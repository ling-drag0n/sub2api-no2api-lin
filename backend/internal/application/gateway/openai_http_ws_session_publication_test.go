package gateway

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// A client is allowed to start the next HTTP request as soon as the terminal
// event is written. Response ownership and the socket binding therefore need
// to be visible before the terminal becomes client-visible.
type httpWSSessionPublicationWriter struct {
	gin.ResponseWriter
	beforeWrite func([]byte)
}

func (w *httpWSSessionPublicationWriter) Write(p []byte) (int, error) {
	w.beforeWrite(p)
	return w.ResponseWriter.Write(p)
}

func TestHTTPWSSessionPublicationIsReadyBeforeTerminalDelivery(t *testing.T) {
	for _, stream := range []bool{true, false} {
		t.Run(fmt.Sprintf("stream_%v", stream), func(t *testing.T) {
			const responseID = "resp_publication_ready"
			conn := newHTTPWSSessionFlowConn(
				httpWSSessionFlowCompleted(responseID, "["+httpWSSessionFlowAnswerOne+"]"),
			)
			svc, account, _, _ := newHTTPWSSessionFlowFixture(t, conn)
			c, _ := newHTTPWSSessionFlowContext()
			store := svc.getOpenAIWSStateStore()
			var checked bool
			var ownerAtDelivery int64
			var connAtDelivery string
			var sessionConnAtDelivery string
			scope := openAIHTTPWSSessionScope(c, account, httpWSSessionIdentity(c, nil))
			c.Writer = &httpWSSessionPublicationWriter{
				ResponseWriter: c.Writer,
				beforeWrite: func(p []byte) {
					if checked || !bytes.Contains(p, []byte(responseID)) {
						return
					}
					checked = true
					ownerAtDelivery, _ = store.GetResponseAccount(context.Background(), 0, responseID)
					connAtDelivery, _ = store.GetResponseConn(responseID)
					sessionConnAtDelivery, _ = store.GetSessionConn(0, scope)
				},
			}
			body := []byte(fmt.Sprintf(
				`{"model":"gpt-5.6","stream":%t,"store":false,"input":[%s]}`,
				stream,
				httpWSSessionFlowUserOne,
			))
			_, err := svc.Forward(context.Background(), c, account, body)
			require.NoError(t, err)
			require.True(t, checked, "the terminal response must reach the client")
			require.Equal(t, account.ID, ownerAtDelivery,
				"response ownership must be registered before terminal delivery")
			require.NotEmpty(t, connAtDelivery,
				"response-to-socket binding must be registered before terminal delivery")
			require.Equal(t, connAtDelivery, sessionConnAtDelivery,
				"a full-history client starting immediately also needs the session socket binding")
		})
	}
}

func TestHTTPWSSessionFailedEnvelopeDoesNotPublishParent(t *testing.T) {
	for _, terminal := range []string{
		`{"type":"response.completed","error":{"message":"terminal error"},"response":{"id":"resp_invalid_parent","status":"completed","output":[]}}`,
		`{"type":"response.done","response":{"id":"resp_invalid_parent","status":"done","incomplete_details":{"reason":"max_output_tokens"},"output":[]}}`,
	} {
		conn := newHTTPWSSessionFlowConn(terminal)
		svc, account, _, _ := newHTTPWSSessionFlowFixture(t, conn)
		c, _ := newHTTPWSSessionFlowContext()
		_, err := svc.Forward(t.Context(), c, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))
		require.NoError(t, err)
		store := svc.getOpenAIWSStateStore()
		owner, err := store.GetResponseAccount(t.Context(), 0, "resp_invalid_parent")
		require.NoError(t, err)
		require.Zero(t, owner, "an error or incomplete envelope cannot establish a successful parent")
		_, bound := store.GetResponseConn("resp_invalid_parent")
		require.False(t, bound)
	}
}

func TestHTTPWSTerminalStatusClassifiesFailedDoneAndPreservesJSONError(t *testing.T) {
	for _, stream := range []bool{true, false} {
		for _, tc := range []struct {
			name           string
			terminal       string
			wantScheduling bool
			wantError      bool
		}{
			{
				name:           "completed_with_outer_error",
				terminal:       `{"type":"response.completed","error":{"message":"terminal error"},"response":{"id":"resp_outer_error","status":"completed","output":[]}}`,
				wantScheduling: false,
				wantError:      true,
			},
			{
				name:           "done_failed",
				terminal:       `{"type":"response.done","response":{"id":"resp_done_failed","status":"failed","error":{"message":"terminal error"},"output":[]}}`,
				wantScheduling: false,
				wantError:      true,
			},
			{
				name:           "done_incomplete",
				terminal:       `{"type":"response.done","response":{"id":"resp_done_incomplete","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[]}}`,
				wantScheduling: true,
				wantError:      false,
			},
		} {
			t.Run(fmt.Sprintf("stream_%v/%s", stream, tc.name), func(t *testing.T) {
				conn := newHTTPWSSessionFlowConn(tc.terminal)
				svc, account, _, _ := newHTTPWSSessionFlowFixture(t, conn)
				c, recorder := newHTTPWSSessionFlowContext()
				body := strings.Replace(string(httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", "")), `"stream":true`, fmt.Sprintf(`"stream":%t`, stream), 1)
				result, err := svc.Forward(t.Context(), c, account, []byte(body))
				require.NoError(t, err)
				require.NotNil(t, result)
				require.Equal(t, tc.wantScheduling, result.SucceededForScheduling())
				require.Equal(t, tc.wantError, strings.Contains(recorder.Body.String(), "terminal error"))
				_, bound := svc.getOpenAIWSStateStore().GetResponseConn(gjson.Get(tc.terminal, "response.id").String())
				require.False(t, bound, "failed or incomplete terminal must not publish a continuation socket")
			})
		}
	}
}
