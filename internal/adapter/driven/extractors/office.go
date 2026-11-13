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

// openPart checks that a document starts as a ZIP archive, reads the rest
// into memory, and opens the part that holds its text, through a reader that
// fails with ErrTooLarge past the expansion bound, whatever size the archive
// declares.
func openPart(ctx context.Context, content io.Reader, limits extraction.Limits, name string) (*zip.Reader, io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	magic := make([]byte, len(zipMagic))
	if _, err := io.ReadFull(content, magic); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, nil, fmt.Errorf("%w: not a ZIP archive", extraction.ErrCorrupted)
		}
		return nil, nil, err
	}
	if !bytes.Equal(magic, zipMagic) {
		return nil, nil, fmt.Errorf("%w: not a ZIP archive", extraction.ErrCorrupted)
	}
	rest, err := io.ReadAll(content)
	if err != nil {
		return nil, nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	data := append(magic, rest...)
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

// paragraphs collects the paragraphs of an XML part. A paragraph nested in
// another, such as a text box or a note, ends the text of the outer one so
// far, is a paragraph of its own, and the outer one goes on after it; each
// keeps its heading level. Runs of whitespace are collapsed.
type paragraphs struct {
	list     []extraction.Paragraph
	text     strings.Builder
	headings []int
}

func (p *paragraphs) flush() {
	heading := 0
	if len(p.headings) > 0 {
		heading = p.headings[len(p.headings)-1]
	}
	if text := strings.Join(strings.Fields(p.text.String()), " "); text != "" {
		p.list = append(p.list, extraction.Paragraph{Text: text, Heading: heading})
	}
	p.text.Reset()
}

func (p *paragraphs) open(heading int) {
	p.flush()
	p.headings = append(p.headings, heading)
}

func (p *paragraphs) close() {
	p.flush()
	if len(p.headings) > 0 {
		p.headings = p.headings[:len(p.headings)-1]
	}
}

func (p *paragraphs) inside() bool { return len(p.headings) > 0 }

func (p *paragraphs) setHeading(level int) {
	if len(p.headings) > 0 {
		p.headings[len(p.headings)-1] = level
	}
}

// tokens walks an XML part, checking for cancellation as it goes, and leaves
// out the subtrees skip names. A syntax error is a corrupted document; an
// expansion past the bound stays too large.
func tokens(ctx context.Context, part io.Reader, skip func(xml.Name) bool, visit func(xml.Token)) error {
	decoder := xml.NewDecoder(part)
	skipping := 0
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
		switch t := token.(type) {
		case xml.StartElement:
			if skipping > 0 || skip(t.Name) {
				skipping++
				continue
			}
		case xml.EndElement:
			if skipping > 0 {
				skipping--
				continue
			}
		default:
			if skipping > 0 {
				continue
			}
		}
		visit(token)
	}
}

// Namespaces of the parts read.
const (
	wordNamespace          = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"
	compatibilityNamespace = "http://schemas.openxmlformats.org/markup-compatibility/2006"
	odtOffice              = "urn:oasis:names:tc:opendocument:xmlns:office:1.0"
	odtText                = "urn:oasis:names:tc:opendocument:xmlns:text:1.0"
)

// headingStyle recognizes the built-in heading styles of word processors
// in the languages a style identifier is commonly written in: Heading1,
// Titre1, Überschrift1. Title is a level 1 heading.
var headingStyle = regexp.MustCompile(`(?i)^(?:heading|titre|t[ií]tulo|titolo|überschrift|kop)\s*([1-6])$`)

// DOCX extracts the paragraphs of word/document.xml, tables and text boxes
// included, with the headings their built-in styles mark. The fallback copy
// Word writes of a text box, deleted text and the source of a tracked move
// are left out, so moved text is read once, where it went.
type DOCX struct{}

func (DOCX) Extract(ctx context.Context, content io.Reader, limits extraction.Limits) (extraction.Text, error) {
	_, part, err := openPart(ctx, content, limits, "word/document.xml")
	if err != nil {
		return extraction.Text{}, err
	}
	defer part.Close()
	var collected paragraphs
	inText := false
	skip := func(name xml.Name) bool {
		return (name.Space == compatibilityNamespace && name.Local == "Fallback") || (name.Space == wordNamespace && name.Local == "moveFrom")
	}
	err = tokens(ctx, part, skip, func(token xml.Token) {
		switch t := token.(type) {
		case xml.StartElement:
			if t.Name.Space != wordNamespace {
				return
			}
			switch t.Name.Local {
			case "p":
				collected.open(0)
			case "t":
				inText = true
			case "tab", "br", "cr":
				collected.text.WriteByte(' ')
			case "pStyle":
				for _, attribute := range t.Attr {
					if attribute.Name.Local != "val" {
						continue
					}
					if strings.EqualFold(attribute.Value, "Title") {
						collected.setHeading(1)
					} else if match := headingStyle.FindStringSubmatch(attribute.Value); match != nil {
						level, _ := strconv.Atoi(match[1])
						collected.setHeading(level)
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
				collected.close()
			}
		case xml.CharData:
			if inText && collected.inside() {
				collected.text.Write(t)
			}
		}
	})
	if err != nil {
		return extraction.Text{}, err
	}
	collected.flush()
	return one(collected.list), nil
}

const odtMediaType = "application/vnd.oasis.opendocument.text"

// ODT extracts the paragraphs and headings of content.xml, with the level
// each heading declares; a note is a paragraph of its own. Comments, with
// their author and date, note citation marks, and the text change tracking
// keeps of a deletion are left out. Its mimetype
// part must name an OpenDocument text.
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
	skip := func(name xml.Name) bool {
		return (name.Space == odtOffice && (name.Local == "annotation" || name.Local == "annotation-end")) ||
			(name.Space == odtText && (name.Local == "note-citation" || name.Local == "tracked-changes"))
	}
	err = tokens(ctx, part, skip, func(token xml.Token) {
		switch t := token.(type) {
		case xml.StartElement:
			if t.Name.Space != odtText {
				return
			}
			switch t.Name.Local {
			case "p":
				collected.open(0)
			case "h":
				level := 1
				for _, attribute := range t.Attr {
					if attribute.Name.Local == "outline-level" {
						if declared, err := strconv.Atoi(attribute.Value); err == nil && declared >= 1 {
							level = min(declared, 6)
						}
					}
				}
				collected.open(level)
			case "s", "tab", "line-break":
				collected.text.WriteByte(' ')
			}
		case xml.EndElement:
			if t.Name.Space == odtText && (t.Name.Local == "p" || t.Name.Local == "h") {
				collected.close()
			}
		case xml.CharData:
			if collected.inside() {
				collected.text.Write(t)
			}
		}
	})
	if err != nil {
		return extraction.Text{}, err
	}
	collected.flush()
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
