package service

import (
	"context"
	"fmt"

	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

type ChangeStore interface {
	CaptureChangePosition(context.Context) (int64, error)
	ReadChanges(context.Context, int64, int) (domain.ChangePage, error)
}

type ChangeReader struct{ store ChangeStore }

func NewChangeReader(store ChangeStore) *ChangeReader { return &ChangeReader{store: store} }

func (s *ChangeReader) CaptureChangePosition(ctx context.Context) (int64, error) {
	position, err := s.store.CaptureChangePosition(ctx)
	if err != nil {
		return 0, fmt.Errorf("capture change position: %w", err)
	}
	return position, nil
}

func (s *ChangeReader) ReadChanges(ctx context.Context, after int64, limit int) (domain.ChangePage, error) {
	if after < 0 {
		return domain.ChangePage{}, domain.ErrInvalidChangePosition
	}
	if limit < 1 || limit > 1000 {
		return domain.ChangePage{}, &domain.ValidationError{Field: "limit", Message: "must be between 1 and 1000"}
	}
	page, err := s.store.ReadChanges(ctx, after, limit)
	if err != nil {
		return domain.ChangePage{}, fmt.Errorf("read changes: %w", err)
	}
	return page, nil
}
