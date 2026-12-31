package openai_ws_v2

import (
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/openaitiming"
)

type relayTurnTiming struct {
	openAITiming          openaitiming.Collector
	startAt               time.Time
	firstTokenMs          *int
	firstEventTTFTMs      *int
	firstResponseModel    string
	terminalResponseModel string
	responseModelConflict bool
}

func (s *relayState) startsFirstToken(eventType string, message []byte) bool {
	// The local Codex first-event metric is independent of the configurable
	// token classifier. Preserve it while aligning payload-aware token timing.
	if isFirstEventTTFTEvent(eventType) {
		return true
	}
	if s != nil && s.isFirstTokenEvent != nil {
		return !isTerminalEvent(eventType) && s.isFirstTokenEvent(eventType, message)
	}
	return isTTFTEvent(eventType, s != nil && s.legacyTTFT)
}

func openAIWSRelayGetOrInitTurnTiming(state *relayState, responseID string, now time.Time) *relayTurnTiming {
	if state == nil {
		return nil
	}
	if state.turnTimingByID == nil {
		state.turnTimingByID = make(map[string]*relayTurnTiming, 8)
	}
	timing, ok := state.turnTimingByID[responseID]
	if !ok || timing == nil || timing.startAt.IsZero() {
		timing = &relayTurnTiming{startAt: now}
		state.turnTimingByID[responseID] = timing
		state.activeTurn = timing
		return timing
	}
	return timing
}

func openAIWSRelayDeleteTurnTiming(state *relayState, responseID string) (relayTurnTiming, bool) {
	if state == nil || state.turnTimingByID == nil {
		return relayTurnTiming{}, false
	}
	timing, ok := state.turnTimingByID[responseID]
	if !ok || timing == nil {
		return relayTurnTiming{}, false
	}
	delete(state.turnTimingByID, responseID)
	if state.activeTurn == timing {
		state.activeTurn = nil
	}
	return *timing, true
}

func openAIWSRelayActiveTurnID(state *relayState) string {
	if state == nil || state.activeTurn == nil {
		return ""
	}
	for responseID, timing := range state.turnTimingByID {
		if timing == state.activeTurn {
			return responseID
		}
	}
	return ""
}

func openAIWSRelayCloneIntPtr(v *int) *int {
	if v == nil {
		return nil
	}
	cloned := *v
	return &cloned
}

func (s *relayState) setPendingFirstEventTTFT(value *int) {
	if s == nil {
		return
	}
	s.pendingFirstEventMu.Lock()
	s.pendingFirstEventTTFTMs = openAIWSRelayCloneIntPtr(value)
	s.pendingFirstEventMu.Unlock()
}

func (s *relayState) resetFirstEventTTFT() {
	if s == nil {
		return
	}
	s.pendingFirstEventMu.Lock()
	s.firstEventTTFTMs = nil
	s.pendingFirstEventTTFTMs = nil
	s.pendingFirstEventMu.Unlock()
}

func (s *relayState) setFirstEventTTFTIfNil(value *int) {
	if s == nil || value == nil {
		return
	}
	s.pendingFirstEventMu.Lock()
	if s.firstEventTTFTMs == nil {
		s.firstEventTTFTMs = openAIWSRelayCloneIntPtr(value)
	}
	s.pendingFirstEventMu.Unlock()
}

func (s *relayState) firstEventTTFT() *int {
	if s == nil {
		return nil
	}
	s.pendingFirstEventMu.Lock()
	defer s.pendingFirstEventMu.Unlock()
	return openAIWSRelayCloneIntPtr(s.firstEventTTFTMs)
}

func (s *relayState) clearFirstEventTTFT() {
	if s == nil {
		return
	}
	s.pendingFirstEventMu.Lock()
	s.firstEventTTFTMs = nil
	s.pendingFirstEventTTFTMs = nil
	s.pendingFirstEventMu.Unlock()
}

func (s *relayState) pendingFirstEventTTFT() *int {
	if s == nil {
		return nil
	}
	s.pendingFirstEventMu.Lock()
	defer s.pendingFirstEventMu.Unlock()
	return openAIWSRelayCloneIntPtr(s.pendingFirstEventTTFTMs)
}

func (s *relayState) takePendingFirstEventTTFT() *int {
	if s == nil {
		return nil
	}
	s.pendingFirstEventMu.Lock()
	defer s.pendingFirstEventMu.Unlock()
	value := openAIWSRelayCloneIntPtr(s.pendingFirstEventTTFTMs)
	s.pendingFirstEventTTFTMs = nil
	return value
}
