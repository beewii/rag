//go:build integration

package provisioning

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestManagedContractReads(t *testing.T) {
	base := os.Getenv("GO_SAAS_TEST_PROVISIONING_URL")
	if base == "" {
		t.Skip("run make test-contract for the managed fixture")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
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
	request := func(t *testing.T, method, path, body string, status int) ([]byte, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal("read fixture transport failed")
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != status {
			t.Fatalf("%s %s status=%d want=%d", method, strings.Split(path, "?")[0], res.StatusCode, status)
		}
		if !validRequestID(res.Header.Get("X-Request-ID")) {
			t.Fatal("read missing request ID")
		}
		return data, res.Header.Get("ETag")
	}
	const tenantID = "91000000-0000-0000-0000-000000000001"
	const otherID = "91000000-0000-0000-0000-000000000002"
	const orgID = "92000000-0000-0000-0000-000000000001"
	const memberID = "93000000-0000-0000-0000-000000000001"
	tenant := "/tenants/" + tenantID
	type resource struct{ path, body, key string }
	resources := []resource{
		{tenant, `{"slug":"read-fixture","name":"Read fixture","status":"active"}`, "tenant_id"},
		{tenant + "/domains/read.localhost", `{"status":"active"}`, "hostname"},
		{tenant + "/organizations/" + orgID, `{"slug":"read-fixture","name":"Read fixture","status":"active"}`, "organization_id"},
		{tenant + "/members/" + memberID, `{"email":"read@example.test","tenant_role":"member","status":"active"}`, "member_id"},
		{tenant + "/organizations/" + orgID + "/members/" + memberID, `{"role":"member","status":"active"}`, "member_id"},
	}
	for _, item := range resources {
		request(t, "PUT", item.path, item.body, 200)
	}
	request(t, "PUT", "/tenants/"+otherID, `{"slug":"read-other","name":"Other","status":"suspended"}`, 200)
	t.Run("representations-etags-and-suspension", func(t *testing.T) {
		for _, item := range resources {
			put, tag := request(t, "PUT", item.path, item.body, 200)
			get, getTag := request(t, "GET", item.path, "", 200)
			if !bytes.Equal(put, get) || tag != getTag || !strings.HasPrefix(tag, `W/"u-`) {
				t.Fatal("GET/PUT representation or ETag mismatch")
			}
			_, noOpTag := request(t, "PUT", item.path, item.body, 200)
			if noOpTag != tag {
				t.Fatal("no-op changed ETag")
			}
			fields := map[string]string{}
			if json.Unmarshal([]byte(item.body), &fields) != nil {
				t.Fatal("fixture JSON")
			}
			fields["status"] = "suspended"
			body, _ := json.Marshal(fields)
			changed, changedTag := request(t, "PUT", item.path, string(body), 200)
			get, getTag = request(t, "GET", item.path, "", 200)
			if !bytes.Equal(changed, get) || getTag != changedTag || getTag == tag {
				t.Fatal("suspended resource unreadable or stale validator")
			}
			collection := item.path[:strings.LastIndex(item.path, "/")]
			data, _ := request(t, "GET", collection, "", 200)
			var page struct {
				Items []struct {
					Key            map[string]string
					Representation json.RawMessage
					ETag           string
				}
				NextCursor *string `json:"next_cursor"`
			}
			if json.Unmarshal(data, &page) != nil {
				t.Fatal("invalid list JSON")
			}
			found := false
			for _, entry := range page.Items {
				if entry.Key[item.key] == item.path[strings.LastIndex(item.path, "/")+1:] {
					found = true
					if !bytes.Equal(bytes.TrimSpace(get), entry.Representation) || entry.ETag != getTag {
						t.Fatal("list representation/ETag mismatch")
					}
				}
			}
			if !found {
				t.Fatal("suspended resource missing from list")
			}
		}
	})
	t.Run("foreign-and-missing-resources", func(t *testing.T) {
		for _, item := range resources[1:] {
			data, _ := request(t, "GET", strings.Replace(item.path, tenantID, otherID, 1), "", 404)
			if !strings.Contains(string(data), `"code":"not_found"`) {
				t.Fatal("foreign unit error leaked existence")
			}
		}
		for _, suffix := range []string{"/domains", "/organizations", "/members"} {
			data, _ := request(t, "GET", "/tenants/"+otherID+suffix, "", 200)
			if string(data) != "{\"items\":[],\"next_cursor\":null}\n" {
				t.Fatal("foreign list was not empty")
			}
			data, _ = request(t, "GET", "/tenants/91000000-0000-0000-0000-000000000099"+suffix, "", 404)
			if !strings.Contains(string(data), `"code":"parent_not_found"`) {
				t.Fatal("missing parent error")
			}
		}
		request(t, "GET", "/tenants/"+otherID+"/organizations/"+orgID+"/members", "", 404)
		request(t, "GET", tenant+"/domains/ READ.LOCALHOST ", "", 200)
	})
	// Populate directly so large-page verification does not exhaust the mTLS rate budget.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('app.tenant_id',$1,true)`, otherID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO users(id,tenant_id,email,tenant_role) SELECT ('94000000-0000-0000-0000-'||lpad(i::text,12,'0'))::uuid,$1,'member'||i||'@example.test','member' FROM generate_series(1,1005) i`, otherID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	t.Run("pagination-over-one-thousand-members", func(t *testing.T) {
		collection := "/tenants/" + otherID + "/members"
		var firstCursor string
		for _, limit := range []int{100, 1000} {
			seen := map[string]bool{}
			previous := ""
			cursor := ""
			for {
				query := ""
				if limit == 1000 {
					query = "limit=1000"
				}
				if cursor != "" {
					if query != "" {
						query += "&"
					}
					query += "cursor=" + url.QueryEscape(cursor)
				}
				data, _ := request(t, "GET", collection+"?"+query, "", 200)
				var page resourcePage
				if json.Unmarshal(data, &page) != nil {
					t.Fatal("invalid page")
				}
				if len(page.Items) > limit {
					t.Fatal("page exceeds limit")
				}
				for _, item := range page.Items {
					key := item.Key["member_id"]
					if key <= previous || seen[key] {
						t.Fatal("duplicate or unordered member")
					}
					seen[key] = true
					previous = key
				}
				if page.NextCursor == nil {
					break
				}
				cursor = *page.NextCursor
				if firstCursor == "" {
					firstCursor = cursor
					// A mutable field change must not affect continuation order.
					tx, err := db.BeginTx(ctx, nil)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := tx.ExecContext(ctx, `SELECT set_config('app.tenant_id',$1,true)`, otherID); err != nil {
						tx.Rollback()
						t.Fatal(err)
					}
					if _, err := tx.ExecContext(ctx, `UPDATE users SET display_name='Renamed' WHERE tenant_id=$1`, otherID); err != nil {
						tx.Rollback()
						t.Fatal(err)
					}
					if err := tx.Commit(); err != nil {
						t.Fatal(err)
					}
				}
			}
			if len(seen) != 1005 {
				t.Fatalf("enumerated %d members", len(seen))
			}
		}
		data, _ := request(t, "GET", collection+"?limit=1", "", 200)
		var page resourcePage
		if json.Unmarshal(data, &page) != nil || len(page.Items) != 1 || page.NextCursor == nil {
			t.Fatal("limit=1 failed")
		}
		request(t, "GET", collection+"?limit=1&cursor="+url.QueryEscape(*page.NextCursor), "", 200)
		request(t, "GET", collection+"?limit=1&cursor="+url.QueryEscape(firstCursor), "", 400)
		request(t, "GET", tenant+"/members?cursor="+url.QueryEscape(firstCursor), "", 400)
	})
	t.Run("domain-bytewise-order", func(t *testing.T) {
		for _, host := range []string{"a0.localhost", "a.localhost", "a-b.localhost"} {
			request(t, "PUT", tenant+"/domains/"+host, `{"status":"suspended"}`, 200)
		}
		cursor := ""
		got := []string{}
		for {
			path := tenant + "/domains?limit=1"
			if cursor != "" {
				path += "&cursor=" + url.QueryEscape(cursor)
			}
			data, _ := request(t, "GET", path, "", 200)
			var page resourcePage
			if json.Unmarshal(data, &page) != nil {
				t.Fatal("invalid domain page")
			}
			for _, entry := range page.Items {
				got = append(got, entry.Key["hostname"])
			}
			if page.NextCursor == nil {
				break
			}
			cursor = *page.NextCursor
		}
		if !reflect.DeepEqual(got, []string{"a-b.localhost", "a.localhost", "a0.localhost", "read.localhost"}) {
			t.Fatal("domains not in ASCII key order")
		}
	})
	t.Run("atomic-representation-and-validator", func(t *testing.T) {
		done := make(chan error, 1)
		raceTenant := "/tenants/95000000-0000-0000-0000-000000000001"
		request(t, "PUT", raceTenant, `{"slug":"read-race","name":"Initial","status":"active"}`, 200)
		_, err := db.ExecContext(ctx, `UPDATE tenants SET name='1790812800000000', updated_at=to_timestamp(1790812800) WHERE slug='read-race'`)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			for i := 1; i <= 100; i++ {
				if _, err := db.ExecContext(ctx, `UPDATE tenants SET name=(1790812800000000+$1::bigint)::text, updated_at=to_timestamp(1790812800)+$1::bigint*interval '1 microsecond' WHERE slug='read-race'`, i); err != nil {
					done <- err
					return
				}
			}
			done <- nil
		}()
		defer func() {
			if err := <-done; err != nil {
				t.Error("concurrent writer failed")
			}
		}()
		for i := 0; i < 10; i++ {
			data, tag := request(t, "GET", raceTenant, "", 200)
			var value tenantRepresentation
			if json.Unmarshal(data, &value) != nil || tag != fmt.Sprintf(`W/"u-%s"`, value.Name) {
				t.Fatal("GET paired distinct resource versions")
			}
			data, _ = request(t, "GET", "/tenants?limit=1000", "", 200)
			var page resourcePage
			if json.Unmarshal(data, &page) != nil {
				t.Fatal("invalid page")
			}
			for _, item := range page.Items {
				if item.Key["tenant_id"] == "95000000-0000-0000-0000-000000000001" {
					value := item.Representation.(map[string]any)
					if item.ETag != fmt.Sprintf(`W/"u-%s"`, value["name"]) {
						t.Fatal("list paired distinct resource versions")
					}
				}
			}
		}
	})
}
