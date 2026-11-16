package retrievalapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	authdomain "github.com/beewii/rag/internal/core/auth/domain"
	indexing "github.com/beewii/rag/internal/core/indexing/domain"
	"github.com/beewii/rag/internal/core/indexing/retrieval"
	search "github.com/beewii/rag/internal/core/search/domain"
)

// exchange is one request and the response the contract fixes for it.
type exchange struct {
	Method      string          `json:"method"`
	Path        string          `json:"path"`
	Request     json.RawMessage `json:"request"`
	Status      int             `json:"status"`
	ContentType string          `json:"content_type"`
	Body        json.RawMessage `json:"body"`
}

type contract struct {
	Collections exchange                   `json:"collections"`
	Retrieve    exchange                   `json:"retrieve"`
	NoMatch     exchange                   `json:"no_match"`
	Problems    map[string]json.RawMessage `json:"problems"`
}

func loadContract(t *testing.T) contract {
	t.Helper()
	data, err := os.ReadFile("testdata/contract.json")
	if err != nil {
		t.Fatal(err)
	}
	var c contract
	if err := json.Unmarshal(data, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

// sameJSON compares two JSON documents by value, member order aside.
func sameJSON(t *testing.T, got []byte, want json.RawMessage) bool {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("response is not JSON: %s", got)
	}
	if err := json.Unmarshal(want, &w); err != nil {
		t.Fatalf("fixture is not JSON: %s", want)
	}
	return reflect.DeepEqual(g, w)
}

func (h *harness) send(e exchange) *httptest.ResponseRecorder {
	return h.do(e.Method, e.Path, validToken, string(e.Request))
}

// TestContract fixes the wire format of the retrieval API: the routes, the
// request and response bodies and every problem. A change of a member name
// or of nesting fails it. Chat may run it from a RAG checkout or read
// testdata/contract.json into its own tests.
func TestContract(t *testing.T) {
	c := loadContract(t)
	h := newHarness(t)

	h.collections.choices = search.Choices{Collections: []search.Collection{{ID: "21111111-2222-4333-8444-555555555555", Name: "Policies"}}}
	h.retriever.passages = []retrieval.Passage{{
		Text: "Travel is booked through the travel desk.", Score: 0.031,
		Document:   retrieval.Document{ID: "41111111-2222-4333-8444-555555555555", Name: "travel.md", Path: "policies/travel.md", Source: retrieval.Source{ID: "51111111-2222-4333-8444-555555555555", Name: "Documents S3"}},
		Collection: retrieval.Collection{ID: "21111111-2222-4333-8444-555555555555", Name: "Policies"},
	}}
	for name, e := range map[string]exchange{"collections": c.Collections, "retrieve": c.Retrieve} {
		recorder := h.send(e)
		if recorder.Code != e.Status || recorder.Header().Get("Content-Type") != e.ContentType || !sameJSON(t, recorder.Body.Bytes(), e.Body) {
			t.Errorf("%s: %d %q %s", name, recorder.Code, recorder.Header().Get("Content-Type"), recorder.Body.String())
		}
	}
	if got := h.retriever.requests[0]; got.Query != "What is the travel policy?" || got.CollectionID != "21111111-2222-4333-8444-555555555555" || got.Limit != 6 {
		t.Fatalf("request read as %+v", got)
	}
	h.retriever.passages = nil
	if recorder := h.send(c.NoMatch); recorder.Code != c.NoMatch.Status || !sameJSON(t, recorder.Body.Bytes(), c.NoMatch.Body) {
		t.Errorf("no match: %d %s", recorder.Code, recorder.Body.String())
	}

	// Each problem of the contract, produced by the handler.
	problems := map[string]func(*harness) *httptest.ResponseRecorder{
		"unauthorized": func(h *harness) *httptest.ResponseRecorder {
			return h.do(c.Retrieve.Method, c.Retrieve.Path, "", string(c.Retrieve.Request))
		},
		"forbidden": func(h *harness) *httptest.ResponseRecorder {
			h.members.resolveErr = authdomain.ErrAPIMemberRefused
			return h.send(c.Retrieve)
		},
		"collection_not_found": func(h *harness) *httptest.ResponseRecorder {
			h.retriever.err = indexing.ErrUnknownCollection
			return h.send(c.Retrieve)
		},
		"invalid_query": func(h *harness) *httptest.ResponseRecorder {
			return h.do(c.Retrieve.Method, c.Retrieve.Path, validToken, `{"query":"travel"}`)
		},
		"too_many_documents": func(h *harness) *httptest.ResponseRecorder {
			h.retriever.err = indexing.ErrTooManyDocuments
			return h.send(c.Retrieve)
		},
		"rate_limited": func(h *harness) *httptest.ResponseRecorder {
			for range 3 {
				h.send(c.Collections)
			}
			return h.send(c.Collections)
		},
		"unavailable": func(h *harness) *httptest.ResponseRecorder {
			h.retriever.err = indexing.ErrEmbeddingUnavailable
			return h.send(c.Retrieve)
		},
		"internal": func(h *harness) *httptest.ResponseRecorder {
			h.retriever.err = errors.New("the retrieval failed")
			return h.send(c.Retrieve)
		},
		"not_found": func(h *harness) *httptest.ResponseRecorder {
			return h.do(http.MethodGet, strings.Replace(c.Collections.Path, "collections", "documents", 1), validToken, "")
		},
		"method_not_allowed": func(h *harness) *httptest.ResponseRecorder {
			return h.do(http.MethodGet, c.Retrieve.Path, validToken, "")
		},
	}
	if len(problems) != len(c.Problems) {
		t.Fatalf("the contract lists %d problems, the test produces %d", len(c.Problems), len(problems))
	}
	for code, produce := range problems {
		want, ok := c.Problems[code]
		if !ok {
			t.Errorf("%s is missing from the contract", code)
			continue
		}
		recorder := produce(newHarness(t))
		if recorder.Header().Get("Content-Type") != "application/problem+json" || recorder.Header().Get("Cache-Control") != "no-store" || !sameJSON(t, recorder.Body.Bytes(), want) {
			t.Errorf("%s: %d %q %s", code, recorder.Code, recorder.Header().Get("Content-Type"), recorder.Body.String())
		}
	}
}
