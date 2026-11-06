package service

import (
	"context"
	"fmt"

	"github.com/kvitrvn/go-saas/internal/core/auth/domain"
)

func (s *Service) BackChannelLogout(ctx context.Context, providerID, raw string) error {
	provider, ok := s.providerByID[providerID]
	if !ok {
		return ErrUnknownProvider
	}
	claims, err := provider.VerifyLogoutToken(ctx, raw)
	if err != nil {
		return domain.ErrInvalidLogout
	}
	if err := s.sessions.RevokePrincipalSessions(ctx, claims); err != nil {
		return fmt.Errorf("revoke principal sessions: %w", err)
	}
	return nil
}
