package synchronization

import (
	"fmt"
	"testing"
	"time"

	"github.com/beewii/rag/internal/core/sources/catalog"
	"github.com/beewii/rag/internal/core/sources/domain"
)

func TestDecideAppliesTheIndicatorsOfEachConnector(t *testing.T) {
	// The SMB connector reports its last write time and size as the version.
	smbVersion := func(at time.Time, size int64) string { return fmt.Sprintf("%s %d", at.Format(time.RFC3339Nano), size) }
	written := time.Date(2026, 5, 1, 8, 0, 0, 0, time.UTC)
	base := func(version string, size int64) catalog.Entry {
		return catalog.Entry{ProviderID: "reports/a.pdf", Name: "a.pdf", Path: "reports/a.pdf", Size: size, Version: version}
	}
	stored := func(entry catalog.Entry, state catalog.ContentState) *catalog.Entry {
		entry.State = state
		return &entry
	}
	none := domain.Capabilities{}
	cases := []struct {
		name         string
		item         catalog.Entry
		stored       *catalog.Entry
		capabilities domain.Capabilities
		want         catalog.ContentState
		changed      bool
	}{
		{"unknown item", base(`"etag-1"`, 3), nil, none, catalog.ContentNew, false},
		{"S3 entity tag changed", base(`"etag-2"`, 3), stored(base(`"etag-1"`, 3), catalog.ContentUnchanged), none, catalog.ContentChanged, true},
		{"S3 version identifier changed", base("v2", 3), stored(base("v1", 3), catalog.ContentUnchanged), none, catalog.ContentChanged, true},
		{"S3 size changed alone", base(`"etag-1"`, 4), stored(base(`"etag-1"`, 3), catalog.ContentUnchanged), none, catalog.ContentChanged, true},
		{"S3 identical", base(`"etag-1"`, 3), stored(base(`"etag-1"`, 3), catalog.ContentUnchanged), none, catalog.ContentUnchanged, false},
		{"SMB write time changed", base(smbVersion(written.Add(time.Second), 3), 3), stored(base(smbVersion(written, 3), 3), catalog.ContentUnchanged), none, catalog.ContentChanged, true},
		{"SMB size changed", base(smbVersion(written, 4), 4), stored(base(smbVersion(written, 3), 3), catalog.ContentUnchanged), none, catalog.ContentChanged, true},
		{"SMB identical", base(smbVersion(written, 3), 3), stored(base(smbVersion(written, 3), 3), catalog.ContentUnchanged), none, catalog.ContentUnchanged, false},
		{"a pending new entry stays new when it changes", base("v2", 3), stored(base("v1", 3), catalog.ContentNew), none, catalog.ContentNew, true},
		{"a failed entry that changes is changed", base("v2", 3), stored(base("v1", 3), catalog.ContentFailed), none, catalog.ContentChanged, true},
	}
	for _, state := range catalog.ContentStates() {
		cases = append(cases, struct {
			name         string
			item         catalog.Entry
			stored       *catalog.Entry
			capabilities domain.Capabilities
			want         catalog.ContentState
			changed      bool
		}{"identical keeps " + string(state), base("v1", 3), stored(base("v1", 3), state), none, state, false})
	}
	renamed := base("v1", 3)
	renamed.Name, renamed.Path = "b.pdf", "archive/b.pdf"
	cases = append(cases, struct {
		name         string
		item         catalog.Entry
		stored       *catalog.Entry
		capabilities domain.Capabilities
		want         catalog.ContentState
		changed      bool
	}{"a rename alone keeps the state", renamed, stored(base("v1", 3), catalog.ContentUnchanged), none, catalog.ContentUnchanged, false})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state, changed := Decide(tc.item, tc.stored, tc.capabilities)
			if state != tc.want || changed != tc.changed {
				t.Fatalf("Decide = %q, %t, want %q, %t", state, changed, tc.want, tc.changed)
			}
		})
	}
}

func TestDecideUsesAFingerprintOnlyWhereItIsDeclared(t *testing.T) {
	item := catalog.Entry{Version: "v1", Size: 3, Fingerprint: "sha256:b"}
	stored := &catalog.Entry{Version: "v1", Size: 3, Fingerprint: "sha256:a", State: catalog.ContentUnchanged}
	if state, changed := Decide(item, stored, domain.Capabilities{}); state != catalog.ContentUnchanged || changed {
		t.Fatalf("undeclared fingerprint: %q, %t", state, changed)
	}
	if state, changed := Decide(item, stored, domain.Capabilities{ContentFingerprint: true}); state != catalog.ContentChanged || !changed {
		t.Fatalf("declared fingerprint: %q, %t", state, changed)
	}
	// Equal fingerprints say that the content is the same, whatever the
	// version.
	same := catalog.Entry{Version: "v2", Size: 4, Fingerprint: "sha256:a"}
	if state, changed := Decide(same, stored, domain.Capabilities{ContentFingerprint: true}); state != catalog.ContentUnchanged || changed {
		t.Fatalf("equal fingerprints, new version: %q, %t", state, changed)
	}
	// An item reported without a fingerprint falls back to the indicators.
	item.Fingerprint = ""
	if state, changed := Decide(item, stored, domain.Capabilities{ContentFingerprint: true}); state != catalog.ContentUnchanged || changed {
		t.Fatalf("missing fingerprint: %q, %t", state, changed)
	}
}
