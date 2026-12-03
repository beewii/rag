package extractors

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/beewii/rag/internal/core/sources/extraction"
)

var limits = extraction.Limits{MaxBytes: 1 << 20, MaxExpanded: 4 << 20}

func paragraphsOf(t *testing.T, text extraction.Text) []extraction.Paragraph {
	t.Helper()
	if len(text.Pages) != 1 || text.OCR {
		t.Fatalf("text = %+v, want one page without OCR", text)
	}
	return text.Pages[0].Paragraphs
}

func extract(t *testing.T, extractor extraction.Extractor, content []byte) ([]extraction.Paragraph, error) {
	t.Helper()
	text, err := extractor.Extract(context.Background(), bytes.NewReader(content), limits)
	if err != nil {
		return nil, err
	}
	return paragraphsOf(t, text), nil
}

func wantParagraphs(t *testing.T, got []extraction.Paragraph, want ...extraction.Paragraph) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("paragraphs = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("paragraph %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func p(text string) extraction.Paragraph { return extraction.Paragraph{Text: text} }
func h(level int, text string) extraction.Paragraph {
	return extraction.Paragraph{Text: text, Heading: level}
}

func TestTextSplitsParagraphsAtBlankLines(t *testing.T) {
	got, err := extract(t, Text{}, []byte("\xEF\xBB\xBFFirst line\r\nstill first\r\n\r\n\n  Second  \nbad \xff byte\n"))
	if err != nil {
		t.Fatal(err)
	}
	wantParagraphs(t, got, p("First line still first"), p("Second bad � byte"))
	if got, err := extract(t, Text{}, nil); err != nil || len(got) != 0 {
		t.Fatalf("empty text = %+v, %v", got, err)
	}
}

func TestMarkdownKeepsItsHeadings(t *testing.T) {
	source := "# Policy\n\nIntro *text*\non two lines.\n\n## Scope ##\n- item\n```\n# not a heading\n```\n####### seven\n#hashtag\n###\n"
	got, err := extract(t, Markdown{}, []byte(source))
	if err != nil {
		t.Fatal(err)
	}
	wantParagraphs(t, got, h(1, "Policy"), p("Intro *text* on two lines."), h(2, "Scope"),
		p("- item ``` # not a heading ``` ####### seven #hashtag"))
}

func TestCSVReadsEachRecord(t *testing.T) {
	got, err := extract(t, CSV{}, []byte("name,amount\nAda,\"4,242\"\n,,\nBob,,extra\nlazy \"quote\",1\n"))
	if err != nil {
		t.Fatal(err)
	}
	// An empty field keeps its place; a record of empty fields is left out.
	wantParagraphs(t, got, p("name | amount"), p("Ada | 4,242"), p("Bob |  | extra"), p(`lazy "quote" | 1`))
}

func TestTextFormatsRefuseBinaryContent(t *testing.T) {
	for _, extractor := range []extraction.Extractor{Text{}, Markdown{}, CSV{}} {
		if _, err := extract(t, extractor, []byte("%PDF-1.7\x00\x01binary")); !errors.Is(err, extraction.ErrCorrupted) {
			t.Errorf("%T on binary content = %v", extractor, err)
		}
	}
}

// archive builds a ZIP document from its parts, in order.
func archive(t *testing.T, parts ...[2]string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for _, part := range parts {
		method := zip.Deflate
		if part[0] == "mimetype" {
			method = zip.Store
		}
		file, err := writer.CreateHeader(&zip.FileHeader{Name: part[0], Method: method})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(file, part[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

const wordDocument = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
<w:body>
<w:p><w:pPr><w:pStyle w:val="Title"/></w:pPr><w:r><w:t>Annual report</w:t></w:r></w:p>
<w:p><w:pPr><w:pStyle w:val="Titre2"/></w:pPr><w:r><w:t>Résumé</w:t></w:r></w:p>
<w:p><w:r><w:t xml:space="preserve">Hel</w:t></w:r><w:r><w:t>lo</w:t></w:r><w:r><w:tab/><w:t>world</w:t><w:br/><w:t>again</w:t></w:r></w:p>
<w:p><w:r><w:t>kept</w:t></w:r><w:del w:id="1" w:author="Hugo Marchetti"><w:r><w:delText>deleted</w:delText></w:r></w:del></w:p>
<w:tbl><w:tr><w:tc><w:p><w:r><w:t>cell one</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>cell two</w:t></w:r></w:p></w:tc></w:tr></w:tbl>
<w:p><w:pPr><w:pStyle w:val="Heading7"/></w:pPr><w:r><w:t>not a heading level</w:t></w:r></w:p>
</w:body>
</w:document>`

func TestDOCXReadsParagraphsTablesAndHeadings(t *testing.T) {
	document := archive(t, [2]string{"[Content_Types].xml", "<Types/>"}, [2]string{"word/document.xml", wordDocument},
		[2]string{"word/header1.xml", `<w:hdr xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:p><w:r><w:t>Confidential</w:t></w:r></w:p></w:hdr>`})
	got, err := extract(t, DOCX{}, document)
	if err != nil {
		t.Fatal(err)
	}
	wantParagraphs(t, got, h(1, "Annual report"), h(2, "Résumé"), p("Hello world again"), p("kept"), p("cell one"), p("cell two"), p("not a heading level"))
}

const odtContent = `<?xml version="1.0" encoding="UTF-8"?>
<office:document-content xmlns:office="urn:oasis:names:tc:opendocument:xmlns:office:1.0" xmlns:text="urn:oasis:names:tc:opendocument:xmlns:text:1.0">
<office:body><office:text>
<text:h text:outline-level="1">Policy</text:h>
<text:h text:outline-level="9">Deep</text:h>
<text:p>Two<text:s text:c="3"/>spaces, a<text:tab/>tab and <text:span>a span</text:span>.</text:p>
<text:list><text:list-item><text:p>An item<text:note><text:note-body><text:p>its note</text:p></text:note-body></text:note></text:p></text:list-item></text:list>
<text:p/>
</office:text></office:body>
</office:document-content>`

func odt(t *testing.T, mimetype, content string) []byte {
	return archive(t, [2]string{"mimetype", mimetype}, [2]string{"content.xml", content})
}

func TestODTReadsParagraphsAndHeadingLevels(t *testing.T) {
	got, err := extract(t, ODT{}, odt(t, odtMediaType, odtContent))
	if err != nil {
		t.Fatal(err)
	}
	wantParagraphs(t, got, h(1, "Policy"), h(6, "Deep"), p("Two spaces, a tab and a span."), p("An item"), p("its note"))
}

func TestCorruptedDocumentsAreRefused(t *testing.T) {
	words := archive(t, [2]string{"word/document.xml", wordDocument})
	for name, tc := range map[string]struct {
		extractor extraction.Extractor
		content   []byte
	}{
		"DOCX that is not a ZIP":     {DOCX{}, []byte("PK not really a zip")},
		"DOCX starting elsewhere":    {DOCX{}, append([]byte("garbage"), words...)},
		"DOCX cut short":             {DOCX{}, words[:len(words)/2]},
		"DOCX without its text part": {DOCX{}, archive(t, [2]string{"word/other.xml", "<x/>"})},
		"DOCX with broken XML":       {DOCX{}, archive(t, [2]string{"word/document.xml", "<w:document><w:p>"})},
		"ODT of another kind":        {ODT{}, odt(t, "application/vnd.oasis.opendocument.spreadsheet", odtContent)},
		"ODT without mimetype":       {ODT{}, archive(t, [2]string{"content.xml", odtContent})},
		"ODT with broken XML":        {ODT{}, odt(t, odtMediaType, "<office:document-content><text:p>")},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := extract(t, tc.extractor, tc.content); !errors.Is(err, extraction.ErrCorrupted) {
				t.Fatalf("err = %v, want corrupted", err)
			}
		})
	}
}

func TestATextPartPastTheExpansionBoundIsRefused(t *testing.T) {
	// One mebibyte of the same paragraph compresses to a few kilobytes.
	body := strings.Repeat(`<w:p><w:r><w:t>aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa</w:t></w:r></w:p>`, 1<<20/64)
	bomb := archive(t, [2]string{"word/document.xml", `<w:document xmlns:w="` + wordNamespace + `"><w:body>` + body + `</w:body></w:document>`})
	if len(bomb) > 64<<10 {
		t.Fatalf("the fixture is %d bytes, not a bomb", len(bomb))
	}
	small := extraction.Limits{MaxBytes: 1 << 20, MaxExpanded: 256 << 10}
	if _, err := (DOCX{}).Extract(context.Background(), bytes.NewReader(bomb), small); !errors.Is(err, extraction.ErrTooLarge) {
		t.Fatalf("DOCX bomb = %v", err)
	}
	odtBomb := odt(t, odtMediaType, `<office:document-content xmlns:office="o" xmlns:text="`+odtText+`">`+strings.Repeat("<text:p>aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa</text:p>", 1<<20/64)+`</office:document-content>`)
	if _, err := (ODT{}).Extract(context.Background(), bytes.NewReader(odtBomb), small); !errors.Is(err, extraction.ErrTooLarge) {
		t.Fatalf("ODT bomb = %v", err)
	}
	// Just under the bound, the same document is read.
	if text, err := (DOCX{}).Extract(context.Background(), bytes.NewReader(bomb), extraction.Limits{MaxBytes: 1 << 20, MaxExpanded: 2 << 20}); err != nil || len(text.Pages[0].Paragraphs) != 1<<20/64 {
		t.Fatalf("DOCX under its bound = %v", err)
	}
}

// failingReader stands for the bounded stream of the pipeline once a
// document passes its size bound.
type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, extraction.ErrTooLarge }

func TestEveryExtractorStopsAtTheBoundOfItsStream(t *testing.T) {
	for _, route := range Routes() {
		if _, err := route.Extractor.Extract(context.Background(), failingReader{}, limits); !errors.Is(err, extraction.ErrTooLarge) {
			t.Errorf("%s on an oversized stream = %v", route.Format, err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := route.Extractor.Extract(ctx, strings.NewReader("text"), limits); !errors.Is(err, context.Canceled) {
			t.Errorf("%s once canceled = %v", route.Format, err)
		}
	}
}

func TestErrorsNeverQuoteContent(t *testing.T) {
	secret := "salary of Ada 4242"
	for _, tc := range []struct {
		extractor extraction.Extractor
		content   []byte
	}{
		{Text{}, []byte(secret + "\x00")},
		{DOCX{}, archive(t, [2]string{"word/document.xml", "<w:p>" + secret})},
		{ODT{}, odt(t, odtMediaType, "<text:p>"+secret)},
	} {
		_, err := extract(t, tc.extractor, tc.content)
		if err == nil || strings.Contains(err.Error(), "Ada") {
			t.Errorf("%T error = %v", tc.extractor, err)
		}
	}
}

func TestRoutesFindEachFormat(t *testing.T) {
	router := extraction.NewRouter(Routes()...)
	for _, tc := range []struct {
		contentType, path string
		want              extraction.Format
	}{
		{"text/plain; charset=utf-8", "a", FormatText},
		{"", "notes.MD", FormatMarkdown},
		{"text/csv", "a", FormatCSV},
		{"application/octet-stream", "report.docx", FormatDOCX},
		{"application/vnd.oasis.opendocument.text", "a", FormatODT},
	} {
		if route, ok := router.Find(tc.contentType, tc.path); !ok || route.Format != tc.want {
			t.Errorf("Find(%q, %q) = %q, %t", tc.contentType, tc.path, route.Format, ok)
		}
	}
	if _, ok := router.Find("application/pdf", "scan.pdf"); ok {
		t.Error("this package routes PDF, which the OCR adapter extracts")
	}
}

func TestNoExtractorWritesAFile(t *testing.T) {
	temporary, working := t.TempDir(), t.TempDir()
	t.Setenv("TMPDIR", temporary)
	t.Chdir(working)
	for _, tc := range []struct {
		extractor extraction.Extractor
		content   []byte
	}{
		{Text{}, []byte("text")},
		{DOCX{}, archive(t, [2]string{"word/document.xml", wordDocument})},
		{ODT{}, odt(t, odtMediaType, odtContent)},
		{DOCX{}, []byte("PK broken")},
	} {
		_, _ = extract(t, tc.extractor, tc.content)
	}
	for _, dir := range []string{temporary, working} {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 0 {
			t.Fatalf("%s holds %d entries, %v", dir, len(entries), err)
		}
	}
}

// A part whose header understates its size is still stopped at the bound.
func TestABoundedPartStopsWhateverItsHeaderSays(t *testing.T) {
	part := &boundedPart{ReadCloser: io.NopCloser(strings.NewReader(strings.Repeat("a", 100))), left: 10}
	data, err := io.ReadAll(part)
	if !errors.Is(err, extraction.ErrTooLarge) || len(data) > 11 {
		t.Fatalf("read %d bytes, %v", len(data), err)
	}
	exact := &boundedPart{ReadCloser: io.NopCloser(strings.NewReader(strings.Repeat("a", 10))), left: 10}
	if data, err := io.ReadAll(exact); err != nil || len(data) != 10 {
		t.Fatalf("at the bound: %d bytes, %v", len(data), err)
	}
}

func TestMarkdownFencesAndHeadingsFollowCommonMark(t *testing.T) {
	source := strings.Join([]string{
		"# C#",
		"## Issue #123#",
		"### Closed ###",
		"````",
		"```",
		"# inside a longer fence",
		"```",
		"````",
		"~~~",
		"```",
		"# inside a tilde fence",
		"~~~",
		"    # indented code",
		"\t# tab code",
		"   # Three spaces",
		"",
	}, "\n")
	got, err := extract(t, Markdown{}, []byte(source))
	if err != nil {
		t.Fatal(err)
	}
	wantParagraphs(t, got, h(1, "C#"), h(2, "Issue #123#"), h(3, "Closed"),
		p("```` ``` # inside a longer fence ``` ```` ~~~ ``` # inside a tilde fence ~~~ # indented code # tab code"), h(1, "Three spaces"))
}

func TestDOCXTextBoxesAreParagraphsOfTheirOwn(t *testing.T) {
	document := `<w:document xmlns:w="` + wordNamespace + `" xmlns:mc="` + compatibilityNamespace + `"><w:body>
<w:p><w:pPr><w:pStyle w:val="Heading1"/></w:pPr><w:r><w:t xml:space="preserve">Before </w:t></w:r>
<mc:AlternateContent><mc:Choice><w:txbxContent><w:p><w:pPr><w:pStyle w:val="Heading3"/></w:pPr><w:r><w:t>Inside</w:t></w:r></w:p></w:txbxContent></mc:Choice>
<mc:Fallback><w:txbxContent><w:p><w:r><w:t>Inside</w:t></w:r></w:p></w:txbxContent></mc:Fallback></mc:AlternateContent>
<w:r><w:t>After</w:t></w:r></w:p>
</w:body></w:document>`
	got, err := extract(t, DOCX{}, archive(t, [2]string{"word/document.xml", document}))
	if err != nil {
		t.Fatal(err)
	}
	wantParagraphs(t, got, h(1, "Before"), h(3, "Inside"), h(1, "After"))
}

func TestODTLeavesCommentsAndCitationsOut(t *testing.T) {
	content := `<office:document-content xmlns:office="` + odtOffice + `" xmlns:text="` + odtText + `" xmlns:dc="http://purl.org/dc/elements/1.1/"><office:body><office:text>
<text:p>Budget<office:annotation><dc:creator>Hugo Marchetti</dc:creator><dc:date>2026-10-01</dc:date><text:p>À revoir avec la DRH</text:p></office:annotation> validé<text:note><text:note-citation>1</text:note-citation><text:note-body><text:p>Voir annexe.</text:p></text:note-body></text:note> en comité.</text:p>
<office:annotation><dc:creator>Inès Carvalho</dc:creator><text:p>Comment between paragraphs</text:p></office:annotation>
<text:p>Fin.</text:p>
</office:text></office:body></office:document-content>`
	got, err := extract(t, ODT{}, odt(t, odtMediaType, content))
	if err != nil {
		t.Fatal(err)
	}
	wantParagraphs(t, got, p("Budget validé"), p("Voir annexe."), p("en comité."), p("Fin."))
}

func TestCSVFindsItsSeparator(t *testing.T) {
	for name, source := range map[string]string{
		"semicolon": "nom;montant;note\nAda;\"4,242\";bonne, très\n",
		"tab":       "nom\tmontant\tnote\nAda\t4,242\tbonne, très\n",
	} {
		t.Run(name, func(t *testing.T) {
			got, err := extract(t, CSV{}, []byte(source))
			if err != nil {
				t.Fatal(err)
			}
			wantParagraphs(t, got, p("nom | montant | note"), p("Ada | 4,242 | bonne, très"))
		})
	}
	// A comma inside a quoted header does not decide.
	got, err := extract(t, CSV{}, []byte("\"a;b\",c\n1,2\n"))
	if err != nil {
		t.Fatal(err)
	}
	wantParagraphs(t, got, p("a;b | c"), p("1 | 2"))
}

func TestODTLeavesTrackedDeletionsOut(t *testing.T) {
	content := `<office:document-content xmlns:office="` + odtOffice + `" xmlns:text="` + odtText + `" xmlns:dc="http://purl.org/dc/elements/1.1/"><office:body><office:text>
<text:tracked-changes><text:changed-region text:id="ct1"><text:deletion><office:change-info><dc:creator>Hugo Marchetti</dc:creator></office:change-info>
<text:p>Removed salary figure: 5600</text:p></text:deletion></text:changed-region></text:tracked-changes>
<text:p>Current text<text:change text:change-id="ct1"/>.</text:p>
</office:text></office:body></office:document-content>`
	got, err := extract(t, ODT{}, odt(t, odtMediaType, content))
	if err != nil {
		t.Fatal(err)
	}
	wantParagraphs(t, got, p("Current text."))
}

func TestDOCXReadsATrackedMoveOnce(t *testing.T) {
	document := `<w:document xmlns:w="` + wordNamespace + `"><w:body>
<w:p><w:moveFrom w:id="1"><w:r><w:t>Moved sentence.</w:t></w:r></w:moveFrom><w:r><w:t>First.</w:t></w:r></w:p>
<w:p><w:r><w:t>Second.</w:t></w:r><w:moveTo w:id="2"><w:r><w:t>Moved sentence.</w:t></w:r></w:moveTo></w:p>
</w:body></w:document>`
	got, err := extract(t, DOCX{}, archive(t, [2]string{"word/document.xml", document}))
	if err != nil {
		t.Fatal(err)
	}
	wantParagraphs(t, got, p("First."), p("Second.Moved sentence."))
}
