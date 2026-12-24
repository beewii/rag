package domain

import (
	"errors"
	"fmt"
	"math"
	"regexp"
)

var ErrInvalidProfile = errors.New("invalid indexing profile")

// profileName is the name part of a profile identifier, without its version.
var profileName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,47}$`)

// MaxStorageNumber keeps the index schema name of a tenant and profile,
// idx_<32 digits>_p<number>, within the 63 bytes of a PostgreSQL name.
const MaxStorageNumber = 99999

// Chunking fixes how a profile splits a text into passages.
type Chunking struct {
	// MaxWords and MaxBytes bound one passage, its heading path included.
	MaxWords int
	MaxBytes int
	// OverlapWords is shared by two pieces of one long paragraph.
	OverlapWords int
	// HeadingPathBytes bounds the heading path that starts a passage.
	HeadingPathBytes int
}

// Fusion weights the two rankings of a hybrid search: a passage ranked r by one
// scores its weight divided by 60 + r. Only the ratio of the weights matters.
type Fusion struct {
	FullText float64
	Vector   float64
}

// Profile fixes everything that changes the passages of a document or their
// vectors, and how a hybrid search fuses its rankings, which depends on the
// model. A profile never changes in place: any change is a new version,
// registered by a migration under a new storage number.
type Profile struct {
	Name    string
	Version int
	// Storage numbers the index schema of the profile in every tenant.
	Storage int
	// ExtractionVersion is raised when an extractor change alters its text.
	ExtractionVersion int
	Chunking          Chunking
	Model             EmbeddingModel
	// TextSearchConfig and ChunkWords are the amoxtli options of the index:
	// amoxtli cuts a passage longer than ChunkWords times six bytes.
	TextSearchConfig string
	ChunkWords       int
	Fusion           Fusion
}

// ID names the profile with its version, such as bekko-a25m-384-v1.
func (p Profile) ID() string { return fmt.Sprintf("%s-v%d", p.Name, p.Version) }

// MaxPassageBytes is the longest passage amoxtli stores without cutting it,
// so that the stored text is the embedded text.
func (p Profile) MaxPassageBytes() int { return p.ChunkWords * 6 }

func (p Profile) Validate() error {
	switch {
	case !profileName.MatchString(p.Name):
		return fmt.Errorf("%w: the name must be lower-case letters, digits and hyphens", ErrInvalidProfile)
	case p.Version < 1 || p.Version > 999999:
		return fmt.Errorf("%w: the version must be between 1 and 999999", ErrInvalidProfile)
	case p.Storage < 1 || p.Storage > MaxStorageNumber:
		return fmt.Errorf("%w: the storage number must be between 1 and %d", ErrInvalidProfile, MaxStorageNumber)
	case p.ExtractionVersion < 1:
		return fmt.Errorf("%w: the extraction version must be positive", ErrInvalidProfile)
	case p.Chunking.MaxWords < 1 || p.Chunking.MaxBytes < 1 || p.Chunking.HeadingPathBytes < 1 || p.Chunking.HeadingPathBytes >= p.Chunking.MaxBytes:
		return fmt.Errorf("%w: the chunking bounds must be positive, the heading path under the passage", ErrInvalidProfile)
	case p.Chunking.OverlapWords < 0 || p.Chunking.OverlapWords >= p.Chunking.MaxWords:
		return fmt.Errorf("%w: the overlap must be shorter than a passage", ErrInvalidProfile)
	case p.TextSearchConfig == "":
		return fmt.Errorf("%w: the text search configuration is missing", ErrInvalidProfile)
	case p.ChunkWords < 1 || p.Chunking.MaxBytes > p.MaxPassageBytes():
		return fmt.Errorf("%w: a passage must stay under the cut size of the index", ErrInvalidProfile)
	case !validWeight(p.Fusion.FullText) || !validWeight(p.Fusion.Vector):
		return fmt.Errorf("%w: the fusion weights must be positive and finite", ErrInvalidProfile)
	}
	if err := p.Model.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidProfile, err)
	}
	return nil
}

// validWeight refuses NaN too, which fails every comparison.
func validWeight(weight float64) bool { return weight > 0 && !math.IsInf(weight, 1) }

// profiles holds every profile ever defined, in storage order. A profile is
// added, never edited. Migration 000029 registers the first one and 000047 the
// second, whose model is distilled for French text
// (scripts/indecis/bekko-a25m-fr-v1/README.md); its fusion weights were
// chosen with it.
var profiles = []Profile{{
	Name:              "bekko-a25m-384",
	Version:           1,
	Storage:           1,
	ExtractionVersion: 1,
	Chunking:          Chunking{MaxWords: 300, MaxBytes: 1800, OverlapWords: 40, HeadingPathBytes: 200},
	Model:             EmbeddingModel{Name: "bekko-embedding-v1-a25m", Dimension: 384},
	TextSearchConfig:  "simple",
	ChunkWords:        2000,
	Fusion:            Fusion{FullText: 1, Vector: 1},
}, {
	Name:              "bekko-a25m-fr-384",
	Version:           1,
	Storage:           2,
	ExtractionVersion: 1,
	Chunking:          Chunking{MaxWords: 300, MaxBytes: 1800, OverlapWords: 40, HeadingPathBytes: 200},
	Model:             EmbeddingModel{Name: "bekko-a25m-fr-v1", Dimension: 384},
	TextSearchConfig:  "simple",
	ChunkWords:        2000,
	Fusion:            Fusion{FullText: 0.2, Vector: 0.8},
}}

// Profiles returns every defined profile, in storage order.
func Profiles() []Profile { return append([]Profile(nil), profiles...) }

// LookupProfile returns the profile with that identifier.
func LookupProfile(id string) (Profile, bool) {
	for _, profile := range profiles {
		if profile.ID() == id {
			return profile, true
		}
	}
	return Profile{}, false
}
