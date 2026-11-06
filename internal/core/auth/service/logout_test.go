package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/kvitrvn/go-saas/internal/core/auth/domain"
)

type logoutProvider struct {
	fakeProvider
	claims domain.LogoutClaims
	err    error
	raw    string
}

func (p *logoutProvider) VerifyLogoutToken(_ context.Context, raw string) (domain.LogoutClaims, error) {
	p.raw = raw
	return p.claims, p.err
}

type logoutSessions struct {
	fakeSessions
	calls  int
	claims domain.LogoutClaims
	err    error
}

func (s *logoutSessions) RevokePrincipalSessions(_ context.Context, claims domain.LogoutClaims) error {
	s.calls++
	s.claims = claims
	return s.err
}

func TestBackChannelLogoutUsesOnlyVerifiedClaims(t *testing.T) {
	storageError := errors.New("storage failure")
	for _, tt := range []struct {
		name, provider            string
		verifyErr, storeErr, want error
		calls                     int
	}{
		{name: "valid", provider: "oidc", calls: 1},
		{name: "invalid", provider: "oidc", verifyErr: errors.New("bad signature with sensitive details"), want: domain.ErrInvalidLogout},
		{name: "unsupported", provider: "oidc", verifyErr: domain.ErrLogoutUnsupported, want: domain.ErrInvalidLogout},
		{name: "unknown", provider: "missing", want: ErrUnknownProvider},
		{name: "replayed", provider: "oidc", storeErr: domain.ErrInvalidLogout, want: domain.ErrInvalidLogout, calls: 1},
		{name: "storage", provider: "oidc", storeErr: storageError, want: storageError, calls: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t, validClaims())
			provider := &logoutProvider{claims: domain.LogoutClaims{Issuer: "issuer", Subject: "subject", ID: "id", ExpiresAt: time.Now().Add(time.Minute)}, err: tt.verifyErr}
			sessions := &logoutSessions{err: tt.storeErr}
			f.service.providerByID["oidc"] = provider
			f.service.sessions = sessions
			err := f.service.BackChannelLogout(t.Context(), tt.provider, "raw-secret")
			if !errors.Is(err, tt.want) || sessions.calls != tt.calls {
				t.Fatalf("error=%v calls=%d", err, sessions.calls)
			}
			if tt.calls > 0 && sessions.claims != provider.claims {
				t.Fatal("claims were not forwarded")
			}
		})
	}
}
