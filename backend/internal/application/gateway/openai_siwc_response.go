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
	switch {
	case mediaType == "text/event-stream":
		resp.Body = newSIWCResponsesClientToolStreamBody(resp.Body, mapping, siwcResponseLineSize(cfg))
		resp.ContentLength = -1
		resp.Header.Del("Content-Length")
		return nil
	case mediaType == "application/json", mediaType == "text/json", strings.HasSuffix(mediaType, "+json"):
		return restoreSIWCJSONResponseBody(resp, mapping, gatewayprotocol.ResolveUpstreamResponseReadLimit(cfg))
	default:
		return nil
	}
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
