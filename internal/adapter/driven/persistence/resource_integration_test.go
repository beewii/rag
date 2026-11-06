//go:build integration

package persistence

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/kvitrvn/go-saas/internal/adapter/driven/persistence/migrations"
	provisioning "github.com/kvitrvn/go-saas/internal/adapter/driving/provisioning"
	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

// This fixture is outside the provisioning package and exists only in tests.
// It registers a complete resource without changing the base adapter or core.
func TestRegisteredResourceLifecycle(t *testing.T) {
	f := newPlatformStoreFixture(t)
	pool := journalPool(t, f, "go_saas_provisioner")
	ctx := t.Context()
	const tenantID = "90000000-0000-0000-0000-000000000041"
	const itemID = "90000000-0000-0000-0000-000000000042"
	const secondID = "90000000-0000-0000-0000-000000000043"
	const otherTenant = "90000000-0000-0000-0000-000000000044"
	for _, id := range []string{tenantID, otherTenant} {
		if _, err := NewTenancyStore(pool).EnsureTenant(ctx, journalActor, domain.Tenant{ID: id, Slug: "fixture-" + id, Name: "Fixture", Status: domain.StatusActive}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.owner.Exec(`CREATE TABLE fixture_resources (
 tenant_id uuid NOT NULL REFERENCES tenants(id), id uuid NOT NULL, value text NOT NULL,
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp(), PRIMARY KEY(tenant_id,id));
 ALTER TABLE fixture_resources ENABLE ROW LEVEL SECURITY;
 ALTER TABLE fixture_resources FORCE ROW LEVEL SECURITY;
 CREATE POLICY fixture_scope ON fixture_resources USING (tenant_id = NULLIF(current_setting('app.tenant_id',true),'')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id',true),'')::uuid);
 GRANT SELECT,INSERT,UPDATE ON fixture_resources TO go_saas_provisioner;`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := f.owner.Exec(`DROP TABLE fixture_resources`); err != nil {
			t.Error(err)
		}
	})
	type body struct {
		Value string `json:"value"`
	}
	type record struct {
		tenant, id, value string
		updated           time.Time
	}
	descriptor := provisioning.ResourceDescriptor{Type: "fixture", UnitPath: "/v1/tenants/{tenantID}/fixtures/{fixtureID}", CollectionPath: "/v1/tenants/{tenantID}/fixtures", Keys: []string{"tenant_id", "fixture_id"}, Ownership: "control_plane", EventTypes: []string{"fixture.created.v1", "fixture.updated.v1"}}
	failEvent := false
	resource, err := provisioning.NewResource(descriptor, provisioning.ResourceOperations[body, record]{
		Ensure: func(r *http.Request, actor provisioning.Actor, input body, condition *provisioning.WriteCondition) (record, error) {
			result := record{tenant: r.PathValue("tenantID"), id: r.PathValue("fixtureID"), value: strings.TrimSpace(input.Value)}
			if result.value == "" {
				return record{}, provisioning.ErrInvalidRepresentation
			}
			err := withTenant(r.Context(), pool, result.tenant, func(tx pgx.Tx) error {
				var previous string
				err := tx.QueryRow(r.Context(), `SELECT value,updated_at FROM fixture_resources WHERE tenant_id=$1 AND id=$2 FOR UPDATE`, result.tenant, result.id).Scan(&previous, &result.updated)
				exists := err == nil
				if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
				if condition != nil && (!exists || !(condition.Any || slices.Contains(condition.UpdatedAtMicros, result.updated.UnixMicro()))) {
					return provisioning.ErrPreconditionFailed
				}
				if exists && previous == result.value {
					return nil
				}
				if err := tx.QueryRow(r.Context(), `INSERT INTO fixture_resources(tenant_id,id,value) VALUES($1,$2,$3)
 ON CONFLICT(tenant_id,id) DO UPDATE SET value=EXCLUDED.value,updated_at=clock_timestamp() RETURNING updated_at`, result.tenant, result.id, result.value).Scan(&result.updated); err != nil {
					return err
				}
				action := "fixture.updated"
				if !exists {
					action = "fixture.created"
				}
				if failEvent {
					action = "invalid"
				}
				return RecordResourceEvent(r.Context(), tx, ResourceEvent{TenantID: result.tenant, ActorURI: actor.URI, RequestID: actor.RequestID, Action: action, ResourceType: "fixture", SubjectID: result.id,
					Key: map[string]string{"tenant_id": result.tenant, "fixture_id": result.id}, UpdatedAt: result.updated})
			})
			return result, err
		},
		Read: func(r *http.Request) (record, error) {
			result := record{tenant: r.PathValue("tenantID"), id: r.PathValue("fixtureID")}
			err := withTenantReadOnly(r.Context(), pool, result.tenant, func(tx pgx.Tx) error {
				return tx.QueryRow(r.Context(), `SELECT value,updated_at FROM fixture_resources WHERE tenant_id=$1 AND id=$2`, result.tenant, result.id).Scan(&result.value, &result.updated)
			})
			return result, err
		},
		List: func(r *http.Request, page provisioning.ReadPage) ([]record, error) {
			items := []record{}
			err := withTenantReadOnly(r.Context(), pool, r.PathValue("tenantID"), func(tx pgx.Tx) error {
				rows, err := tx.Query(r.Context(), `SELECT tenant_id,id,value,updated_at FROM fixture_resources WHERE tenant_id=$1 AND id::text>$2 ORDER BY id LIMIT $3`, r.PathValue("tenantID"), page.After, page.Limit+1)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var v record
					if err := rows.Scan(&v.tenant, &v.id, &v.value, &v.updated); err != nil {
						return err
					}
					items = append(items, v)
				}
				return rows.Err()
			})
			return items, err
		},
		Represent: func(v record) (provisioning.ResourceItem, string) {
			return provisioning.ResourceItem{Key: map[string]string{"tenant_id": v.tenant, "fixture_id": v.id}, Representation: body{v.value}, ETag: fmt.Sprintf(`W/"u-%d"`, v.updated.UnixMicro())}, v.id
		},
		MapError: func(err error) error {
			if errors.Is(err, pgx.ErrNoRows) {
				return provisioning.ErrNotFound
			}
			return err
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	changes := NewChangeStore(pool)
	source, err := changes.Source(ctx)
	if err != nil {
		t.Fatal(err)
	}
	start, err := changes.CaptureChangePosition(ctx)
	if err != nil {
		t.Fatal(err)
	}
	h := provisioning.NewHandler(provisioning.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Resources: []provisioning.Resource{resource}, AllowedClientURIs: []string{journalActor.URI}, CursorKey: make([]byte, 32), Changes: changes, EventSource: source})
	request := func(method, path, payload, match string, authorized bool) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Request-ID", journalActor.RequestID)
		if match != "" {
			r.Header.Set("If-Match", match)
		}
		if authorized {
			uri, _ := url.Parse(journalActor.URI)
			r.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{{URIs: []*url.URL{uri}}}}
		}
		response := httptest.NewRecorder()
		h.ServeHTTP(response, r)
		if response.Header().Get("X-Request-ID") != journalActor.RequestID {
			t.Fatal("request context bypassed")
		}
		return response
	}
	collection := "/v1/tenants/" + tenantID + "/fixtures"
	path := collection + "/" + itemID
	check := func(method, path, payload, match string, status int) *httptest.ResponseRecorder {
		t.Helper()
		res := request(method, path, payload, match, true)
		if res.Code != status {
			t.Fatalf("%s %s: %d %s", method, path, res.Code, res.Body)
		}
		return res
	}
	if res := request("PUT", path, `{"value":"private fixture"}`, "", false); res.Code != 403 {
		t.Fatal("authorization bypassed")
	}
	for _, payload := range []string{`null`, `{"value":""}`, `{"value":"x","extra":true}`, `{} {}`} {
		check("PUT", path, payload, "", 400)
	}
	check("PUT", path, `{"value":"x"}`, "*", 412)
	created := check("PUT", path, `{"value":"first"}`, "", 200)
	etag := created.Header().Get("ETag")
	if res := check("PUT", path, `{"value":"first"}`, etag, 200); res.Header().Get("ETag") != etag {
		t.Fatal("no-op version changed")
	}
	check("PUT", path, `{"value":"second"}`, `W/"u-0"`, 412)
	updated := check("PUT", path, `{"value":"second"}`, etag, 200)
	if updated.Header().Get("ETag") == etag {
		t.Fatal("update did not change version")
	}
	failEvent = true
	check("PUT", path, `{"value":"must roll back"}`, "", 500)
	failEvent = false
	read := check("GET", path, "", "", 200)
	if read.Body.String() != updated.Body.String() || read.Header().Get("ETag") != updated.Header().Get("ETag") {
		t.Fatal("event failure did not roll back resource")
	}
	check("GET", "/v1/tenants/"+otherTenant+"/fixtures/"+itemID, "", "", 404)
	check("PUT", collection+"/"+secondID, `{"value":"third"}`, "", 200)
	first := check("GET", collection+"?limit=1", "", "", 200)
	var page struct {
		Items []struct {
			Key map[string]string `json:"key"`
		}
		Next string `json:"next_cursor"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &page); err != nil || len(page.Items) != 1 || page.Next == "" {
		t.Fatalf("first page %s", first.Body)
	}
	second := check("GET", collection+"?limit=1&cursor="+url.QueryEscape(page.Next), "", "", 200)
	var last struct {
		Items []struct {
			Key map[string]string `json:"key"`
		}
		Next *string `json:"next_cursor"`
	}
	if err := json.Unmarshal(second.Body.Bytes(), &last); err != nil || len(last.Items) != 1 || last.Next != nil || last.Items[0].Key["fixture_id"] != secondID {
		t.Fatalf("second page %s", second.Body)
	}
	check("GET", "/v1/tenants/"+otherTenant+"/fixtures?limit=1&cursor="+url.QueryEscape(page.Next), "", "", 400)
	check("GET", collection+"?limit=2&cursor="+url.QueryEscape(page.Next), "", "", 400)
	check("GET", collection+"?unexpected=1", "", "", 400)
	check("GET", path+"?unexpected=1", "", "", 400)
	manifest := check("GET", "/v1/manifest?profile="+provisioning.ManifestProfile, "", "", 200)
	if !strings.Contains(manifest.Body.String(), `"type":"fixture"`) || !strings.Contains(manifest.Body.String(), `"fixture.updated.v1"`) {
		t.Fatal("registered resource absent from manifest")
	}
	facts, err := changes.ReadChanges(ctx, start, 100)
	if err != nil || len(facts.Items) != 3 {
		t.Fatalf("facts=%+v err=%v", facts, err)
	}
	for i, fact := range facts.Items {
		action := "fixture.created.v1"
		if i == 1 {
			action = "fixture.updated.v1"
		}
		if fact.Type != action || fact.RequestID != journalActor.RequestID || fact.Key["tenant_id"] != tenantID {
			t.Fatalf("fact=%+v", fact)
		}
	}
	if facts.Items[1].Version != updated.Header().Get("ETag") {
		t.Fatal("event and representation version drift")
	}
	var count int
	if err := f.owner.QueryRow(`SELECT count(*) FROM tenancy_events WHERE subject_type='fixture' AND actor_uri=$1 AND request_id=$2`, journalActor.URI, journalActor.RequestID).Scan(&count); err != nil || count != 3 {
		t.Fatalf("audit count=%d %v", count, err)
	}
	// Both migrations preserve audit and already published facts.
	tx, err := f.owner.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, direction := range []string{"down", "up"} {
		data, err := migrations.Files.ReadFile("000014_resource_publication." + direction + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, string(data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.QueryRow(`SELECT count(*) FROM change_publication WHERE resource_type='fixture'`).Scan(&count); err != nil || count != 3 {
		t.Fatal("migration discarded facts", err)
	}
}

func TestProductFactsShareHorizonAndEnforceJournalBoundaries(t *testing.T) {
	f := newPlatformStoreFixture(t)
	pool := journalPool(t, f, "go_saas_provisioner")
	ctx := t.Context()
	const tenantID = "90000000-0000-0000-0000-000000000051"
	const otherTenant = "90000000-0000-0000-0000-000000000052"
	for _, id := range []string{tenantID, otherTenant} {
		if _, err := NewTenancyStore(pool).EnsureTenant(ctx, journalActor, domain.Tenant{ID: id, Slug: "fixture-" + id, Name: "Fixture", Status: domain.StatusActive}, nil); err != nil {
			t.Fatal(err)
		}
	}
	store := NewChangeStore(pool)
	before, err := store.CaptureChangePosition(ctx)
	if err != nil {
		t.Fatal(err)
	}
	event := ResourceEvent{TenantID: tenantID, ActorURI: journalActor.URI, RequestID: journalActor.RequestID, ResourceType: "fixture", Action: "fixture.created", SubjectID: "id", Key: map[string]string{"tenant_id": tenantID, "fixture_id": "id"}, UpdatedAt: time.Now()}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id',$1,true)`, tenantID); err != nil {
		t.Fatal(err)
	}
	if err := RecordResourceEvent(ctx, tx, event); err != nil {
		t.Fatal(err)
	}
	if got, err := store.CaptureChangePosition(ctx); err != nil || got != before {
		t.Fatalf("uncommitted fact advanced horizon: %d %v", got, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := store.ReadChanges(ctx, before, 100); err != nil || len(got.Items) != 1 || got.Items[0].ResourceType != "fixture" {
		t.Fatalf("missing committed fact: %+v %v", got, err)
	}
	for _, change := range []func(*ResourceEvent){
		func(e *ResourceEvent) { e.TenantID = otherTenant; e.Key = map[string]string{"tenant_id": otherTenant} },
		func(e *ResourceEvent) { e.Key = map[string]string{"tenant_id": otherTenant} },
		func(e *ResourceEvent) { e.Key = map[string]string{"fixture_id": "id"} },
		func(e *ResourceEvent) { e.ResourceType = "tenant"; e.Action = "tenant.created" },
		func(e *ResourceEvent) { e.Action = "fixture.created.v1" },
		func(e *ResourceEvent) { e.ActorUserID = "00000000-0000-0000-0000-000000000001" },
		func(e *ResourceEvent) { e.RequestID = "" },
		func(e *ResourceEvent) { e.UpdatedAt = time.Time{} },
	} {
		bad := event
		change(&bad)
		if err := withTenant(ctx, pool, tenantID, func(tx pgx.Tx) error { return RecordResourceEvent(ctx, tx, bad) }); err == nil {
			t.Fatalf("invalid fact accepted: %+v", bad)
		}
	}
	// Even direct SQL cannot poison the feed with non-string identifier values.
	for _, key := range []string{`{"tenant_id":null}`, `{"tenant_id":"` + tenantID + `","fixture_id":3}`, `{"tenant_id":"` + tenantID + `","fixture_id":{}}`} {
		if err := withTenant(ctx, pool, tenantID, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO tenancy_events(tenant_id,actor_uri,request_id,action,subject_type,subject_id,resource_key,resource_etag)
 VALUES($1,$2,$3,'fixture.created','fixture','id',$4,'W/"u-1"')`, tenantID, journalActor.URI, journalActor.RequestID, key)
			return err
		}); err == nil {
			t.Fatalf("invalid key accepted: %s", key)
		}
	}
	for _, role := range []string{"go_saas_app", "go_saas_webhook"} {
		restricted := journalPool(t, f, role)
		if err := withTenant(ctx, restricted, tenantID, func(tx pgx.Tx) error { return RecordResourceEvent(ctx, tx, event) }); err == nil {
			t.Fatalf("%s impersonated URI actor", role)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO change_publication(sequence,id,tenant_id,event_type,resource_type,resource_key,etag,request_id,occurred_at)
 VALUES(99999,gen_random_uuid(),$1,'fixture.created.v1','fixture','{}','x',$2,now())`, tenantID, journalActor.RequestID); err == nil {
		t.Fatal("direct publication allowed")
	}
	var count int
	if err := f.owner.QueryRow(`SELECT count(*) FROM tenancy_events WHERE subject_type='fixture'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("failed writes left audit facts: %d %v", count, err)
	}
	// Existing maintenance includes product facts without adding another worker.
	if _, err := f.owner.Exec(`SELECT prune_change_history(now()+interval '-1 microsecond',now()+interval '-1 microsecond')`); err != nil {
		t.Fatal(err)
	}
	if err := f.owner.QueryRow(`SELECT count(*) FROM tenancy_events WHERE subject_type='fixture'`).Scan(&count); err != nil || count != 0 {
		t.Fatal("product audit was not pruned", err)
	}
}
