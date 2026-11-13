// Package indecisocr extracts the text of PDF files and of PNG and JPEG
// images with indecis-ocr, a Go library that reads printed text on CPU, run
// inside the worker: no service, and the bytes never leave the process.
//
// A PDF page whose text layer is sound is read from it, with no
// recognition; a page without one is rendered by poppler's pdftoppm, which
// reads the PDF on its standard input and writes the page on its standard
// output, so no temporary file is written, and then read by OCR. A document
// whose pages poppler counts otherwise than indecis-ocr is corrupted, since
// pdftoppm would render another page than the one read. A cancellation ends
// OCR at the next stage of its page. An image is
// read by OCR. A document read by OCR for at least one page carries the OCR
// flag.
//
// The bounds of the deployment hold before the memory they guard is
// allocated: a PDF of more than MaxPages pages is refused, an image of more
// than MaxPixels pixels is refused from its header, and a page is rendered
// scaled down to fit MaxPixels. At most Concurrency documents are read by OCR
// at once. The decompression of the streams of a PDF is not bounded: the
// reader of indecis-ocr v0.1.0 decompresses them whole, a known risk until it
// takes a budget (docs/implementation/04-extraction.md).
//
// Without models, a PDF page with a sound text layer is still read, and a
// page or an image that needs OCR is extraction.ErrOCRUnavailable. Errors
// never quote content.
package indecisocr
