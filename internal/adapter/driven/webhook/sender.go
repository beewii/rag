package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	core "github.com/kvitrvn/go-saas/internal/core/webhook"
)

type Sender struct {
	client *http.Client
	now    func() time.Time
}

func New(timeout time.Duration, roots *x509.CertPool) *Sender {
	transport := &http.Transport{DialContext: (&net.Dialer{Timeout: timeout}).DialContext, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}, TLSHandshakeTimeout: timeout, ResponseHeaderTimeout: timeout, MaxResponseHeaderBytes: 16384, MaxIdleConns: 10, IdleConnTimeout: time.Minute}
	return &Sender{client: &http.Client{Transport: transport, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, now: time.Now}
}

func (s *Sender) Close() { s.client.CloseIdleConnections() }

func (s *Sender) Send(ctx context.Context, d core.Delivery) core.Outcome {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.URL, bytes.NewReader(d.Body))
	if err != nil || req.URL.Scheme != "https" || req.URL.User != nil {
		return core.Outcome{Code: "invalid_destination", Permanent: true}
	}
	timestamp := strconv.FormatInt(s.now().Unix(), 10)
	signatures := make([]string, 0, len(d.Secrets))
	for _, secret := range d.Secrets {
		key, err := base64.StdEncoding.Strict().DecodeString(strings.TrimPrefix(secret, "whsec_"))
		if err != nil || len(key) != 32 {
			return core.Outcome{Code: "invalid_signing_key", Permanent: true}
		}
		mac := hmac.New(sha256.New, key)
		_, _ = mac.Write([]byte(d.ID + "." + timestamp + "."))
		_, _ = mac.Write(d.Body)
		signatures = append(signatures, "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	}
	if len(signatures) == 0 {
		return core.Outcome{Code: "invalid_signing_key", Permanent: true}
	}
	req.Header.Set("Content-Type", "application/cloudevents+json")
	req.Header.Set("Webhook-Id", d.ID)
	req.Header.Set("Webhook-Timestamp", timestamp)
	req.Header.Set("Webhook-Signature", strings.Join(signatures, " "))
	res, err := s.client.Do(req)
	if err != nil {
		return core.Outcome{Code: "transport_failed"}
	}
	defer res.Body.Close()
	n, err := io.Copy(io.Discard, io.LimitReader(res.Body, 65537))
	if err != nil || n > 65536 {
		return core.Outcome{Code: "response_limit_or_read_failed"}
	}
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		return core.Outcome{}
	}
	return core.Outcome{Code: "http_" + strconv.Itoa(res.StatusCode), Permanent: res.StatusCode < 500 && res.StatusCode != 408 && res.StatusCode != 429}
}
