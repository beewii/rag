package extractors

import "github.com/beewii/rag/internal/core/sources/extraction"

// Formats of this package, as their routes name them.
const (
	FormatText     extraction.Format = "text"
	FormatMarkdown extraction.Format = "markdown"
	FormatCSV      extraction.Format = "csv"
	FormatDOCX     extraction.Format = "docx"
	FormatODT      extraction.Format = "odt"
)

// Routes are the formats of this package, by media type and extension.
func Routes() []extraction.Route {
	return []extraction.Route{
		{Format: FormatText, Extractor: Text{}, MediaTypes: []string{"text/plain"}, Extensions: []string{".txt"}},
		{Format: FormatMarkdown, Extractor: Markdown{}, MediaTypes: []string{"text/markdown", "text/x-markdown"}, Extensions: []string{".md", ".markdown"}},
		{Format: FormatCSV, Extractor: CSV{}, MediaTypes: []string{"text/csv", "application/csv"}, Extensions: []string{".csv"}},
		{Format: FormatDOCX, Extractor: DOCX{}, MediaTypes: []string{"application/vnd.openxmlformats-officedocument.wordprocessingml.document"}, Extensions: []string{".docx"}},
		{Format: FormatODT, Extractor: ODT{}, MediaTypes: []string{"application/vnd.oasis.opendocument.text"}, Extensions: []string{".odt"}},
	}
}
