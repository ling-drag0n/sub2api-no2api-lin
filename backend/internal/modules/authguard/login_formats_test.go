package authguard

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNormalizeLoginReusableCredentials(t *testing.T) {
	for _, test := range []struct {
		name, password, secret, inbox, mode, wantMode, wantSecret string
	}{
		{name: "password", password: " password ", wantMode: "password"},
		{name: "password and totp", password: " password ", secret: " jbsw-y3dp ehpk-3pxp=== ", wantMode: "password_2fa", wantSecret: "JBSWY3DPEHPK3PXP"},
		{name: "otpauth", password: "password", secret: "otpauth://totp/example:user?secret=jbswy3dpehpk3pxp&issuer=example", wantMode: "password_2fa", wantSecret: "JBSWY3DPEHPK3PXP"},
		{name: "short convert secret", password: "password", secret: "JBSWY3DP", wantMode: "password_2fa", wantSecret: "JBSWY3DP"},
		{name: "convert secret without padded byte boundary", password: "password", secret: "JBSWY3DPA", wantMode: "password_2fa", wantSecret: "JBSWY3DPA"},
		{name: "password and inbox", password: " password ", inbox: "https://mail.example.test/messages?token=inbox-canary", wantMode: "password"},
		{name: "password totp and inbox", password: " password ", secret: "JBSWY3DPEHPK3PXP", inbox: "https://mail.example.test/messages", wantMode: "password_2fa", wantSecret: "JBSWY3DPEHPK3PXP"},
		{name: "inbox", inbox: "https://mail.example.test/messages?token=inbox-canary", wantMode: "email_otp"},
		{name: "http inbox", inbox: "http://mail.example.test/messages?token=inbox-canary", wantMode: "email_otp"},
		{name: "explicit email mode", password: "password", inbox: "https://mail.example.test/messages", mode: "email_otp", wantMode: "email_otp"},
		{name: "password 2fa alias", password: "password", secret: "JBSWY3DPEHPK3PXP", mode: "password2fa", wantMode: "password_2fa", wantSecret: "JBSWY3DPEHPK3PXP"},
	} {
		t.Run(test.name, func(t *testing.T) {
			login, err := NormalizeLogin(Login{
				Email: " USER@example.com ", Password: test.password, TOTPSecret: test.secret,
				InboxURL: test.inbox, AuthMode: test.mode,
			})
			require.NoError(t, err)
			require.Equal(t, "user@example.com", login.Email)
			require.Equal(t, test.password, login.Password)
			require.Equal(t, test.wantSecret, login.TOTPSecret)
			require.Equal(t, test.inbox, login.InboxURL)
			require.Equal(t, test.wantMode, login.LoginMode())
		})
	}
}

func TestNormalizeLoginRejectsIncompleteOrInvalidMaterials(t *testing.T) {
	for _, test := range []struct {
		name, password, secret, inbox, mode, reason string
	}{
		{name: "missing credentials", reason: "invalid_password"},
		{name: "totp alone", secret: "JBSWY3DPEHPK3PXP", reason: "invalid_password"},
		{name: "temporary code", password: "password", secret: "123456", reason: "invalid_totp_secret"},
		{name: "invalid base32 character", password: "password", secret: "JBSWY3DP0", reason: "invalid_totp_secret"},
		{name: "hotp", password: "password", secret: "otpauth://hotp/example?secret=JBSWY3DPEHPK3PXP", reason: "invalid_totp_secret"},
		{name: "otpauth missing secret", password: "password", secret: "otpauth://totp/example", reason: "invalid_totp_secret"},
		{name: "unsupported inbox scheme", password: "password", inbox: "ftp://mail.example.test/messages", reason: "invalid_inbox_url"},
		{name: "inbox user info", password: "password", inbox: "https://user:password@mail.example.test/messages", reason: "invalid_inbox_url"},
		{name: "inbox fragment", password: "password", inbox: "https://mail.example.test/messages#token", reason: "invalid_inbox_url"},
		{name: "inbox whitespace", password: "password", inbox: "https://mail.example.test/message id", reason: "invalid_inbox_url"},
		{name: "online mfa mode is separate", password: "password", mode: "password_mfa", reason: "invalid_auth_mode"},
		{name: "explicit totp missing secret", password: "password", mode: "password_2fa", reason: "invalid_totp_secret"},
		{name: "email mode missing inbox", mode: "email_otp", reason: "invalid_inbox_url"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := NormalizeLogin(Login{
				Email: "user@example.com", Password: test.password, TOTPSecret: test.secret,
				InboxURL: test.inbox, AuthMode: test.mode,
			})
			require.EqualError(t, err, test.reason)
		})
	}
}

func TestMailboxLoginSurvivesImportUpdateAndWorkerWithoutLeaking(t *testing.T) {
	ctx := context.Background()
	service, store, authorizer, accounts, _ := newTestService(t)
	request := validImportRequest()
	request.Entries[0].Password = ""
	request.Entries[0].TOTPSecret = ""
	request.Entries[0].InboxURL = "https://mail.example.test/messages?token=original-mail-canary"
	registration, original := importExisting(t, service, accounts, request)

	again, err := service.Import(ctx, 7, request)
	require.NoError(t, err)
	require.Equal(t, registration.ID, again[0].Registration.ID)
	request.Entries[0].InboxURL += "-different"
	conflict, err := service.Import(ctx, 7, request)
	require.NoError(t, err)
	require.Equal(t, "conflict", conflict[0].Reason)
	_, err = service.Cancel(ctx, original.ID)
	require.NoError(t, err)

	updatedURL := "https://mail.example.test/messages?token=updated-mail-canary"
	updated, err := service.UpdateRegistration(ctx, registration.ID, RegistrationUpdate{
		Revision: registration.Revision, InboxURL: &updatedURL,
	})
	require.NoError(t, err)
	var login Login
	require.NoError(t, service.open("login:"+updated.ID, updated.LoginCiphertext, &login))
	require.Equal(t, updatedURL, login.InboxURL)
	require.Empty(t, login.Password)
	require.Empty(t, login.TOTPSecret)
	require.Equal(t, "email_otp", login.LoginMode())

	// Updating an unrelated setting must retain the sealed inbox configuration.
	enabled := false
	updated, err = service.UpdateRegistration(ctx, updated.ID, RegistrationUpdate{Revision: updated.Revision, AutoRecover: &enabled})
	require.NoError(t, err)
	require.NoError(t, service.open("login:"+updated.ID, updated.LoginCiphertext, &login))
	require.Equal(t, updatedURL, login.InboxURL)

	job, err := service.Retry(ctx, registration.ID)
	require.NoError(t, err)
	configureSuccessfulExternal(authorizer, registration.Email)
	store.completeFn = func(plan CommitPlan) (CommitResult, error) {
		require.NotContains(t, plan.Account.Credentials, "inbox_url")
		require.NotContains(t, plan.Account.Credentials, "auth_mode")
		require.Equal(t, "existing", plan.Account.Name)
		return CommitResult{AccountID: plan.Account.ID}, nil
	}
	require.NoError(t, service.runNext(ctx))
	require.Len(t, authorizer.authorizeCalls, 1)
	require.Equal(t, updatedURL, authorizer.authorizeCalls[0].InboxURL)
	require.Equal(t, "email_otp", authorizer.authorizeCalls[0].LoginMode())
	finished, err := store.GetJob(ctx, job.ID)
	require.NoError(t, err)
	require.Equal(t, "succeeded", finished.Status)
	encoded, err := json.Marshal([]any{updated, finished})
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "mail-canary")
	require.NotContains(t, string(encoded), "inbox_url")
}
