package amoxtli

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/beewii/rag/internal/core/indexing/domain"
)

func TestVectorClientServesTheVectorsOfItsWrite(t *testing.T) {
	document := vectored(domain.Document{ID: "doc", Passages: []domain.Passage{
		{ID: "1-p1", Text: "  An amber anchor.\n"},
		{ID: "2-p1", Text: "A bronze bell."},
	}})
	ctx := withVectors(context.Background(), document)
	// amoxtli asks for the texts trimmed of their outer spaces.
	found, err := vectorClient{}.Embeddings(ctx, []string{"A bronze bell.", "An amber anchor."})
	if err != nil {
		t.Fatal(err)
	}
	vectors := found.Embeddings()
	for i, passage := range []domain.Passage{document.Passages[1], document.Passages[0]} {
		want := make([]float64, len(passage.Vector))
		for j, value := range passage.Vector {
			want[j] = float64(value)
		}
		if !slices.Equal(vectors[i], want) {
			t.Fatalf("vector %d is not the vector of its text", i)
		}
	}

	if _, err := (vectorClient{}).Embeddings(ctx, []string{"A secret passage."}); !errors.Is(err, errUnboundText) || strings.Contains(err.Error(), "secret") {
		t.Fatalf("an unbound text = %v, want errUnboundText without the text", err)
	}
	if _, err := (vectorClient{}).Embeddings(context.Background(), []string{"A bronze bell."}); !errors.Is(err, errNoVectors) {
		t.Fatalf("a write without vectors = %v, want errNoVectors", err)
	}
	// Two writes in flight keep their own vectors.
	other := withVectors(context.Background(), vectored(domain.Document{ID: "doc", Passages: []domain.Passage{{ID: "1-p1", Text: "A copper cog."}}}))
	if _, err := (vectorClient{}).Embeddings(other, []string{"A bronze bell."}); !errors.Is(err, errUnboundText) {
		t.Fatalf("a write served the vector of another = %v", err)
	}
	if _, err := (vectorClient{}).ChatCompletion(ctx); !errors.Is(err, errNoModel) {
		t.Fatalf("chat completion = %v, want errNoModel", err)
	}
}
