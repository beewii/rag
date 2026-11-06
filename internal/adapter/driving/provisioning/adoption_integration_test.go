//go:build integration

package provisioning

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestManagedContractAdoptionRestartsPreserveState(t *testing.T) {
	binary := os.Getenv("GO_SAAS_TEST_APP_BINARY")
	if binary == "" {
		t.Skip("run make test-contract for the managed fixture")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	pair, err := tls.LoadX509KeyPair(os.Getenv("GO_SAAS_TEST_CLIENT_CERT"), os.Getenv("GO_SAAS_TEST_CLIENT_KEY"))
	if err != nil {
		t.Fatal(err)
	}
	pem, err := os.ReadFile(os.Getenv("GO_SAAS_PROVISIONING_CLIENT_CA_FILE"))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		t.Fatal("invalid CA")
	}
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{pair}}}}
	defer client.CloseIdleConnections()
	env := func(mode string) []string {
		result := []string{}
		for _, value := range os.Environ() {
			if !strings.HasPrefix(value, "GO_SAAS_DEPLOYMENT_MODE=") && !strings.HasPrefix(value, "GO_SAAS_RESOURCE_OWNERSHIP=") {
				result = append(result, value)
			}
		}
		return append(result, "GO_SAAS_DEPLOYMENT_MODE="+mode, "GO_SAAS_RESOURCE_OWNERSHIP=")
	}
	start := func(mode string) (string, func()) {
		t.Helper()
		log, err := os.CreateTemp(t.TempDir(), "server")
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, binary, "serve")
		cmd.Env = env(mode)
		cmd.Stdout = log
		cmd.Stderr = log
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		stopped := false
		stop := func() {
			if stopped {
				return
			}
			stopped = true
			_ = cmd.Process.Signal(os.Interrupt)
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("stop %s: %v", mode, err)
				}
			case <-time.After(5 * time.Second):
				_ = cmd.Process.Kill()
				<-done
				t.Error("server shutdown timed out")
			}
			_ = log.Close()
		}
		t.Cleanup(stop)
		re := regexp.MustCompile(`listener=provisioning address=([^\s]+)`)
		for range 100 {
			data, _ := os.ReadFile(log.Name())
			match := re.FindSubmatch(data)
			if len(match) == 2 {
				return "https://" + string(match[1]) + "/v1", stop
			}
			select {
			case err := <-done:
				stopped = true
				_ = log.Close()
				t.Fatalf("start %s: %v", mode, err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(50 * time.Millisecond):
			}
		}
		t.Fatal("provisioning listener readiness timed out")
		return "", stop
	}
	request := func(base, method, path, body string, status int) ([]byte, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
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
		return data, res.Header.Get("ETag")
	}
	const tenant = "90000000-0000-0000-0000-000000000081"
	const org = "90000000-0000-0000-0000-000000000082"
	const member = "90000000-0000-0000-0000-000000000083"
	// Operator bootstrap creates the initial local IDs; the console adopts them.
	bootstrap := exec.CommandContext(ctx, binary, "provision", "ensure", "--tenant-id", tenant, "--tenant-slug", "adoption-restart", "--tenant-name", "Adoption", "--domain", "adoption-restart.test", "--organization-id", org, "--organization-slug", "home", "--organization-name", "Home", "--member-id", member, "--member-email", "adoption@example.test", "--member-display-name", "Adoption owner")
	bootstrap.Env = env("standalone")
	if data, err := bootstrap.CombinedOutput(); err != nil {
		t.Fatalf("bootstrap: %v %s", err, data)
	}
	local, stop := start("standalone")
	original, etag := request(local, "GET", "/tenants/"+tenant, "", 200)
	request(local, "PUT", "/tenants/"+tenant, string(original), 409)
	raw, _ := request(local, "GET", "/manifest?profile="+ManifestProfile, "", 200)
	var manifest fullManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	for _, resource := range manifest.Resources {
		if resource.Ownership != "local" {
			t.Fatal("standalone ownership")
		}
	}
	exportPath := filepath.Join(t.TempDir(), "export.ndjson")
	export := exec.CommandContext(ctx, binary, "provision", "export", "--output", exportPath)
	export.Env = env("standalone")
	if data, err := export.CombinedOutput(); err != nil {
		t.Fatalf("export: %v %s", err, data)
	}
	data, err := os.ReadFile(exportPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSuffix(data, []byte{'\n'}), []byte{'\n'})
	var header struct {
		Cursor string
		Source string
	}
	if err := json.Unmarshal(lines[0], &header); err != nil {
		t.Fatal(err)
	}
	var footer struct {
		Type      string
		Resources int
		SHA256    string
	}
	if err := json.Unmarshal(lines[len(lines)-1], &footer); err != nil {
		t.Fatal(err)
	}
	prefix := bytes.Join(lines[:len(lines)-1], []byte{'\n'})
	prefix = append(prefix, '\n')
	sum := sha256.Sum256(prefix)
	if footer.Type != "complete" || footer.Resources < 5 || footer.SHA256 != hex.EncodeToString(sum[:]) || !bytes.Contains(data, []byte(member)) {
		t.Fatal("incomplete adoption export")
	}
	request(local, "GET", "/events?cursor="+header.Cursor, "", 200)
	stop()
	managed, stopManaged := start("managed")
	_, adoptedETag := request(managed, "PUT", "/tenants/"+tenant, string(original), 200)
	if adoptedETag != etag {
		t.Fatal("adoption changed unchanged tenant version")
	}
	db, err := sql.Open("pgx", os.Getenv("GO_SAAS_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var before string
	snapshot := func() string {
		t.Helper()
		var value string
		if err := db.QueryRowContext(ctx, `SELECT jsonb_build_array((SELECT jsonb_agg(u) FROM users u WHERE tenant_id=$1),(SELECT jsonb_agg(m) FROM organization_memberships m WHERE tenant_id=$1),(SELECT id FROM change_feed_identity))::text`, tenant).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	before = snapshot()
	request(managed, "DELETE", "/tenants/"+tenant+"/organizations/"+org+"/members/"+member, "", 409)
	request(managed, "DELETE", "/tenants/"+tenant+"/domains/adoption-restart.test", "", 204)
	request(managed, "GET", "/tenants/"+tenant+"/domains/adoption-restart.test", "", 404)
	request(managed, "PUT", "/tenants/"+tenant+"/domains/adoption-restart.test", `{"status":"active"}`, 200)
	if snapshot() != before {
		t.Fatal("leaf operations changed accounts, memberships or feed identity")
	}
	stopManaged()
	restored, stopRestored := start("standalone")
	current, currentETag := request(restored, "GET", "/tenants/"+tenant, "", 200)
	if !bytes.Equal(current, original) || currentETag != etag || snapshot() != before {
		t.Fatal("return to standalone changed resource identity")
	}
	request(restored, "PUT", "/tenants/"+tenant, string(original), 409)
	request(restored, "GET", "/events?cursor="+header.Cursor, "", 200)
	stopRestored()
}
