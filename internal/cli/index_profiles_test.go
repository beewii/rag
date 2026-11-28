package cli

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/beewii/rag/internal/adapter/driven/persistence"
	"github.com/beewii/rag/internal/config"
	indexing "github.com/beewii/rag/internal/core/indexing/domain"
	"github.com/beewii/rag/internal/core/sources/domain"
)

const firstProfile = "bekko-a25m-384-v1"

func TestResolveIndexProfiles(t *testing.T) {
	registered := []persistence.IndexProfile{{ID: firstProfile, Storage: 1, Dimension: 384}}
	target, active, err := resolveIndexProfiles(registered, firstProfile)
	if err != nil || target.ID() != firstProfile || len(active) != 1 || active[0].ID() != firstProfile {
		t.Fatalf("resolve = %v, %v, %v", target.ID(), active, err)
	}
	for _, tc := range []struct {
		name       string
		registered []persistence.IndexProfile
		target     string
		want       string
	}{
		{"unknown target", registered, "bekko-a25m-384-v9", "is not registered"},
		{"retired target", []persistence.IndexProfile{{ID: firstProfile, Storage: 1, Dimension: 384, Retired: true}}, firstProfile, "is retired"},
		{"registration this binary does not define", append(registered, persistence.IndexProfile{ID: "later-v1", Storage: 2, Dimension: 768}), firstProfile, "not defined by this binary"},
		{"registration of another storage", []persistence.IndexProfile{{ID: firstProfile, Storage: 2, Dimension: 384}}, firstProfile, "registered with storage 2"},
		{"registration of another dimension", []persistence.IndexProfile{{ID: firstProfile, Storage: 1, Dimension: 768}}, firstProfile, "dimension 768"},
		{"nothing registered", nil, firstProfile, "is not registered"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := resolveIndexProfiles(tc.registered, tc.target); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("resolve = %v, want %q", err, tc.want)
			}
		})
	}
	// A retired profile the code no longer needs is skipped.
	withRetired := append([]persistence.IndexProfile{{ID: "gone-v1", Storage: 7, Dimension: 8, Retired: true}}, registered...)
	if _, active, err := resolveIndexProfiles(withRetired, firstProfile); err != nil || len(active) != 1 {
		t.Fatalf("resolve with a retired profile = %v, %v", active, err)
	}
}

type recordingIndex struct {
	deleted []string
	failOn  string
}

func (r *recordingIndex) Delete(_ context.Context, _ indexing.Scope, profile indexing.Profile, documentID string) error {
	if profile.ID() == r.failOn {
		return errors.New("index unavailable")
	}
	r.deleted = append(r.deleted, profile.ID()+"/"+documentID)
	return nil
}

func TestIndexCleanerDeletesUnderEveryProfile(t *testing.T) {
	first, _ := indexing.LookupProfile(firstProfile)
	second := first
	second.Name, second.Storage = "second", 2
	scope, err := domain.NewScope("0b9f6d1e-5a52-4d0a-9d3e-6f1f0a3c2b10", "7c1d2e3f-4a5b-4c6d-8e7f-901a2b3c4d5e")
	if err != nil {
		t.Fatal(err)
	}
	index := &recordingIndex{}
	cleaner := indexCleaner{index: index, profiles: []indexing.Profile{first, second}}
	if err := cleaner.Delete(context.Background(), scope, "entry"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(index.deleted, ",") != firstProfile+"/entry,second-v1/entry" {
		t.Fatalf("deleted %v, want the entry under both profiles", index.deleted)
	}
	failing := &recordingIndex{failOn: "second-v1"}
	if err := (indexCleaner{index: failing, profiles: []indexing.Profile{first, second}}).Delete(context.Background(), scope, "entry"); err == nil || !strings.Contains(err.Error(), "second-v1") {
		t.Fatalf("a failure under one profile = %v, want it returned for a retry", err)
	}
}

func TestRetireProfileCommand(t *testing.T) {
	run := func(id string) (string, []string, error) {
		var output strings.Builder
		var retired []string
		command := New(Options{
			Out:        &output,
			LoadConfig: func() (config.Config, error) { return config.Config{IndexProfile: firstProfile}, nil },
			RetireProfile: func(_ context.Context, _ config.Config, profile string) (int, error) {
				retired = append(retired, profile)
				return 3, nil
			},
		})
		command.SetArgs([]string{"index", "retire-profile", id})
		err := command.Execute()
		return output.String(), retired, err
	}
	out, retired, err := run("older-v1")
	if err != nil || out != "Retired index profile older-v1; dropped 3 index schemas.\n" || len(retired) != 1 {
		t.Fatalf("output = %q, retired %v, %v", out, retired, err)
	}
	if _, retired, err := run(firstProfile); err == nil || len(retired) != 0 {
		t.Fatalf("the target of RAG_INDEX_PROFILE was retired: %v, %v", retired, err)
	}
}
