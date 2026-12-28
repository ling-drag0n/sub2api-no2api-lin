package openaiws

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestOpenAIWSConnLeaseHTTPWSSessionCheckpointCopyAndClose(t *testing.T) {
	conn := NewOpenAIWSConn("checkpoint", 42, &openAIWSFakeConn{}, nil)
	lease := &OpenAIWSConnLease{conn: conn}
	input := HTTPWSSessionCheckpoint{
		AccountID: 42, Scope: "scope", ResponseID: "resp-1",
		InputItemHashes:  []string{"hash-a", "hash-b"},
		PendingToolCalls: map[string]string{"call-1": "function_call_output"},
	}
	lease.SetHTTPWSSessionCheckpoint(input)
	input.InputItemHashes[0] = "mutated"

	got, ok := lease.HTTPWSSessionCheckpoint()
	require.True(t, ok)
	require.Equal(t, "scope", got.Scope)
	require.Equal(t, "resp-1", got.ResponseID)
	require.Equal(t, []string{"hash-a", "hash-b"}, got.InputItemHashes)
	require.Equal(t, map[string]string{"call-1": "function_call_output"}, got.PendingToolCalls)

	got.InputItemHashes[0] = "changed outside"
	again, ok := lease.HTTPWSSessionCheckpoint()
	require.True(t, ok)
	require.Equal(t, "hash-a", again.InputItemHashes[0])
	got.PendingToolCalls["call-1"] = "custom_tool_call_output"
	again, ok = lease.HTTPWSSessionCheckpoint()
	require.True(t, ok)
	require.Equal(t, "function_call_output", again.PendingToolCalls["call-1"])

	conn.close()
	require.Nil(t, conn.checkpoint)
	require.Zero(t, conn.checkpointExpiresAt)
	_, ok = lease.HTTPWSSessionCheckpoint()
	require.False(t, ok)
}

func TestOpenAIWSConnLeaseHTTPWSSessionCheckpointCannotReadAfterRelease(t *testing.T) {
	conn := NewOpenAIWSConn("checkpoint-release", 42, &openAIWSFakeConn{}, nil)
	lease := &OpenAIWSConnLease{conn: conn}
	lease.SetHTTPWSSessionCheckpoint(HTTPWSSessionCheckpoint{AccountID: 42, ResponseID: "resp"})
	lease.Release()
	_, ok := lease.HTTPWSSessionCheckpoint()
	require.False(t, ok)
}

func TestOpenAIWSConnHTTPCheckpointInvalidatedBeforeAnyWrite(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fail  bool
		write func(*openAIWSConn) error
	}{
		{name: "native", write: func(conn *openAIWSConn) error {
			return conn.writeJSON(map[string]any{"type": "response.create"}, context.Background())
		}},
		{name: "prewarm", write: func(conn *openAIWSConn) error {
			return conn.writeJSONWithTimeout(context.Background(), map[string]any{"type": "response.create", "generate": false}, time.Second)
		}},
		{name: "failed", fail: true, write: func(conn *openAIWSConn) error {
			return conn.writeJSONWithTimeout(context.Background(), map[string]any{"type": "response.create"}, time.Second)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws := &openAIWSFakeConn{closed: tc.fail}
			conn := NewOpenAIWSConn("checkpoint-write", 42, ws, nil)
			lease := &OpenAIWSConnLease{conn: conn}
			lease.SetHTTPWSSessionCheckpoint(HTTPWSSessionCheckpoint{AccountID: 42, ResponseID: "resp"})
			err := tc.write(conn)
			if tc.fail {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			_, ok := lease.HTTPWSSessionCheckpoint()
			require.False(t, ok, "even a failed write invalidates the prior socket baseline")
		})
	}
}

func TestOpenAIWSConnHTTPCheckpointExpiresWithSocketLocalTTL(t *testing.T) {
	conn := NewOpenAIWSConn("checkpoint-expiry", 42, &openAIWSFakeConn{}, nil)
	lease := &OpenAIWSConnLease{conn: conn}
	lease.SetHTTPWSSessionCheckpoint(HTTPWSSessionCheckpoint{
		AccountID: 42, ResponseID: "resp", Scope: "owner",
		InputItemHashes: []string{"history"}, RequestFingerprint: "request",
		PendingToolCalls: map[string]string{"call": "function_call_output"},
	})
	require.WithinDuration(t, time.Now().Add(10*time.Minute), conn.checkpointExpiresAt, time.Second)
	conn.checkpointMu.Lock()
	conn.checkpointExpiresAt = time.Now().Add(-time.Second)
	conn.checkpointMu.Unlock()
	checkpoint, ok := lease.HTTPWSSessionCheckpoint()
	require.True(t, ok, "a proven parent survives the optional delta TTL on the same socket")
	require.Equal(t, "resp", checkpoint.ResponseID)
	require.Equal(t, "owner", checkpoint.Scope)
	require.Empty(t, checkpoint.InputItemHashes)
	require.Empty(t, checkpoint.PendingToolCalls)
	require.Empty(t, checkpoint.RequestFingerprint)
}
