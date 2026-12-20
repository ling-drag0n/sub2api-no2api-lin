package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	appadmin "github.com/DR-lin-eng/sub2api-no2api/internal/application/admin"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type batchEmailRepoStub struct {
	rows  []appadmin.AccountEmailCandidates
	calls [][]int64
	err   error
}

func (s *batchEmailRepoStub) ListAccountEmailCandidates(_ context.Context, ids []int64) ([]appadmin.AccountEmailCandidates, error) {
	s.calls = append(s.calls, append([]int64(nil), ids...))
	return s.rows, s.err
}

func requestBatchEmails(t *testing.T, repo *batchEmailRepoStub, ids []int64) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	handler := NewAccountEmailHandler(appadmin.NewAccountEmailService(repo))
	router := gin.New()
	router.POST("/admin/accounts/emails/batch", handler.GetBatchEmails)
	body, err := json.Marshal(gin.H{"account_ids": ids})
	require.NoError(t, err)
	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/admin/accounts/emails/batch", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(recorder, req)
	return recorder
}

func TestAccountHandlerGetBatchEmailsProjectsOnlySelectedIDAndEmail(t *testing.T) {
	parent := appadmin.AccountEmailFields{CredentialEmail: "parent@example.org"}
	selectedParent := appadmin.AccountEmailFields{EmailAddress: "four@example.org", ExtraEmail: "other@example.org", CredentialEmail: "auth@example.org"}
	repo := &batchEmailRepoStub{rows: []appadmin.AccountEmailCandidates{
		{ID: 1, Self: appadmin.AccountEmailFields{EmailAddress: "  First+Tag@Example.com  ", ExtraEmail: "wrong@example.com", CredentialEmail: "auth@example.com"}},
		{ID: 2, Self: appadmin.AccountEmailFields{EmailAddress: "9", ExtraEmail: "second@example.org"}},
		{ID: 3, Self: appadmin.AccountEmailFields{Name: "third@example.org"}},
		{ID: 4, Self: selectedParent},
		{ID: 5, Parent: parent, Self: appadmin.AccountEmailFields{Name: "shadow@example.com"}},
		{ID: 6, Parent: parent},
		{ID: 7, Parent: selectedParent},
		{ID: 8, Self: appadmin.AccountEmailFields{
			Name: "Account <name@example.org>", EmailAddress: "a@example.org\nb@example.org",
			ExtraEmail: "user@local", CredentialEmail: "one@example.com,two@example.com",
		}},
		{ID: 9, Self: appadmin.AccountEmailFields{EmailAddress: "two@@example.org", ExtraEmail: "a..b@example.org"}},
		{ID: 15, Self: parent},
	}}

	recorder := requestBatchEmails(t, repo, []int64{5, 1, 3, 2, 1, 7, 8, 9, 6, 404, 4})
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, "no-store", recorder.Header().Get("Cache-Control"))
	require.Equal(t, [][]int64{{5, 1, 3, 2, 7, 8, 9, 6, 404, 4}}, repo.calls)
	var result struct{ Data json.RawMessage }
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &result))
	require.JSONEq(t, `{"items":[
		{"id":5,"email":"parent@example.org"},
		{"id":1,"email":"First+Tag@Example.com"},
		{"id":3,"email":"third@example.org"},
		{"id":2,"email":"second@example.org"},
		{"id":7,"email":"four@example.org"},
		{"id":8,"email":""},
		{"id":9,"email":""},
		{"id":6,"email":"parent@example.org"},
		{"id":4,"email":"four@example.org"}
	]}`, string(result.Data))
}

func TestAccountHandlerGetBatchEmailsLimitsAndMissingRows(t *testing.T) {
	ids := make([]int64, 501)
	for i := range ids {
		ids[i] = int64(i + 1)
	}
	repo := &batchEmailRepoStub{}
	for _, invalid := range [][]int64{nil, {}, {1, 0}, {-2}, ids} {
		recorder := requestBatchEmails(t, repo, invalid)
		require.Equal(t, http.StatusBadRequest, recorder.Code)
	}
	require.Empty(t, repo.calls)
	recorder := requestBatchEmails(t, repo, ids[:500])
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Contains(t, recorder.Body.String(), `"items":[]`)
	require.Len(t, repo.calls, 1)
}

func TestAccountHandlerGetBatchEmailsLookupErrorsReturnNoPartialResult(t *testing.T) {
	repo := &batchEmailRepoStub{
		err:  errors.New("account read failed"),
		rows: []appadmin.AccountEmailCandidates{{ID: 1, Self: appadmin.AccountEmailFields{Name: "private@example.org"}}},
	}
	recorder := requestBatchEmails(t, repo, []int64{1, 2})
	require.Equal(t, http.StatusInternalServerError, recorder.Code)
	require.NotContains(t, recorder.Body.String(), "private@example.org")
	require.NotContains(t, recorder.Body.String(), `"items"`)
	require.Len(t, repo.calls, 1)
}
