package indecisserve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/beewii/rag/internal/core/indexing/domain"
)

const (
	key      = "sk-test-sentinel-key"
	sentinel = "confidential passage sentinel"
)

var model = domain.EmbeddingModel{Name: "bekko-embedding-v1-a25m", Dimension: 3}

// endpoint is a fake indecis-serve. handle answers each request; it gets the
// decoded body and the number of the request, from 1.
type endpoint struct {
	server   *httptest.Server
	requests atomic.Int32
}

func newEndpoint(t *testing.T, handle func(w http.ResponseWriter, r *http.Request, body request, n int)) *endpoint {
	t.Helper()
	e := &endpoint{}
	e.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(e.requests.Add(1))
		var body request
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("request body: %v", err)
		}
		handle(w, r, body, n)
	}))
	t.Cleanup(e.server.Close)
	return e
}

// newClient returns a client of e whose retry delays are recorded instead
// of waited for.
func newClient(t *testing.T, url string, options Options) (*Client, *[]time.Duration) {
	t.Helper()
	options.URL = url
	if options.Timeout == 0 {
		options.Timeout = 5 * time.Second
	}
	if options.BatchSize == 0 {
		options.BatchSize = 32
	}
	if options.Concurrency == 0 {
		options.Concurrency = 2
	}
	client, err := New(options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	var (
		mu     sync.Mutex
		delays []time.Duration
	)
	client.sleep = func(ctx context.Context, delay time.Duration) error {
		mu.Lock()
		delays = append(delays, delay)
		mu.Unlock()
		return ctx.Err()
	}
	return client, &delays
}

// vector is the vector of the text at position i of a request: its
// values identify the text, so a misplaced vector shows.
func vector(text string, dimension int) []float32 {
	values := make([]float32, dimension)
	for i := range values {
		values[i] = float32(len(text)) + float32(i)/10
	}
	return values
}

type item struct {
	Index     *int      `json:"index,omitempty"`
	Embedding []float32 `json:"embedding"`
}

func answer(w http.ResponseWriter, modelName string, items []item, tokens int) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "model": modelName, "data": items, "usage": map[string]int{"prompt_tokens": tokens}})
}

// answerAll answers every text of body, in reverse order, which the client
// must restore from the indexes.
func answerAll(w http.ResponseWriter, body request) {
	items := make([]item, 0, len(body.Input))
	for i := len(body.Input) - 1; i >= 0; i-- {
		index := i
		items = append(items, item{Index: &index, Embedding: vector(body.Input[i], model.Dimension)})
	}
	answer(w, body.Model, items, 10*len(body.Input))
}

func TestEmbedSendsBatchesAndRestoresOrder(t *testing.T) {
	var (
		mu      sync.Mutex
		batches [][]string
	)
	e := newEndpoint(t, func(w http.ResponseWriter, r *http.Request, body request, _ int) {
		if r.Method != http.MethodPost || r.URL.Path != "/base/v1/embeddings" || r.URL.RawQuery != "" {
			t.Errorf("request = %s %s", r.Method, r.URL)
		}
		if r.Header.Get("Authorization") != "Bearer "+key || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("headers = %v", r.Header)
		}
		if body.Model != model.Name || body.EncodingFormat != "float" {
			t.Errorf("body = %+v", body)
		}
		mu.Lock()
		batches = append(batches, body.Input)
		mu.Unlock()
		answerAll(w, body)
	})
	client, _ := newClient(t, e.server.URL+"/base/", Options{APIKey: key, BatchSize: 2})
	texts := []string{"a", "bb", "ccc", "dddd", "eeeee"}
	result, err := client.Embed(context.Background(), model, texts)
	if err != nil {
		t.Fatal(err)
	}
	if len(batches) != 3 {
		t.Fatalf("batches = %v, want 3 of at most 2 texts", batches)
	}
	for _, batch := range batches {
		if len(batch) > 2 {
			t.Fatalf("batch of %d texts", len(batch))
		}
	}
	if len(result.Vectors) != len(texts) || result.Tokens != 50 {
		t.Fatalf("result = %d vectors, %d tokens", len(result.Vectors), result.Tokens)
	}
	for i, text := range texts {
		if fmt.Sprint(result.Vectors[i]) != fmt.Sprint(vector(text, model.Dimension)) {
			t.Fatalf("vector %d = %v, want the vector of %q", i, result.Vectors[i], text)
		}
	}
}

func TestEmbedWithoutKeySendsNoAuthorization(t *testing.T) {
	e := newEndpoint(t, func(w http.ResponseWriter, r *http.Request, body request, _ int) {
		if _, set := r.Header["Authorization"]; set {
			t.Error("Authorization sent without a key")
		}
		answerAll(w, body)
	})
	client, _ := newClient(t, e.server.URL, Options{})
	if _, err := client.Embed(context.Background(), model, []string{"a"}); err != nil {
		t.Fatal(err)
	}
}

func TestEmbedNothingSendsNoRequest(t *testing.T) {
	e := newEndpoint(t, func(w http.ResponseWriter, _ *http.Request, body request, _ int) { answerAll(w, body) })
	client, _ := newClient(t, e.server.URL, Options{})
	result, err := client.Embed(context.Background(), model, nil)
	if err != nil || len(result.Vectors) != 0 || e.requests.Load() != 0 {
		t.Fatalf("Embed(nil) = %+v, %v after %d requests", result, err, e.requests.Load())
	}
	if _, err := client.Embed(context.Background(), domain.EmbeddingModel{Name: model.Name}, []string{"a"}); !errors.Is(err, domain.ErrInvalidEmbeddingModel) || e.requests.Load() != 0 {
		t.Fatalf("invalid model = %v after %d requests", err, e.requests.Load())
	}
}

func TestEmbedRetriesTransientFailures(t *testing.T) {
	retryDate := time.Now().Add(time.Hour).UTC().Format(http.TimeFormat)
	tests := []struct {
		name   string
		fail   func(w http.ResponseWriter)
		delays []time.Duration
	}{
		{"server error", func(w http.ResponseWriter) { w.WriteHeader(http.StatusBadGateway) }, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}},
		{"request timeout", func(w http.ResponseWriter) { w.WriteHeader(http.StatusRequestTimeout) }, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}},
		{"rate limit with Retry-After", func(w http.ResponseWriter) {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
		}, []time.Duration{7 * time.Second, 7 * time.Second, 7 * time.Second}},
		{"Retry-After past the cap", func(w http.ResponseWriter) {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(http.StatusServiceUnavailable)
		}, []time.Duration{maxRetryAfter, maxRetryAfter, maxRetryAfter}},
		{"Retry-After as a date", func(w http.ResponseWriter) {
			w.Header().Set("Retry-After", retryDate)
			w.WriteHeader(http.StatusTooManyRequests)
		}, []time.Duration{maxRetryAfter, maxRetryAfter, maxRetryAfter}},
	}
	for _, tc := range tests {
		t.Run(tc.name+" then success", func(t *testing.T) {
			e := newEndpoint(t, func(w http.ResponseWriter, _ *http.Request, body request, n int) {
				if n == 1 {
					tc.fail(w)
					return
				}
				answerAll(w, body)
			})
			client, delays := newClient(t, e.server.URL, Options{})
			if _, err := client.Embed(context.Background(), model, []string{"a"}); err != nil {
				t.Fatal(err)
			}
			if e.requests.Load() != 2 || len(*delays) != 1 || (*delays)[0] != tc.delays[0] {
				t.Fatalf("%d requests, delays %v", e.requests.Load(), *delays)
			}
		})
		t.Run(tc.name+" until the retries are spent", func(t *testing.T) {
			e := newEndpoint(t, func(w http.ResponseWriter, _ *http.Request, _ request, _ int) { tc.fail(w) })
			client, delays := newClient(t, e.server.URL, Options{})
			_, err := client.Embed(context.Background(), model, []string{"a"})
			if !errors.Is(err, domain.ErrEmbeddingUnavailable) {
				t.Fatalf("error = %v, want ErrEmbeddingUnavailable", err)
			}
			if e.requests.Load() != 4 || fmt.Sprint(*delays) != fmt.Sprint(tc.delays) {
				t.Fatalf("%d requests, delays %v, want 4 and %v", e.requests.Load(), *delays, tc.delays)
			}
		})
	}
}

func TestEmbedTimesOut(t *testing.T) {
	release := make(chan struct{})
	e := newEndpoint(t, func(w http.ResponseWriter, r *http.Request, body request, _ int) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	defer close(release)
	client, delays := newClient(t, e.server.URL, Options{Timeout: 20 * time.Millisecond})
	_, err := client.Embed(context.Background(), model, []string{"a"})
	if !errors.Is(err, domain.ErrEmbeddingUnavailable) || !strings.Contains(err.Error(), "timeout") {
		t.Fatalf("error = %v, want an unavailable timeout", err)
	}
	if e.requests.Load() != 4 || len(*delays) != 3 {
		t.Fatalf("%d requests, delays %v", e.requests.Load(), *delays)
	}
}

func TestEmbedClassifiesStatuses(t *testing.T) {
	for status, want := range map[int]error{
		http.StatusBadRequest:            domain.ErrEmbeddingMisconfigured,
		http.StatusUnauthorized:          domain.ErrEmbeddingMisconfigured,
		http.StatusForbidden:             domain.ErrEmbeddingMisconfigured,
		http.StatusNotFound:              domain.ErrEmbeddingMisconfigured,
		http.StatusRequestEntityTooLarge: domain.ErrEmbeddingRefused,
		http.StatusUnprocessableEntity:   domain.ErrEmbeddingRefused,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			e := newEndpoint(t, func(w http.ResponseWriter, _ *http.Request, _ request, _ int) {
				// A provider message may quote the request; none of it may
				// reach the error.
				http.Error(w, `{"error":{"message":"`+sentinel+` `+key+`"}}`, status)
			})
			client, delays := newClient(t, e.server.URL, Options{APIKey: key})
			_, err := client.Embed(context.Background(), model, []string{sentinel})
			if !errors.Is(err, want) {
				t.Fatalf("error = %v, want %v", err, want)
			}
			if e.requests.Load() != 1 || len(*delays) != 0 {
				t.Fatalf("%d requests, delays %v: a failure that does not clear on its own is not retried", e.requests.Load(), *delays)
			}
			assertQuotesNothing(t, err)
		})
	}
}

func TestEmbedRefusesWrongResponses(t *testing.T) {
	one, two := 0, 1
	tests := []struct {
		name   string
		answer func(w http.ResponseWriter)
	}{
		{"wrong model", func(w http.ResponseWriter) {
			answer(w, "granite", []item{{Index: &one, Embedding: vector("a", 3)}, {Index: &two, Embedding: vector("b", 3)}}, 2)
		}},
		{"missing vector", func(w http.ResponseWriter) {
			answer(w, model.Name, []item{{Index: &one, Embedding: vector("a", 3)}}, 2)
		}},
		{"shorter vector", func(w http.ResponseWriter) {
			answer(w, model.Name, []item{{Index: &one, Embedding: vector("a", 3)}, {Index: &two, Embedding: vector("b", 2)}}, 2)
		}},
		{"longer vector, never truncated", func(w http.ResponseWriter) {
			answer(w, model.Name, []item{{Index: &one, Embedding: vector("a", 3)}, {Index: &two, Embedding: vector("b", 4)}}, 2)
		}},
		{"missing index", func(w http.ResponseWriter) {
			answer(w, model.Name, []item{{Index: &one, Embedding: vector("a", 3)}, {Embedding: vector("b", 3)}}, 2)
		}},
		{"repeated index", func(w http.ResponseWriter) {
			answer(w, model.Name, []item{{Index: &one, Embedding: vector("a", 3)}, {Index: &one, Embedding: vector("b", 3)}}, 2)
		}},
		{"null coordinate", func(w http.ResponseWriter) {
			_, _ = w.Write([]byte(`{"model":"` + model.Name + `","data":[{"index":0,"embedding":[0.1,0.2,0.3]},{"index":1,"embedding":[null,null,null]}]}`))
		}},
		{"malformed body", func(w http.ResponseWriter) { _, _ = w.Write([]byte(`{"data": [` + sentinel)) }},
		{"value out of range", func(w http.ResponseWriter) {
			_, _ = w.Write([]byte(`{"model":"` + model.Name + `","data":[{"index":0,"embedding":[1e300,0,0]},{"index":1,"embedding":[0,0,0]}]}`))
		}},
		{"oversized body", func(w http.ResponseWriter) {
			_, _ = w.Write([]byte(`{"model":"` + model.Name + `","padding":"` + strings.Repeat("x", responseEnvelope+1024) + `"}`))
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := newEndpoint(t, func(w http.ResponseWriter, _ *http.Request, _ request, _ int) { tc.answer(w) })
			client, delays := newClient(t, e.server.URL, Options{APIKey: key})
			result, err := client.Embed(context.Background(), model, []string{sentinel, "b"})
			if !errors.Is(err, domain.ErrEmbeddingMisconfigured) || result.Vectors != nil {
				t.Fatalf("Embed() = %v, %v, want no vector and ErrEmbeddingMisconfigured", result.Vectors, err)
			}
			if e.requests.Load() != 1 || len(*delays) != 0 {
				t.Fatalf("%d requests, delays %v", e.requests.Load(), *delays)
			}
			assertQuotesNothing(t, err)
		})
	}
}

func TestEmbedReturnsNothingWhenOneBatchFails(t *testing.T) {
	e := newEndpoint(t, func(w http.ResponseWriter, _ *http.Request, body request, _ int) {
		if body.Input[0] == "c" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		answerAll(w, body)
	})
	client, _ := newClient(t, e.server.URL, Options{BatchSize: 2})
	result, err := client.Embed(context.Background(), model, []string{"a", "b", "c", "d"})
	if !errors.Is(err, domain.ErrEmbeddingMisconfigured) || result.Vectors != nil {
		t.Fatalf("Embed() = %v, %v", result.Vectors, err)
	}
}

func TestEmbedRefusesRedirects(t *testing.T) {
	var followed atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed.Store(true) }))
	defer target.Close()
	e := newEndpoint(t, func(w http.ResponseWriter, r *http.Request, _ request, _ int) {
		http.Redirect(w, r, target.URL+"/v1/embeddings", http.StatusTemporaryRedirect)
	})
	client, _ := newClient(t, e.server.URL, Options{APIKey: key})
	if _, err := client.Embed(context.Background(), model, []string{"a"}); !errors.Is(err, domain.ErrEmbeddingMisconfigured) {
		t.Fatalf("error = %v, want ErrEmbeddingMisconfigured", err)
	}
	if followed.Load() {
		t.Fatal("the redirect was followed, with the key")
	}
}

func TestEmbedBoundsConcurrencyAcrossCallers(t *testing.T) {
	var inFlight, peak atomic.Int32
	e := newEndpoint(t, func(w http.ResponseWriter, _ *http.Request, body request, _ int) {
		now := inFlight.Add(1)
		for {
			seen := peak.Load()
			if now <= seen || peak.CompareAndSwap(seen, now) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		inFlight.Add(-1)
		answerAll(w, body)
	})
	client, _ := newClient(t, e.server.URL, Options{BatchSize: 1, Concurrency: 2})
	var wait sync.WaitGroup
	for range 3 {
		wait.Go(func() {
			if _, err := client.Embed(context.Background(), model, []string{"a", "b", "c"}); err != nil {
				t.Error(err)
			}
		})
	}
	wait.Wait()
	if e.requests.Load() != 9 || peak.Load() > 2 {
		t.Fatalf("%d requests, %d at once, want 9 and at most 2", e.requests.Load(), peak.Load())
	}
}

func TestEmbedHonoursCancellation(t *testing.T) {
	t.Run("during a request", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		e := newEndpoint(t, func(w http.ResponseWriter, r *http.Request, _ request, _ int) {
			cancel()
			<-r.Context().Done()
		})
		client, delays := newClient(t, e.server.URL, Options{})
		if _, err := client.Embed(ctx, model, []string{"a"}); !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
		if len(*delays) != 0 {
			t.Fatalf("delays %v after a cancellation", *delays)
		}
	})
	t.Run("during a retry delay", func(t *testing.T) {
		e := newEndpoint(t, func(w http.ResponseWriter, _ *http.Request, _ request, _ int) {
			w.WriteHeader(http.StatusServiceUnavailable)
		})
		client, err := New(Options{URL: e.server.URL, Timeout: time.Second, BatchSize: 1, Concurrency: 1})
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			for e.requests.Load() == 0 {
				time.Sleep(time.Millisecond)
			}
			cancel()
		}()
		started := time.Now()
		if _, err := client.Embed(ctx, model, []string{"a"}); !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
		if elapsed := time.Since(started); elapsed >= time.Second {
			t.Fatalf("the retry delay outlived the cancellation: %v", elapsed)
		}
	})
}

func TestEmbedReleasesSlotsWhenCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	e := newEndpoint(t, func(w http.ResponseWriter, _ *http.Request, body request, n int) {
		if n == 2 {
			cancel()
		}
		answerAll(w, body)
	})
	client, _ := newClient(t, e.server.URL, Options{BatchSize: 1, Concurrency: 1})
	if _, err := client.Embed(ctx, model, []string{"a", "b", "c", "d", "e"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if len(client.slots) != 0 {
		t.Fatalf("%d slots still held", len(client.slots))
	}
	if _, err := client.Embed(context.Background(), model, []string{"a"}); err != nil {
		t.Fatalf("the next call = %v", err)
	}
}

func TestNewRefusesInvalidOptions(t *testing.T) {
	valid := Options{URL: "https://embed.internal", Timeout: time.Second, BatchSize: 1, Concurrency: 1}
	for name, change := range map[string]func(*Options){
		"relative URL":   func(o *Options) { o.URL = "embed.internal" },
		"other scheme":   func(o *Options) { o.URL = "ftp://embed.internal" },
		"userinfo":       func(o *Options) { o.URL = "https://" + key + "@embed.internal" },
		"query":          func(o *Options) { o.URL = "https://embed.internal/?key=" + key },
		"fragment":       func(o *Options) { o.URL = "https://embed.internal/#" + key },
		"no timeout":     func(o *Options) { o.Timeout = 0 },
		"no batch size":  func(o *Options) { o.BatchSize = 0 },
		"no concurrency": func(o *Options) { o.Concurrency = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			options := valid
			change(&options)
			_, err := New(options)
			if err == nil {
				t.Fatal("New() accepted invalid options")
			}
			assertQuotesNothing(t, err)
		})
	}
	if _, err := New(valid); err != nil {
		t.Fatal(err)
	}
}

func assertQuotesNothing(t *testing.T, err error) {
	t.Helper()
	if strings.Contains(err.Error(), key) || strings.Contains(err.Error(), sentinel) {
		t.Fatalf("error quotes the key or a text: %v", err)
	}
}
