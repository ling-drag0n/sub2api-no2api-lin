package repository

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/usagestats"
	"github.com/stretchr/testify/require"
)

func TestHTTPUpstreamMetricBodyClassification(t *testing.T) {
	const tooLarge = `{"error":{"code":"context_length_exceeded"}}`
	oversized := tooLarge + strings.Repeat(" ", upstreamMetricBodyLimit)
	base := time.Now().UnixNano()
	for i, tc := range []struct {
		name   string
		status int
		body   string
		skip   bool
	}{
		{"status_only", 413, "not JSON", true},
		{"code", 400, tooLarge, true},
		{"payload", 422, `{"error":{"type":"request_too_large"}}`, true},
		{"nested", 502, `{"response":{"error":{"message":"Your input exceeds the context window of this model"}}}`, true},
		{"anthropic", 400, `{"error":{"message":"prompt is too long: 901 tokens > 900 maximum"}}`, true},
		{"ignored_input", 400, `{"input":{"code":"context_length_exceeded"},"error":{"message":"invalid format"}}`, false},
		{"unknown_error", 502, `{"error":{"type":"server_error"}}`, false},
		{"invalid_json", 422, tooLarge + "not JSON", false},
		{"over_limit", 400, oversized, false},
		{"quota", 429, tooLarge, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := base + int64(i)
			reader := strings.NewReader(tc.body)
			resp := &http.Response{StatusCode: tc.status, Body: io.NopCloser(reader), ContentLength: -1}
			observeUpstreamHTTPResponse(&http.Request{Method: http.MethodPost}, resp, id)
			require.Equal(t, len(tc.body), reader.Len(), "must not read ahead")
			got, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.Equal(t, tc.body, string(got))
			require.NoError(t, resp.Body.Close())
			require.NoError(t, resp.Body.Close())
			want := usagestats.AccountTransportStats{HTTPResponses: 1, HTTPErrors: 1}
			if tc.skip {
				want = usagestats.AccountTransportStats{}
			}
			require.Equal(t, want, usagestats.SnapshotAccountTransport(id, time.Now()))
		})
	}
}

func TestHTTPUpstreamMetricBodyPartialReadRetainsHeaderTime(t *testing.T) {
	const fragment = `{"error":{"code":"context_length_exceeded"}}`
	id := time.Now().UnixNano()
	at := time.Now().Add(-time.Hour)
	reader := strings.NewReader(fragment + " trailing error")
	body := &upstreamMetricBody{
		ReadCloser: io.NopCloser(reader), status: 400, accountID: id, received: at, length: int64(reader.Len()),
	}
	got := make([]byte, len(fragment))
	_, err := io.ReadFull(body, got)
	require.NoError(t, err)
	require.NoError(t, body.Close())
	require.Equal(t, len(" trailing error"), reader.Len())
	require.Equal(t, usagestats.AccountTransportStats{HTTPResponses: 1, HTTPErrors: 1},
		usagestats.SnapshotAccountTransportSince(id, at, at.Add(time.Second)))
	require.Empty(t, usagestats.SnapshotAccountTransportSince(id, at.Add(time.Second), time.Now()))
}

func TestHTTPUpstreamMetricBodyConcurrentClose(t *testing.T) {
	reader, writer := io.Pipe()
	t.Cleanup(func() { _ = writer.Close() })
	started := make(chan struct{})
	id := time.Now().UnixNano()
	resp := &http.Response{StatusCode: 502, ContentLength: -1, Body: &notifyReadCloser{ReadCloser: reader, started: started}}
	observeUpstreamHTTPResponse(&http.Request{Method: http.MethodPost}, resp, id)
	done := make(chan error, 1)
	go func() {
		_, err := resp.Body.Read(make([]byte, 8))
		done <- err
	}()
	<-started
	closed := make(chan error, 1)
	go func() { closed <- resp.Body.Close() }()
	select {
	case err := <-closed:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("Close must unblock an in-flight Read")
	}
	require.ErrorIs(t, <-done, io.ErrClosedPipe)
	require.Equal(t, usagestats.AccountTransportStats{HTTPResponses: 1, HTTPErrors: 1}, usagestats.SnapshotAccountTransport(id, time.Now()))
}

func TestHTTPUpstreamMetricBodyPreservesLifecycle(t *testing.T) {
	const payload = `{"error":{"code":"context_length_exceeded"}}`
	for _, tls := range []bool{false, true} {
		t.Run(fmt.Sprintf("tls=%v", tls), func(t *testing.T) {
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, payload)
			}))
			if tls {
				srv.StartTLS()
			} else {
				srv.Start()
			}
			t.Cleanup(srv.Close)
			upstream, do := lifecycleClient(t, srv, tls)
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL, nil)
			require.NoError(t, err)
			resp, err := do(req)
			require.NoError(t, err)
			got, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.Equal(t, payload, string(got))
			require.NoError(t, resp.Body.Close())
			requireNoUpstreamInFlight(t, upstream)
		})
	}
}
