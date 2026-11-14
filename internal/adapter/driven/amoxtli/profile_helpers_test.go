package amoxtli

import (
	"hash/fnv"

	"github.com/beewii/rag/internal/core/indexing/domain"
)

// testProfile is the first defined profile, which migration 000029
// registers.
var testProfile, _ = domain.LookupProfile("bekko-a25m-384-v1")

// vectored gives every passage of document a vector of the dimension of
// testProfile, derived from its text, so that one text has one vector.
func vectored(document domain.Document) domain.Document {
	return vectoredFor(testProfile, document)
}

func vectoredFor(profile domain.Profile, document domain.Document) domain.Document {
	passages := make([]domain.Passage, len(document.Passages))
	for i, passage := range document.Passages {
		passage.Vector = textVector(passage.Text, profile.Model.Dimension)
		passages[i] = passage
	}
	document.Passages = passages
	return document
}

func textVector(text string, dimension int) []float32 {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(text))
	seed := hash.Sum64() | 1
	vector := make([]float32, dimension)
	for i := range vector {
		seed ^= seed << 13
		seed ^= seed >> 7
		seed ^= seed << 17
		vector[i] = float32(seed%2000)/1000 - 1
	}
	return vector
}
