// Package extractors holds the extractors of the formats that carry their
// text: plain text, Markdown and CSV, DOCX and ODT. Each implements the
// extraction port of the sources context, in pure Go, with no external tool.
//
// An extractor reads the bytes the pipeline streams to it, within its size
// bound, and holds them in memory; it writes no file. A DOCX or an ODT is a
// ZIP archive: only the part that holds the text (word/document.xml,
// content.xml) is decompressed, through a reader that stops at the expansion
// bound. A ZIP document is checked from its first bytes before the rest is
// read, and a text document is refused when a NUL byte shows in its first
// 8 KiB; a file that does not match, or does not parse, is
// extraction.ErrCorrupted. Errors never quote content.
//
// The text keeps the structure later stages use: one page, of paragraphs,
// with the headings the format marks; a text box or a note is a paragraph of
// its own, and runs of whitespace are collapsed. Headers, footers and
// comments, with their author, are left out. See
// docs/implementation/04-extraction.md.
package extractors
