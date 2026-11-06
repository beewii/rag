//go:build integration

package provisioning

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

func TestManagedContract(t *testing.T) {
	base := os.Getenv("GO_SAAS_TEST_PROVISIONING_URL")
	if base == "" {
		t.Skip("run make test-contract for the managed fixture")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Minute)
	defer cancel()
	pair, err := tls.LoadX509KeyPair(os.Getenv("GO_SAAS_TEST_CLIENT_CERT"), os.Getenv("GO_SAAS_TEST_CLIENT_KEY"))
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	clientURI := leaf.URIs[0].String()

	ca, err := os.ReadFile(os.Getenv("GO_SAAS_PROVISIONING_CLIENT_CA_FILE"))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		t.Fatal("invalid CA")
	}
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{pair}}}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	db, err := sql.Open("pgx", os.Getenv("GO_SAAS_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	snapshot := func() string {
		t.Helper()
		var value string
		err := db.QueryRowContext(ctx, `SELECT json_build_array((SELECT count(*) FROM tenants),(SELECT count(*) FROM tenant_domains),(SELECT count(*) FROM organizations),(SELECT count(*) FROM users),(SELECT count(*) FROM organization_memberships))::text`).Scan(&value)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}

	put := func(path, body string, status int, code string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, "PUT", base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal("PUT transport failed")
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != status {
			t.Fatalf("PUT status=%d want=%d", res.StatusCode, status)
		}
		var got any
		if json.Unmarshal(data, &got) != nil {
			t.Fatal("invalid JSON response")
		}
		if status == 200 {
			var want any
			_ = json.Unmarshal([]byte(body), &want)
			if !reflect.DeepEqual(got, want) {
				t.Fatal("representation mismatch")
			}
		} else {
			var e struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			_ = json.Unmarshal(data, &e)
			if e.Error.Code != code {
				t.Fatal("wrong error code")
			}
		}
	}
	const ta = "10000000-0000-0000-0000-000000000001"
	const tb = "10000000-0000-0000-0000-000000000002"
	const org = "20000000-0000-0000-0000-000000000001"
	const member = "30000000-0000-0000-0000-000000000001"
	tenant := "/tenants/" + ta
	type resource struct{ path, body, query string }
	resources := []resource{
		{tenant, `{"slug":"contract-a","name":"Fixture","status":"active"}`, `SELECT json_build_object('slug',slug,'name',name,'status',CASE WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END)::text,updated_at FROM tenants WHERE id='` + ta + `'`},
		{tenant + "/domains/contract.localhost", `{"status":"active"}`, `SELECT json_build_object('status',CASE WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END)::text,updated_at FROM tenant_domains WHERE hostname='contract.localhost' AND tenant_id='` + ta + `'`},
		{tenant + "/organizations/" + org, `{"slug":"workspace","name":"Fixture","status":"active"}`, `SELECT json_build_object('slug',slug,'name',name,'status',CASE WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END)::text,updated_at FROM organizations WHERE id='` + org + `' AND tenant_id='` + ta + `'`},
		{tenant + "/members/" + member, `{"email":"fixture@example.test","display_name":"Fixture","tenant_role":"member","status":"active"}`, `SELECT json_build_object('email',email,'display_name',display_name,'tenant_role',tenant_role,'status',CASE WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END)::text,updated_at FROM users WHERE id='` + member + `' AND tenant_id='` + ta + `'`},
		{tenant + "/organizations/" + org + "/members/" + member, `{"role":"member","status":"active"}`, `SELECT json_build_object('role',role,'status',CASE WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END)::text,updated_at FROM organization_memberships WHERE tenant_id='` + ta + `' AND organization_id='` + org + `' AND user_id='` + member + `'`},
	}
	read := func(query, want string) time.Time {
		t.Helper()
		var data string
		var at time.Time
		if err := db.QueryRowContext(ctx, query).Scan(&data, &at); err != nil {
			t.Fatal(err)
		}
		var a, b any
		_ = json.Unmarshal([]byte(data), &a)
		_ = json.Unmarshal([]byte(want), &b)
		if !reflect.DeepEqual(a, b) {
			t.Fatal("durable representation mismatch")
		}
		return at
	}
	t.Run("five-durable-writes", func(t *testing.T) {
		for i, item := range resources {
			t.Run(fmt.Sprint(i), func(t *testing.T) {
				put(item.path, item.body, 200, "")
				at := read(item.query, item.body)
				put(item.path, item.body, 200, "")
				if !read(item.query, item.body).Equal(at) {
					t.Fatal("no-op changed timestamp")
				}
				var fields map[string]string
				_ = json.Unmarshal([]byte(item.body), &fields)
				fields["status"] = "suspended"
				switch i {
				case 0, 2:
					fields["name"] = "Changed"
					fields["slug"] += "-changed"
				case 3:
					fields["email"] = "changed@example.test"
					fields["display_name"] = "Changed"
					fields["tenant_role"] = "owner"
				case 4:
					fields["role"] = "admin"
				}
				data, _ := json.Marshal(fields)
				put(item.path, string(data), 200, "")
				next := read(item.query, string(data))
				if !next.After(at) {
					t.Fatal("change did not advance timestamp")
				}
				put(item.path, string(data), 200, "")
				if !read(item.query, string(data)).Equal(next) {
					t.Fatal("suspended no-op changed timestamp")
				}
				put(item.path, item.body, 200, "")
			})
		}
	})
	t.Run("transactional-change-journal", func(t *testing.T) {
		var facts int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM tenancy_events e JOIN change_publication p USING(id,sequence,request_id) WHERE e.tenant_id=$1 AND e.actor_uri=$2 AND e.actor_user_id IS NULL`, ta, clientURI).Scan(&facts); err != nil {
			t.Fatal(err)
		}
		if facts != 15 {
			t.Fatalf("five create/update/restore facts=%d want=15", facts)
		}
	})

	t.Run("display-name-null-does-not-mutate", func(t *testing.T) {
		item := resources[3]
		before := read(item.query, item.body)
		nullBody := strings.Replace(item.body, `"display_name":"Fixture"`, `"display_name":null`, 1)
		put(item.path, nullBody, 400, "invalid_representation")
		if !read(item.query, item.body).Equal(before) {
			t.Fatal("rejected null changed the stored member timestamp")
		}
		cleared := strings.Replace(item.body, `,"display_name":"Fixture"`, "", 1)
		put(item.path, cleared, 200, "")
		var displayName sql.NullString
		var updatedAt time.Time
		if err := db.QueryRowContext(ctx, `SELECT display_name,updated_at FROM users WHERE tenant_id=$1 AND id=$2`, ta, member).Scan(&displayName, &updatedAt); err != nil {
			t.Fatal(err)
		}
		if displayName.Valid || !updatedAt.After(before) {
			t.Fatal("omission did not clear the stored display name")
		}
		put(item.path, cleared, 200, "")
		var repeatedAt time.Time
		if err := db.QueryRowContext(ctx, `SELECT updated_at FROM users WHERE tenant_id=$1 AND id=$2`, ta, member).Scan(&repeatedAt); err != nil {
			t.Fatal(err)
		}
		if !repeatedAt.Equal(updatedAt) {
			t.Fatal("repeated omission changed the member timestamp")
		}
		put(item.path, item.body, 200, "")
	})

	t.Run("conflicts-and-isolation", func(t *testing.T) {
		second := "/tenants/" + tb
		put(second, `{"slug":"contract-b","name":"Fixture","status":"active"}`, 200, "")
		for _, item := range resources[:4] {
			other := strings.Replace(item.path, tenant, second, 1)
			if item.path == tenant {
				other = "/tenants/10000000-0000-0000-0000-000000000003"
			}
			put(other, item.body, 409, "conflict")
			read(item.query, item.body)
		}
		put(tenant+"/organizations/20000000-0000-0000-0000-000000000003", resources[2].body, 409, "conflict")
		put(tenant+"/members/30000000-0000-0000-0000-000000000003", resources[3].body, 409, "conflict")
		put(second+"/organizations/20000000-0000-0000-0000-000000000002", resources[2].body, 200, "")
		put(second+"/members/30000000-0000-0000-0000-000000000002", resources[3].body, 200, "")
		put(second+"/organizations/"+org+"/members/"+member, resources[4].body, 404, "parent_not_found")
		put(tenant+"/organizations/"+org+"/members/30000000-0000-0000-0000-000000000002", resources[4].body, 404, "parent_not_found")
		for _, item := range resources {
			read(item.query, item.body)
		}
		app, err := sql.Open("pgx", os.Getenv("GO_SAAS_DATABASE_URL"))
		if err != nil {
			t.Fatal(err)
		}
		defer app.Close()
		tx, err := app.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, `SELECT set_config('app.tenant_id',$1,true)`, tb); err != nil {
			t.Fatal(err)
		}
		for _, table := range []string{"organizations", "users", "organization_memberships"} {
			var count int
			if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM "+table+" WHERE tenant_id=$1", ta).Scan(&count); err != nil || count != 0 {
				t.Fatal("tenant isolation failed")
			}
		}
		var count int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM access_email_outbox`).Scan(&count); err != nil || count != 0 {
			t.Fatal("unexpected managed onboarding email")
		}
	})
	t.Run("manifest-and-conformance-report", func(t *testing.T) {
		before := snapshot()
		req, err := http.NewRequestWithContext(ctx, "GET", base+"/manifest", nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal("manifest transport failed")
		}
		var manifest map[string]string
		decodeErr := json.NewDecoder(res.Body).Decode(&manifest)
		res.Body.Close()
		want := map[string]string{"name": "go-saas", "version": "contract-fixture", "contract_version": "0.1.0-draft.3"}
		if decodeErr != nil || res.StatusCode != 200 || !reflect.DeepEqual(manifest, want) {
			t.Fatal("unexpected manifest or build version")
		}
		if after := snapshot(); after != before {
			t.Fatal("discovery changed durable state")
		}
		publicReq, err := http.NewRequestWithContext(ctx, "GET", os.Getenv("GO_SAAS_TEST_PUBLIC_URL")+"/v1/manifest", nil)
		if err != nil {
			t.Fatal(err)
		}
		publicReq.Host = "reserved.localhost:8080"
		publicRes, err := client.Do(publicReq)
		if err != nil {
			t.Fatal("public listener transport failed")
		}
		publicRes.Body.Close()
		if publicRes.StatusCode != 404 {
			t.Fatal("manifest exposed on public listener")
		}

		fixture := writeContractFixtures(t)
		reportPath := os.Getenv("GO_SAAS_TEST_CONTRACT_REPORT")
		cmd := exec.CommandContext(ctx, os.Getenv("GO_SAAS_TEST_COVENANT_BINARY"), "--base-url", base, "--contract-dir", filepath.Join(os.Getenv("GO_SAAS_TEST_COVENANT_DIR"), "contract"), "--ca", os.Getenv("GO_SAAS_PROVISIONING_CLIENT_CA_FILE"), "--cert", os.Getenv("GO_SAAS_TEST_CLIENT_CERT"), "--key", os.Getenv("GO_SAAS_TEST_CLIENT_KEY"), "--fixtures", fixture, "--profile", "provisioning", "--report", reportPath)
		output, err := cmd.CombinedOutput()
		exitCode := 0
		if err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 {
				t.Fatalf("harness execution failed: %s", output)
			}
			exitCode = 1
		}
		data, err := os.ReadFile(reportPath)
		if err != nil {
			t.Fatal(err)
		}
		var report struct {
			Version string                                                            `json:"contract_version"`
			Profile string                                                            `json:"profile"`
			Writes  int                                                               `json:"write_attempts"`
			Exit    int                                                               `json:"exit_code"`
			Results []struct{ Scenario, Assertion, Expected, Observed, State string } `json:"results"`
		}
		if json.Unmarshal(data, &report) != nil || report.Version != "0.1.0-draft.3" || report.Profile != "provisioning" || report.Writes == 0 || report.Exit != exitCode {
			t.Fatal("invalid conformance report")
		}
		covered := map[string]bool{}
		failed := 0
		for _, result := range report.Results {
			switch result.State {
			case "passed", "failed":
				covered[result.Scenario] = true
				if result.State == "failed" {
					failed++
					t.Logf("%s %s: expected %s; observed %s", result.Scenario, result.Assertion, result.Expected, result.Observed)
					t.Error("provisioning conformance regression")
				}
			case "deferred":
			case "blocked":
				t.Errorf("blocked coverage: %s %s", result.Scenario, result.Assertion)
			default:
				t.Error("unknown report state")
			}
		}
		for i := 1; i <= 13; i++ {
			if !covered[fmt.Sprintf("S-%02d", i)] {
				t.Errorf("scenario S-%02d was not exercised", i)
			}
		}
		if (failed > 0) != (exitCode == 1) {
			t.Error("report verdict contradicts assertion outcomes")
		}
		t.Logf("%s", output)
		if exitCode != 0 {
			t.Error("provisioning requires a successful harness verdict")
		}
		t.Run("rate-limited-writes-do-not-mutate", func(t *testing.T) {
			data, err := os.ReadFile(fixture)
			if err != nil {
				t.Fatal(err)
			}
			var fixtures struct {
				Rate struct {
					Client   struct{ Cert, Key string }
					Requests int
				}
			}
			if err := json.Unmarshal(data, &fixtures); err != nil {
				t.Fatal(err)
			}
			pair, err := tls.LoadX509KeyPair(fixtures.Rate.Client.Cert, fixtures.Rate.Client.Key)
			if err != nil {
				t.Fatal(err)
			}
			transport := client.Transport.(*http.Transport).Clone()
			transport.TLSClientConfig.Certificates = []tls.Certificate{pair}
			rateClient := &http.Client{Transport: transport, Timeout: client.Timeout, CheckRedirect: client.CheckRedirect}
			defer rateClient.CloseIdleConnections()
			request := func(method, path, body string) int {
				t.Helper()
				req, err := http.NewRequestWithContext(ctx, method, base+path, strings.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Content-Type", "application/json")
				res, err := rateClient.Do(req)
				if err != nil {
					t.Fatal("rate fixture transport failed")
				}
				defer res.Body.Close()
				data, err := io.ReadAll(res.Body)
				if err != nil {
					t.Fatal(err)
				}
				if res.StatusCode == 429 {
					var envelope struct{ Error struct{ Code string } }
					seconds, err := strconv.Atoi(res.Header.Get("Retry-After"))
					if json.Unmarshal(data, &envelope) != nil || envelope.Error.Code != "rate_limited" || err != nil || seconds <= 0 || !validRequestID(res.Header.Get("X-Request-ID")) {
						t.Fatal("invalid rate-limit response")
					}
				}
				return res.StatusCode
			}
			limited := false
			for range fixtures.Rate.Requests {
				status := request("GET", "/manifest", "")
				if status == 429 {
					limited = true
					break
				}
				if status != 200 {
					t.Fatal("unexpected rate fixture discovery response")
				}
			}
			if !limited {
				t.Fatal("rate fixture did not exhaust its budget")
			}
			for _, item := range resources {
				before := read(item.query, item.body)
				changed := strings.Replace(item.body, `"status":"active"`, `"status":"suspended"`, 1)
				if request("PUT", item.path, changed) != 429 {
					t.Fatal("exhausted URI was allowed to write")
				}
				if !read(item.query, item.body).Equal(before) {
					t.Fatal("rate-limited write changed the stored timestamp")
				}
			}
		})
	})

	// Both the technical fixture and harness use this disposable database.
	if bytes.Equal([]byte(snapshot()), []byte("[0, 0, 0, 0, 0]")) {
		t.Fatal("technical fixture wrote no resources")
	}
}
