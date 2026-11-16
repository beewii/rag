package domain

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxRetrievalQueryLength bounds a retrieval query, in code points
	// after trimming its surrounding white space. A retrieval query is a
	// prompt, so it has no word bound.
	MaxRetrievalQueryLength = 2000
	// DefaultRetrievalLimit is the number of passages a retrieval returns
	// when the request names none.
	DefaultRetrievalLimit = 6
	// MaxRetrievalLimit bounds the passages one retrieval returns.
	MaxRetrievalLimit = 8
)

// ValidateRetrieval checks a retrieval query and its limit, and returns the
// query trimmed of its surrounding white space: the text that is embedded
// and searched. The query holds 1 to MaxRetrievalQueryLength code points of
// valid UTF-8, no control character but white space, and at least one letter
// or digit, as a keyword search query does, but no word bound: quotes and
// operators are not syntax. The limit is 1 to MaxRetrievalLimit. The errors
// never quote the query. ValidateSearch keeps the bounds of the keyword
// search.
func ValidateRetrieval(query string, limit int) (string, error) {
	if !utf8.ValidString(query) {
		return "", fmt.Errorf("%w: query is not valid UTF-8", ErrInvalidSearch)
	}
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		return "", fmt.Errorf("%w: query is blank", ErrInvalidSearch)
	}
	if utf8.RuneCountInString(trimmed) > MaxRetrievalQueryLength {
		return "", fmt.Errorf("%w: query must hold at most %d characters", ErrInvalidSearch, MaxRetrievalQueryLength)
	}
	if strings.ContainsFunc(trimmed, func(r rune) bool { return unicode.IsControl(r) && !unicode.IsSpace(r) }) {
		return "", fmt.Errorf("%w: query holds a control character", ErrInvalidSearch)
	}
	if strings.IndexFunc(trimmed, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) < 0 {
		return "", fmt.Errorf("%w: query holds no letter or digit", ErrInvalidSearch)
	}
	if limit < 1 || limit > MaxRetrievalLimit {
		return "", fmt.Errorf("%w: limit must be between 1 and %d", ErrInvalidSearch, MaxRetrievalLimit)
	}
	return trimmed, nil
}

// ScoredPassage is one passage a hybrid search found, with its fused score.
// The score ranks passages within one search only.
type ScoredPassage struct {
	PassageRef
	Score float64
}

// RetrievedPassage is one passage a retrieval returns: its text, which is
// document content, never logged and never in an error, and its fused
// score, which ranks passages within one retrieval only.
type RetrievedPassage struct {
	PassageText
	Score float64
}
