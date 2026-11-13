package extractors

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/beewii/rag/internal/core/sources/extraction"
)

var zipMagic = []byte("PK\x03\x04")

// openPart reads a ZIP document into memory and opens the part that holds
// its text, through a reader that fails with ErrTooLarge past the expansion
// bound, whatever size the archive declares.
func openPart(ctx context.Context, content io.Reader, limits extraction.Limits, name string) (*zip.Reader, io.ReadCloser, error) {
	data, err := io.ReadAll(content)
	if err != nil {
		return nil, nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if !bytes.HasPrefix(data, zipMagic) {
		return nil, nil, fmt.Errorf("%w: not a ZIP archive", extraction.ErrCorrupted)
	}
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, nil, fmt.Errorf("%w: unreadable archive", extraction.ErrCorrupted)
	}
	for _, file := range archive.File {
		if file.Name != name {
			continue
		}
		if file.UncompressedSize64 > uint64(limits.MaxExpanded) {
			return nil, nil, fmt.Errorf("%w: the text part expands past its bound", extraction.ErrTooLarge)
		}
		part, err := file.Open()
		if err != nil {
			return nil, nil, fmt.Errorf("%w: unreadable text part", extraction.ErrCorrupted)
		}
		return archive, &boundedPart{ReadCloser: part, left: limits.MaxExpanded}, nil
	}
	return nil, nil, fmt.Errorf("%w: no text part", extraction.ErrCorrupted)
}

// boundedPart stops a decompressed part at the expansion bound.
type boundedPart struct {
	io.ReadCloser
	left int64
}

func (p *boundedPart) Read(buffer []byte) (int, error) {
	if int64(len(buffer)) > p.left+1 {
		buffer = buffer[:p.left+1]
	}
	n, err := p.ReadCloser.Read(buffer)
	p.left -= int64(n)
	if p.left < 0 {
		return n, fmt.Errorf("%w: the text part expands past its bound", extraction.ErrTooLarge)
	}
	return n, err
}

// paragraphs collects the paragraphs of an XML part.
type paragraphs struct {
	list    []extraction.Paragraph
	text    strings.Builder
	heading int
}

func (p *paragraphs) end() {
	if text := strings.Join(strings.Fields(p.text.String()), " "); text != "" {
		p.list = append(p.list, extraction.Paragraph{Text: text, Heading: p.heading})
	}
	p.text.Reset()
	p.heading = 0
}

// tokens walks an XML part, checking for cancellation as it goes. A syntax
// error is a corrupted document; an expansion past the bound stays too
// large.
func tokens(ctx context.Context, part io.Reader, visit func(xml.Token)) error {
	decoder := xml.NewDecoder(part)
	for count := 0; ; count++ {
		if count%4096 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if errors.Is(err, extraction.ErrTooLarge) {
			return err
		}
		if err != nil {
			return fmt.Errorf("%w: malformed text part", extraction.ErrCorrupted)
		}
		visit(token)
	}
}

// Namespaces of the parts read.
const (
	wordNamespace = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"
	odtText       = "urn:oasis:names:tc:opendocument:xmlns:text:1.0"
)

// headingStyle recognizes the built-in heading styles of word processors
// in the languages a style identifier is commonly written in: Heading1,
// Titre1, Überschrift1. Title is a level 1 heading.
var headingStyle = regexp.MustCompile(`(?i)^(?:heading|titre|t[ií]tulo|titolo|überschrift|kop)\s*([1-6])$`)

// DOCX extracts the paragraphs of word/document.xml, tables included,
// with the headings their built-in styles mark.
type DOCX struct{}

func (DOCX) Extract(ctx context.Context, content io.Reader, limits extraction.Limits) (extraction.Text, error) {
	_, part, err := openPart(ctx, content, limits, "word/document.xml")
	if err != nil {
		return extraction.Text{}, err
	}
	defer part.Close()
	var collected paragraphs
	depth := 0
	inText := false
	err = tokens(ctx, part, func(token xml.Token) {
		switch t := token.(type) {
		case xml.StartElement:
			if t.Name.Space != wordNamespace {
				return
			}
			switch t.Name.Local {
			case "p":
				depth++
			case "t":
				inText = true
			case "tab":
				collected.text.WriteByte(' ')
			case "br", "cr":
				collected.text.WriteByte(' ')
			case "pStyle":
				for _, attribute := range t.Attr {
					if attribute.Name.Local != "val" {
						continue
					}
					if strings.EqualFold(attribute.Value, "Title") {
						collected.heading = 1
					} else if match := headingStyle.FindStringSubmatch(attribute.Value); match != nil {
						collected.heading, _ = strconv.Atoi(match[1])
					}
				}
			}
		case xml.EndElement:
			if t.Name.Space != wordNamespace {
				return
			}
			switch t.Name.Local {
			case "t":
				inText = false
			case "p":
				depth--
				if depth == 0 {
					collected.end()
				}
			}
		case xml.CharData:
			if inText {
				collected.text.Write(t)
			}
		}
	})
	if err != nil {
		return extraction.Text{}, err
	}
	return one(collected.list), nil
}

const odtMediaType = "application/vnd.oasis.opendocument.text"

// ODT extracts the paragraphs and headings of content.xml, with the level
// each heading declares. Its mimetype part must name an OpenDocument text.
type ODT struct{}

func (ODT) Extract(ctx context.Context, content io.Reader, limits extraction.Limits) (extraction.Text, error) {
	archive, part, err := openPart(ctx, content, limits, "content.xml")
	if err != nil {
		return extraction.Text{}, err
	}
	defer part.Close()
	if !odtMimetype(archive) {
		return extraction.Text{}, fmt.Errorf("%w: not an OpenDocument text", extraction.ErrCorrupted)
	}
	var collected paragraphs
	depth := 0
	err = tokens(ctx, part, func(token xml.Token) {
		switch t := token.(type) {
		case xml.StartElement:
			if t.Name.Space != odtText {
				return
			}
			switch t.Name.Local {
			case "p", "h":
				// A paragraph inside another, such as a note's, joins it
				// as a separate word.
				depth++
				if depth > 1 {
					collected.text.WriteByte(' ')
				}
				if depth == 1 && t.Name.Local == "h" {
					collected.heading = 1
					for _, attribute := range t.Attr {
						if attribute.Name.Local == "outline-level" {
							if level, err := strconv.Atoi(attribute.Value); err == nil && level >= 1 {
								collected.heading = min(level, 6)
							}
						}
					}
				}
			case "s":
				spaces := 1
				for _, attribute := range t.Attr {
					if attribute.Name.Local == "c" {
						if count, err := strconv.Atoi(attribute.Value); err == nil && count > 0 {
							spaces = min(count, 64)
						}
					}
				}
				collected.text.WriteString(strings.Repeat(" ", spaces))
			case "tab", "line-break":
				collected.text.WriteByte(' ')
			}
		case xml.EndElement:
			if t.Name.Space == odtText && (t.Name.Local == "p" || t.Name.Local == "h") {
				depth--
				if depth == 0 {
					collected.end()
				}
			}
		case xml.CharData:
			if depth > 0 {
				collected.text.Write(t)
			}
		}
	})
	if err != nil {
		return extraction.Text{}, err
	}
	return one(collected.list), nil
}

// odtMimetype reads the mimetype part of an OpenDocument archive, which is
// stored uncompressed and small.
func odtMimetype(archive *zip.Reader) bool {
	for _, file := range archive.File {
		if file.Name != "mimetype" {
			continue
		}
		if file.UncompressedSize64 > 256 {
			return false
		}
		part, err := file.Open()
		if err != nil {
			return false
		}
		defer part.Close()
		value, err := io.ReadAll(io.LimitReader(part, 256))
		return err == nil && strings.TrimSpace(string(value)) == odtMediaType
	}
	return false
}
