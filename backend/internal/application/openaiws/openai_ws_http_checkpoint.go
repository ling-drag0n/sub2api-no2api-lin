package openaiws

import (
	"maps"
	"slices"
)

// HTTPWSSessionCheckpoint holds the completed parent on one leased socket.
// Input hashes are optional delta-optimization data; their absence must not
// invalidate explicit continuation. The lease serializes reads and updates.
type HTTPWSSessionCheckpoint struct {
	Scope string

	AccountID  int64
	ResponseID string
	Model      string
	WindowID   string

	RequestFingerprint string
	InputItemHashes    []string
	PendingToolCalls   map[string]string
}

func cloneHTTPWSSessionCheckpoint(checkpoint HTTPWSSessionCheckpoint) HTTPWSSessionCheckpoint {
	checkpoint.InputItemHashes = slices.Clone(checkpoint.InputItemHashes)
	checkpoint.PendingToolCalls = maps.Clone(checkpoint.PendingToolCalls)
	return checkpoint
}
