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

// Markdown extracts a Markdown document: an ATX heading ("#" to "######")
// is a paragraph of its own with its level; the other lines form paragraphs
// as in plain text. The markup is kept as written.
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
	fenced := false
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fenced = !fenced
		}
		if level, title, ok := atxHeading(trimmed); ok && !fenced {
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

// atxHeading reads "## Title ##" as a level 2 heading "Title".
func atxHeading(line string) (int, string, bool) {
	level := 0
	for level < len(line) && line[level] == '#' {
		level++
	}
	if level == 0 || level > 6 || (level < len(line) && line[level] != ' ' && line[level] != '\t') {
		return 0, "", false
	}
	title := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(line[level:]), "#"))
	return level, title, true
}

// CSV extracts a table: each record is a paragraph of its fields, separated
// by " | ". Records may hold different numbers of fields, and quotes are read
// leniently, as spreadsheets write them.
type CSV struct{}

func (CSV) Extract(ctx context.Context, content io.Reader, _ extraction.Limits) (extraction.Text, error) {
	text, err := readText(ctx, content)
	if err != nil {
		return extraction.Text{}, err
	}
	reader := csv.NewReader(strings.NewReader(text))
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
		fields := make([]string, 0, len(record))
		for _, field := range record {
			if field = strings.TrimSpace(field); field != "" {
				fields = append(fields, field)
			}
		}
		if len(fields) > 0 {
			paragraphs = append(paragraphs, extraction.Paragraph{Text: strings.Join(fields, " | ")})
		}
	}
	return one(paragraphs), nil
}
