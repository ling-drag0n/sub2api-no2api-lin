package authguard

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

type siwcCommitErrorStore struct {
	*fakeStore
	committed bool
}

func (s *siwcCommitErrorStore) Complete(ctx context.Context, job Job, plan CommitPlan) (CommitResult, error) {
	if s.committed {
		if _, err := s.fakeStore.Complete(ctx, job, plan); err != nil {
			return CommitResult{}, err
		}
	}
	return CommitResult{}, errors.New("commit outcome not received")
}

func TestSIWCCommitFailureReconcilesWithoutRepeatingLogin(t *testing.T) {
	for _, committed := range []bool{false, true} {
		name := "rolled_back"
		if committed {
			name = "lost_success_response"
		}
		t.Run(name, func(t *testing.T) {
			service, store, authorizer, accounts, _ := newTestService(t)
			owner := &fakeSIWCOwner{session: testSIWCWorkerSession(), credentials: siwcCandidateCredentials()}
			service.SetSIWCSessionOwner(owner)
			_, job := importSIWCRegistration(t, service, accounts, 84, OAuthProfileSIWC)
			authorizer.authorizeFn = func(Login) (ExternalResult, error) {
				return ExternalResult{OAuthProfile: OAuthProfileSIWC, SessionID: owner.session.SessionID, CallbackURL: "http://127.0.0.1:1455/auth/callback?code=fixture&state=fixture"}, nil
			}
			service.store = &siwcCommitErrorStore{fakeStore: store, committed: committed}
			require.NoError(t, service.runNext(context.Background()))
			current, err := store.GetJob(context.Background(), job.ID)
			require.NoError(t, err)
			if committed {
				require.Equal(t, "succeeded", current.Status)
			} else {
				require.Equal(t, "action_required", current.Status)
				require.Equal(t, "storage_unavailable", current.Reason)
			}
			require.Equal(t, 1, owner.startCalls)
			require.Equal(t, 1, owner.exchangeCalls)
		})
	}
}
