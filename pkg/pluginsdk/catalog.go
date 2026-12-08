// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"regexp"
	"strings"
)

// SourceLocale is the language every plugin catalog is written in first. Its
// catalog defines the key set and is the fallback for a key or a locale
// another catalog lacks.
const SourceLocale = "en"

// catalogName is a BCP 47 language tag followed by .json, such as fr.json,
// pt-BR.json or the private-use x-demo.json.
var catalogName = regexp.MustCompile(`^((?:[A-Za-z]{2,8}(?:-[A-Za-z0-9]{1,8})*|[Xx](?:-[A-Za-z0-9]{1,8})+))\.json$`)

// Catalogs holds the UI messages of a plugin, one flat JSON object of
// strings per language. A plugin embeds them and resolves them from the
// locale the host states in Request.Locale, so its copy never depends on the
// host catalogs.
type Catalogs struct {
	// messages is keyed by the lower-case tag.
	messages map[string]map[string]string
	// tags maps a lower-case tag to its file spelling.
	tags map[string]string
}

// LoadCatalogs reads every <tag>.json file at the root of fsys, typically an
// fs.Sub of an embed.FS. The en catalog is required and defines the key set:
// another catalog may omit a key, which then renders in English, but may not
// add one.
func LoadCatalogs(fsys fs.FS) (*Catalogs, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("list catalogs: %w", err)
	}
	catalogs := &Catalogs{messages: map[string]map[string]string{}, tags: map[string]string{}}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		match := catalogName.FindStringSubmatch(entry.Name())
		if match == nil {
			return nil, fmt.Errorf("catalog %s must be named after a language tag", entry.Name())
		}
		tag, folded := match[1], strings.ToLower(match[1])
		if _, ok := catalogs.tags[folded]; ok {
			return nil, fmt.Errorf("catalog %s duplicates the language of %s.json", entry.Name(), catalogs.tags[folded])
		}
		data, err := fs.ReadFile(fsys, entry.Name())
		if err != nil {
			return nil, fmt.Errorf("read catalog %s: %w", entry.Name(), err)
		}
		// Pointers tell a null, which would render as an empty label, apart
		// from a string.
		var decoded map[string]*string
		if err := json.Unmarshal(data, &decoded); err != nil {
			return nil, fmt.Errorf("decode catalog %s: %w", entry.Name(), err)
		}
		if decoded == nil {
			return nil, fmt.Errorf("catalog %s must be a JSON object of strings", entry.Name())
		}
		messages := make(map[string]string, len(decoded))
		for key, value := range decoded {
			if value == nil {
				return nil, fmt.Errorf("catalog %s: message %q must be a string", entry.Name(), key)
			}
			messages[key] = *value
		}
		catalogs.messages[folded], catalogs.tags[folded] = messages, tag
	}
	source := catalogs.messages[SourceLocale]
	if len(source) == 0 {
		return nil, fmt.Errorf("catalog %s.json is required and must define a message", SourceLocale)
	}
	for folded, messages := range catalogs.messages {
		for key := range messages {
			if _, ok := source[key]; !ok {
				return nil, fmt.Errorf("catalog %s.json defines %q, which %s.json lacks", catalogs.tags[folded], key, SourceLocale)
			}
		}
	}
	return catalogs, nil
}

// For returns the localizer of the catalog closest to locale: the same tag,
// then its base language (fr for fr-CA), then en. The host sends a tag it
// supports, so a plugin without that catalog renders in English.
func (c *Catalogs) For(locale string) Localizer {
	folded := strings.ToLower(locale)
	for {
		if messages, ok := c.messages[folded]; ok {
			return Localizer{Tag: c.tags[folded], messages: messages, source: c.messages[SourceLocale]}
		}
		cut := strings.LastIndexByte(folded, '-')
		if cut < 0 {
			break
		}
		folded = folded[:cut]
	}
	return Localizer{Tag: c.tags[SourceLocale], messages: c.messages[SourceLocale], source: c.messages[SourceLocale]}
}

// Localizer renders the messages of one language. Its zero value renders
// every key as itself.
type Localizer struct {
	// Tag is the language of the catalog, for the lang attribute of a page.
	Tag string

	messages map[string]string
	source   map[string]string
}

// T returns the message of key, formatted with args by fmt.Sprintf when any
// are given. A key the language lacks renders in English, and a key no
// catalog defines renders as itself.
func (l Localizer) T(key string, args ...any) string {
	message, ok := l.messages[key]
	if !ok {
		message, ok = l.source[key]
	}
	if !ok {
		return key
	}
	if len(args) == 0 {
		return message
	}
	return fmt.Sprintf(message, args...)
}
