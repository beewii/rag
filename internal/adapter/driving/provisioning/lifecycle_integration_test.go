//go:build integration

package provisioning

import (
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestManagedContractLifecycle(t *testing.T) {
	base := os.Getenv("GO_SAAS_TEST_PROVISIONING_URL")
	if base == "" {
		t.Skip("run make test-contract")
	}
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
		t.Fatal("invalid CA")
	}
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{pair}}}}
	defer client.CloseIdleConnections()
	request := func(method, path, body, condition string, status int) ([]byte, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if condition != "" {
			req.Header.Set("If-Match", condition)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != status {
			t.Fatalf("%s %s: %d %s", method, path, res.StatusCode, data)
		}
		if res.Header.Get("Cache-Control") != "no-store" || !validRequestID(res.Header.Get("X-Request-ID")) {
			t.Fatal("middleware missing")
		}
		return data, res.Header.Get("ETag")
	}
	const tenant = "70000000-0000-0000-0000-000000000011"
	const org = "70000000-0000-0000-0000-000000000012"
	path := "/tenants/" + tenant
	request("PUT", path, `{"slug":"lifecycle-http","name":"Lifecycle","status":"active"}`, "", 200)
	request("PUT", path+"/organizations/"+org, `{"slug":"home","name":"Home","status":"active"}`, "", 200)
	_, etag := request("DELETE", path+"/organizations/"+org, "", "", 202)
	request("POST", path+"/organizations/"+org+"/purge-confirmation", `{"export_sha256":"`+strings.Repeat("a", 64)+`"}`, "", 428)
	request("POST", path+"/organizations/"+org+"/purge-confirmation", `{"export_sha256":"`+strings.Repeat("a", 64)+`"}`, `W/"u-0"`, 412)
	request("POST", path+"/organizations/"+org+"/purge-confirmation", `{"export_sha256":"`+strings.Repeat("a", 64)+`"}`, etag, 200)
	request("PUT", path+"/organizations/"+org, `{"slug":"home","name":"Home","status":"active"}`, "", 410)
	raw, _ := request("GET", path+"/organizations/"+org, "", "", 200)
	var representation map[string]any
	if err := json.Unmarshal(raw, &representation); err != nil || representation["status"] != "deleted" {
		t.Fatal("deleted representation", err)
	}
	db, err := sql.Open("pgx", os.Getenv("GO_SAAS_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(t.Context(), `UPDATE resource_deletions SET deleted_at=clock_timestamp()-interval '2 hours',purge_after=clock_timestamp()-interval '1 hour' WHERE tenant_id=$1`, tenant); err != nil {
		t.Fatal(err)
	}
	worker := exec.Command(os.Getenv("GO_SAAS_TEST_APP_BINARY"), "worker")
	worker.Env = append(os.Environ(), "GO_SAAS_PURGE_POLL_INTERVAL=1s")
	worker.Stdout = io.Discard
	worker.Stderr = io.Discard
	if err := worker.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = worker.Process.Signal(os.Interrupt)
		done := make(chan error, 1)
		go func() { done <- worker.Wait() }()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			_ = worker.Process.Kill()
			<-done
			t.Error("worker shutdown timed out")
		}
	})
	deadline := time.Now().Add(10 * time.Second)
	for {
		var exists bool
		if err := db.QueryRowContext(t.Context(), `SELECT EXISTS(SELECT 1 FROM resource_deletions WHERE tenant_id=$1)`, tenant).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if !exists {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("real worker did not purge")
		}
		time.Sleep(50 * time.Millisecond)
	}
	request("GET", path+"/organizations/"+org, "", "", 404)
	request("GET", path, "", "", 200)
	_, etag = request("DELETE", path, "", "", 202)
	request("GET", path+"/deletion", "", "", 200)
	request("PUT", path, `{"slug":"lifecycle-http","name":"Lifecycle","status":"active"}`, "", 410)
	request("POST", path+"/purge-confirmation", `{"export_sha256":"`+strings.Repeat("b", 64)+`"}`, etag, 200)
	// The default retention remains in force, even while a worker is running.
	var remains bool
	if err := db.QueryRowContext(t.Context(), `SELECT EXISTS(SELECT 1 FROM tenants WHERE id=$1 AND deleted_at IS NOT NULL)`, tenant).Scan(&remains); err != nil || !remains {
		t.Fatal("retention bypass", err)
	}
}
