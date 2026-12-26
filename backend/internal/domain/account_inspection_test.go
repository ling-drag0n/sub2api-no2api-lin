package domain

import "testing"

func TestInspectionPauseOwnershipIsIndependent(t *testing.T) {
	for _, source := range []string{"", AccountAutoEnableSourceManual, AccountAutoEnableSourceQualityProbe, AccountAutoEnableSourceOpenAIOAuthFailure, AccountAutoEnableSourceInspection} {
		account := &Account{Extra: map[string]any{AccountAutoEnableSourceExtraKey: source}}
		if got, want := account.InspectionAutoPaused(), source == AccountAutoEnableSourceInspection; got != want {
			t.Errorf("source %q: got %v, want %v", source, got, want)
		}
		account.Schedulable = true
		if account.InspectionAutoPaused() {
			t.Errorf("enabled account is never inspection paused: %q", source)
		}
	}
}
