package amoxtli

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/bornholm/amoxtli/index"
	"github.com/bornholm/amoxtli/model"

	"github.com/beewii/rag/internal/core/indexing/domain"
)

func TestQueryVectorClientServesTheVectorOfItsQueryOnly(t *testing.T) {
	const query = "what is the confidential travel policy?"
	ctx := withQueryVector(context.Background(), query, []float32{0.5, -0.25})
	found, err := queryVectorClient{}.Embeddings(ctx, []string{query})
	if err != nil {
		t.Fatal(err)
	}
	if vectors := found.Embeddings(); len(vectors) != 1 || fmt.Sprint(vectors[0]) != "[0.5 -0.25]" {
		t.Fatalf("vectors = %v", vectors)
	}
	for name, inputs := range map[string][]string{
		"another text":     {"another confidential text"},
		"the query padded": {" " + query},
		"several inputs":   {query, query},
		"no input":         {},
	} {
		if _, err := (queryVectorClient{}).Embeddings(ctx, inputs); !errors.Is(err, errUnboundQuery) || strings.Contains(err.Error(), "confidential") {
			t.Errorf("%s = %v, want errUnboundQuery without the text", name, err)
		}
	}
	if _, err := (queryVectorClient{}).Embeddings(context.Background(), []string{query}); !errors.Is(err, errNoQueryVector) {
		t.Fatalf("a search without a vector = %v", err)
	}
	// The vectors of a write never answer a search, nor the reverse.
	write := withVectors(context.Background(), vectored(domain.Document{ID: "doc", Passages: []domain.Passage{{ID: "1-p1", Text: query}}}))
	if _, err := (queryVectorClient{}).Embeddings(write, []string{query}); !errors.Is(err, errNoQueryVector) {
		t.Fatalf("a write binding answered a search = %v", err)
	}
	if _, err := (vectorClient{}).Embeddings(ctx, []string{query}); !errors.Is(err, errNoVectors) {
		t.Fatalf("a query binding answered a write = %v", err)
	}
	if _, err := (queryVectorClient{}).ChatCompletion(ctx); !errors.Is(err, errNoModel) {
		t.Fatalf("chat completion = %v", err)
	}
	if _, err := (queryVectorClient{}).ChatCompletionStream(ctx); !errors.Is(err, errNoModel) {
		t.Fatalf("chat completion stream = %v", err)
	}
	if _, err := (queryVectorClient{}).Transcription(ctx, nil); !errors.Is(err, errNoModel) {
		t.Fatalf("transcription = %v", err)
	}
}

func TestScoredPassagesRankEveryPassageByItsFusedScore(t *testing.T) {
	parse := func(raw string) *url.URL {
		parsed, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	found := []*index.SearchResult{
		{Source: parse("rag://" + testOrganization + "/doc-a"), Score: 0.9, SectionScores: map[model.SectionID]float64{"a1": 0.9, "a2": 0.5, "a3": 0.2}},
		{Source: parse("rag://" + testOrganization + "/doc-b"), Score: 0.7, SectionScores: map[model.SectionID]float64{"b1": 0.7, "b2": 0.5}},
		{Source: parse("rag://" + otherOrganization + "/doc-c"), Score: 0.95, SectionScores: map[model.SectionID]float64{"c1": 0.95}},
		{Source: nil, Score: 0.99, SectionScores: map[model.SectionID]float64{"x": 0.99}},
	}
	got := scoredPassages(testOrganization, found, 4)
	var order []string
	for _, passage := range got {
		order = append(order, passage.DocumentID+"/"+passage.PassageID)
	}
	// Passages of one document are not grouped, a tie falls back to the
	// document then the passage, and another organization is dropped.
	if strings.Join(order, " ") != "doc-a/a1 doc-b/b1 doc-a/a2 doc-b/b2" {
		t.Fatalf("order = %v", order)
	}
	if got[0].Score != 0.9 || got[3].Score != 0.5 {
		t.Fatalf("scores = %+v", got)
	}
	if all := scoredPassages(testOrganization, found, 10); len(all) != 5 {
		t.Fatalf("passages = %d, want every passage of the organization", len(all))
	}
}

func TestHybridSearchRefusesInvalidInputBeforeAnyConnection(t *testing.T) {
	adapter := unreachableAdapter(t)
	ctx := context.Background()
	scope, err := domain.NewScope(testTenant, testOrganization)
	if err != nil {
		t.Fatal(err)
	}
	vector := make([]float32, testProfile.Model.Dimension)
	for name, call := range map[string]func() error{
		"no scope": func() error {
			_, err := adapter.HybridSearch(ctx, domain.Scope{}, testProfile, "aurora", vector, 6, []string{"doc"})
			return err
		},
		"blank query": func() error {
			_, err := adapter.HybridSearch(ctx, scope, testProfile, " ", vector, 6, []string{"doc"})
			return err
		},
		"wrong dimension": func() error {
			_, err := adapter.HybridSearch(ctx, scope, testProfile, "aurora", vector[1:], 6, []string{"doc"})
			return err
		},
		"no limit": func() error {
			_, err := adapter.HybridSearch(ctx, scope, testProfile, "aurora", vector, 0, []string{"doc"})
			return err
		},
		"empty filter": func() error {
			_, err := adapter.HybridSearch(ctx, scope, testProfile, "aurora", vector, 6, nil)
			return err
		},
	} {
		err := call()
		if !errors.Is(err, domain.ErrInvalidSearch) && !errors.Is(err, domain.ErrInvalidScope) {
			t.Errorf("%s = %v", name, err)
		}
	}
}
