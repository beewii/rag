package pipeline

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/beewii/rag/internal/core/indexing/domain"
)

// headingSeparator joins the headings of a heading path.
const headingSeparator = " > "

// Chunk splits a text into the passages of a profile, in memory, without
// vectors. Paragraphs are read in order across pages: a heading starts a
// passage and becomes part of the heading path, and paragraphs join the
// current passage while it stays within the word and byte bounds. A
// paragraph too long for one passage is cut at sentence ends, or at word
// boundaries, and its pieces share OverlapWords words; a word too long for
// one passage is cut at a character boundary. The text of a passage is its
// heading path on one line, then its paragraphs. A passage is identified by
// its position and its first page, such as 12-p3. A text without any
// paragraph outside headings has no passage. More than maxPassages passages
// is ErrTooManyPassages.
func Chunk(text Text, chunking domain.Chunking, maxPassages int) ([]domain.Passage, error) {
	c := chunker{chunking: chunking, max: maxPassages}
	for number, page := range text.Pages {
		for _, paragraph := range page.Paragraphs {
			body := strings.Join(strings.Fields(paragraph.Text), " ")
			if body == "" {
				continue
			}
			if paragraph.Heading > 0 {
				c.flush()
				c.heading(min(paragraph.Heading, 6), body)
				continue
			}
			c.paragraph(number+1, body)
			if c.err != nil {
				return nil, c.err
			}
		}
	}
	c.flush()
	return c.passages, c.err
}

type chunker struct {
	chunking domain.Chunking
	max      int
	// headings holds the current heading of each level, 1 to 6.
	headings [6]string
	// path is the heading path of the passage in progress.
	path      string
	body      []string
	words     int
	bytes     int
	firstPage int
	passages  []domain.Passage
	err       error
}

func (c *chunker) heading(level int, text string) {
	c.headings[level-1] = text
	for deeper := level; deeper < len(c.headings); deeper++ {
		c.headings[deeper] = ""
	}
	c.path = c.headingPath()
}

// headingPath keeps the nearest headings within HeadingPathBytes: the
// farthest go first, and a nearest heading too long alone is cut.
func (c *chunker) headingPath() string {
	var headings []string
	for _, heading := range c.headings {
		if heading != "" {
			headings = append(headings, heading)
		}
	}
	for len(headings) > 1 && len(strings.Join(headings, headingSeparator)) > c.chunking.HeadingPathBytes {
		headings = headings[1:]
	}
	if len(headings) == 0 {
		return ""
	}
	return cutBytes(strings.Join(headings, headingSeparator), c.chunking.HeadingPathBytes)
}

// budget is what a passage body may hold under the current heading path.
func (c *chunker) budget() (words, bytes int) {
	words, bytes = c.chunking.MaxWords, c.chunking.MaxBytes
	if c.path != "" {
		words -= len(strings.Fields(c.path))
		bytes -= len(c.path) + 1
	}
	return max(words, 1), max(bytes, 1)
}

func (c *chunker) paragraph(page int, text string) {
	maxWords, maxBytes := c.budget()
	words := strings.Fields(text)
	separator := 0
	if len(c.body) > 0 {
		separator = 2
	}
	if len(words) <= maxWords && len(text) <= maxBytes {
		if c.words+len(words) > maxWords || c.bytes+separator+len(text) > maxBytes {
			c.flush()
			separator = 0
		}
		if len(c.body) == 0 {
			c.firstPage = page
		}
		c.body = append(c.body, text)
		c.words += len(words)
		c.bytes += separator + len(text)
		return
	}
	c.flush()
	c.pieces(words, maxWords, maxBytes, func(piece string) bool {
		c.body, c.words, c.bytes, c.firstPage = []string{piece}, 0, len(piece), page
		c.flush()
		return c.err == nil
	})
}

// pieces cuts the words of one long paragraph into pieces within the
// bounds, preferring a sentence end, and hands each to emit as it is cut, so
// that the passage bound stops a huge paragraph early. Two pieces share
// OverlapWords words, at most half of a piece, so each piece moves on by at
// least half its length.
func (c *chunker) pieces(words []string, maxWords, maxBytes int, emit func(string) bool) {
	for start := 0; start < len(words); {
		end, size := start, 0
		for end < len(words) && end-start < maxWords {
			added := len(words[end])
			if end > start {
				added++
			}
			if size+added > maxBytes {
				break
			}
			size += added
			end++
		}
		if end == start {
			// One word longer than a passage: cut at character boundaries.
			for rest := words[start]; rest != ""; {
				piece := cutBytes(rest, maxBytes)
				if !emit(piece) {
					return
				}
				rest = rest[len(piece):]
			}
			start++
			continue
		}
		if end < len(words) {
			for cut := end; cut > start+c.chunking.OverlapWords; cut-- {
				if strings.ContainsAny(words[cut-1][len(words[cut-1])-1:], ".!?") {
					end = cut
					break
				}
			}
		}
		if !emit(strings.Join(words[start:end], " ")) || end == len(words) {
			return
		}
		next := end - min(c.chunking.OverlapWords, (end-start)/2)
		if next <= start {
			next = end
		}
		start = next
	}
}

func (c *chunker) flush() {
	if len(c.body) == 0 || c.err != nil {
		c.body, c.words, c.bytes = nil, 0, 0
		return
	}
	text := strings.Join(c.body, "\n\n")
	if c.path != "" {
		text = c.path + "\n" + text
	}
	c.body, c.words, c.bytes = nil, 0, 0
	if len(c.passages) == c.max {
		c.err = ErrTooManyPassages
		return
	}
	c.passages = append(c.passages, domain.Passage{
		ID:   fmt.Sprintf("%d-p%d", len(c.passages)+1, c.firstPage),
		Text: strings.TrimSpace(text),
	})
}

// cutBytes returns the longest prefix of text within limit bytes that ends
// on a character boundary.
func cutBytes(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	if cut == 0 {
		_, size := utf8.DecodeRuneInString(text)
		return text[:size]
	}
	return text[:cut]
}
