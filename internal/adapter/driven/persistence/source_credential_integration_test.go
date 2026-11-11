//go:build integration

package persistence

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	"github.com/jackc/pgx/v5"

	"github.com/beewii/rag/internal/core/sources/credential"
	sources "github.com/beewii/rag/internal/core/sources/domain"
)

const credentialCanary = "canary-wJalrXUtnFEMI-K7MDENG"

func testKeyring(t *testing.T, current string, ids ...string) *credential.Keyring {
	t.Helper()
	keys := map[string][]byte{}
	for _, id := range append(ids, current) {
		keys[id] = bytes.Repeat([]byte(id[:1]), 32)
	}
	keyring, err := credential.NewKeyring(current, keys)
	if err != nil {
		t.Fatal(err)
	}
	return keyring
}

func canaryCredential() sources.Credential {
	return sources.Credential{Provider: sources.ProviderS3, S3: &sources.S3Credential{AccessKeyID: "AKIAEXAMPLE", SecretAccessKey: credentialCanary}}
}

// withCredential declares a source in scope and stores a credential sealed by
// keyring for it.
func (f *sourceFixture) withCredential(t *testing.T, scope sources.Scope, actor sources.Actor, name string, keyring *credential.Keyring) sources.Source {
	t.Helper()
	ctx := t.Context()
	created, err := f.store.Create(ctx, scope, actor, s3Draft(name))
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := keyring.Seal(scope, created.ID, canaryCredential())
	if err != nil {
		t.Fatal(err)
	}
	updated, err := f.store.ReplaceCredential(ctx, scope, actor, created.ID, created.UpdatedAt, sealed)
	if err != nil {
		t.Fatal(err)
	}
	return updated
}

// credentialKeys returns the key identifier of each credential of a tenant,
// by source.
func (f *sourceFixture) credentialKeys(t *testing.T, tenant string) map[string]string {
	t.Helper()
	keys := map[string]string{}
	asTenant(t, f.owner, tenant, func(tx pgx.Tx) error {
		rows, err := tx.Query(context.Background(), `SELECT source_id::text, key_id FROM source_credentials WHERE tenant_id=$1`, tenant)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var source, key string
			if err := rows.Scan(&source, &key); err != nil {
				return err
			}
			keys[source] = key
		}
		return rows.Err()
	})
	return keys
}

func TestSourceCredentialIsStoredSealed(t *testing.T) {
	eachSourceCluster(t, func(t *testing.T, f *sourceFixture) {
		ctx := t.Context()
		keyring := testKeyring(t, "k1")
		created, err := f.store.Create(ctx, f.a1, f.actorA, s3Draft("Archives"))
		if err != nil {
			t.Fatal(err)
		}
		if err := f.store.RecordTest(ctx, f.a1, created.ID, created.UpdatedAt, sources.TestResult{Outcome: sources.TestCredentialRefused, TestedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		sealed, err := keyring.Seal(f.a1, created.ID, canaryCredential())
		if err != nil {
			t.Fatal(err)
		}
		updated, err := f.store.ReplaceCredential(ctx, f.a1, f.actorA, created.ID, created.UpdatedAt, sealed)
		if err != nil {
			t.Fatal(err)
		}
		if updated.CredentialSetAt == nil || !updated.UpdatedAt.After(created.UpdatedAt) || updated.LastTest != nil {
			t.Fatalf("after a credential = %+v, want a credential date, a new version and no test result", updated)
		}
		if read, err := f.store.Get(ctx, f.a1, created.ID); err != nil || read.CredentialSetAt == nil {
			t.Fatalf("read = %+v, %v", read, err)
		}
		if f.facts(t, sourceTenantA, created.ID, sources.EventCredentialReplaced) != 1 {
			t.Fatal("no credential fact")
		}
		// A test started with the previous credential cannot record.
		if err := f.store.RecordTest(ctx, f.a1, created.ID, created.UpdatedAt, sources.TestResult{Outcome: sources.TestSucceeded, TestedAt: time.Now()}); !errors.Is(err, sources.ErrConflict) {
			t.Fatalf("test of the previous credential = %v", err)
		}
		if _, err := f.store.ReplaceCredential(ctx, f.a1, f.actorA, created.ID, created.UpdatedAt, sealed); !errors.Is(err, sources.ErrConflict) {
			t.Fatalf("credential on a stale version = %v", err)
		}

		loaded, err := f.store.LoadCredential(ctx, f.a1, created.ID)
		if err != nil {
			t.Fatal(err)
		}
		if opened, err := keyring.Open(f.a1, created.ID, loaded); err != nil || opened.S3.SecretAccessKey != credentialCanary {
			t.Fatalf("loaded credential does not open: %v", err)
		}

		// The raw column holds ciphertext only.
		var raw []byte
		asTenant(t, f.owner, sourceTenantA, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT nonce || ciphertext FROM source_credentials WHERE source_id=$1`, created.ID).Scan(&raw)
		})
		if bytes.Contains(raw, []byte(credentialCanary)) || bytes.Contains(raw, []byte("AKIAEXAMPLE")) {
			t.Fatal("the stored record carries the credential in clear")
		}

		// Another organization or tenant reaches nothing.
		for name, scope := range map[string]sources.Scope{"sibling organization": f.a2, "other tenant": f.b1} {
			if _, err := f.store.LoadCredential(ctx, scope, created.ID); !errors.Is(err, sources.ErrCredentialMissing) {
				t.Fatalf("%s loads the credential: %v", name, err)
			}
			if _, err := f.store.ReplaceCredential(ctx, scope, f.actorA, created.ID, updated.UpdatedAt, sealed); !errors.Is(err, sources.ErrNotFound) {
				t.Fatalf("%s replaces the credential: %v", name, err)
			}
		}
		var visible int
		if err := f.app.QueryRow(ctx, `SELECT count(*) FROM source_credentials`).Scan(&visible); err != nil || visible != 0 {
			t.Fatalf("unscoped read sees %d credentials: %v", visible, err)
		}
		if err := f.provision.QueryRow(ctx, `SELECT count(*) FROM source_credentials`).Scan(&visible); err == nil {
			t.Fatal("the provisioning role reads credentials")
		}

		// Facts, publication and versions carry neither the credential nor
		// its record.
		forms := []string{credentialCanary, base64.StdEncoding.EncodeToString([]byte(credentialCanary)), hex.EncodeToString([]byte(credentialCanary)), hex.EncodeToString(loaded.Ciphertext[:8])}
		var leaked int
		asTenant(t, f.owner, sourceTenantA, func(tx pgx.Tx) error {
			for _, form := range forms {
				var count int
				if err := tx.QueryRow(ctx, `
					SELECT (SELECT count(*) FROM tenancy_events e WHERE e::text LIKE '%' || $1 || '%')
					     + (SELECT count(*) FROM change_publication p WHERE p::text LIKE '%' || $1 || '%')
					     + (SELECT count(*) FROM sources s WHERE s::text LIKE '%' || $1 || '%')`, form).Scan(&count); err != nil {
					return err
				}
				leaked += count
			}
			return nil
		})
		if leaked != 0 {
			t.Fatalf("%d rows carry the credential or its record", leaked)
		}

		// The credential goes with its source.
		if err := f.store.Delete(ctx, f.a1, f.actorA, created.ID); err != nil {
			t.Fatal(err)
		}
		if keys := f.credentialKeys(t, sourceTenantA); len(keys) != 0 {
			t.Fatalf("a removed source left credentials %v", keys)
		}
	})
}

func TestSourceCredentialOfADeletedOwnerIsNeverUsed(t *testing.T) {
	eachSourceCluster(t, func(t *testing.T, f *sourceFixture) {
		ctx := t.Context()
		keyring := testKeyring(t, "k1")
		item := f.withCredential(t, f.a1, f.actorA, "Archives", keyring)
		if _, err := NewLifecycleStore(f.provision).ScheduleDeletion(ctx, journalActor, "organization", sourceTenantA, sourceOrgA1, nil, time.Hour); err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.LoadCredential(ctx, f.a1, item.ID); !errors.Is(err, sources.ErrOwnerDeleted) {
			t.Fatalf("load for a deleted owner = %v", err)
		}
		sealed, err := keyring.Seal(f.a1, item.ID, canaryCredential())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.ReplaceCredential(ctx, f.a1, f.actorA, item.ID, item.UpdatedAt, sealed); !errors.Is(err, sources.ErrOwnerDeleted) {
			t.Fatalf("replace for a deleted owner = %v", err)
		}
		// A direct write of the data plane role is refused by the trigger.
		tx, err := f.app.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, sourceTenantA); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM source_credentials WHERE source_id=$1`, item.ID); !pgCode(err, "P7501") {
			t.Fatalf("direct delete in a deleted organization: %v", err)
		}
	})
}

func TestSourcePurgeLeavesNoCredential(t *testing.T) {
	eachSourceCluster(t, func(t *testing.T, f *sourceFixture) {
		keyring := testKeyring(t, "k1")
		f.withCredential(t, f.a1, f.actorA, "Archives", keyring)
		kept := f.withCredential(t, f.a2, f.actorA, "Archives", keyring)
		other := f.withCredential(t, f.b1, f.actorB, "Archives", keyring)
		if err := f.purgeDue(t, "organization", sourceTenantA, sourceOrgA1); err != nil {
			t.Fatal(err)
		}
		if keys := f.credentialKeys(t, sourceTenantA); len(keys) != 1 || keys[kept.ID] == "" {
			t.Fatalf("after the organization purge, tenant A keeps %v, want the sibling's credential only", keys)
		}
		if err := f.purgeDue(t, "tenant", sourceTenantA, sourceTenantA); err != nil {
			t.Fatal(err)
		}
		if keys := f.credentialKeys(t, sourceTenantA); len(keys) != 0 {
			t.Fatalf("a purged tenant keeps credentials %v", keys)
		}
		if keys := f.credentialKeys(t, sourceTenantB); len(keys) != 1 || keys[other.ID] == "" {
			t.Fatalf("the other tenant lost its credential: %v", keys)
		}
	})
}

func TestSourceCredentialRotationResumes(t *testing.T) {
	eachSourceCluster(t, func(t *testing.T, f *sourceFixture) {
		ctx := t.Context()
		old, current := testKeyring(t, "old"), testKeyring(t, "new", "old")
		items := map[string]sources.Scope{}
		for _, item := range []struct {
			scope sources.Scope
			actor sources.Actor
			name  string
		}{{f.a1, f.actorA, "One"}, {f.a1, f.actorA, "Two"}, {f.a2, f.actorA, "Three"}, {f.b1, f.actorB, "Four"}} {
			items[f.withCredential(t, item.scope, item.actor, item.name, old).ID] = item.scope
		}
		already := f.withCredential(t, f.b1, f.actorB, "Already", current)
		items[already.ID] = f.b1
		// A deleted owner keeps its credential until the purge; it is
		// rotated too, since rotation never dials.
		if _, err := NewLifecycleStore(f.provision).ScheduleDeletion(ctx, journalActor, "organization", sourceTenantA, sourceOrgA2, nil, time.Hour); err != nil {
			t.Fatal(err)
		}
		versions := map[string]time.Time{}
		for id, scope := range items {
			item, err := f.store.Get(ctx, scope, id)
			if err != nil {
				t.Fatal(err)
			}
			versions[id] = item.UpdatedAt
		}
		var facts int
		count := func() int {
			var n int
			for _, tenant := range []string{sourceTenantA, sourceTenantB} {
				asTenant(t, f.owner, tenant, func(tx pgx.Tx) error {
					var c int
					err := tx.QueryRow(ctx, `SELECT count(*) FROM tenancy_events WHERE tenant_id=$1`, tenant).Scan(&c)
					n += c
					return err
				})
			}
			return n
		}
		facts = count()

		// The first run stops after one credential, as an interrupted run.
		interrupted, cancel := context.WithCancel(ctx)
		calls := 0
		stopping := func(scope sources.Scope, source string, sealed credential.Sealed) (credential.Sealed, error) {
			calls++
			if calls == 2 {
				cancel()
			}
			return current.Reseal(scope, source, sealed)
		}
		summary, err := NewSourceCredentialRotation(f.owner).Rotate(interrupted, "new", stopping)
		if err == nil || summary.Rotated != 1 {
			t.Fatalf("interrupted rotation = %+v, %v, want one committed credential and an error", summary, err)
		}

		// A restart builds everything again and finishes the rotation.
		summary, err = NewSourceCredentialRotation(f.owner).Rotate(ctx, "new", testKeyring(t, "new", "old").Reseal)
		if err != nil || summary.Rotated != 3 || summary.Remaining != 0 {
			t.Fatalf("resumed rotation = %+v, %v", summary, err)
		}
		if again, err := NewSourceCredentialRotation(f.owner).Rotate(ctx, "new", current.Reseal); err != nil || again.Rotated != 0 {
			t.Fatalf("a rotation with nothing left = %+v, %v", again, err)
		}

		// The current key alone opens every credential; versions and facts
		// did not move.
		alone := testKeyring(t, "new")
		for _, tenant := range []string{sourceTenantA, sourceTenantB} {
			for source, key := range f.credentialKeys(t, tenant) {
				if key != "new" {
					t.Fatalf("source %s is still under key %s", source, key)
				}
				scope := items[source]
				var sealed credential.Sealed
				asTenant(t, f.owner, tenant, func(tx pgx.Tx) error {
					return tx.QueryRow(ctx, `SELECT format_version, key_id, nonce, ciphertext FROM source_credentials WHERE source_id=$1`, source).Scan(&sealed.Version, &sealed.KeyID, &sealed.Nonce, &sealed.Ciphertext)
				})
				if opened, err := alone.Open(scope, source, sealed); err != nil || opened.S3.SecretAccessKey != credentialCanary {
					t.Fatalf("source %s does not open under the current key: %v", source, err)
				}
				item, err := f.store.Get(ctx, scope, source)
				if err != nil || !item.UpdatedAt.Equal(versions[source]) {
					t.Fatalf("rotation changed the version of source %s: %v", source, err)
				}
			}
		}
		if count() != facts {
			t.Fatal("rotation recorded facts")
		}
	})
}

func TestSourceCredentialRotationStopsOnAnUnreadableRecord(t *testing.T) {
	eachSourceCluster(t, func(t *testing.T, f *sourceFixture) {
		ctx := t.Context()
		item := f.withCredential(t, f.a1, f.actorA, "Archives", testKeyring(t, "old"))
		asTenant(t, f.owner, sourceTenantA, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE source_credentials SET ciphertext = set_byte(ciphertext, 0, get_byte(ciphertext, 0) # 1) WHERE source_id=$1`, item.ID)
			return err
		})
		current := testKeyring(t, "new", "old")
		_, err := NewSourceCredentialRotation(f.owner).Rotate(ctx, "new", current.Reseal)
		if !errors.Is(err, sources.ErrCredentialUnreadable) || !strings.Contains(err.Error(), item.ID) {
			t.Fatalf("rotation over a tampered record = %v, want ErrCredentialUnreadable naming the source", err)
		}
		if keys := f.credentialKeys(t, sourceTenantA); keys[item.ID] != "old" {
			t.Fatalf("the tampered record moved: %v", keys)
		}
	})
}

func TestSourceCredentialMigrationRollback(t *testing.T) {
	for _, variable := range indexClusterVariables {
		t.Run(variable, func(t *testing.T) {
			databaseURL := os.Getenv(variable)
			if databaseURL == "" {
				t.Skip(variable + " is not set")
			}
			ctx := context.Background()
			engine, owner, err := newMigrationEngine(ctx, databaseURL)
			if err != nil {
				t.Fatal(err)
			}
			if err := engine.Down(); err != nil && !errors.Is(err, migrate.ErrNoChange) && !errors.Is(err, migrate.ErrNilVersion) {
				t.Fatalf("clear database: %v", err)
			}
			t.Cleanup(func() {
				_, _ = owner.Exec(`UPDATE schema_migrations SET version=24, dirty=false WHERE dirty AND version=23`)
				for _, table := range []string{"source_credentials", "sources"} {
					_, _ = owner.Exec(`ALTER TABLE ` + table + ` NO FORCE ROW LEVEL SECURITY`)
					_, _ = owner.Exec(`DELETE FROM ` + table)
				}
				dropIndexSchemas(owner)
				cleanupTenantData(owner)
				if err := engine.Down(); err != nil && !errors.Is(err, migrate.ErrNoChange) && !errors.Is(err, migrate.ErrNilVersion) {
					t.Errorf("cleanup migrations: %v", err)
				}
				_, _ = engine.Close()
				_ = owner.Close()
			})
			if err := engine.Steps(24); err != nil {
				t.Fatalf("migrate to 24: %v", err)
			}
			const tenant, organization, source = "95000000-0000-4000-8000-000000000001", "95000000-0000-4000-8000-000000000002", "95000000-0000-4000-8000-000000000003"
			for _, statement := range []string{
				`INSERT INTO tenants (id, slug, name) VALUES ('` + tenant + `', 'credentials', 'Credentials')`,
				`SELECT set_config('app.tenant_id', '` + tenant + `', false)`,
				`INSERT INTO organizations (id, tenant_id, slug, name) VALUES ('` + organization + `', '` + tenant + `', 'main', 'Main')`,
				`INSERT INTO sources (id, tenant_id, organization_id, provider, name, location) VALUES ('` + source + `', '` + tenant + `', '` + organization + `', 's3', 'Kept', '{}')`,
				`INSERT INTO source_credentials (tenant_id, organization_id, source_id, format_version, key_id, nonce, ciphertext)
					VALUES ('` + tenant + `', '` + organization + `', '` + source + `', 1, 'k1', '\x000000000000000000000000', '\x0102030405060708090a0b0c0d0e0f1011')`,
				`SELECT set_config('app.tenant_id', '', false)`,
			} {
				if _, err := owner.Exec(statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			if err := engine.Steps(-1); err == nil || !strings.Contains(err.Error(), "source credentials exist; migration 000024 cannot be rolled back") {
				t.Fatalf("rollback over a credential = %v", err)
			}
			if _, err := owner.Exec(`UPDATE schema_migrations SET version=24, dirty=false WHERE dirty AND version=23`); err != nil {
				t.Fatal(err)
			}
			if _, err := owner.Exec(`ALTER TABLE source_credentials NO FORCE ROW LEVEL SECURITY`); err != nil {
				t.Fatal(err)
			}
			if _, err := owner.Exec(`DELETE FROM source_credentials`); err != nil {
				t.Fatal(err)
			}
			if err := engine.Steps(-1); err != nil {
				t.Fatalf("roll back 000024: %v", err)
			}
			var table bool
			if err := owner.QueryRow(`SELECT to_regclass('public.source_credentials') IS NOT NULL`).Scan(&table); err != nil || table {
				t.Fatalf("credential table after rollback=%t %v", table, err)
			}
			if err := engine.Steps(1); err != nil {
				t.Fatalf("migrate to 24 again: %v", err)
			}
		})
	}
}
