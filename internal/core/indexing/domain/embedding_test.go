package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestEmbeddingModelValidate(t *testing.T) {
	tests := []struct {
		name  string
		model EmbeddingModel
		valid bool
	}{
		{name: "first profile", model: EmbeddingModel{Name: "bekko-embedding-v1-a25m", Dimension: 384}, valid: true},
		{name: "longest name", model: EmbeddingModel{Name: strings.Repeat("m", maxModelNameBytes), Dimension: 1}, valid: true},
		{name: "largest dimension", model: EmbeddingModel{Name: "m", Dimension: MaxEmbeddingDimension}, valid: true},
		{name: "empty name", model: EmbeddingModel{Dimension: 384}},
		{name: "name too long", model: EmbeddingModel{Name: strings.Repeat("m", maxModelNameBytes+1), Dimension: 384}},
		{name: "control character", model: EmbeddingModel{Name: "bekko\n", Dimension: 384}},
		{name: "invalid UTF-8", model: EmbeddingModel{Name: "bekko\xff", Dimension: 384}},
		{name: "zero dimension", model: EmbeddingModel{Name: "m"}},
		{name: "negative dimension", model: EmbeddingModel{Name: "m", Dimension: -1}},
		{name: "dimension too large", model: EmbeddingModel{Name: "m", Dimension: MaxEmbeddingDimension + 1}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.model.Validate()
			if tc.valid != (err == nil) {
				t.Fatalf("Validate() = %v, want valid %v", err, tc.valid)
			}
			if err != nil && !errors.Is(err, ErrInvalidEmbeddingModel) {
				t.Fatalf("error = %v, want ErrInvalidEmbeddingModel", err)
			}
		})
	}
}
