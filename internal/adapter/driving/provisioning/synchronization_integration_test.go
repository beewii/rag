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
	"io"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

// This consumer belongs to the test: synchronization is a console responsibility.
func TestManagedContractSynchronization(t *testing.T) {
	base := os.Getenv("GO_SAAS_TEST_PROVISIONING_URL")
	if base == "" {
		t.Skip("run make test-contract for the managed fixture")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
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
		t.Fatal("invalid CA")
	}
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{pair}}}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	db, err := sql.Open("pgx", os.Getenv("GO_SAAS_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	request := func(method, path, body, condition string, status int) ([]byte, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if condition != "" {
			req.Header.Set("If-Match", condition)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal("synchronization fixture transport failed")
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != status {
			t.Fatalf("%s %s status=%d want=%d", method, strings.Split(path, "?")[0], res.StatusCode, status)
		}
		if !validRequestID(res.Header.Get("X-Request-ID")) || (method == "GET" && res.Header.Get("Cache-Control") != "no-store") {
			t.Fatal("missing request ID or cache protection")
		}
		return data, res.Header.Get("ETag")
	}
	capture := func() string {
		data, _ := request("GET", "/events/cursor", "", "", 200)
		var result struct{ Cursor string }
		if json.Unmarshal(data, &result) != nil || result.Cursor == "" {
			t.Fatal("invalid captured cursor")
		}
		return result.Cursor
	}
	type value struct{ Body, ETag string }
	compact := func(data []byte, tag string) value {
		var out bytes.Buffer
		if err := json.Compact(&out, data); err != nil {
			t.Fatal(err)
		}
		return value{out.String(), tag}
	}
	state := map[string]value{}
	var list func(string, string, int)
	var children func(string, map[string]string)
	children = func(path string, key map[string]string) {
		if key["member_id"] != "" || key["hostname"] != "" {
			return
		}
		if key["organization_id"] != "" {
			list(path+"/members", "member_id", 1000)
			return
		}
		list(path+"/domains", "hostname", 1000)
		list(path+"/members", "member_id", 1000)
		list(path+"/organizations", "organization_id", 1000)
	}
	var betweenPages func(string)
	list = func(collection, keyName string, limit int) {
		query := url.Values{"limit": {"1000"}}
		if limit == 1 {
			query.Set("limit", "1")
		}
		for {
			data, _ := request("GET", collection+"?"+query.Encode(), "", "", 200)
			var page struct {
				Items []struct {
					Key            map[string]string
					Representation json.RawMessage
					ETag           string
				}
				NextCursor *string `json:"next_cursor"`
			}
			if err := json.Unmarshal(data, &page); err != nil {
				t.Fatal(err)
			}
			for _, item := range page.Items {
				path := collection + "/" + url.PathEscape(item.Key[keyName])
				state[path] = compact(item.Representation, item.ETag)
				children(path, item.Key)
			}
			if page.NextCursor == nil {
				return
			}
			if betweenPages != nil {
				betweenPages(collection)
			}
			query.Set("cursor", *page.NextCursor)
		}
	}
	const tenant = "/tenants/98000000-0000-0000-0000-000000000001"
	const other = "/tenants/98000000-0000-0000-0000-000000000002"
	const org = "/organizations/96000000-0000-0000-0000-000000000001"
	const newOrg = "/organizations/96000000-0000-0000-0000-000000000002"
	const otherOrg = "/organizations/96000000-0000-0000-0000-000000000003"
	const member = "/members/97000000-0000-0000-0000-000000000001"
	const otherMember = "/members/97000000-0000-0000-0000-000000000002"
	resources := []struct{ path, body string }{
		{tenant, `{"slug":"sync-fixture","name":"Sync fixture","status":"active"}`},
		{tenant + "/domains/z.sync.localhost", `{"status":"active"}`},
		{tenant + org, `{"slug":"sync-fixture","name":"Sync fixture","status":"active"}`},
		{tenant + member, `{"email":"sync@example.test","tenant_role":"member","status":"active"}`},
		{tenant + org + member, `{"role":"member","status":"active"}`},
	}
	for _, resource := range resources {
		request("PUT", resource.path, resource.body, "*", 412)
		_, tag := request("PUT", resource.path, resource.body, "", 200)
		for _, condition := range []string{tag, strings.TrimPrefix(tag, "W/"), `"other", ` + tag, "*"} {
			_, retryTag := request("PUT", resource.path, resource.body, condition, 200)
			if retryTag != tag {
				t.Fatal("conditional no-op changed version")
			}
		}
		request("PUT", resource.path, resource.body, `W/"u-0"`, 412)
		request("PUT", resource.path, resource.body, `*, "other"`, 400)
	}
	request("PUT", tenant+"/domains/zz.sync.localhost", `{"status":"suspended"}`, "", 200)
	checkpoint := capture()
	start := checkpoint
	list("/tenants", "tenant_id", 1000)
	// Insert before the last immutable key after the first domain page was read.
	inserted := false
	betweenPages = func(collection string) {
		if collection == tenant+"/domains" && !inserted {
			inserted = true
			request("PUT", tenant+"/domains/a.sync.localhost", `{"status":"suspended"}`, "", 200)
		}
	}
	list(tenant+"/domains", "hostname", 1)
	betweenPages = nil
	if !inserted {
		t.Fatal("fixture did not interrupt pagination")
	}
	if _, ok := state[tenant+"/domains/a.sync.localhost"]; ok {
		t.Fatal("fixture should require replay to see insertion before cursor")
	}
	// These parents were absent during traversal. Replay must enumerate children.
	request("PUT", other, `{"slug":"sync-new","name":"New","status":"suspended"}`, "", 200)
	request("PUT", other+otherOrg, `{"slug":"sync-new","name":"New","status":"suspended"}`, "", 200)
	request("PUT", other+otherMember, `{"email":"new-sync@example.test","tenant_role":"member","status":"suspended"}`, "", 200)
	request("PUT", other+otherOrg+otherMember, `{"role":"member","status":"suspended"}`, "", 200)
	request("PUT", tenant+newOrg, `{"slug":"sync-late","name":"Late","status":"active"}`, "", 200)
	request("PUT", tenant+newOrg+member, `{"role":"member","status":"active"}`, "", 200)
	request("PUT", tenant, `{"slug":"sync-fixture","name":"Updated","status":"active"}`, "", 200)
	request("PUT", tenant, `{"slug":"sync-fixture","name":"Latest","status":"active"}`, "", 200)
	seen := map[string]bool{}
	duplicates := 0
	parentEnumerations := 0
	failRead := errors.New("simulated interrupted resource read")
	replay := func(failAfter int) error {
		processed := 0
		for {
			data, _ := request("GET", "/events?limit=2&cursor="+url.QueryEscape(checkpoint), "", "", 200)
			var page eventPage
			if err := json.Unmarshal(data, &page); err != nil {
				t.Fatal(err)
			}
			for _, event := range page.Items {
				identity := event.Source + "/" + event.ID
				if seen[identity] {
					duplicates++
					continue
				}
				if processed == failAfter {
					return failRead
				}
				key := event.Data.Key
				path := "/tenants/" + key["tenant_id"]
				switch event.Data.ResourceType {
				case "tenant":
				case "tenant_domain":
					path += "/domains/" + url.PathEscape(key["hostname"])
				case "organization":
					path += "/organizations/" + key["organization_id"]
				case "member":
					path += "/members/" + key["member_id"]
				case "organization_membership":
					path += "/organizations/" + key["organization_id"] + "/members/" + key["member_id"]
				default:
					t.Fatalf("unexpected resource type %q", event.Data.ResourceType)
				}
				_, exists := state[path]
				body, tag := request("GET", path, "", "", 200)
				state[path] = compact(body, tag)
				if !exists && (event.Data.ResourceType == "tenant" || event.Data.ResourceType == "organization") {
					parentEnumerations++
					children(path, key)
				}
				seen[identity] = true
				processed++
			}
			// A page is acknowledged only once every dependent read succeeds.
			checkpoint = page.NextCursor
			if !page.HasMore {
				return nil
			}
		}
	}
	if err := replay(1); !errors.Is(err, failRead) || checkpoint != start {
		t.Fatal("failed read advanced checkpoint")
	}
	if err := replay(-1); err != nil {
		t.Fatal(err)
	}
	if duplicates == 0 || parentEnumerations != 2 || len(seen) != 9 {
		t.Fatalf("replay coverage: duplicates=%d parents=%d unique facts=%d", duplicates, parentEnumerations, len(seen))
	}
	reconstructed := state
	state = map[string]value{}
	list("/tenants", "tenant_id", 1000)
	if !reflect.DeepEqual(reconstructed, state) {
		t.Fatal("replayed state differs from complete settled enumeration")
	}
	// Expiration is determined by the durable floor, including an empty journal.
	if _, err := db.ExecContext(ctx, `SELECT prune_change_history(now(),now())`); err != nil {
		t.Fatal(err)
	}
	request("GET", "/events?cursor="+url.QueryEscape(start), "", "", 410)
	var remaining int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM change_publication`).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("publication not empty after pruning: %d, %v", remaining, err)
	}
	// Discard the whole previous generation on 410, including unknown stale rows.
	state["/stale-consumer-row"] = value{}
	checkpoint = capture()
	state = map[string]value{}
	seen = map[string]bool{}
	list("/tenants", "tenant_id", 1000)
	if err := replay(-1); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(reconstructed, state) {
		t.Fatal("fresh generation after 410 did not reconstruct the instance")
	}
}
