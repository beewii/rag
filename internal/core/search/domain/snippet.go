package domain

import (
	"strings"
	"unicode"
)

const (
	// MaxSnippetLength bounds a snippet, in code points of its raw text.
	MaxSnippetLength = 200
	// MaxSnippets bounds the snippets of one result.
	MaxSnippets = 3
	// minMarkedTerm is the shortest keyword a snippet marks: shorter ones
	// are mostly stop words, which the index drops.
	minMarkedTerm = 3
	// leadIn is how much text a snippet keeps before its first match.
	leadIn = 60
)

// Span locates a match in a snippet, in code points, end excluded.
type Span struct {
	Start, End int
}

// Snippet is a piece of a passage around its first match, as raw text with
// the spans of its matches: the page escapes the text and marks the spans.
type Snippet struct {
	Text    string
	Matches []Span
}

// NewSnippet cuts at most MaxSnippetLength code points of text, on word
// boundaries, around the first word that matches a keyword, and locates the
// matching words in it. Matching is approximate: the index matches stemmed
// words under the language it detects, which this does not reproduce, so a
// word matches a keyword when both, folded to lower case without accents,
// share a prefix of at least three letters that covers all but two letters
// of the keyword. A text
// without a marked word is cut from its start. A word longer than the
// snippet, or a matched word that runs past its end, is cut, and so is the
// span of its match.
func NewSnippet(text, keywords string) Snippet {
	runes := []rune(text)
	terms := keywordTerms(keywords)
	var matches []Span
	for _, word := range words(runes) {
		if matchesAny(fold(string(runes[word.Start:word.End])), terms) {
			matches = append(matches, word)
		}
	}
	start := 0
	if len(matches) > 0 && matches[0].Start > leadIn {
		start = nextWord(runes, matches[0].Start-leadIn)
	}
	end := min(len(runes), start+MaxSnippetLength)
	if end < len(runes) {
		cut := end
		for cut > start && isWordRune(runes[cut]) && isWordRune(runes[cut-1]) {
			cut--
		}
		// Cutting back never drops the first match: a matched word that
		// runs past the end is cut inside, as a word longer than the snippet
		// is.
		first := len(matches) > 0 && matches[0].Start >= start && matches[0].Start < end
		if cut > start && (!first || cut > matches[0].Start) {
			end = cut
		}
	}
	for start < end && unicode.IsSpace(runes[start]) {
		start++
	}
	for end > start && unicode.IsSpace(runes[end-1]) {
		end--
	}
	snippet := Snippet{Text: string(runes[start:end])}
	for _, match := range matches {
		if match.Start >= start && match.Start < end {
			snippet.Matches = append(snippet.Matches, Span{Start: match.Start - start, End: min(match.End, end) - start})
		}
	}
	return snippet
}

// nextWord returns the start of the first word at or after position, or
// position itself when it already starts a word.
func nextWord(runes []rune, position int) int {
	if position <= 0 {
		return 0
	}
	for position < len(runes) && isWordRune(runes[position]) && isWordRune(runes[position-1]) {
		position++
	}
	for position < len(runes) && !isWordRune(runes[position]) {
		position++
	}
	return position
}

func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// words locates the runs of letters and digits.
func words(runes []rune) []Span {
	var spans []Span
	for i := 0; i < len(runes); {
		if !isWordRune(runes[i]) {
			i++
			continue
		}
		start := i
		for i < len(runes) && isWordRune(runes[i]) {
			i++
		}
		spans = append(spans, Span{Start: start, End: i})
	}
	return spans
}

// keywordTerms folds the words of the keywords that are long enough to mark.
func keywordTerms(keywords string) []string {
	var terms []string
	for _, word := range strings.FieldsFunc(keywords, func(r rune) bool { return !isWordRune(r) }) {
		if term := fold(word); len([]rune(term)) >= minMarkedTerm {
			terms = append(terms, term)
		}
	}
	return terms
}

func matchesAny(word string, terms []string) bool {
	for _, term := range terms {
		w, t := []rune(word), []rune(term)
		shared := 0
		for shared < len(w) && shared < len(t) && w[shared] == t[shared] {
			shared++
		}
		if shared >= minMarkedTerm && shared >= len(t)-2 {
			return true
		}
	}
	return false
}

// fold lowers a word and removes the accents of Latin letters.
func fold(word string) string {
	var folded strings.Builder
	for _, r := range strings.ToLower(word) {
		if plain, ok := unaccented[r]; ok {
			folded.WriteString(plain)
		} else {
			folded.WriteRune(r)
		}
	}
	return folded.String()
}

var unaccented = func() map[rune]string {
	table := map[rune]string{}
	for plain, accented := range map[string]string{
		"a": "àáâãäåāăą", "c": "çćĉċč", "d": "ďđ", "e": "èéêëēĕėęě", "g": "ĝğġģ", "h": "ĥħ",
		"i": "ìíîïĩīĭįı", "j": "ĵ", "k": "ķ", "l": "ĺļľŀł", "n": "ñńņňŉ", "o": "òóôõöøōŏő",
		"r": "ŕŗř", "s": "śŝşš", "t": "ţťŧ", "u": "ùúûüũūŭůűų", "w": "ŵ", "y": "ýÿŷ", "z": "źżž",
	} {
		for _, r := range accented {
			table[r] = plain
		}
	}
	table['æ'], table['œ'], table['ß'] = "ae", "oe", "ss"
	return table
}()
