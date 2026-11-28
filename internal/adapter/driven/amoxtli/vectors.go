package amoxtli

import (
	"context"
	"errors"
	"strings"

	"github.com/bornholm/genai/llm"

	"github.com/beewii/rag/internal/core/indexing/domain"
)

var (
	errNoVectors   = errors.New("index write carries no vectors")
	errUnboundText = errors.New("index write asked for the vector of a text it does not carry")
	errNoModel     = errors.New("the index calls no model")
)

type vectorsKey struct{}

// withVectors binds the vectors of a document to the write that carries ctx.
// amoxtli asks for the vector of each passage text, trimmed of its outer
// spaces, inside its write transaction; the binding answers from memory, so
// a write makes no network call. The caller validated the document, so one
// text has one vector.
func withVectors(ctx context.Context, document domain.Document) context.Context {
	vectors := make(map[string][]float64, len(document.Passages))
	for _, passage := range document.Passages {
		vector := make([]float64, len(passage.Vector))
		for i, value := range passage.Vector {
			vector[i] = float64(value)
		}
		vectors[strings.TrimSpace(passage.Text)] = vector
	}
	return context.WithValue(ctx, vectorsKey{}, vectors)
}

// vectorClient is the model client of the write index. It serves the
// vectors bound to the write and refuses any other text, which rolls the
// write back. Its errors never quote a text.
type vectorClient struct{}

var _ llm.Client = vectorClient{}

func (vectorClient) Embeddings(ctx context.Context, inputs []string, _ ...llm.EmbeddingsOptionFunc) (llm.EmbeddingsResponse, error) {
	vectors, ok := ctx.Value(vectorsKey{}).(map[string][]float64)
	if !ok {
		return nil, errNoVectors
	}
	found := make([][]float64, len(inputs))
	for i, input := range inputs {
		vector, ok := vectors[input]
		if !ok {
			return nil, errUnboundText
		}
		found[i] = vector
	}
	return embeddings(found), nil
}

func (vectorClient) ChatCompletion(context.Context, ...llm.ChatCompletionOptionFunc) (llm.ChatCompletionResponse, error) {
	return nil, errNoModel
}

func (vectorClient) ChatCompletionStream(context.Context, ...llm.ChatCompletionOptionFunc) (<-chan llm.StreamChunk, error) {
	return nil, errNoModel
}

func (vectorClient) Transcription(context.Context, []byte, ...llm.TranscriptionOptionFunc) (llm.TranscriptionResponse, error) {
	return nil, errNoModel
}

var (
	errNoQueryVector = errors.New("index search carries no query vector")
	errUnboundQuery  = errors.New("index search asked for the vector of a text other than its query")
)

type queryVectorKey struct{}

type queryVector struct {
	text   string
	vector []float64
}

// withQueryVector binds the vector of a query to the hybrid search that
// carries ctx. amoxtli asks for the vector of the query exactly as the search
// received it, so the caller passes the same text to both.
func withQueryVector(ctx context.Context, query string, vector []float32) context.Context {
	bound := queryVector{text: query, vector: make([]float64, len(vector))}
	for i, value := range vector {
		bound.vector[i] = float64(value)
	}
	return context.WithValue(ctx, queryVectorKey{}, bound)
}

// queryVectorClient is the model client of the hybrid index. It serves the
// vector bound to the search for its query only, and refuses any other text,
// so the index calls no model. Its errors never quote a text.
type queryVectorClient struct{}

var _ llm.Client = queryVectorClient{}

func (queryVectorClient) Embeddings(ctx context.Context, inputs []string, _ ...llm.EmbeddingsOptionFunc) (llm.EmbeddingsResponse, error) {
	bound, ok := ctx.Value(queryVectorKey{}).(queryVector)
	if !ok {
		return nil, errNoQueryVector
	}
	if len(inputs) != 1 || inputs[0] != bound.text {
		return nil, errUnboundQuery
	}
	return embeddings{bound.vector}, nil
}

func (queryVectorClient) ChatCompletion(context.Context, ...llm.ChatCompletionOptionFunc) (llm.ChatCompletionResponse, error) {
	return nil, errNoModel
}

func (queryVectorClient) ChatCompletionStream(context.Context, ...llm.ChatCompletionOptionFunc) (<-chan llm.StreamChunk, error) {
	return nil, errNoModel
}

func (queryVectorClient) Transcription(context.Context, []byte, ...llm.TranscriptionOptionFunc) (llm.TranscriptionResponse, error) {
	return nil, errNoModel
}

type embeddings [][]float64

func (e embeddings) Embeddings() [][]float64  { return e }
func (embeddings) Usage() llm.EmbeddingsUsage { return noUsage{} }

type noUsage struct{}

func (noUsage) PromptTokens() int64 { return 0 }
func (noUsage) TotalTokens() int64  { return 0 }
