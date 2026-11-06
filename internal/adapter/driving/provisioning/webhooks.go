package provisioning

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
	core "github.com/kvitrvn/go-saas/internal/core/webhook"
)

type webhookSubscriptions interface {
	Ensure(context.Context, core.Subscription, []string, *core.Condition) (core.Subscription, error)
	Read(context.Context, string) (core.Subscription, error)
	List(context.Context, string, int) ([]core.Subscription, error)
	Status(context.Context, string) (core.Status, error)
}
type subscriptionRepresentation struct {
	URL    string `json:"url"`
	Status string `json:"status"`
}

func (h *handler) registerWebhooks(mux *http.ServeMux) {
	registerResource(h, mux, "/v1/webhook-subscriptions/{subscriptionID}", "/v1/webhook-subscriptions",
		func(r *http.Request) (core.Subscription, error) {
			if h.webhooks == nil {
				return core.Subscription{}, errors.New("webhooks unavailable")
			}
			v, err := h.webhooks.Read(r.Context(), r.PathValue("subscriptionID"))
			if errors.Is(err, core.ErrNotFound) {
				err = domain.ErrNotFound
			}
			return v, err
		}, func(r *http.Request, p domain.ReadPage) ([]core.Subscription, error) {
			if h.webhooks == nil {
				return nil, errors.New("webhooks unavailable")
			}
			return h.webhooks.List(r.Context(), p.After, p.Limit)
		}, func(s core.Subscription) (listItem, string) {
			return listItem{Key: map[string]string{"subscription_id": s.ID}, Representation: subscriptionRepresentation{s.URL, s.Status}, ETag: resourceETag(s.UpdatedAt)}, s.ID
		})
	mux.HandleFunc("PUT /v1/webhook-subscriptions/{subscriptionID}", h.requireResourceOwner("webhook_subscription", h.ensureWebhook))
	mux.HandleFunc("GET /v1/webhook-subscriptions/{subscriptionID}/delivery-status", h.webhookStatus)
}
func (h *handler) ensureWebhook(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if audit, ok := r.Context().Value(auditKey).(*auditContext); ok {
		audit.operation = r.Pattern
	}
	var body struct {
		URL     string   `json:"url"`
		Status  string   `json:"status"`
		Secrets []string `json:"secrets"`
	}
	if !decode(w, r, &body) {
		return
	}
	condition, ok := readWriteCondition(w, r)
	if !ok {
		return
	}
	if h.webhooks == nil {
		writeError(w, 500, "internal_error", "An internal error occurred.")
		return
	}
	sub, err := h.webhooks.Ensure(r.Context(), core.Subscription{ID: r.PathValue("subscriptionID"), URL: body.URL, Status: body.Status}, body.Secrets, (*core.Condition)(condition))
	if !h.handleError(w, r, "ensure_webhook", "", "", err) {
		return
	}
	w.Header().Set("ETag", resourceETag(sub.UpdatedAt))
	writeJSON(w, 200, subscriptionRepresentation{sub.URL, sub.Status})
}
func (h *handler) webhookStatus(w http.ResponseWriter, r *http.Request) {
	if !h.validateRead(w, r) {
		return
	}
	if r.URL.RawQuery != "" {
		writeError(w, 400, "invalid_parameter", "The query parameters are invalid.")
		return
	}
	if h.webhooks == nil {
		writeError(w, 500, "internal_error", "An internal error occurred.")
		return
	}
	s, err := h.webhooks.Status(r.Context(), r.PathValue("subscriptionID"))
	if errors.Is(err, core.ErrNotFound) {
		writeError(w, 404, "not_found", "Resource not found.")
		return
	}
	if !h.handleError(w, r, "webhook_status", "", "", err) {
		return
	}
	writeJSON(w, 200, struct {
		Unqueued         int64      `json:"unqueued"`
		OldestUnqueuedAt *time.Time `json:"oldest_unqueued_at"`
		Pending          int64      `json:"pending"`
		Failed           int64      `json:"failed"`
		OldestPendingAt  *time.Time `json:"oldest_pending_at"`
		LastDeliveredAt  *time.Time `json:"last_delivered_at"`
		HistoryLostAt    *time.Time `json:"history_lost_at"`
		Position         string     `json:"enqueued_sequence"`
	}{s.Unqueued, s.OldestUnqueuedAt, s.Pending, s.Failed, s.OldestPendingAt, s.LastDeliveredAt, s.HistoryLostAt, strconv.FormatInt(s.Position, 10)})
}
