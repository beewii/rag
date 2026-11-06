package persistence

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
	"github.com/kvitrvn/go-saas/internal/core/tenancy/service"
)

type ChangeStore struct{ pool *pgxpool.Pool }

var _ service.ChangeStore = (*ChangeStore)(nil)

func NewChangeStore(pool *pgxpool.Pool) *ChangeStore { return &ChangeStore{pool: pool} }

func (s *ChangeStore) Source(ctx context.Context) (string, error) {
	var id string
	if err := s.pool.QueryRow(ctx, `SELECT id FROM change_feed_identity WHERE singleton`).Scan(&id); err != nil {
		return "", fmt.Errorf("load change feed identity: %w", err)
	}
	return "urn:uuid:" + id, nil
}

func (s *ChangeStore) CaptureChangePosition(ctx context.Context) (int64, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return 0, fmt.Errorf("begin change horizon: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var position int64
	if err := tx.QueryRow(ctx, `SELECT refresh_change_horizon()`).Scan(&position); err != nil {
		return 0, fmt.Errorf("refresh change horizon: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit change horizon: %w", err)
	}
	return position, nil
}

func (s *ChangeStore) ReadChanges(ctx context.Context, after int64, limit int) (domain.ChangePage, error) {
	if _, err := s.CaptureChangePosition(ctx); err != nil {
		return domain.ChangePage{}, err
	}
	// Release the publisher lock before reading. A single read-only snapshot
	// keeps retention_floor and rows coherent while maintenance prunes history.
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return domain.ChangePage{}, fmt.Errorf("begin change page: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	page := domain.ChangePage{Items: make([]domain.PublishedChange, 0)}
	var floor int64
	if err := tx.QueryRow(ctx, `SELECT horizon,retention_floor FROM change_publication_state WHERE singleton`).Scan(&page.NextSequence, &floor); err != nil {
		return domain.ChangePage{}, fmt.Errorf("read change bounds: %w", err)
	}
	if after < floor {
		return domain.ChangePage{}, domain.ErrChangeHistoryExpired
	}
	if after > page.NextSequence {
		return domain.ChangePage{}, domain.ErrInvalidChangePosition
	}
	rows, err := tx.Query(ctx, `SELECT sequence,id,event_type,resource_type,resource_key,etag,request_id,occurred_at
 FROM change_publication WHERE sequence>$1 AND sequence<=$2 ORDER BY sequence LIMIT $3`, after, page.NextSequence, limit+1)
	if err != nil {
		return domain.ChangePage{}, fmt.Errorf("query change page: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var change domain.PublishedChange
		var key []byte
		if err := rows.Scan(&change.Sequence, &change.ID, &change.Type, &change.ResourceType, &key, &change.Version, &change.RequestID, &change.OccurredAt); err != nil {
			return domain.ChangePage{}, fmt.Errorf("scan change: %w", err)
		}
		if len(page.Items) == limit {
			page.HasMore = true
			page.NextSequence = page.Items[len(page.Items)-1].Sequence
			break
		}
		if err := json.Unmarshal(key, &change.Key); err != nil {
			return domain.ChangePage{}, fmt.Errorf("decode change key: %w", err)
		}
		page.Items = append(page.Items, change)
	}
	if err := rows.Err(); err != nil {
		return domain.ChangePage{}, fmt.Errorf("iterate changes: %w", err)
	}
	rows.Close()
	if err := tx.Commit(ctx); err != nil {
		return domain.ChangePage{}, fmt.Errorf("commit change page: %w", err)
	}
	return page, nil
}
