package usagestats

import (
	"sync"
	"testing"
	"time"
)

func resetAccountTransportStats() {
	accountTransportState.Lock()
	clear(accountTransportState.accounts)
	clear(accountTransportState.ring[:])
	accountTransportState.next = 0
	accountTransportState.Unlock()
}

func TestSnapshotAccountTransportUsesRollingWindow(t *testing.T) {
	resetAccountTransportStats()
	base := time.Unix(1_800_000_000, 0)
	RecordAccountTransportHTTP(11, 200, base.Add(-59*time.Minute))
	RecordAccountTransportHTTP(11, 503, base.Add(-2*time.Minute))
	RecordAccountTransportWSResult(11, true, base.Add(-time.Minute))
	RecordAccountTransportHTTP(11, 200, base.Add(-60*time.Minute))

	got := SnapshotAccountTransport(11, base)
	if got.HTTPResponses != 2 || got.HTTPErrors != 1 || got.WSTurns != 1 || got.WSDisconnects != 1 {
		t.Fatalf("unexpected rolling stats: %+v", got)
	}
}

func TestRecordAccountTransportWSResultKeepsTurnAndDisconnectTogether(t *testing.T) {
	resetAccountTransportStats()
	base := time.Unix(1_800_000_000, 0)
	RecordAccountTransportWSResult(11, true, base.Add(-60*time.Minute))
	RecordAccountTransportWSResult(11, false, base.Add(-time.Minute))

	got := SnapshotAccountTransport(11, base)
	if got.WSTurns != 1 || got.WSDisconnects != 0 {
		t.Fatalf("unexpected WS rolling stats: %+v", got)
	}
}

func TestSnapshotAccountTransportSinceUsesExactHalfOpenWindow(t *testing.T) {
	resetAccountTransportStats()
	end := time.Unix(1_800_000_000, 1234)
	start := end.Add(-time.Minute)
	RecordAccountTransportHTTP(11, 200, start)
	RecordAccountTransportHTTP(11, 502, end)
	RecordAccountTransportHTTP(11, 400, start.Add(-time.Nanosecond))
	RecordAccountTransportHTTP(11, 413, start)
	RecordAccountTransportHTTP(11, 103, start)
	RecordAccountTransportHTTP(11, 600, start)
	RecordAccountTransportHTTP(12, 503, start)
	RecordAccountTransportWSResult(11, true, end.Add(-time.Nanosecond))
	RecordAccountTransportWSResult(11, false, end.Add(-24*time.Hour))
	RecordAccountTransportHTTP(11, 429, end.Add(-24*time.Hour-time.Nanosecond))
	RecordAccountTransportHTTP(11, 301, end.Add(-30*time.Second))

	got := SnapshotAccountTransportSince(11, start, end)
	if want := (AccountTransportStats{HTTPResponses: 2, WSTurns: 1, WSDisconnects: 1}); got != want {
		t.Fatalf("one minute: %+v, want %+v", got, want)
	}
	got = SnapshotAccountTransportSince(11, end.Add(-25*time.Hour), end)
	if want := (AccountTransportStats{HTTPResponses: 3, HTTPErrors: 1, WSTurns: 2, WSDisconnects: 1}); got != want {
		t.Fatalf("one day: %+v, want %+v", got, want)
	}
	for _, invalid := range []AccountTransportStats{
		SnapshotAccountTransportSince(11, end, end),
		SnapshotAccountTransportSince(11, end, start),
		SnapshotAccountTransportSince(-1, start, end),
		SnapshotAccountTransportSince(13, start, end),
	} {
		if invalid != (AccountTransportStats{}) {
			t.Fatalf("invalid or empty window: %+v", invalid)
		}
	}
}

func TestAccountTransportStatsAreBoundedAcrossAccounts(t *testing.T) {
	resetAccountTransportStats()
	now := time.Unix(1_800_000_000, 0)
	RecordAccountTransportHTTP(7, 503, now)
	RecordAccountTransportWSResult(8, true, now)
	RecordAccountTransportHTTP(7, 200, now)
	for i := 0; i < accountTransportMaxObservations-1; i++ {
		RecordAccountTransportWSResult(9, false, now)
	}
	if got := SnapshotAccountTransport(7, now); got.HTTPResponses != 1 || got.HTTPErrors != 0 {
		t.Fatalf("wrong partial eviction: %+v", got)
	}
	if _, exists := accountTransportState.accounts[8]; exists {
		t.Fatal("empty account index retained after eviction")
	}
	for i := 0; i < accountTransportMaxObservations; i++ {
		RecordAccountTransportWSResult(9, true, now)
	}
	got := SnapshotAccountTransport(9, now)
	if got.WSTurns != accountTransportMaxObservations || got.WSDisconnects != got.WSTurns || len(accountTransportState.accounts) != 1 {
		t.Fatalf("unexpected full ring counts: %+v", got)
	}
}

func TestAccountTransportStatsAreConcurrencySafe(t *testing.T) {
	resetAccountTransportStats()
	base := time.Unix(1_800_000_000, 0)
	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 1500; i++ {
				RecordAccountTransportHTTP(1, 200, base)
				RecordAccountTransportWSResult(1, true, base)
				if i%100 == 0 {
					got := SnapshotAccountTransport(1, base)
					if got.WSTurns != got.WSDisconnects {
						t.Errorf("partial observation: %+v", got)
					}
				}
			}
		}()
	}
	wg.Wait()
	got := SnapshotAccountTransport(1, base)
	if got.HTTPResponses != 12000 || got.WSTurns != 12000 || got.WSDisconnects != 12000 {
		t.Fatalf("missing concurrent observations: %+v", got)
	}
}
