package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestValidateRetrievalAcceptsAPromptAndTrimsIt(t *testing.T) {
	for name, tc := range map[string]struct {
		query, want string
		limit       int
	}{
		"full length after trimming": {query: "  " + strings.Repeat("é", MaxRetrievalQueryLength) + "\n", want: strings.Repeat("é", MaxRetrievalQueryLength), limit: 6},
		"more words than a keyword search": {
			query: strings.TrimSpace(strings.Repeat("word ", MaxQueryWords+10)),
			want:  strings.TrimSpace(strings.Repeat("word ", MaxQueryWords+10)),
			limit: 6,
		},
		"white space inside":    {query: "first line\n\tsecond line", want: "first line\n\tsecond line", limit: 6},
		"quotes and operators":  {query: `"annual report" -draft & (q1 | q2)`, want: `"annual report" -draft & (q1 | q2)`, limit: 6},
		"multibyte":             {query: " 東京の会議 ", want: "東京の会議", limit: 6},
		"lowest limit":          {query: "aurora", want: "aurora", limit: 1},
		"highest limit":         {query: "aurora", want: "aurora", limit: MaxRetrievalLimit},
		"one digit is a letter": {query: "7", want: "7", limit: 6},
	} {
		got, err := ValidateRetrieval(tc.query, tc.limit)
		if err != nil {
			t.Errorf("%s = %v", name, err)
			continue
		}
		if got != tc.want {
			t.Errorf("%s returned %q", name, got)
		}
	}
}

func TestValidateRetrievalRefusesWithoutQuotingTheQuery(t *testing.T) {
	const secret = "confidential-marker"
	for name, tc := range map[string]struct {
		query string
		limit int
	}{
		"too long":        {query: secret + strings.Repeat("é", MaxRetrievalQueryLength), limit: 6},
		"invalid UTF-8":   {query: secret + "\xff", limit: 6},
		"control":         {query: secret + "\x00", limit: 6},
		"escape":          {query: secret + "\x1b", limit: 6},
		"separators only": {query: `"" & | ( )`, limit: 6},
		"blank":           {query: " \t\n", limit: 6},
		"empty":           {query: "", limit: 6},
		"zero limit":      {query: secret, limit: 0},
		"limit above":     {query: secret, limit: MaxRetrievalLimit + 1},
		"negative limit":  {query: secret, limit: -1},
	} {
		_, err := ValidateRetrieval(tc.query, tc.limit)
		if !errors.Is(err, ErrInvalidSearch) {
			t.Errorf("%s = %v, want ErrInvalidSearch", name, err)
			continue
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("%s quotes the query: %v", name, err)
		}
	}
}

func TestValidateRetrievalKeepsTheKeywordSearchBounds(t *testing.T) {
	long := strings.Repeat("é", MaxQueryLength+1)
	if _, err := ValidateRetrieval(long, 6); err != nil {
		t.Fatalf("retrieval refuses a query the keyword search refuses: %v", err)
	}
	if err := ValidateSearch(long, 10); !errors.Is(err, ErrInvalidSearch) {
		t.Fatalf("keyword search accepts %d code points: %v", MaxQueryLength+1, err)
	}
	if err := ValidateSearch(strings.Repeat("w ", MaxQueryWords+1), 10); !errors.Is(err, ErrInvalidSearch) {
		t.Fatalf("keyword search accepts more than %d words: %v", MaxQueryWords, err)
	}
}
