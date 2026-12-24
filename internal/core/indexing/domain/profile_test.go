package domain

import (
	"errors"
	"math"
	"strings"
	"testing"
)

func TestDefinedProfiles(t *testing.T) {
	seen := map[int]bool{}
	for _, profile := range Profiles() {
		if err := profile.Validate(); err != nil {
			t.Fatalf("%s: %v", profile.ID(), err)
		}
		if seen[profile.Storage] {
			t.Fatalf("%s repeats storage number %d", profile.ID(), profile.Storage)
		}
		seen[profile.Storage] = true
	}
	first, ok := LookupProfile("bekko-a25m-384-v1")
	if !ok || first.Storage != 1 || first.Model.Name != "bekko-embedding-v1-a25m" || first.Model.Dimension != 384 || first.MaxPassageBytes() != 12000 {
		t.Fatalf("first profile = %+v, %t", first, ok)
	}
	if first.Fusion != (Fusion{FullText: 1, Vector: 1}) {
		t.Fatalf("the fusion of the first profile changed: %+v", first.Fusion)
	}
	french, ok := LookupProfile("bekko-a25m-fr-384-v1")
	if !ok || french.Storage != 2 || french.Model.Name != "bekko-a25m-fr-v1" || french.Model.Dimension != 384 || french.Fusion != (Fusion{FullText: 0.2, Vector: 0.8}) {
		t.Fatalf("French profile = %+v, %t", french, ok)
	}
	if _, ok := LookupProfile("bekko-a25m-384-v2"); ok {
		t.Fatal("an undefined version was found")
	}
	list := Profiles()
	list[0].Model.Dimension = 1
	if again, _ := LookupProfile("bekko-a25m-384-v1"); again.Model.Dimension != 384 {
		t.Fatal("a caller changed a defined profile")
	}
}

func TestProfileValidate(t *testing.T) {
	first, _ := LookupProfile("bekko-a25m-384-v1")
	for name, change := range map[string]func(*Profile){
		"upper-case name":            func(p *Profile) { p.Name = "Bekko" },
		"name with a version suffix": func(p *Profile) { p.Name = "" },
		"zero version":               func(p *Profile) { p.Version = 0 },
		"zero storage":               func(p *Profile) { p.Storage = 0 },
		"storage too large":          func(p *Profile) { p.Storage = MaxStorageNumber + 1 },
		"zero extraction version":    func(p *Profile) { p.ExtractionVersion = 0 },
		"zero passage words":         func(p *Profile) { p.Chunking.MaxWords = 0 },
		"overlap of a passage":       func(p *Profile) { p.Chunking.OverlapWords = p.Chunking.MaxWords },
		"heading path of a passage":  func(p *Profile) { p.Chunking.HeadingPathBytes = p.Chunking.MaxBytes },
		"passage over the cut size":  func(p *Profile) { p.ChunkWords = 100 },
		"no text configuration":      func(p *Profile) { p.TextSearchConfig = "" },
		"invalid model":              func(p *Profile) { p.Model.Dimension = 0 },
		"no fusion weights":          func(p *Profile) { p.Fusion = Fusion{} },
		"zero full-text weight":      func(p *Profile) { p.Fusion.FullText = 0 },
		"negative vector weight":     func(p *Profile) { p.Fusion.Vector = -1 },
		"NaN weight":                 func(p *Profile) { p.Fusion.Vector = math.NaN() },
		"infinite weight":            func(p *Profile) { p.Fusion.FullText = math.Inf(1) },
	} {
		t.Run(name, func(t *testing.T) {
			profile := first
			change(&profile)
			if err := profile.Validate(); !errors.Is(err, ErrInvalidProfile) {
				t.Fatalf("Validate() = %v, want ErrInvalidProfile", err)
			}
		})
	}
}

func TestDocumentValidateFor(t *testing.T) {
	profile, _ := LookupProfile("bekko-a25m-384-v1")
	vector := func(size int) []float32 {
		values := make([]float32, size)
		for i := range values {
			values[i] = 0.5
		}
		return values
	}
	valid := func() Document {
		return Document{ID: "doc", Passages: []Passage{{ID: "1-p1", Text: "first", Vector: vector(384)}, {ID: "2-p1", Text: "second", Vector: vector(384)}}}
	}
	if err := valid().ValidateFor(profile); err != nil {
		t.Fatal(err)
	}
	nan := vector(384)
	nan[3] = float32(math.NaN())
	inf := vector(384)
	inf[0] = float32(math.Inf(1))
	other := vector(384)
	other[0] = 0.25
	for name, change := range map[string]func(*Document){
		"no vector":             func(d *Document) { d.Passages[0].Vector = nil },
		"shorter vector":        func(d *Document) { d.Passages[0].Vector = vector(100) },
		"longer vector":         func(d *Document) { d.Passages[1].Vector = vector(512) },
		"NaN":                   func(d *Document) { d.Passages[0].Vector = nan },
		"infinity":              func(d *Document) { d.Passages[0].Vector = inf },
		"over the cut size":     func(d *Document) { d.Passages[0].Text = strings.Repeat("x", profile.MaxPassageBytes()+1) },
		"one text, two vectors": func(d *Document) { d.Passages[1].Text, d.Passages[1].Vector = " first ", other },
		"invalid passage id":    func(d *Document) { d.Passages[0].ID = "a/b" },
	} {
		t.Run(name, func(t *testing.T) {
			document := valid()
			change(&document)
			err := document.ValidateFor(profile)
			if !errors.Is(err, ErrInvalidDocument) {
				t.Fatalf("ValidateFor() = %v, want ErrInvalidDocument", err)
			}
			if strings.Contains(err.Error(), "0.5") || strings.Contains(err.Error(), "first") {
				t.Fatalf("error quotes a value or a text: %v", err)
			}
		})
	}
	// One text twice with one vector is accepted.
	same := valid()
	same.Passages[1].Text, same.Passages[1].Vector = "first", vector(384)
	if err := same.ValidateFor(profile); err != nil {
		t.Fatal(err)
	}
}
