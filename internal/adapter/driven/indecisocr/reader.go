package indecisocr

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // the images read
	_ "image/png"  // the images read and the pages rendered
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/beewii/indecis-ocr/ocr"

	"github.com/beewii/rag/internal/core/sources/extraction"
)

// Formats of this package, as their routes name them.
const (
	FormatPDF  extraction.Format = "pdf"
	FormatPNG  extraction.Format = "png"
	FormatJPEG extraction.Format = "jpeg"
)

// renderDPI is the resolution pages are rendered at, as indecis-ocr reads
// them.
const renderDPI = 200

// Models are the trained models OCR reads with.
type Models struct {
	detector   *ocr.Detector
	recognizer *ocr.Recognizer
}

// LoadModels reads the models of a directory: det/ and rec/, as the
// indecis-ocr release ships them, and the optional language model lm.bin.
func LoadModels(dir string) (*Models, error) {
	detector, err := ocr.LoadDetector(filepath.Join(dir, "det"))
	if err != nil {
		return nil, fmt.Errorf("load OCR detector: %w", err)
	}
	options := []ocr.Option{ocr.WithInt8()}
	languageModel := filepath.Join(dir, "lm.bin")
	if _, err := os.Stat(languageModel); err == nil {
		model, err := ocr.LoadLanguageModel(languageModel)
		if err != nil {
			return nil, fmt.Errorf("load OCR language model: %w", err)
		}
		options = append(options, ocr.WithLanguageModel(model, ocr.DefaultLM()))
	}
	recognizer, err := ocr.Load(filepath.Join(dir, "rec"), options...)
	if err != nil {
		return nil, fmt.Errorf("load OCR recognizer: %w", err)
	}
	return &Models{detector: detector, recognizer: recognizer}, nil
}

// Options bound the reading of one process.
type Options struct {
	MaxPages    int
	MaxPixels   int
	Concurrency int
	// Renderer and Info are the pdftoppm and pdfinfo executables; empty
	// looks them up in PATH.
	Renderer, Info string
}

// Reader reads PDF files and images. Nil models leave OCR unavailable.
type Reader struct {
	models         *Models
	options        Options
	renderer, info string
	slots          chan struct{}
}

func NewReader(models *Models, options Options) (*Reader, error) {
	if options.MaxPages < 1 || options.MaxPixels < 1 || options.Concurrency < 1 {
		return nil, errors.New("OCR needs positive page, pixel and concurrency bounds")
	}
	// Without poppler, a page without a sound text layer cannot be read.
	return &Reader{models: models, options: options, renderer: lookPath(options.Renderer, "pdftoppm"), info: lookPath(options.Info, "pdfinfo"),
		slots: make(chan struct{}, options.Concurrency)}, nil
}

func lookPath(configured, name string) string {
	if configured == "" {
		configured = name
	}
	if path, err := exec.LookPath(configured); err == nil {
		return path
	}
	return ""
}

// Routes are the formats of this package, by media type and extension.
func (r *Reader) Routes() []extraction.Route {
	return []extraction.Route{
		{Format: FormatPDF, Extractor: pdfExtractor{r}, MediaTypes: []string{"application/pdf"}, Extensions: []string{".pdf"}},
		{Format: FormatPNG, Extractor: imageExtractor{r, pngMagic}, MediaTypes: []string{"image/png"}, Extensions: []string{".png"}},
		{Format: FormatJPEG, Extractor: imageExtractor{r, jpegMagic}, MediaTypes: []string{"image/jpeg"}, Extensions: []string{".jpg", ".jpeg"}},
	}
}

var (
	pdfMagic  = []byte("%PDF-")
	pngMagic  = []byte("\x89PNG\r\n\x1a\n")
	jpegMagic = []byte{0xFF, 0xD8, 0xFF}
)

// readChecked checks the first bytes of a document against its format, then
// reads the rest, within the size bound of the pipeline's stream.
func readChecked(ctx context.Context, content io.Reader, magic []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	head := make([]byte, len(magic))
	if _, err := io.ReadFull(content, head); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, fmt.Errorf("%w: the document does not start as its format", extraction.ErrCorrupted)
		}
		return nil, err
	}
	if !bytes.Equal(head, magic) {
		return nil, fmt.Errorf("%w: the document does not start as its format", extraction.ErrCorrupted)
	}
	rest, err := io.ReadAll(content)
	if err != nil {
		return nil, err
	}
	return append(head, rest...), ctx.Err()
}

// session is one document read by OCR: it takes an OCR slot at its first
// page that needs one, and gives it back at the end.
type session struct {
	reader *Reader
	held   bool
}

func (s *session) acquire(ctx context.Context) error {
	if s.held {
		return nil
	}
	if s.reader.models == nil {
		return fmt.Errorf("%w: no OCR model is configured", extraction.ErrOCRUnavailable)
	}
	select {
	case s.reader.slots <- struct{}{}:
		s.held = true
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *session) release() {
	if s.held {
		<-s.reader.slots
		s.held = false
	}
}

// recognize reads a page image: turned upright and straightened, its lines
// found and read, then grouped into paragraphs, as indecis-ocr reads a page.
// The library takes no context: a cancellation ends the page at its next
// stage, a fraction of a second on a page.
func (s *session) recognize(ctx context.Context, page *image.Gray) ([]extraction.Paragraph, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	detector, recognizer := s.reader.models.detector, s.reader.models.recognizer
	page, _, boxes, lines := ocr.Orient(detector, recognizer, page)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	page, angle := ocr.Deskew(page)
	if boxes == nil || angle != 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		boxes, lines = detector.Detect(page), nil
	}
	if lines == nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		lines = recognizer.ReadLines(page, boxes)
	}
	return paragraphs(ocr.Clean(boxes, lines)), ctx.Err()
}

func paragraphs(boxes []ocr.Box, lines []ocr.Line) []extraction.Paragraph {
	var out []extraction.Paragraph
	for _, text := range ocr.Paragraphs(boxes, lines) {
		if text = strings.Join(strings.Fields(text), " "); text != "" {
			out = append(out, extraction.Paragraph{Text: text})
		}
	}
	return out
}

type pdfExtractor struct{ reader *Reader }

func (e pdfExtractor) Extract(ctx context.Context, content io.Reader, _ extraction.Limits) (extraction.Text, error) {
	data, err := readChecked(ctx, content, pdfMagic)
	if err != nil {
		return extraction.Text{}, err
	}
	document, err := ocr.OpenPDF(data)
	if err != nil {
		return extraction.Text{}, fmt.Errorf("%w: unreadable PDF", extraction.ErrCorrupted)
	}
	pages := document.NumPages()
	if pages == 0 {
		return extraction.Text{}, fmt.Errorf("%w: a PDF without pages", extraction.ErrCorrupted)
	}
	if pages > e.reader.options.MaxPages {
		return extraction.Text{}, extraction.ErrTooManyPages
	}
	ocrSession := &session{reader: e.reader}
	defer ocrSession.release()
	counted := false
	text := extraction.Text{Pages: make([]extraction.Page, 0, pages)}
	for i := range pages {
		if err := ctx.Err(); err != nil {
			return extraction.Text{}, err
		}
		layer, err := document.TextLayer(i)
		if err != nil {
			return extraction.Text{}, fmt.Errorf("%w: unreadable page", extraction.ErrCorrupted)
		}
		if layer.Trusted {
			w, h := int(layer.Width*renderDPI/72), int(layer.Height*renderDPI/72)
			text.Pages = append(text.Pages, extraction.Page{Paragraphs: paragraphs(ocr.Clean(layer.Scaled(w, h)))})
			continue
		}
		if err := ocrSession.acquire(ctx); err != nil {
			return extraction.Text{}, err
		}
		// pdftoppm numbers the pages as poppler counts them: a page tree
		// indecis-ocr reads otherwise would render another page.
		if !counted {
			if err := e.reader.samePages(ctx, data, pages); err != nil {
				return extraction.Text{}, err
			}
			counted = true
		}
		page, err := e.reader.render(ctx, data, i, layer.Width, layer.Height)
		if err != nil {
			return extraction.Text{}, err
		}
		read, err := ocrSession.recognize(ctx, page)
		if err != nil {
			return extraction.Text{}, err
		}
		text.Pages = append(text.Pages, extraction.Page{Paragraphs: read})
		text.OCR = true
	}
	return text, nil
}

// samePages checks that poppler counts the pages of a document as
// indecis-ocr does, with pdfinfo reading it on its standard input.
func (r *Reader) samePages(ctx context.Context, data []byte, pages int) error {
	if r.info == "" {
		return fmt.Errorf("%w: pdfinfo is not installed", extraction.ErrOCRUnavailable)
	}
	command := exec.CommandContext(ctx, r.info, "-")
	command.Stdin = bytes.NewReader(data)
	var output bytes.Buffer
	command.Stdout = &output
	if err := command.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w: the document cannot be read by poppler", extraction.ErrCorrupted)
	}
	for _, line := range strings.Split(output.String(), "\n") {
		if value, ok := strings.CutPrefix(line, "Pages:"); ok {
			if counted, err := strconv.Atoi(strings.TrimSpace(value)); err == nil && counted == pages {
				return nil
			}
			break
		}
	}
	return fmt.Errorf("%w: its page tree is read two ways", extraction.ErrCorrupted)
}

// render rasterizes one page with pdftoppm, through pipes, scaled down so
// that it holds at most MaxPixels pixels.
func (r *Reader) render(ctx context.Context, data []byte, index int, widthPoints, heightPoints float64) (*image.Gray, error) {
	if r.renderer == "" {
		return nil, fmt.Errorf("%w: pdftoppm is not installed", extraction.ErrOCRUnavailable)
	}
	page := strconv.Itoa(index + 1)
	arguments := []string{"-q", "-cropbox", "-gray", "-png", "-singlefile", "-f", page, "-l", page, "-r", strconv.Itoa(renderDPI)}
	width, height := widthPoints*renderDPI/72, heightPoints*renderDPI/72
	if width <= 0 || height <= 0 {
		return nil, fmt.Errorf("%w: a page without a size", extraction.ErrCorrupted)
	}
	if pixels := width * height; pixels > float64(r.options.MaxPixels) {
		scale := math.Sqrt(float64(r.options.MaxPixels) / pixels)
		arguments = append(arguments, "-scale-to-x", strconv.Itoa(max(1, int(width*scale))), "-scale-to-y", strconv.Itoa(max(1, int(height*scale))))
	}
	command := exec.CommandContext(ctx, r.renderer, append(arguments, "-")...)
	command.Stdin = bytes.NewReader(data)
	var output, failure bytes.Buffer
	command.Stdout, command.Stderr = &output, &failure
	if err := command.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// pdftoppm messages may quote the document: they are dropped.
		return nil, fmt.Errorf("%w: the page cannot be rendered", extraction.ErrCorrupted)
	}
	return decodeBounded(output.Bytes(), r.options.MaxPixels)
}

// decodeBounded decodes an image after checking from its header that it
// holds at most maxPixels pixels.
func decodeBounded(data []byte, maxPixels int) (*image.Gray, error) {
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%w: unreadable image", extraction.ErrCorrupted)
	}
	if config.Width <= 0 || config.Height <= 0 {
		return nil, fmt.Errorf("%w: an image without a size", extraction.ErrCorrupted)
	}
	if int64(config.Width)*int64(config.Height) > int64(maxPixels) {
		return nil, fmt.Errorf("%w: the image holds more pixels than the bound", extraction.ErrTooLarge)
	}
	decoded, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%w: unreadable image", extraction.ErrCorrupted)
	}
	return ocr.Gray(decoded), nil
}

type imageExtractor struct {
	reader *Reader
	magic  []byte
}

func (e imageExtractor) Extract(ctx context.Context, content io.Reader, _ extraction.Limits) (extraction.Text, error) {
	data, err := readChecked(ctx, content, e.magic)
	if err != nil {
		return extraction.Text{}, err
	}
	ocrSession := &session{reader: e.reader}
	defer ocrSession.release()
	if err := ocrSession.acquire(ctx); err != nil {
		return extraction.Text{}, err
	}
	page, err := decodeBounded(data, e.reader.options.MaxPixels)
	if err != nil {
		return extraction.Text{}, err
	}
	read, err := ocrSession.recognize(ctx, page)
	if err != nil {
		return extraction.Text{}, err
	}
	return extraction.Text{Pages: []extraction.Page{{Paragraphs: read}}, OCR: true}, nil
}
