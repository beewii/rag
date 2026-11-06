//go:build integration

package provisioning

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestManagedContractWebhooks(t *testing.T) {
	base := os.Getenv("GO_SAAS_TEST_PROVISIONING_URL")
	if base == "" {
		t.Skip("run make test-contract")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	pair, err := tls.LoadX509KeyPair(os.Getenv("GO_SAAS_TEST_CLIENT_CERT"), os.Getenv("GO_SAAS_TEST_CLIENT_KEY"))
	if err != nil {
		t.Fatal(err)
	}
	ca, err := os.ReadFile(os.Getenv("GO_SAAS_PROVISIONING_CLIENT_CA_FILE"))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		t.Fatal("invalid test CA")
	}
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{pair}}}}
	defer client.CloseIdleConnections()
	request := func(method, path, body string, status int) ([]byte, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal("mTLS fixture request failed")
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != status || !json.Valid(data) {
			t.Fatalf("%s %s status=%d expected=%d validJSON=%v", method, path, res.StatusCode, status, json.Valid(data))
		}
		return data, res.Header.Get("ETag")
	}
	key := []byte(strings.Repeat("a", 32))
	key2 := []byte(strings.Repeat("b", 32))
	secret := "whsec_" + base64.StdEncoding.EncodeToString(key)
	secret2 := "whsec_" + base64.StdEncoding.EncodeToString(key2)
	type received struct {
		body          []byte
		id, timestamp string
		valid         bool
	}
	deliveries := make(chan received, 4)
	var calls atomic.Int64
	receiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		timestamp := r.Header.Get("Webhook-Timestamp")
		id := r.Header.Get("Webhook-Id")
		signatures := strings.Fields(r.Header.Get("Webhook-Signature"))
		valid := len(signatures) == 2 && r.Header.Get("Content-Type") == "application/cloudevents+json"
		for _, key := range [][]byte{key, key2} {
			mac := hmac.New(sha256.New, key)
			_, _ = mac.Write([]byte(id + "." + timestamp + "."))
			_, _ = mac.Write(body)
			found := false
			for _, signature := range signatures {
				decoded, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(signature, "v1,"))
				found = found || hmac.Equal(decoded, mac.Sum(nil))
			}
			valid = valid && found
		}
		deliveries <- received{body, id, timestamp, valid}
		if calls.Add(1) == 1 {
			w.WriteHeader(503)
		} else {
			w.WriteHeader(204)
		}
	}))
	defer receiver.Close()
	const path = "/webhook-subscriptions/b0000000-0000-0000-0000-000000000001"
	body := func(secrets []string) string {
		data, _ := json.Marshal(map[string]any{"url": receiver.URL, "status": "active", "secrets": secrets})
		return string(data)
	}
	put, tag := request("PUT", path, body([]string{secret}), 200)
	get, getTag := request("GET", path, "", 200)
	if string(get) != string(put) || tag != getTag || strings.Contains(string(get), "whsec_") {
		t.Fatal("subscription read leaked secrets or drifted")
	}
	_, rotatedTag := request("PUT", path, body([]string{secret, secret2}), 200)
	if rotatedTag != tag {
		t.Fatal("rotation changed public ETag")
	}
	page, _ := request("GET", "/webhook-subscriptions?limit=1", "", 200)
	if strings.Contains(string(page), "whsec_") {
		t.Fatal("list leaked signing secrets")
	}
	request("PUT", path, `{"url":"http://receiver.example","status":"active","secrets":[]}`, 400)
	request("GET", path+"/delivery-status?secret=bad", "", 400)
	request("GET", "/webhook-subscriptions/b0000000-0000-0000-0000-000000000099", "", 404)
	// The real managed worker loads the fourth role and verifies private receiver TLS.
	caPath := filepath.Join(t.TempDir(), "receiver.pem")
	if err := os.WriteFile(caPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: receiver.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	worker := exec.CommandContext(ctx, os.Getenv("GO_SAAS_TEST_APP_BINARY"), "worker")
	worker.Env = append(os.Environ(), "GO_SAAS_WEBHOOK_CA_FILE="+caPath, "GO_SAAS_DATABASE_AUTO_MIGRATE=false", "GO_SAAS_WEBHOOK_POLL_INTERVAL=50ms")
	worker.Stdout = io.Discard
	worker.Stderr = io.Discard
	if err := worker.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = worker.Process.Signal(os.Interrupt)
		done := make(chan error, 1)
		go func() { done <- worker.Wait() }()
		select {
		case err := <-done:
			if err != nil && ctx.Err() == nil {
				t.Errorf("worker shutdown: %v", err)
			}
		case <-time.After(3 * time.Second):
			_ = worker.Process.Kill()
			<-done
			t.Error("worker did not stop")
		}
	}()
	cursorBody, _ := request("GET", "/events/cursor", "", 200)
	var captured struct{ Cursor string }
	if json.Unmarshal(cursorBody, &captured) != nil {
		t.Fatal("invalid cursor")
	}
	request("PUT", "/tenants/b1000000-0000-0000-0000-000000000001", `{"slug":"webhook-fixture","name":"Private name","status":"active"}`, 200)
	await := func() received {
		t.Helper()
		select {
		case d := <-deliveries:
			return d
		case <-ctx.Done():
			t.Fatal("signed delivery timed out")
			return received{}
		}
	}
	first, second := await(), await()
	if !first.valid || !second.valid || first.id != second.id || string(first.body) != string(second.body) || first.timestamp == second.timestamp {
		t.Fatal("retry violated signature or stable event profile")
	}
	if strings.Contains(string(second.body), "Private name") || strings.Contains(string(second.body), "whsec_") {
		t.Fatal("webhook leaked resource data")
	}
	var event cloudEvent
	if json.Unmarshal(second.body, &event) != nil || event.Type != "tenant.created.v1" || event.ID != second.id {
		t.Fatal("invalid event envelope")
	}
	feedBody, _ := request("GET", "/events?cursor="+captured.Cursor, "", 200)
	var feed eventPage
	if json.Unmarshal(feedBody, &feed) != nil || len(feed.Items) != 1 || !reflect.DeepEqual(feed.Items[0], event) {
		t.Fatal("webhook and feed event profiles differ")
	}
	// Wait for durable acknowledgement rather than treating HTTP receipt as success.
	db, err := sql.Open("pgx", os.Getenv("GO_SAAS_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		var sent int
		err := db.QueryRowContext(ctx, `SELECT count(*) FROM webhook_deliveries WHERE event_id=$1 AND status='sent'`, second.id).Scan(&sent)
		if err != nil {
			t.Fatal(err)
		}
		if sent == 1 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("delivery not acknowledged")
		case <-ticker.C:
		}
	}
	status, _ := request("GET", path+"/delivery-status", "", 200)
	if !strings.Contains(string(status), `"pending":0`) || !strings.Contains(string(status), `"failed":0`) {
		t.Fatal("delivery status did not converge")
	}
}
