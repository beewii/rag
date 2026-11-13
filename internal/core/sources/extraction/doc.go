// Package extraction obtains the text of a catalog entry: it streams the
// document from its connector, routes it to the extractor of its format, and
// records the outcome on the entry, without keeping the file or the text.
//
// The bytes of a document are read once, in memory, within the size bound of
// the deployment; nothing is written to disk, not even a temporary file. The
// text is handed in memory to the caller, the processing of epic 5, which
// chunks and indexes it: it is never stored. An extractor bounds what a file
// expands to before allocating it.
//
// The outcome describes one revision of the content of the entry: an
// extraction whose entry changed meanwhile records nothing. An extraction
// interrupted by its caller records nothing either, so the entry stays
// pending and is extracted again from its source. A format no extractor
// handles is recorded unsupported, never skipped. A failure of the
// deployment rather than of the document, such as a store error, a provider
// no connector serves, or a credential key the deployment lacks, is
// returned to the caller and never recorded on the entry.
//
// Logs carry entry identifiers, formats, outcomes, reasons and durations
// only: never a name, a path, a provider message, a credential or content.
// See docs/implementation/04-extraction.md.
package extraction
