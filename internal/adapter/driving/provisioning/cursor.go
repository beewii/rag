package provisioning

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
)

const listCursorLifetime = 24 * time.Hour

var (
	errInvalidCursor = errors.New("invalid list cursor")
	errExpiredCursor = errors.New("expired list cursor")
)

type listCursor struct {
	Version int    `json:"v"`
	Scope   string `json:"scope"`
	Limit   int    `json:"limit"`
	After   string `json:"after"`
	Expires int64  `json:"expires"`
}

func encodeListCursor(key []byte, cursor listCursor) string {
	payload, _ := json.Marshal(cursor)
	return signCursor(key, payload)
}

func signCursor(key, payload []byte) string {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(payload)
	return base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func decodeListCursor(key []byte, token, scope string, limit int, now time.Time) (listCursor, error) {
	var cursor listCursor
	payload, err := verifyCursor(key, token)
	if err != nil {
		return cursor, err
	}
	if json.Unmarshal(payload, &cursor) != nil || cursor.Version != 1 || cursor.Scope != scope || cursor.Limit != limit || cursor.After == "" {
		return listCursor{}, errInvalidCursor
	}
	if now.Unix() >= cursor.Expires {
		return listCursor{}, errExpiredCursor
	}
	return cursor, nil
}

func resourceETag(updatedAt time.Time) string {
	return `W/"u-` + strconv.FormatInt(updatedAt.UnixMicro(), 10) + `"`
}

func verifyCursor(key []byte, token string) ([]byte, error) {
	if len(token) > 4096 {
		return nil, errInvalidCursor
	}
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return nil, errInvalidCursor
	}
	payload, err := base64.RawURLEncoding.Strict().DecodeString(parts[0])
	if err != nil {
		return nil, errInvalidCursor
	}
	signature, err := base64.RawURLEncoding.Strict().DecodeString(parts[1])
	if err != nil {
		return nil, errInvalidCursor
	}
	if base64.RawURLEncoding.EncodeToString(payload) != parts[0] || base64.RawURLEncoding.EncodeToString(signature) != parts[1] {
		return nil, errInvalidCursor
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(payload)
	if !hmac.Equal(signature, mac.Sum(nil)) {
		return nil, errInvalidCursor
	}

	return payload, nil
}
