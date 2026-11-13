package indecisocr

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/beewii/indecis-ocr/ocr"

	"github.com/beewii/rag/internal/core/sources/extraction"
)

// samples are the fictional development documents, which double as
// fixtures: born-digital PDFs, scans and images.
const samples = "../../../../scripts/samples"

var limits = extraction.Limits{MaxBytes: 64 << 20, MaxExpanded: 256 << 20}

func read(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func newReader(t *testing.T, models *Models, options Options) *Reader {
	t.Helper()
	if options.MaxPages == 0 {
		options.MaxPages = 50
	}
	if options.MaxPixels == 0 {
		options.MaxPixels = 40_000_000
	}
	if options.Concurrency == 0 {
		options.Concurrency = 2
	}
	reader, err := NewReader(models, options)
	if err != nil {
		t.Fatal(err)
	}
	return reader
}

func route(t *testing.T, reader *Reader, format extraction.Format) extraction.Extractor {
	t.Helper()
	for _, candidate := range reader.Routes() {
		if candidate.Format == format {
			return candidate.Extractor
		}
	}
	t.Fatalf("no route for %s", format)
	return nil
}

func joined(text extraction.Text, page int) string {
	var parts []string
	for _, paragraph := range text.Pages[page].Paragraphs {
		parts = append(parts, paragraph.Text)
	}
	return strings.Join(parts, "\n")
}

// testModels loads the release models RAG_TEST_OCR_MODELS names, or skips:
// CI cannot download them. A run with models needs pdftoppm.
func testModels(t *testing.T) *Models {
	t.Helper()
	dir := os.Getenv("RAG_TEST_OCR_MODELS")
	if dir == "" {
		t.Skip("RAG_TEST_OCR_MODELS is not set")
	}
	if _, err := exec.LookPath("pdftoppm"); err != nil {
		t.Fatal("pdftoppm is needed with RAG_TEST_OCR_MODELS")
	}
	models, err := LoadModels(dir)
	if err != nil {
		t.Fatal(err)
	}
	return models
}

func TestATextLayerIsReadWithoutOCR(t *testing.T) {
	reader := newReader(t, nil, Options{})
	pdf := route(t, reader, FormatPDF)
	text, err := pdf.Extract(context.Background(), bytes.NewReader(read(t, samples+"/smb/procedures/protocoles/consignes-incendie.pdf")), limits)
	if err != nil {
		t.Fatal(err)
	}
	if len(text.Pages) != 1 || text.OCR || !strings.Contains(joined(text, 0), "incendie") || !strings.Contains(joined(text, 0), "parking B") {
		t.Fatalf("text = %+v", text)
	}
	text, err = pdf.Extract(context.Background(), bytes.NewReader(read(t, samples+"/s3/policies/politique-de-confidentialite.pdf")), limits)
	if err != nil || len(text.Pages) != 3 || text.OCR || !strings.Contains(joined(text, 2), "Chiffrement") {
		t.Fatalf("three pages = %d, %v", len(text.Pages), err)
	}
}

func TestOCRWithoutModelsIsUnavailable(t *testing.T) {
	reader := newReader(t, nil, Options{})
	for path, format := range map[string]extraction.Format{
		samples + "/smb/legal/contracts/accord-confidentialite-signe.pdf": FormatPDF,
		"testdata/mixed.pdf": FormatPDF,
		samples + "/smb/medical/certificat-aptitude-traore.png":  FormatPNG,
		samples + "/s3/scans/attestation-employeur-carvalho.jpg": FormatJPEG,
	} {
		if _, err := route(t, reader, format).Extract(context.Background(), bytes.NewReader(read(t, path)), limits); !errors.Is(err, extraction.ErrOCRUnavailable) {
			t.Errorf("%s = %v, want OCR unavailable", path, err)
		}
	}
	if extraction.ReasonOf(extraction.ErrOCRUnavailable) != "ocr_unavailable" {
		t.Fatal("unexpected reason")
	}
}

func TestCorruptedDocumentsAreRefused(t *testing.T) {
	reader := newReader(t, &Models{}, Options{})
	scan := read(t, samples+"/smb/legal/contracts/accord-confidentialite-signe.pdf")
	for name, tc := range map[string]struct {
		format  extraction.Format
		content []byte
	}{
		"not a PDF":          {FormatPDF, []byte("PK\x03\x04 a ZIP named .pdf")},
		"a PDF header only":  {FormatPDF, []byte("%PDF-1.7\n%%EOF\n")},
		"empty":              {FormatPDF, nil},
		"a PNG that is not":  {FormatPNG, scan},
		"a JPEG that is not": {FormatJPEG, []byte("\x89PNG\r\n\x1a\n")},
		"a cut PNG":          {FormatPNG, read(t, samples+"/smb/medical/certificat-aptitude-traore.png")[:100]},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := route(t, reader, tc.format).Extract(context.Background(), bytes.NewReader(tc.content), limits)
			if !errors.Is(err, extraction.ErrCorrupted) {
				t.Fatalf("err = %v, want corrupted", err)
			}
		})
	}
}

// pngHeader is a PNG signature and header announcing width by height
// pixels, with no image data: decoding its configuration costs nothing.
func pngHeader(width, height uint32) []byte {
	header := make([]byte, 13)
	binary.BigEndian.PutUint32(header[0:], width)
	binary.BigEndian.PutUint32(header[4:], height)
	header[8], header[9] = 8, 0 // 8-bit grey
	chunk := append([]byte("IHDR"), header...)
	var out bytes.Buffer
	out.Write(pngMagic)
	_ = binary.Write(&out, binary.BigEndian, uint32(len(header)))
	out.Write(chunk)
	_ = binary.Write(&out, binary.BigEndian, crc32.ChecksumIEEE(chunk))
	return out.Bytes()
}

func TestBoundsHoldBeforeAllocation(t *testing.T) {
	reader := newReader(t, &Models{}, Options{MaxPages: 2, MaxPixels: 1_000_000})
	three := read(t, samples+"/s3/policies/politique-de-confidentialite.pdf")
	if _, err := route(t, reader, FormatPDF).Extract(context.Background(), bytes.NewReader(three), limits); !errors.Is(err, extraction.ErrTooManyPages) {
		t.Fatalf("three pages over a bound of two = %v", err)
	}
	// 100,000 by 100,000 pixels would need 10 GB once decoded.
	if _, err := route(t, reader, FormatPNG).Extract(context.Background(), bytes.NewReader(pngHeader(100_000, 100_000)), limits); !errors.Is(err, extraction.ErrTooLarge) {
		t.Fatalf("a huge image = %v", err)
	}
	if _, err := decodeBounded(pngHeader(1000, 1000), 1_000_000); errors.Is(err, extraction.ErrTooLarge) {
		t.Fatal("an image at the bound was refused as too large")
	}
}

func TestARenderedPageFitsThePixelBound(t *testing.T) {
	if _, err := exec.LookPath("pdftoppm"); err != nil {
		t.Skip("pdftoppm is not installed")
	}
	reader := newReader(t, &Models{}, Options{MaxPixels: 300_000})
	// An A4 page at 200 dpi holds 3.9 million pixels.
	page, err := reader.render(context.Background(), read(t, samples+"/smb/legal/contracts/accord-confidentialite-signe.pdf"), 0, 595, 842)
	if err != nil {
		t.Fatal(err)
	}
	if pixels := page.Rect.Dx() * page.Rect.Dy(); pixels > 300_000 || pixels < 200_000 {
		t.Fatalf("rendered %dx%d", page.Rect.Dx(), page.Rect.Dy())
	}
	if _, err := reader.render(context.Background(), []byte("%PDF-1.7 not a document"), 0, 595, 842); !errors.Is(err, extraction.ErrCorrupted) {
		t.Fatalf("an unrenderable page = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := reader.render(ctx, read(t, "testdata/mixed.pdf"), 1, 595, 842); !errors.Is(err, context.Canceled) {
		t.Fatalf("a canceled render = %v", err)
	}
}

func TestOCRNeverExceedsItsConcurrency(t *testing.T) {
	reader := newReader(t, &Models{}, Options{Concurrency: 1})
	held := &session{reader: reader}
	if err := held.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := route(t, reader, FormatPNG).Extract(ctx, bytes.NewReader(pngHeader(10, 10)), limits); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a second document while the only slot is held = %v", err)
	}
	held.release()
	if _, err := route(t, reader, FormatPNG).Extract(context.Background(), bytes.NewReader(pngHeader(10, 10)), limits); !errors.Is(err, extraction.ErrCorrupted) {
		t.Fatalf("once the slot is free, the header-only image = %v", err)
	}
}

func TestScansAreReadByOCR(t *testing.T) {
	models := testModels(t)
	reader := newReader(t, models, Options{})
	temporary := t.TempDir()
	t.Setenv("TMPDIR", temporary)

	scan, err := route(t, reader, FormatPDF).Extract(context.Background(), bytes.NewReader(read(t, samples+"/smb/legal/contracts/accord-confidentialite-signe.pdf")), limits)
	if err != nil || !scan.OCR || len(scan.Pages) != 1 || !strings.Contains(strings.ToLower(joined(scan, 0)), "confidentialit") {
		t.Fatalf("scan = %q, %v", joined(scan, 0), err)
	}
	mixed, err := route(t, reader, FormatPDF).Extract(context.Background(), bytes.NewReader(read(t, "testdata/mixed.pdf")), limits)
	if err != nil || !mixed.OCR || len(mixed.Pages) != 2 || !strings.Contains(joined(mixed, 0), "parking B") || !strings.Contains(strings.ToLower(joined(mixed, 1)), "confidentialit") {
		t.Fatalf("mixed = %+v, %v", mixed, err)
	}
	blank, err := route(t, reader, FormatPDF).Extract(context.Background(), bytes.NewReader(read(t, "testdata/blank-scan.pdf")), limits)
	if err != nil || len(blank.Pages) != 1 || len(blank.Pages[0].Paragraphs) > 1 {
		t.Fatalf("a blank scan = %+v, %v", blank, err)
	}
	image, err := route(t, reader, FormatPNG).Extract(context.Background(), bytes.NewReader(read(t, samples+"/smb/medical/certificat-aptitude-traore.png")), limits)
	if err != nil || !image.OCR || !strings.Contains(strings.ToLower(joined(image, 0)), "aptitude") {
		t.Fatalf("image = %q, %v", joined(image, 0), err)
	}
	photo, err := route(t, reader, FormatJPEG).Extract(context.Background(), bytes.NewReader(read(t, samples+"/s3/scans/attestation-employeur-carvalho.jpg")), limits)
	if err != nil || !photo.OCR || !strings.Contains(strings.ToLower(joined(photo, 0)), "attestation") {
		t.Fatalf("photo = %q, %v", joined(photo, 0), err)
	}
	if entries, err := os.ReadDir(temporary); err != nil || len(entries) != 0 {
		t.Fatalf("OCR left %d files in TMPDIR", len(entries))
	}
}

// A canceled recognition stops before its first stage; this needs no model.
func TestACanceledRecognitionStops(t *testing.T) {
	reader := newReader(t, &Models{}, Options{})
	page, err := decodeBounded(read(t, samples+"/smb/medical/certificat-aptitude-traore.png"), 40_000_000)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (&session{reader: reader}).recognize(ctx, page); !errors.Is(err, context.Canceled) {
		t.Fatalf("a canceled recognition = %v", err)
	}
	if _, err := route(t, reader, FormatPNG).Extract(ctx, bytes.NewReader(read(t, samples+"/smb/medical/certificat-aptitude-traore.png")), limits); !errors.Is(err, context.Canceled) {
		t.Fatalf("a canceled image = %v", err)
	}
}

func TestLoadModelsNeedsTheReleaseLayout(t *testing.T) {
	if _, err := LoadModels(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("a missing directory loaded")
	}
	if _, err := NewReader(nil, Options{MaxPages: 0, MaxPixels: 1, Concurrency: 1}); err == nil {
		t.Fatal("a zero page bound was accepted")
	}
}

func TestADocumentPopplerCountsOtherwiseIsCorrupted(t *testing.T) {
	if _, err := exec.LookPath("pdfinfo"); err != nil {
		t.Skip("pdfinfo is not installed")
	}
	reader := newReader(t, &Models{}, Options{})
	// A page tree with a missing kid: poppler counts three pages from /Count,
	// indecis-ocr reads two.
	dangling := read(t, "testdata/dangling.pdf")
	if err := reader.samePages(context.Background(), dangling, 2); !errors.Is(err, extraction.ErrCorrupted) {
		t.Fatalf("a page tree read two ways = %v", err)
	}
	if err := reader.samePages(context.Background(), read(t, "testdata/mixed.pdf"), 2); err != nil {
		t.Fatalf("a sound page tree = %v", err)
	}
	none := newReader(t, &Models{}, Options{Info: "no-such-pdfinfo"})
	if err := none.samePages(context.Background(), dangling, 2); !errors.Is(err, extraction.ErrOCRUnavailable) {
		t.Fatalf("without pdfinfo = %v", err)
	}
}

func TestParagraphsJoinTheLinesOfABlock(t *testing.T) {
	boxes := []ocr.Box{{X0: 100, Y0: 100, X1: 900, Y1: 130}, {X0: 100, Y0: 135, X1: 700, Y1: 165}, {X0: 100, Y0: 400, X1: 600, Y1: 430}, {X0: 100, Y0: 600, X1: 300, Y1: 630}}
	lines := []ocr.Line{{Text: "Consignes  en cas"}, {Text: "d'incendie."}, {Text: "Point de rassemblement"}, {Text: "   "}}
	got := paragraphs(boxes, lines)
	if len(got) != 2 || got[0].Text != "Consignes en cas d'incendie." || got[1].Text != "Point de rassemblement" || got[0].Heading != 0 {
		t.Fatalf("paragraphs = %+v", got)
	}
}
