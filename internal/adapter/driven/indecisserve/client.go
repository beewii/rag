package indecisserve

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/beewii/rag/internal/core/indexing/domain"
	"github.com/beewii/rag/internal/core/indexing/port/driven"
)

const (
	retries       = 3
	maxRetryAfter = 30 * time.Second
	// A float32 printed in JSON takes at most about 16 bytes, its separator
	// included; the rest covers the envelope and the usage.
	bytesPerValue    = 32
	responseEnvelope = 1 << 20
)

// Options configure a Client. URL is the base URL of the endpoint; APIKey
// may be empty for an endpoint that asks for none.
type Options struct {
	URL         string
	APIKey      string
	Timeout     time.Duration
	BatchSize   int
	Concurrency int
}

// Client embeds texts through one endpoint. It is safe for concurrent use.
type Client struct {
	endpoint  string
	key       string
	timeout   time.Duration
	batchSize int
	slots     chan struct{}
	http      *http.Client
	// sleep waits for a retry delay, or returns the error of ctx.
	sleep func(ctx context.Context, delay time.Duration) error
}

var _ driven.Embedder = (*Client)(nil)

// New checks the options and opens no connection.
func New(options Options) (*Client, error) {
	base, err := url.Parse(options.URL)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		return nil, errors.New("embedding endpoint must be an http or https URL with a host and no userinfo, query or fragment")
	}
	if options.Timeout <= 0 || options.BatchSize < 1 || options.Concurrency < 1 {
		return nil, errors.New("embedding client needs a positive timeout, batch size and concurrency")
	}
	base.Path = strings.TrimSuffix(base.Path, "/") + "/v1/embeddings"
	base.RawPath = ""
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	return &Client{
		endpoint:  base.String(),
		key:       options.APIKey,
		timeout:   options.Timeout,
		batchSize: options.BatchSize,
		slots:     make(chan struct{}, options.Concurrency),
		http: &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		sleep: sleep,
	}, nil
}

// Close releases idle connections.
func (c *Client) Close() { c.http.CloseIdleConnections() }

func (c *Client) Embed(ctx context.Context, model domain.EmbeddingModel, texts []string) (domain.Embeddings, error) {
	if err := model.Validate(); err != nil {
		return domain.Embeddings{}, err
	}
	if len(texts) == 0 {
		return domain.Embeddings{}, nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	vectors := make([][]float32, len(texts))
	var (
		wait     sync.WaitGroup
		mu       sync.Mutex
		tokens   int64
		firstErr error
	)
	fail := func(err error) {
		mu.Lock()
		defer mu.Unlock()
		if firstErr == nil {
			firstErr = err
			cancel()
		}
	}
batches:
	for start := 0; start < len(texts); start += c.batchSize {
		// A batch starts once it holds a slot, so a large input never parks
		// one goroutine per batch.
		select {
		case c.slots <- struct{}{}:
		case <-ctx.Done():
			fail(ctx.Err())
			break batches
		}
		end := min(start+c.batchSize, len(texts))
		wait.Go(func() {
			defer func() { <-c.slots }()
			batch, used, err := c.batch(ctx, model, texts[start:end])
			if err != nil {
				fail(err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			copy(vectors[start:end], batch)
			tokens += used
		})
	}
	wait.Wait()
	if firstErr != nil {
		return domain.Embeddings{}, firstErr
	}
	return domain.Embeddings{Vectors: vectors, Tokens: tokens}, nil
}

// batch sends one batch, retrying the failures that can clear on their own.
// Its caller holds a slot for it, through the retry delays too: a service
// that fails takes no more requests meanwhile.
func (c *Client) batch(ctx context.Context, model domain.EmbeddingModel, texts []string) ([][]float32, int64, error) {
	body, err := json.Marshal(request{Model: model.Name, Input: texts, EncodingFormat: "float"})
	if err != nil {
		return nil, 0, fmt.Errorf("%w: encode request", domain.ErrEmbeddingMisconfigured)
	}
	limit := int64(len(texts))*int64(model.Dimension*bytesPerValue) + responseEnvelope
	for attempt := 0; ; attempt++ {
		vectors, tokens, retryAfter, err := c.send(ctx, model, len(texts), body, limit)
		var transient transientError
		if !errors.As(err, &transient) {
			return vectors, tokens, err
		}
		if attempt == retries {
			return nil, 0, fmt.Errorf("%w: %s after %d attempts", domain.ErrEmbeddingUnavailable, transient.class, attempt+1)
		}
		delay := time.Second << attempt
		if retryAfter > 0 {
			delay = min(retryAfter, maxRetryAfter)
		}
		if err := c.sleep(ctx, delay); err != nil {
			return nil, 0, err
		}
	}
}

type request struct {
	Model          string   `json:"model"`
	Input          []string `json:"input"`
	EncodingFormat string   `json:"encoding_format"`
}

type response struct {
	Data []struct {
		Index *int `json:"index"`
		// A null coordinate decodes to nil, never to a silent zero.
		Embedding []*float32 `json:"embedding"`
	} `json:"data"`
	Model string `json:"model"`
	Usage struct {
		PromptTokens int64 `json:"prompt_tokens"`
	} `json:"usage"`
}

// transientError is a failure worth another attempt. Its class names it
// without quoting the response.
type transientError struct{ class string }

func (e transientError) Error() string { return e.class }

// send makes one attempt. It returns the delay a 429 or a 503 asks for.
func (c *Client) send(ctx context.Context, model domain.EmbeddingModel, count int, body []byte, limit int64) ([][]float32, int64, time.Duration, error) {
	attemptCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(attemptCtx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, 0, 0, fmt.Errorf("%w: build request", domain.ErrEmbeddingMisconfigured)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}
	res, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, 0, 0, ctx.Err()
		}
		if attemptCtx.Err() != nil {
			return nil, 0, 0, transientError{"timeout"}
		}
		return nil, 0, 0, transientError{"transport error"}
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
		_ = res.Body.Close()
	}()

	switch status := res.StatusCode; {
	case status == http.StatusOK:
	case status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500:
		return nil, 0, retryAfter(res.Header.Get("Retry-After"), time.Now()), transientError{"status " + strconv.Itoa(status)}
	case status == http.StatusRequestEntityTooLarge || status == http.StatusUnprocessableEntity:
		return nil, 0, 0, fmt.Errorf("%w: status %d", domain.ErrEmbeddingRefused, status)
	default:
		return nil, 0, 0, fmt.Errorf("%w: status %d", domain.ErrEmbeddingMisconfigured, status)
	}

	raw, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, 0, 0, ctx.Err()
		}
		if attemptCtx.Err() != nil {
			return nil, 0, 0, transientError{"timeout"}
		}
		return nil, 0, 0, transientError{"transport error"}
	}
	if int64(len(raw)) > limit {
		return nil, 0, 0, fmt.Errorf("%w: response larger than %d bytes", domain.ErrEmbeddingMisconfigured, limit)
	}
	vectors, tokens, err := decode(raw, model, count)
	return vectors, tokens, 0, err
}

// decode checks a response before returning any of it. Its errors give
// counts and dimensions, never a value.
func decode(raw []byte, model domain.EmbeddingModel, count int) ([][]float32, int64, error) {
	var parsed response
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, 0, fmt.Errorf("%w: response is not an embeddings object", domain.ErrEmbeddingMisconfigured)
	}
	if parsed.Model != model.Name {
		return nil, 0, fmt.Errorf("%w: response names another model", domain.ErrEmbeddingMisconfigured)
	}
	if len(parsed.Data) != count {
		return nil, 0, fmt.Errorf("%w: %d vectors for %d texts", domain.ErrEmbeddingMisconfigured, len(parsed.Data), count)
	}
	vectors := make([][]float32, count)
	for _, item := range parsed.Data {
		if item.Index == nil || *item.Index < 0 || *item.Index >= count || vectors[*item.Index] != nil {
			return nil, 0, fmt.Errorf("%w: a vector has a missing, out of range or repeated index", domain.ErrEmbeddingMisconfigured)
		}
		if len(item.Embedding) != model.Dimension {
			return nil, 0, fmt.Errorf("%w: a vector has %d dimensions, want %d", domain.ErrEmbeddingMisconfigured, len(item.Embedding), model.Dimension)
		}
		values := make([]float32, model.Dimension)
		for i, value := range item.Embedding {
			if value == nil {
				return nil, 0, fmt.Errorf("%w: a vector has a null coordinate", domain.ErrEmbeddingMisconfigured)
			}
			values[i] = *value
		}
		vectors[*item.Index] = values
	}
	if parsed.Usage.PromptTokens < 0 {
		return nil, 0, fmt.Errorf("%w: negative token count", domain.ErrEmbeddingMisconfigured)
	}
	return vectors, parsed.Usage.PromptTokens, nil
}

// retryAfter reads a delay in seconds or an HTTP date; anything else is no
// delay.
func retryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		if seconds <= 0 {
			return 0
		}
		return time.Duration(min(seconds, int64(maxRetryAfter/time.Second))) * time.Second
	}
	if at, err := http.ParseTime(value); err == nil && at.After(now) {
		return at.Sub(now)
	}
	return 0
}

func sleep(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
