# Epic 4: extraction

## Scope

Epic 4 obtains the text of the documents of the catalog, including through
OCR. It covers the extraction port, the transient processing of the bytes a
connector streams, the extractors of the retained formats, OCR through
indecis-ocr, and the extraction outcome and OCR badge of the Source catalog
screen.

It chunks, embeds and indexes nothing (epic 5), and adds no search (epic 7).
The work queue that claims the documents to process belongs to epic 5
(#33): extraction is a step of that processing.

## Choices

### What "never download" guarantees

- The MVP guarantees that no source file is ever kept on durable storage.
  The bytes of a document reach the worker as a stream from its connector,
  are processed in memory, and are dropped once its text is obtained. No
  step writes them to disk, not even to a temporary file.
- The stricter reading, that no byte of a document ever reaches the RAG
  server, would move extraction and indexing next to the sources. It is not
  a commitment of the MVP. Owner: the product owner, to revisit after the
  MVP with the first deployment that asks for it.

### Derived text

- Extracted text is never persisted. Extraction runs inside the processing
  of one document, and its text goes in memory to the next stage of the
  same processing: chunking, embedding and indexing (epic 5). Nothing stores
  it between two stages, in the database, the work queue or a file.
- The only derived text kept is the text of each indexed passage, which the
  index already keeps for full-text search and snippets
  (`01-indexing-foundation.md`). A reindex, for a profile or pipeline
  change, reads the document from its source again.
- A document whose processing stops keeps no partial text: the next attempt
  reads it again.

### Supported formats

| Format | Recognized by | Text from |
| --- | --- | --- |
| PDF | `application/pdf`, `.pdf` | indecis-ocr: the text layer of each page when it is sound, OCR of the page otherwise |
| PNG, JPEG | `image/png`, `image/jpeg`, `.png`, `.jpg`, `.jpeg` | indecis-ocr OCR |
| Plain text, Markdown, CSV | `text/plain`, `text/markdown`, `text/csv`, `.txt`, `.md`, `.csv` | UTF-8 decoding; invalid sequences are replaced |
| DOCX | the Office Open XML word processing type, `.docx` | the paragraphs of the document part, in pure Go (zip and XML) |
| ODT | the OpenDocument text type, `.odt` | the paragraphs of `content.xml`, in pure Go (zip and XML) |

- A format is recognized from the content type the provider reports, then
  from the extension of the path. A generic type (`text/plain`,
  `application/octet-stream`, `binary/octet-stream`), which S3 servers give
  an object stored without one, counts only for a path without an
  extension: a text file with an extension outside the table, such as
  `.log`, is unsupported even when reported as `text/plain`, the price of
  never reading a binary file as text. The extractor checks the first bytes
  before reading further. A format outside this table is reported
  unsupported: the entry stays in the catalog with that outcome, and is
  never skipped silently.
- Legacy Word (`.doc`), spreadsheets and presentations (XLSX, PPTX, ODS,
  ODP), RTF, HTML and TIFF are not in the first delivery. Owner: the review
  that adds a format, from the demand of the first deployments.
- The text keeps the structure later stages can use: a list of pages (one
  for the formats without pages), each a sequence of paragraphs, with the
  headings the format marks. Chunking (epic 5) decides what to make of it.
- The native extractors (#29) read: plain text by paragraphs separated by
  blank lines; Markdown with its ATX headings, the rest of its markup kept as
  written, outside fenced and indented code; CSV with one paragraph per
  record, its fields joined by ` | ` in their place, separated by the comma,
  the semicolon or the tab its first line holds the most of; DOCX from the
  paragraphs, tables and text boxes of `word/document.xml`, its headings from
  the built-in heading styles (`Heading1`, `Titre1`, `Title`); ODT from the
  paragraphs, headings and notes of `content.xml`, with their outline level.
  A text box or a note is a paragraph of its own. Headers, footers and
  comments, with their author, are left out, and a text file with a NUL byte
  in its first 8 KiB is corrupted. Deciding that a document needs OCR
  concerns PDF only, which indecis-ocr does page by page (#30).
- A document whose text comes, for at least one page, from OCR carries the
  OCR flag.

### indecis-ocr

Assessed at `github.com/beewii/indecis-ocr` revision `c316bac`
(indecis v0.9.0).

- It is a Go library under the MIT license, with no dependency beyond
  indecis and the standard library, that runs on CPU. Its demo, under
  AGPL-3.0, is not used.
- It reads a PDF from its bytes (`ocr.OpenPDF`), with no dependency, and
  uses the text layer of a page when it is sound; a page without one must be
  rendered to an image, which its library leaves to the caller, then read. It reads printed text in the Latin, Greek and Cyrillic
  scripts, straightens a slanted or turned page, keeps the reading order of
  columns, and writes headings and tables as Markdown. It reads neither
  handwriting nor other scripts: such pages yield little or wrong text, with
  no error.
- On its published benchmarks, its character error rate is under 0.6% on
  born-digital PDF lines and 2.4% on old scanned prints; on Omni Parse
  Bench it passes 64% of the text tests (Tesseract 18%, Surya 81%).
- Measured on a 24-core machine: a scanned A4 page at 1241 x 1754 pixels in
  0.35 s (0.6 to 0.7 s on one core), a photographed receipt in 1.8 to 2.6 s,
  a page read from its text layer in about 0.6 s. Its models take about
  5 MB, and its optional language model 69 MB.
- It runs inside the worker, as a library: no service, no network hop, and
  the bytes never leave the process. A page without a sound text layer is
  rendered by poppler's `pdftoppm`, run as a subprocess that reads the PDF
  on its standard input and writes the image on its standard output, so no
  temporary file is needed. `pdfinfo` first checks that poppler counts the
  pages as indecis-ocr does: a page tree read two ways would render another
  page than the one read, so such a document is corrupted. The runtime image
  is `distroless/cc` with `pdftoppm`, `pdfinfo`, the libraries they link, a
  fontconfig setup and DejaVu as the fallback for fonts a page does not
  embed, copied from Debian trixie, still without a shell.
- A page whose text layer is sound is read from it without being rendered:
  the check of indecis-ocr for ink under each line, and the reading of text
  inside the pictures of a born-digital page, are left out, which saves one
  rendering per page.
- OCR runs at most `RAG_OCR_CONCURRENCY` documents at once per worker, so
  that it cannot starve synchronization.
- Its models are read from the directory `RAG_OCR_MODELS`. Without it, a PDF
  page with a text layer is still read and a page that needs OCR fails its
  document with the `ocr_unavailable` reason. The language model is used
  when the directory holds it.
- RAG uses release `v0.1.0`. Its models are release assets: `det/` and
  `rec/` (4.5 MB), and the language model `lm.bin` (66 MB), under CC BY-SA
  4.0. RAG does not ship them: the operator downloads them, checks them
  against `SHA256SUMS`, and points `RAG_OCR_MODELS` at them.
- The repository is private: the Go module is fetched over SSH, with a
  deploy key in CI (`INDECIS_OCR_SSH_KEY`) and in the Docker build
  (`docker build --ssh`), against pinned GitHub host keys, never through the
  public module proxy. The models need an account that reads the
  repository.
- Its PDF reader decompresses each stream whole, with no budget: a small
  PDF can expand in the memory of the worker past every bound. This is a
  known risk, accepted for #30; a decompression budget its callers set
  remains a request to the indecis-ocr maintainers.

### Transient processing

- The processing of a document opens its stream (`Connector.Open`), reads at
  most `RAG_EXTRACTION_MAX_BYTES` of it, and refuses a document that holds
  more with the `too_large` reason; the size the catalog records is a hint,
  not the limit. The PDF, DOCX, ODT and image readers need the whole file,
  which is held in memory within that bound; plain text is decoded as it is
  read.
- What a file expands to is bounded too, each bound checked before the
  memory it guards is allocated, and exceeded with the `too_large` reason:
  - DOCX and ODT: only the part that holds the text (`word/document.xml`,
    `content.xml`) is read, through a decompressing reader that stops at
    `RAG_EXTRACTION_MAX_EXPANDED` bytes;
  - PNG and JPEG: the dimensions are read from the header first, and an
    image of more than `RAG_OCR_MAX_PIXELS` pixels is never decoded;
  - PDF pages without a text layer are rendered at 200 dpi, scaled down
    by `pdftoppm` to fit `RAG_OCR_MAX_PIXELS`;
  - PDF streams are decompressed by the reader of indecis-ocr with no
    budget, the known risk above: `RAG_EXTRACTION_MAX_EXPANDED` does not
    bound them yet.
- One document takes at most `RAG_EXTRACTION_TIMEOUT`, and OCR reads at most
  `RAG_OCR_MAX_PAGES` pages of it; more fail it with the `timeout` or
  `too_many_pages` reason. Canceling the processing ends the stream and the
  poppler subprocesses at once, and OCR at the next stage of its page: the
  library takes no context, so a page can run a fraction of a second past
  the deadline.
- One worker extracts at most `RAG_EXTRACTION_CONCURRENCY` documents at once,
  of which at most `RAG_OCR_CONCURRENCY` through OCR. The memory a worker
  needs for extraction is therefore bounded by `RAG_EXTRACTION_CONCURRENCY`
  times the bytes and the expansion of one document, plus, for each of
  `RAG_OCR_CONCURRENCY` documents, one decoded page of up to
  `RAG_OCR_MAX_PIXELS` pixels at up to 4 bytes a pixel before it is turned
  gray (160 MB at the default) and the working memory of the OCR; the
  operator sizes the worker from it.
- No temporary file is written. An extractor that would need one is a new,
  explicit decision of a later review.
- The credential of the source is opened for the read only, as for
  discovery.

| Variable | Default | Rule |
| --- | --- | --- |
| `RAG_EXTRACTION_MAX_BYTES` | `64MiB` | 1 MiB to 1 GiB |
| `RAG_EXTRACTION_MAX_EXPANDED` | `256MiB` | `RAG_EXTRACTION_MAX_BYTES` to 4 GiB |
| `RAG_EXTRACTION_TIMEOUT` | `10m` | 1 minute to 1 hour |
| `RAG_EXTRACTION_CONCURRENCY` | `4` | 1 to 64 |
| `RAG_OCR_MAX_PAGES` | `500` | 1 to 5000 |
| `RAG_OCR_MAX_PIXELS` | `40000000` | 1 to 200 million |
| `RAG_OCR_CONCURRENCY` | `2`, or `RAG_EXTRACTION_CONCURRENCY` when lower | 1 to `RAG_EXTRACTION_CONCURRENCY` |
| `RAG_OCR_MODELS` | empty (OCR unavailable) | a readable directory |

The `RAG_EXTRACTION_*` variables come with #28, the `RAG_OCR_*` ones with
#30; `RAG_OCR_MODELS` must be an absolute path.

### Extraction outcome

- Each catalog entry records the outcome of its last extraction, beside its
  content state: `pending` until processed, `extracted`, `unsupported` or
  `failed`, with a classified reason (`unsupported_format`, `too_large`,
  `too_many_pages`, `timeout`, `corrupted`, `ocr_unavailable`, or a
  connector class), and the OCR flag. Extraction never changes the content
  state: the processing of epic 5 does, once the text is indexed.
- The outcome describes one revision of the content: each content change
  synchronization detects advances the revision of the entry and makes its
  extraction pending again, while a rename or an identical discovery keeps
  both. An extraction records its outcome only if the revision it read is
  still the current one.
- A document with no text at all, such as a blank scan, is extracted with an
  empty text, not failed.
- The extraction step (`internal/core/sources/extraction`) is called by the
  processing of epic 5 with the revision to extract, and returns the text in
  memory. It runs no loop of its own: claiming, leasing and retrying belong
  to the work queue (#33). A caller that stops it records nothing, and the
  entry stays pending.
- A failed or unsupported document is shown with its reason on the Source
  catalog screen. No manual retry is added: a changed document is processed
  again, and the retry of a failure is the policy of the work queue (#33).

### Personal data

- Extracted text is document content and may hold personal data of any
  category. It lives in the memory of one processing only, never in a log,
  a response, a run, an audit fact or a file.
- Logs carry entry identifiers, formats, outcomes, reasons, page counts and
  durations only.
- indecis-ocr runs inside RAG: it is no processor and receives no data.

## Deferred

| Topic | Owner |
| --- | --- |
| No byte of a document on the RAG server | Product owner, after the MVP |
| A decompression budget for PDF streams, accepted as a known risk by #30 | indecis-ocr maintainers |
| Further formats: DOC, XLSX, PPTX, ODS, ODP, RTF, HTML, TIFF | The review that adds them |
| Retry policy of failed documents | Settled: [epic 5 review](05-indexing.md#failure-policy) |
| Handwriting and scripts other than Latin, Greek and Cyrillic | indecis-ocr maintainers |

## Exit criteria

- The text of a document in a retained format is obtained from a streamed
  read, within the size, time and page bounds (#28, #29, #30).
- Tests feed each bound a document just under it and one just over it,
  including a DOCX and an ODT whose text part expands past
  `RAG_EXTRACTION_MAX_EXPANDED` and an image past `RAG_OCR_MAX_PIXELS`, and
  check that the refusal happens before the large allocation (#28, #29,
  #30).
- No source file and no extracted text remain on any storage after a
  successful, a failed or an interrupted processing (#28).
- A PDF without a text layer, and a PNG or JPEG image, are read by OCR and
  flagged (#30).
- Each document shows its extraction outcome, and its OCR flag, on the
  Source catalog screen; an unsupported or failing document is reported with
  its reason, never silently skipped (#31).
- Logs hold no document content.
- `make verify` and `make docker-build` pass.
