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

type embeddings [][]float64

func (e embeddings) Embeddings() [][]float64  { return e }
func (embeddings) Usage() llm.EmbeddingsUsage { return noUsage{} }

type noUsage struct{}

func (noUsage) PromptTokens() int64 { return 0 }
func (noUsage) TotalTokens() int64  { return 0 }
