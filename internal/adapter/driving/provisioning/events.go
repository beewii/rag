package provisioning

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

type changeReader interface {
	CaptureChangePosition(context.Context) (int64, error)
	ReadChanges(context.Context, int64, int) (domain.ChangePage, error)
}

type eventCursor struct {
	Version int    `json:"v"`
	Scope   string `json:"scope"`
	Source  string `json:"source"`
	After   int64  `json:"after"`
}

// EncodeEventCursor shares the feed cursor format with the operator export.
func EncodeEventCursor(key []byte, source string, after int64) string {
	payload, _ := json.Marshal(eventCursor{Version: 1, Scope: "events", Source: source, After: after})
	return signCursor(key, payload)
}

func decodeEventCursor(key []byte, source, token string) (int64, error) {
	payload, err := verifyCursor(key, token)
	if err != nil {
		return 0, err
	}
	var cursor eventCursor
	if json.Unmarshal(payload, &cursor) != nil || cursor.Version != 1 || cursor.Scope != "events" || cursor.Source != source || cursor.After < 0 {
		return 0, errInvalidCursor
	}
	return cursor.After, nil
}

type cloudEvent struct {
	SpecVersion     string     `json:"specversion"`
	ID              string     `json:"id"`
	Source          string     `json:"source"`
	Type            string     `json:"type"`
	Time            time.Time  `json:"time"`
	DataContentType string     `json:"datacontenttype"`
	Sequence        string     `json:"sequence"`
	RequestID       string     `json:"requestid"`
	Data            changeData `json:"data"`
}
type changeData struct {
	ResourceType string            `json:"resource_type"`
	Key          map[string]string `json:"key"`
	ETag         string            `json:"etag"`
}
type eventPage struct {
	Items      []cloudEvent `json:"items"`
	NextCursor string       `json:"next_cursor"`
	HasMore    bool         `json:"has_more"`
}

func (h *handler) captureEvents(w http.ResponseWriter, r *http.Request) {
	if !h.validateRead(w, r) {
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(query) != 0 {
		writeError(w, 400, "invalid_parameter", "The query parameters are invalid.")
		return
	}
	if !h.validateFeed(w) {
		return
	}
	position, err := h.changes.CaptureChangePosition(r.Context())
	if !h.handleError(w, r, "capture_events", "", "", err) {
		return
	}
	writeJSON(w, 200, struct {
		Cursor string `json:"cursor"`
	}{EncodeEventCursor(h.cursorKey, h.eventSource, position)})
}

func (h *handler) listEvents(w http.ResponseWriter, r *http.Request) {
	if !h.validateRead(w, r) {
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeError(w, 400, "invalid_parameter", "The query parameters are invalid.")
		return
	}
	for name, values := range query {
		if (name != "cursor" && name != "limit") || len(values) != 1 {
			writeError(w, 400, "invalid_parameter", "The query parameters are invalid.")
			return
		}
	}
	if _, ok := query["cursor"]; !ok {
		writeError(w, 400, "invalid_parameter", "An event cursor is required.")
		return
	}
	limit := 100
	if values, ok := query["limit"]; ok {
		limit, err = strconv.Atoi(values[0])
		if err != nil || limit < 1 || limit > 1000 {
			writeError(w, 400, "invalid_parameter", "Limit must be an integer between 1 and 1000.")
			return
		}
	}
	if !h.validateFeed(w) {
		return
	}
	position, err := decodeEventCursor(h.cursorKey, h.eventSource, query.Get("cursor"))
	if err != nil {
		writeError(w, 400, "invalid_cursor", "The cursor is invalid.")
		return
	}
	page, err := h.changes.ReadChanges(r.Context(), position, limit)
	if errors.Is(err, domain.ErrChangeHistoryExpired) {
		writeError(w, 410, "cursor_expired", "The cursor has expired. Rebuild from a fresh cursor.")
		return
	}
	if errors.Is(err, domain.ErrInvalidChangePosition) {
		writeError(w, 400, "invalid_cursor", "The cursor is invalid.")
		return
	}
	if !h.handleError(w, r, "list_events", "", "", err) {
		return
	}
	result := eventPage{Items: make([]cloudEvent, 0, len(page.Items)), NextCursor: EncodeEventCursor(h.cursorKey, h.eventSource, page.NextSequence), HasMore: page.HasMore}
	for _, item := range page.Items {
		result.Items = append(result.Items, cloudEvent{SpecVersion: "1.0", ID: item.ID, Source: h.eventSource, Type: item.Type, Time: item.OccurredAt.UTC(), DataContentType: "application/json", Sequence: strconv.FormatInt(item.Sequence, 10), RequestID: item.RequestID, Data: changeData{ResourceType: item.ResourceType, Key: item.Key, ETag: item.Version}})
	}
	writeJSON(w, 200, result)
}

func (h *handler) validateFeed(w http.ResponseWriter) bool {
	if h.changes == nil || h.eventSource == "" || len(h.cursorKey) != 32 {
		writeError(w, 500, "internal_error", "An internal error occurred.")
		return false
	}
	return true
}
