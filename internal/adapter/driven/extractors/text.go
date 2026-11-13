package extractors

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/beewii/rag/internal/core/sources/extraction"
)

// sniffBytes is how much of a text file is checked for binary content.
const sniffBytes = 8 << 10

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// readText reads a text document: UTF-8, its byte order mark dropped and
// invalid sequences replaced. A NUL byte in its first bytes is a binary file
// under a text name.
func readText(ctx context.Context, content io.Reader) (string, error) {
	data, err := io.ReadAll(content)
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if bytes.IndexByte(data[:min(len(data), sniffBytes)], 0) >= 0 {
		return "", fmt.Errorf("%w: binary content in a text document", extraction.ErrCorrupted)
	}
	data = bytes.TrimPrefix(data, utf8BOM)
	if !utf8.Valid(data) {
		data = bytes.ToValidUTF8(data, []byte("�"))
	}
	return strings.ReplaceAll(string(data), "\r\n", "\n"), nil
}

// one makes the single page of a document without pages.
func one(paragraphs []extraction.Paragraph) extraction.Text {
	return extraction.Text{Pages: []extraction.Page{{Paragraphs: paragraphs}}}
}

// blocks splits text into paragraphs at blank lines, joining the lines of a
// paragraph with a space.
func blocks(text string) []extraction.Paragraph {
	var paragraphs []extraction.Paragraph
	var lines []string
	flush := func() {
		if len(lines) > 0 {
			paragraphs = append(paragraphs, extraction.Paragraph{Text: strings.Join(lines, " ")})
			lines = nil
		}
	}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			flush()
			continue
		}
		lines = append(lines, line)
	}
	flush()
	return paragraphs
}

// Text extracts a plain text document: its paragraphs are separated by blank
// lines.
type Text struct{}

func (Text) Extract(ctx context.Context, content io.Reader, _ extraction.Limits) (extraction.Text, error) {
	text, err := readText(ctx, content)
	if err != nil {
		return extraction.Text{}, err
	}
	return one(blocks(text)), nil
}

// Markdown extracts a Markdown document: an ATX heading ("#" to "######",
// indented by three spaces at most, outside a fenced code block) is a
// paragraph of its own with its level; the other lines form paragraphs as in
// plain text. The markup is kept as written.
type Markdown struct{}

func (Markdown) Extract(ctx context.Context, content io.Reader, _ extraction.Limits) (extraction.Text, error) {
	text, err := readText(ctx, content)
	if err != nil {
		return extraction.Text{}, err
	}
	var paragraphs []extraction.Paragraph
	var body []string
	flush := func() {
		paragraphs = append(paragraphs, blocks(strings.Join(body, "\n"))...)
		body = nil
	}
	var fence string
	for _, line := range strings.Split(text, "\n") {
		if fence == "" {
			fence = openingFence(line)
		} else if closesFence(line, fence) {
			fence = ""
			body = append(body, line)
			continue
		}
		if level, title, ok := atxHeading(line); ok && fence == "" {
			flush()
			if title != "" {
				paragraphs = append(paragraphs, extraction.Paragraph{Text: title, Heading: level})
			}
			continue
		}
		body = append(body, line)
	}
	flush()
	return one(paragraphs), nil
}

// openingFence returns the fence a line opens: three or more backticks or
// tildes, indented by three spaces at most.
func openingFence(line string) string {
	line, ok := unindented(line)
	if !ok || len(line) < 3 || (line[0] != '`' && line[0] != '~') {
		return ""
	}
	n := 0
	for n < len(line) && line[n] == line[0] {
		n++
	}
	if n < 3 || (line[0] == '`' && strings.Contains(line[n:], "`")) {
		return ""
	}
	return line[:n]
}

// closesFence reports a line of at least as many of the fence characters,
// and nothing else.
func closesFence(line, fence string) bool {
	line, ok := unindented(line)
	line = strings.TrimSpace(line)
	return ok && len(line) >= len(fence) && strings.Trim(line, fence[:1]) == ""
}

// unindented removes up to three leading spaces; a line indented further, or
// by a tab, is a code block line.
func unindented(line string) (string, bool) {
	for i := 0; i < 4 && i < len(line); i++ {
		switch line[i] {
		case ' ':
			continue
		case '\t':
			return "", false
		default:
			return line[i:], true
		}
	}
	if strings.TrimSpace(line) == "" {
		return "", true
	}
	return "", len(line) < 4
}

// atxHeading reads "## Title ##" as a level 2 heading "Title". A closing run
// of "#" is dropped only after a space, so "# C#" keeps its title.
func atxHeading(line string) (int, string, bool) {
	line, ok := unindented(line)
	if !ok {
		return 0, "", false
	}
	line = strings.TrimRight(line, " \t")
	level := 0
	for level < len(line) && line[level] == '#' {
		level++
	}
	if level == 0 || level > 6 || (level < len(line) && line[level] != ' ' && line[level] != '\t') {
		return 0, "", false
	}
	title := strings.TrimSpace(line[level:])
	if closing := strings.TrimRight(title, "#"); closing == "" {
		title = ""
	} else if strings.HasSuffix(closing, " ") || strings.HasSuffix(closing, "\t") {
		title = strings.TrimSpace(closing)
	}
	return level, title, true
}

// CSV extracts a table: each record is a paragraph of its fields, separated
// by " | ", an empty field kept in its place; a record whose fields are all
// empty is left out. The separator is the comma, the semicolon or the tab
// that the first line holds the most of: spreadsheets set to French write
// semicolons. Records may hold different numbers of fields, and quotes are
// read leniently, as spreadsheets write them.
type CSV struct{}

func (CSV) Extract(ctx context.Context, content io.Reader, _ extraction.Limits) (extraction.Text, error) {
	text, err := readText(ctx, content)
	if err != nil {
		return extraction.Text{}, err
	}
	reader := csv.NewReader(strings.NewReader(text))
	reader.Comma = separator(text)
	reader.FieldsPerRecord, reader.LazyQuotes, reader.ReuseRecord = -1, true, true
	var paragraphs []extraction.Paragraph
	for {
		record, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return extraction.Text{}, fmt.Errorf("%w: unreadable table", extraction.ErrCorrupted)
		}
		if err := ctx.Err(); err != nil {
			return extraction.Text{}, err
		}
		fields := make([]string, len(record))
		blank := true
		for i, field := range record {
			fields[i] = strings.TrimSpace(field)
			blank = blank && fields[i] == ""
		}
		if !blank {
			paragraphs = append(paragraphs, extraction.Paragraph{Text: strings.Join(fields, " | ")})
		}
	}
	return one(paragraphs), nil
}

// separator picks the field separator from the first line of a table,
// outside quoted fields.
func separator(text string) rune {
	line, _, _ := strings.Cut(strings.TrimLeft(text, "\n"), "\n")
	counts := map[rune]int{}
	quoted := false
	for _, r := range line {
		switch {
		case r == '"':
			quoted = !quoted
		case !quoted && (r == ',' || r == ';' || r == '\t'):
			counts[r]++
		}
	}
	best := ','
	for _, candidate := range []rune{';', '\t'} {
		if counts[candidate] > counts[best] {
			best = candidate
		}
	}
	return best
}
