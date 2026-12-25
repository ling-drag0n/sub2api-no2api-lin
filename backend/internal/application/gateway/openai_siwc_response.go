package gateway

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"

	appbilling "github.com/DR-lin-eng/sub2api-no2api/internal/application/billing"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/apicompat"
	"github.com/tidwall/gjson"
)

// restoreSIWCHTTPResponse reverses only the client-tool lowering performed for
// this SIWC request. Error responses stay untouched so the normal upstream
// error classifier sees the original status and body.
func restoreSIWCHTTPResponse(resp *http.Response, mapping apicompat.ResponsesClientToolMapping, cfg *config.Config) error {
	if resp == nil || resp.Body == nil || mapping.Empty() || resp.StatusCode >= http.StatusBadRequest {
		return nil
	}

	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil {
		mediaType = strings.TrimSpace(strings.SplitN(resp.Header.Get("Content-Type"), ";", 2)[0])
	}
	mediaType = strings.ToLower(mediaType)
	if mediaType != "text/event-stream" && mediaType != "application/json" && mediaType != "text/json" && !strings.HasSuffix(mediaType, "+json") {
		// Some compatible HTTP proxies omit or rewrite Content-Type. SIWC still
		// needs to restore lowered client tools, so inspect only a small prefix
		// and replay it through the selected bounded reader. Do not use Peek or
		// ReadFull here: the first SSE frame must not wait for an arbitrary
		// prefix size to fill.
		sniffedMediaType, sniffedBody, sniffErr := sniffSIWCResponseBody(resp.Body)
		if sniffErr != nil {
			return sniffErr
		}
		mediaType = sniffedMediaType
		resp.Body = sniffedBody
		resp.Header.Set("Content-Type", mediaType)
	}
	if mediaType == "application/json" || mediaType == "text/json" || strings.HasSuffix(mediaType, "+json") {
		// SIWC always requests SSE on the HTTP Responses wire, but a compatible
		// proxy may incorrectly label that body as JSON. Sniff only a bounded
		// prefix and replay it so ordinary JSON still uses the bounded reader
		// below and retains its exact Content-Length handling.
		sniffedMediaType, sniffedBody, sniffErr := sniffSIWCResponseBody(resp.Body)
		if sniffErr != nil {
			return sniffErr
		}
		resp.Body = sniffedBody
		if sniffedMediaType == "text/event-stream" {
			mediaType = sniffedMediaType
			resp.Header.Set("Content-Type", mediaType)
		}
	}
	switch {
	case mediaType == "text/event-stream":
		resp.Body = newSIWCResponsesClientToolStreamBody(resp.Body, mapping, siwcResponseLineSize(cfg))
		resp.ContentLength = -1
		resp.Header.Del("Content-Length")
		return nil
	case mediaType == "application/json", mediaType == "text/json", strings.HasSuffix(mediaType, "+json"):
		return restoreSIWCJSONResponseBody(resp, mapping, gatewayprotocol.ResolveUpstreamResponseReadLimit(cfg))
	default:
		return fmt.Errorf("SIWC Responses response body is neither JSON nor SSE")
	}
}

const siwcResponseSniffLimit = 4 << 10

func sniffSIWCResponseBody(source io.ReadCloser) (string, io.ReadCloser, error) {
	prefix := make([]byte, 0, 256)
	chunk := make([]byte, 256)
	for len(prefix) < siwcResponseSniffLimit {
		n, err := source.Read(chunk)
		if err != nil && err != io.EOF {
			return "", nil, fmt.Errorf("sniff SIWC Responses response body: %w", err)
		}
		if n > 0 {
			prefix = append(prefix, chunk[:n]...)
			if mediaType := classifySIWCResponsePrefix(prefix); mediaType != "" {
				return mediaType, struct {
					io.Reader
					io.Closer
				}{
					Reader: io.MultiReader(bytes.NewReader(prefix), source),
					Closer: source,
				}, nil
			}
		}
		if err == io.EOF {
			break
		}
		if n == 0 {
			return "", nil, fmt.Errorf("sniff SIWC Responses response body: empty read")
		}
	}
	return "", nil, fmt.Errorf("SIWC Responses response body is neither JSON nor SSE")
}

func classifySIWCResponsePrefix(prefix []byte) string {
	trimmed := bytes.TrimLeft(prefix, " \t\r\n")
	trimmed = bytes.TrimPrefix(trimmed, []byte{0xef, 0xbb, 0xbf})
	if len(trimmed) == 0 {
		return ""
	}
	if trimmed[0] == '{' || trimmed[0] == '[' {
		return "application/json"
	}
	for _, marker := range []string{"data:", "event:", "id:", "retry:"} {
		markerBytes := []byte(marker)
		if len(trimmed) < len(markerBytes) && bytes.HasPrefix(markerBytes, trimmed) {
			return ""
		}
		if bytes.HasPrefix(trimmed, markerBytes) {
			return "text/event-stream"
		}
	}
	if trimmed[0] == ':' {
		return "text/event-stream"
	}
	return "unknown"
}

func siwcResponseLineSize(cfg *config.Config) int {
	if cfg != nil && cfg.Gateway.MaxLineSize > 0 {
		return cfg.Gateway.MaxLineSize
	}
	return appbilling.DefaultMaxLineSize
}

func restoreSIWCJSONResponseBody(resp *http.Response, mapping apicompat.ResponsesClientToolMapping, limit int64) error {
	if limit <= 0 {
		limit = gatewayprotocol.ResolveUpstreamResponseReadLimit(nil)
	}
	source := resp.Body
	payload, err := io.ReadAll(io.LimitReader(source, limit+1))
	closeErr := source.Close()
	if err != nil {
		resp.Body = io.NopCloser(bytes.NewReader(payload))
		return fmt.Errorf("read SIWC Responses JSON body: %w", err)
	}
	if int64(len(payload)) > limit {
		resp.Body = io.NopCloser(bytes.NewReader(payload))
		return fmt.Errorf("SIWC Responses JSON body exceeds %d bytes", limit)
	}
	restored, changed, err := apicompat.RestoreResponsesClientToolPayload(payload, mapping)
	if err != nil {
		resp.Body = io.NopCloser(bytes.NewReader(payload))
		return fmt.Errorf("restore SIWC Responses client tools: %w", err)
	}
	if !changed {
		restored = payload
	}
	resp.Body = io.NopCloser(bytes.NewReader(restored))
	resp.ContentLength = int64(len(restored))
	resp.Header.Set("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
	if closeErr != nil {
		return fmt.Errorf("close SIWC Responses JSON body: %w", closeErr)
	}
	return nil
}

type siwcResponsesClientToolStreamBody struct {
	*io.PipeReader
	source    io.ReadCloser
	closeOnce sync.Once
	closeErr  error
}

func (b *siwcResponsesClientToolStreamBody) Close() error {
	readerErr := b.PipeReader.Close()
	sourceErr := b.closeSource()
	if readerErr != nil {
		return readerErr
	}
	return sourceErr
}

func (b *siwcResponsesClientToolStreamBody) closeSource() error {
	b.closeOnce.Do(func() { b.closeErr = b.source.Close() })
	return b.closeErr
}

func newSIWCResponsesClientToolStreamBody(source io.ReadCloser, mapping apicompat.ResponsesClientToolMapping, maxLineSize int) io.ReadCloser {
	reader, writer := io.Pipe()
	body := &siwcResponsesClientToolStreamBody{PipeReader: reader, source: source}
	go transformSIWCResponsesClientToolStream(body, writer, mapping, maxLineSize)
	return body
}

func transformSIWCResponsesClientToolStream(body *siwcResponsesClientToolStreamBody, destination *io.PipeWriter, mapping apicompat.ResponsesClientToolMapping, maxLineSize int) {
	defer func() { _ = body.closeSource() }()
	source := body.source
	if maxLineSize <= 0 {
		maxLineSize = appbilling.DefaultMaxLineSize
	}
	scanner := bufio.NewScanner(source)
	scanBuf := gatewayprotocol.GetSSEScannerBuf64K()
	defer gatewayprotocol.PutSSEScannerBuf64K(scanBuf)
	scanner.Buffer(scanBuf[:0], maxLineSize)
	documents := newOpenAISSEJSONDocumentScanner(scanner)
	restorer := apicompat.NewResponsesClientToolStreamRestorer(mapping)
	buffered := bufio.NewWriterSize(destination, 4*1024)
	pendingFields := make([]string, 0, 2)
	frameHadEventField := false
	frameEmitted := false

	writeLine := func(line string) error {
		if _, err := buffered.WriteString(line); err != nil {
			return err
		}
		return buffered.WriteByte('\n')
	}
	writePendingFields := func(payload []byte, includeNonEvent bool) error {
		eventType := strings.TrimSpace(gjsonString(payload, "type"))
		for _, field := range pendingFields {
			if _, isEvent := extractOpenAISSEEventLine(field); isEvent {
				if eventType != "" {
					if err := writeLine("event: " + eventType); err != nil {
						return err
					}
				} else if err := writeLine(field); err != nil {
					return err
				}
				continue
			}
			if includeNonEvent {
				if err := writeLine(field); err != nil {
					return err
				}
			}
		}
		return nil
	}
	writePayloads := func(payloads [][]byte) error {
		for index, payload := range payloads {
			if index == 0 {
				if err := writePendingFields(payload, true); err != nil {
					return err
				}
			} else if frameHadEventField {
				eventType := strings.TrimSpace(gjsonString(payload, "type"))
				if eventType != "" {
					if err := writeLine("event: " + eventType); err != nil {
						return err
					}
				}
			}
			if err := writeLine("data: " + string(payload)); err != nil {
				return err
			}
			if err := writeLine(""); err != nil {
				return err
			}
		}
		return buffered.Flush()
	}

	for documents.Scan() {
		line := documents.Text()
		data, isData := gatewayprotocol.ExtractOpenAISSEDataLine(line)
		if isData {
			payload := []byte(data)
			payloads := [][]byte{payload}
			if json.Valid(payload) {
				var err error
				payloads, _, err = restorer.RestoreEvent(payload)
				if err != nil {
					_ = buffered.Flush()
					_ = destination.CloseWithError(fmt.Errorf("restore SIWC Responses client tool event: %w", err))
					return
				}
			}
			if err := writePayloads(payloads); err != nil {
				_ = destination.CloseWithError(err)
				return
			}
			pendingFields = pendingFields[:0]
			frameHadEventField = false
			frameEmitted = true
			continue
		}

		if line == "" {
			if !frameEmitted {
				for _, field := range pendingFields {
					if err := writeLine(field); err != nil {
						_ = destination.CloseWithError(err)
						return
					}
				}
				if len(pendingFields) > 0 {
					if err := writeLine(""); err != nil {
						_ = destination.CloseWithError(err)
						return
					}
					if err := buffered.Flush(); err != nil {
						_ = destination.CloseWithError(err)
						return
					}
				}
			}
			pendingFields = pendingFields[:0]
			frameHadEventField = false
			frameEmitted = false
			continue
		}
		if _, isEvent := extractOpenAISSEEventLine(line); isEvent {
			frameHadEventField = true
		}
		pendingFields = append(pendingFields, line)
	}

	for _, field := range pendingFields {
		if err := writeLine(field); err != nil {
			_ = destination.CloseWithError(err)
			return
		}
	}
	if err := buffered.Flush(); err != nil {
		_ = destination.CloseWithError(err)
		return
	}
	if err := documents.Err(); err != nil {
		_ = destination.CloseWithError(err)
		return
	}
	_ = destination.Close()
}

func gjsonString(payload []byte, path string) string {
	return gjson.GetBytes(payload, path).String()
}
