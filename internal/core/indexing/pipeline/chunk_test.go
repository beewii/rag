package pipeline

import (
	"errors"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/beewii/rag/internal/core/indexing/domain"
)

var testChunking = func() domain.Chunking {
	profile, _ := domain.LookupProfile("bekko-a25m-384-v1")
	return profile.Chunking
}()

func words(n int, word string) string {
	return strings.TrimSpace(strings.Repeat(word+" ", n))
}

func text(pages ...[]Paragraph) Text {
	var t Text
	for _, paragraphs := range pages {
		t.Pages = append(t.Pages, Page{Paragraphs: paragraphs})
	}
	return t
}

// checkBounds asserts what every passage must hold: a valid identifier, a
// trimmed text within the word and byte bounds, in valid UTF-8.
func checkBounds(t *testing.T, passages []domain.Passage) {
	t.Helper()
	id := regexp.MustCompile(`^[0-9]+-p[0-9]+$`)
	for i, passage := range passages {
		if !id.MatchString(passage.ID) {
			t.Fatalf("passage %d has identifier %q", i, passage.ID)
		}
		if passage.Text != strings.TrimSpace(passage.Text) || passage.Text == "" {
			t.Fatalf("passage %d is blank or untrimmed", i)
		}
		if n := len(strings.Fields(passage.Text)); n > testChunking.MaxWords {
			t.Fatalf("passage %d holds %d words", i, n)
		}
		if len(passage.Text) > testChunking.MaxBytes || !utf8.ValidString(passage.Text) {
			t.Fatalf("passage %d holds %d bytes, valid UTF-8 %t", i, len(passage.Text), utf8.ValidString(passage.Text))
		}
	}
}

func TestChunkEmptyAndHeadingOnlyTexts(t *testing.T) {
	for name, input := range map[string]Text{
		"no page":           {},
		"blank page":        text([]Paragraph{{Text: "  \n "}}),
		"headings only":     text([]Paragraph{{Text: "Title", Heading: 1}, {Text: "Part", Heading: 2}}),
		"empty pages":       text(nil, nil),
		"heading then none": text([]Paragraph{{Text: "Annex", Heading: 1}}, nil),
	} {
		passages, err := Chunk(input, testChunking, 100)
		if err != nil || len(passages) != 0 {
			t.Fatalf("%s: %d passages, %v, want none", name, len(passages), err)
		}
	}
}

func TestChunkJoinsParagraphsUnderTheirHeadingPath(t *testing.T) {
	passages, err := Chunk(text(
		[]Paragraph{{Text: "Contract", Heading: 1}, {Text: "Terms", Heading: 2}, {Text: "First clause."}},
		// A page break does not cut a passage; a page with only a heading
		// adds to the path of what follows.
		[]Paragraph{{Text: "Second  clause,\nwrapped."}},
		[]Paragraph{{Text: "Termination", Heading: 2}},
		[]Paragraph{{Text: "Notice is due."}},
	), testChunking, 100)
	if err != nil {
		t.Fatal(err)
	}
	checkBounds(t, passages)
	want := []domain.Passage{
		{ID: "1-p1", Text: "Contract > Terms\nFirst clause.\n\nSecond clause, wrapped."},
		{ID: "2-p4", Text: "Contract > Termination\nNotice is due."},
	}
	if len(passages) != len(want) {
		t.Fatalf("passages = %+v", passages)
	}
	for i := range want {
		if passages[i].ID != want[i].ID || passages[i].Text != want[i].Text {
			t.Fatalf("passage %d = %+v, want %+v", i, passages[i], want[i])
		}
	}
}

func TestChunkStartsAPassageWhenTheBoundsWouldPass(t *testing.T) {
	passages, err := Chunk(text([]Paragraph{{Text: words(200, "alpha")}, {Text: words(200, "beta")}}), testChunking, 100)
	if err != nil {
		t.Fatal(err)
	}
	checkBounds(t, passages)
	if len(passages) != 2 || !strings.HasPrefix(passages[1].Text, "beta") {
		t.Fatalf("two paragraphs of 200 words = %d passages", len(passages))
	}
}

func TestChunkCutsALongParagraphAtSentencesWithOverlap(t *testing.T) {
	var sentences []string
	for range 100 {
		sentences = append(sentences, "One two three four five six seven eight nine ten.")
	}
	passages, err := Chunk(text([]Paragraph{{Text: strings.Join(sentences, " ")}}), testChunking, 100)
	if err != nil {
		t.Fatal(err)
	}
	checkBounds(t, passages)
	if len(passages) < 4 {
		t.Fatalf("a paragraph of 1000 words gave %d passages", len(passages))
	}
	for i, passage := range passages {
		if !strings.HasSuffix(passage.Text, ".") {
			t.Fatalf("passage %d does not end at a sentence", i)
		}
		if i > 0 {
			previous := strings.Fields(passages[i-1].Text)
			overlap := strings.Join(previous[len(previous)-testChunking.OverlapWords:], " ")
			if !strings.HasPrefix(passage.Text, overlap) {
				t.Fatalf("passage %d does not start with the last %d words of the previous one", i, testChunking.OverlapWords)
			}
		}
	}
}

func TestChunkBoundsBytesUnderTheWordBound(t *testing.T) {
	// 200 words of 20 bytes: under 300 words, over 1,800 bytes.
	long := words(200, strings.Repeat("x", 19))
	passages, err := Chunk(text([]Paragraph{{Text: "Heading", Heading: 1}, {Text: long}}), testChunking, 100)
	if err != nil {
		t.Fatal(err)
	}
	checkBounds(t, passages)
	if len(passages) < 3 {
		t.Fatalf("4,000 bytes gave %d passages", len(passages))
	}
	for i, passage := range passages {
		if !strings.HasPrefix(passage.Text, "Heading\n") {
			t.Fatalf("passage %d lost its heading path", i)
		}
	}
}

func TestChunkCutsOneLongTokenAtCharacterBoundaries(t *testing.T) {
	token := strings.Repeat("é", 2000) // 4,000 bytes, no space
	passages, err := Chunk(text([]Paragraph{{Text: token}}), testChunking, 100)
	if err != nil {
		t.Fatal(err)
	}
	checkBounds(t, passages)
	var joined strings.Builder
	for _, passage := range passages {
		joined.WriteString(passage.Text)
	}
	if len(passages) < 3 || joined.String() != token {
		t.Fatalf("a 4,000-byte token gave %d passages that do not rebuild it", len(passages))
	}
}

func TestChunkKeepsTheNearestHeadingsWithinTheirBound(t *testing.T) {
	far, near := strings.Repeat("a", 150), strings.Repeat("b", 150)
	passages, err := Chunk(text([]Paragraph{{Text: far, Heading: 1}, {Text: near, Heading: 2}, {Text: "Body."}}), testChunking, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(passages) != 1 || passages[0].Text != near+"\nBody." {
		t.Fatalf("passage = %q, want the nearest heading only", passages[0].Text)
	}
	alone := strings.Repeat("c", 500)
	passages, err = Chunk(text([]Paragraph{{Text: alone, Heading: 1}, {Text: "Body."}}), testChunking, 100)
	if err != nil {
		t.Fatal(err)
	}
	if path, _, _ := strings.Cut(passages[0].Text, "\n"); len(path) != testChunking.HeadingPathBytes {
		t.Fatalf("a long heading kept %d bytes, want %d", len(path), testChunking.HeadingPathBytes)
	}
}

func TestChunkNumbersPassagesByPositionAndFirstPage(t *testing.T) {
	// An OCR document: one long paragraph per page.
	var pages [][]Paragraph
	for range 3 {
		pages = append(pages, []Paragraph{{Text: words(250, "scan")}})
	}
	first, err := Chunk(text(pages...), testChunking, 100)
	if err != nil {
		t.Fatal(err)
	}
	checkBounds(t, first)
	if len(first) != 3 || first[0].ID != "1-p1" || first[1].ID != "2-p2" || first[2].ID != "3-p3" {
		t.Fatalf("passages = %+v", first)
	}
	again, _ := Chunk(text(pages...), testChunking, 100)
	for i := range first {
		if first[i].ID != again[i].ID || first[i].Text != again[i].Text {
			t.Fatal("chunking the same text twice gave other passages")
		}
	}
}

func TestChunkRefusesTooManyPassages(t *testing.T) {
	var paragraphs []Paragraph
	for range 4 {
		paragraphs = append(paragraphs, Paragraph{Text: "Section", Heading: 1}, Paragraph{Text: "Body."})
	}
	if _, err := Chunk(text(paragraphs), testChunking, 4); err != nil {
		t.Fatalf("4 passages under a bound of 4 = %v", err)
	}
	if _, err := Chunk(text(paragraphs), testChunking, 3); !errors.Is(err, ErrTooManyPassages) {
		t.Fatalf("4 passages under a bound of 3 = %v, want ErrTooManyPassages", err)
	}
}

func TestChunkStopsAHugeParagraphAtThePassageBound(t *testing.T) {
	// Long words fit few to a passage: without the overlap bound, each piece
	// would move on by one word.
	huge := words(200_000, strings.Repeat("w", 200))
	passages, err := Chunk(text([]Paragraph{{Text: huge}}), testChunking, 50)
	if !errors.Is(err, ErrTooManyPassages) || passages != nil {
		t.Fatalf("a huge paragraph = %d passages, %v, want ErrTooManyPassages", len(passages), err)
	}
	// Under the bound, each piece moves on by at least half of itself.
	some := words(80, strings.Repeat("w", 200))
	passages, err = Chunk(text([]Paragraph{{Text: some}}), testChunking, 100)
	if err != nil {
		t.Fatal(err)
	}
	checkBounds(t, passages)
	if len(passages) > 2*80*201/testChunking.MaxBytes+2 {
		t.Fatalf("80 long words gave %d passages", len(passages))
	}
}
