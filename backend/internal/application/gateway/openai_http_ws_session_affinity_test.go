package gateway

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestHTTPWSSessionPreservesOtherSessionCheckpoint(t *testing.T) {
	const (
		rootA   = httpWSSessionFlowUserOne
		rootB   = httpWSSessionFlowUserThree
		prefixA = rootA + "," + httpWSSessionFlowAnswerOne + ","
		branch  = prefixA + httpWSSessionFlowUserThree
	)
	for _, tc := range []struct {
		name                     string
		capacity                 int
		thread, evict, nonStream bool
	}{
		{name: "busy_wait_on_original", capacity: 2},
		{name: "busy_open_independent_socket", capacity: 3, thread: true},
		{name: "evicted_rebuild_json", capacity: 2, evict: true, nonStream: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gate := make(chan struct{})
			release := sync.OnceFunc(func() { close(gate) })
			defer release()
			a := newHTTPWSSessionFlowConn(
				httpWSSessionFlowCompleted("resp_a", "["+httpWSSessionFlowAnswerOne+"]"),
				httpWSSessionFlowCompleted("resp_first", "["+httpWSSessionFlowAnswerTwo+"]"),
				httpWSSessionFlowCompleted("resp_queued", "[]"),
			)
			a.gates = []<-chan struct{}{nil, gate}
			b := newHTTPWSSessionFlowConn(
				httpWSSessionFlowCompleted("resp_b", "["+httpWSSessionFlowAnswerOne+"]"),
				httpWSSessionFlowCompleted("resp_b_next", "[]"),
			)
			fresh := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_fresh", "[]"))
			svc, account, _, httpUpstream := newHTTPWSSessionFlowFixture(t, a, b, fresh)
			cfg := &svc.cfg.Gateway.OpenAIWS
			cfg.MaxConnsPerAccount, cfg.MaxIdlePerAccount, account.Concurrency = tc.capacity, tc.capacity, tc.capacity
			cfg.QueueLimitPerConn = 1
			turn := func(lane, input string) error {
				c, _ := newHTTPWSSessionFlowContext()
				if tc.thread {
					c.Request.Header.Set("x-codex-turn-metadata", `{"thread_id":"`+lane+`"}`)
				} else {
					c.Request.Header.Set("session_id", "fixture-"+lane)
				}
				_, err := svc.Forward(t.Context(), c, account, httpWSSessionFlowRequestWithStream("["+input+"]", "", !tc.nonStream))
				return err
			}

			require.NoError(t, turn("a", rootA))
			require.NoError(t, turn("b", rootB))
			require.Len(t, a.payloads(), 1)
			require.Len(t, b.payloads(), 1)
			if tc.evict {
				id, ok := svc.getOpenAIWSStateStore().GetResponseConn("resp_a")
				require.True(t, ok)
				svc.openaiWSPool.EvictConn(account.ID, id)
				require.NoError(t, turn("a", branch))
			} else {
				// 首个 A 分支占住连接，直到第二个分支已选定自己的去向。
				done := make(chan error, 2)
				go func() { done <- turn("a", prefixA+httpWSSessionFlowUserTwo) }()
				require.Eventually(t, func() bool { return len(a.payloads()) == 2 }, time.Second, time.Millisecond)
				go func() { done <- turn("a", branch) }()
				require.Eventually(t, func() bool {
					return len(b.payloads()) > 1 || len(fresh.payloads()) > 0 || svc.openaiWSPool.SnapshotMetrics().AcquireQueueWaitTotal > 0
				}, time.Second, time.Millisecond)
				release()
				require.NoError(t, <-done)
				require.NoError(t, <-done)
				require.Equal(t, "resp_a", gjson.GetBytes(a.payloads()[1], "previous_response_id").String())
			}
			require.Len(t, b.payloads(), 1, "A 的独立分支不应改写 B 的检查点")
			var frame []byte
			if tc.evict || tc.capacity > 2 {
				require.Len(t, fresh.payloads(), 1)
				frame = fresh.payloads()[0]
			} else {
				require.Len(t, a.payloads(), 3)
				frame = a.payloads()[2]
			}
			require.False(t, gjson.GetBytes(frame, "previous_response_id").Exists())
			require.JSONEq(t, "["+branch+"]", gjson.GetBytes(frame, "input").Raw)

			require.NoError(t, turn("b", rootB+","+httpWSSessionFlowAnswerOne+","+httpWSSessionFlowUserTwo))
			require.Len(t, b.payloads(), 2)
			next := b.payloads()[1]
			require.Equal(t, "resp_b", gjson.GetBytes(next, "previous_response_id").String())
			require.JSONEq(t, "["+httpWSSessionFlowUserTwo+"]", gjson.GetBytes(next, "input").Raw)
			require.Empty(t, httpUpstream.Requests)
		})
	}
}
