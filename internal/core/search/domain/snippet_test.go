package domain

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// marked renders the matches of a snippet between brackets.
func marked(s Snippet) string {
	runes := []rune(s.Text)
	var out strings.Builder
	last := 0
	for _, span := range s.Matches {
		out.WriteString(string(runes[last:span.Start]) + "[" + string(runes[span.Start:span.End]) + "]")
		last = span.End
	}
	out.WriteString(string(runes[last:]))
	return out.String()
}

func TestNewSnippetMarksMatchesWithoutCaseOrAccents(t *testing.T) {
	for name, tc := range map[string]struct{ text, keywords, want string }{
		"exact":        {"The annual report is ready.", "report", "The annual [report] is ready."},
		"case":         {"The ANNUAL Report.", "annual report", "The [ANNUAL] [Report]."},
		"accents":      {"L'équipe a rendu les Rapports.", "equipe rapport", "L'[équipe] a rendu les [Rapports]."},
		"inflection":   {"She is running the reports.", "run report", "She is [running] the [reports]."},
		"ligature":     {"Une œuvre complète.", "oeuvre", "Une [œuvre] complète."},
		"short terms":  {"Le plan de la ville.", "le de plan", "Le [plan] de la ville."},
		"no match":     {"Nothing to see here.", "invoice", "Nothing to see here."},
		"html is raw":  {"<b>report</b> & more", "report", "<b>[report]</b> & more"},
		"repeated":     {"report, report and reports", "report", "[report], [report] and [reports]"},
		"short prefix": {"Rep. Smith filed the report.", "report", "Rep. Smith filed the [report]."},
		"long keyword": {"The reporting period.", "reports", "The [reporting] period."},
	} {
		if got := marked(NewSnippet(tc.text, tc.keywords)); got != tc.want {
			t.Errorf("%s = %q, want %q", name, got, tc.want)
		}
	}
}

func TestNewSnippetCutsAroundTheFirstMatchOnWordBoundaries(t *testing.T) {
	long := strings.Repeat("lorem ipsum dolor ", 30)
	text := long + "the hidden needle is here " + long
	snippet := NewSnippet(text, "needle")
	if n := utf8.RuneCountInString(snippet.Text); n > MaxSnippetLength || n < MaxSnippetLength-20 {
		t.Fatalf("snippet holds %d code points", n)
	}
	if len(snippet.Matches) != 1 || !strings.Contains(marked(snippet), "[needle]") {
		t.Fatalf("snippet = %q", marked(snippet))
	}
	// It starts and ends on whole words.
	for _, word := range []string{strings.Fields(snippet.Text)[0], strings.Fields(snippet.Text)[len(strings.Fields(snippet.Text))-1]} {
		if !strings.Contains(" lorem ipsum dolor the hidden needle is here ", " "+word+" ") {
			t.Fatalf("snippet cuts a word: %q", word)
		}
	}
	// A match at the end of a long text stays in the snippet.
	if end := NewSnippet(long+"final needle", "needle"); len(end.Matches) != 1 {
		t.Fatalf("a match at the end = %q", marked(end))
	}
	// Without a match, the snippet is the start of the text.
	if start := NewSnippet(long, "needle"); !strings.HasPrefix(start.Text, "lorem ipsum") || len(start.Matches) != 0 {
		t.Fatalf("no match = %q", start.Text)
	}
}

func TestNewSnippetHandlesMultibyteAndOverLongWords(t *testing.T) {
	text := strings.Repeat("é", 300)
	if snippet := NewSnippet(text, "x"); utf8.RuneCountInString(snippet.Text) != MaxSnippetLength || !utf8.ValidString(snippet.Text) {
		t.Fatalf("an over-long word = %d code points", utf8.RuneCountInString(snippet.Text))
	}
	accented := strings.Repeat("déjà vu ", 40) + "sésame ouvre-toi"
	snippet := NewSnippet(accented, "sesame")
	if !utf8.ValidString(snippet.Text) || utf8.RuneCountInString(snippet.Text) > MaxSnippetLength || !strings.Contains(marked(snippet), "[sésame]") {
		t.Fatalf("accented snippet = %q", marked(snippet))
	}
	for _, span := range snippet.Matches {
		if span.Start < 0 || span.End > utf8.RuneCountInString(snippet.Text) || span.Start >= span.End {
			t.Fatalf("span %+v out of range", span)
		}
	}
	if empty := NewSnippet("", "report"); empty.Text != "" || len(empty.Matches) != 0 {
		t.Fatalf("empty text = %+v", empty)
	}
}

// A matched word longer than what is left of the window is cut inside, and
// its span with it, never dropped.
func TestNewSnippetKeepsALongFirstMatchThatRunsPastTheEnd(t *testing.T) {
	long := strings.Repeat("a", MaxSnippetLength)
	for name, text := range map[string]string{
		"after a space":        " " + long + " trailing words here",
		"after a lead-in":      "some words before " + long + " and after",
		"after a long lead-in": strings.Repeat("lorem ipsum ", 10) + long + " and after",
	} {
		snippet := NewSnippet(text, "aaa")
		n := utf8.RuneCountInString(snippet.Text)
		if n == 0 || n > MaxSnippetLength || len(snippet.Matches) != 1 {
			t.Errorf("%s = %d code points, matches %+v", name, n, snippet.Matches)
			continue
		}
		if span := snippet.Matches[0]; span.End != n || span.Start >= span.End {
			t.Errorf("%s: span %+v of %d code points", name, span, n)
		}
	}
}
