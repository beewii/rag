// Package i18n holds the message catalogs of the user interface and the
// language negotiation shared by the adapters.
//
// Each supported language is one embedded locales/<tag>.json file named after
// its canonical BCP 47 tag. A file maps stable message keys to either a
// golang.org/x/text/message format string or an object of CLDR plural forms
// ("zero", "one", "two", "few", "many", "other"; "other" is required) selected
// by the first argument. Every file defines "locale.name", the language's
// native name.
//
// English (locales/en.json) is the source: it defines the key set and is the
// fallback for a key another catalog lacks. Tests require every catalog to
// define exactly the source keys with the same formatting verbs.
//
// To add a language, copy locales/en.json to locales/<tag>.json and translate
// it. Loading discovers the file; no code changes.
//
// Lookup accepts only a supported canonical tag, such as a cookie value.
// Closest serves a stored account locale, which may name a language the
// interface does not offer, in the nearest supported language.
//
// Has reports whether the source catalog defines a key, which a printer
// cannot: it renders a missing key as itself. The console uses it for the
// optional plugin.<name>.title and plugin.<name>.description of a plugin.
package i18n
