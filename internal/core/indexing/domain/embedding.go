package domain

import (
	"errors"
	"fmt"
	"unicode"
)

// MaxEmbeddingDimension is the largest vector pgvector stores in a column.
const MaxEmbeddingDimension = 16000

// maxModelNameBytes bounds the model name sent to the endpoint.
const maxModelNameBytes = 255

var (
	ErrInvalidEmbeddingModel = errors.New("invalid embedding model")
	// ErrEmbeddingRefused reports a batch the endpoint refused for its
	// content: a failure of the document, retried within its attempts.
	ErrEmbeddingRefused = errors.New("embedding refused for its content")
	// ErrEmbeddingUnavailable reports an endpoint that did not answer in
	// time, failed, or limited the rate, once the retries are spent. It never
	// fails a document.
	ErrEmbeddingUnavailable = errors.New("embedding service unavailable")
	// ErrEmbeddingMisconfigured reports a failure that will not clear
	// without the operator: a refused key, an unknown model or path, a
	// request refused as malformed, or a response with the wrong count,
	// model or dimension. It never fails a document.
	ErrEmbeddingMisconfigured = errors.New("embedding service misconfigured")
)

// EmbeddingModel names the model an indexing profile embeds with, as the
// endpoint serves it, and the exact dimension of its vectors.
type EmbeddingModel struct {
	Name      string
	Dimension int
}

func (m EmbeddingModel) Validate() error {
	if m.Name == "" || len(m.Name) > maxModelNameBytes {
		return fmt.Errorf("%w: the name must hold 1 to %d bytes", ErrInvalidEmbeddingModel, maxModelNameBytes)
	}
	for _, r := range m.Name {
		if unicode.IsControl(r) || r == unicode.ReplacementChar {
			return fmt.Errorf("%w: the name holds a control or invalid character", ErrInvalidEmbeddingModel)
		}
	}
	if m.Dimension < 1 || m.Dimension > MaxEmbeddingDimension {
		return fmt.Errorf("%w: the dimension must be between 1 and %d", ErrInvalidEmbeddingModel, MaxEmbeddingDimension)
	}
	return nil
}

// Embeddings holds one vector per text, in the order of the texts, each of
// the dimension of its model, and the tokens the endpoint reports reading.
type Embeddings struct {
	Vectors [][]float32
	Tokens  int64
}
