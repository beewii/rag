// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"strings"
	"testing"
	"testing/fstest"
)

func catalogFS(files map[string]string) fstest.MapFS {
	fsys := fstest.MapFS{}
	for name, content := range files {
		fsys[name] = &fstest.MapFile{Data: []byte(content)}
	}
	return fsys
}

func TestCatalogsResolveTheClosestLanguage(t *testing.T) {
	catalogs, err := LoadCatalogs(catalogFS(map[string]string{
		"en.json":     `{"title": "Settings", "greeting": "Hello, %s.", "rate": "100%", "only_en": "English only"}`,
		"fr.json":     `{"title": "Réglages", "greeting": "Bonjour, %s."}`,
		"pt-BR.json":  `{"title": "Configurações"}`,
		"x-demo.json": `{"title": "Demo"}`,
		"notes.txt":   "ignored",
	}))
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		locale, tag, title string
	}{
		{"en", "en", "Settings"},
		{"fr", "fr", "Réglages"},
		{"FR", "fr", "Réglages"},
		{"fr-CA", "fr", "Réglages"},
		{"pt-br", "pt-BR", "Configurações"},
		{"pt", "en", "Settings"},
		{"x-demo", "x-demo", "Demo"},
		{"de", "en", "Settings"},
		{"", "en", "Settings"},
		{"not a tag", "en", "Settings"},
	} {
		localizer := catalogs.For(test.locale)
		if localizer.Tag != test.tag || localizer.T("title") != test.title {
			t.Errorf("For(%q) = %q %q, want %q %q", test.locale, localizer.Tag, localizer.T("title"), test.tag, test.title)
		}
	}
	fr := catalogs.For("fr")
	if got := fr.T("greeting", "Ada"); got != "Bonjour, Ada." {
		t.Errorf("greeting = %q", got)
	}
	if got := fr.T("only_en"); got != "English only" {
		t.Errorf("a key the language lacks = %q, want the English text", got)
	}
	if got := fr.T("missing.key"); got != "missing.key" {
		t.Errorf("an unknown key = %q, want the key", got)
	}
	if got := fr.T("rate"); got != "100%" {
		t.Errorf("a message without arguments = %q, want it verbatim", got)
	}
	if got := (Localizer{}).T("title"); got != "title" {
		t.Errorf("zero Localizer = %q, want the key", got)
	}
}

func TestLoadCatalogsRefusesAnInvalidSet(t *testing.T) {
	for name, test := range map[string]struct {
		files map[string]string
		want  string
	}{
		"no source":         {map[string]string{"fr.json": `{"a": "b"}`}, "en.json is required"},
		"empty source":      {map[string]string{"en.json": `{}`}, "en.json is required"},
		"malformed":         {map[string]string{"en.json": `{"a": "b"}`, "fr.json": `{"a":`}, "decode catalog fr.json"},
		"plural object":     {map[string]string{"en.json": `{"a": {"other": "b"}}`}, "decode catalog en.json"},
		"null document":     {map[string]string{"en.json": `{"a": "b"}`, "fr.json": `null`}, "fr.json must be a JSON object"},
		"null message":      {map[string]string{"en.json": `{"a": "b"}`, "fr.json": `{"a": null}`}, `"a" must be a string`},
		"bad name":          {map[string]string{"en.json": `{"a": "b"}`, "fr_FR.json": `{}`}, "named after a language tag"},
		"single letter":     {map[string]string{"en.json": `{"a": "b"}`, "a-demo.json": `{}`}, "named after a language tag"},
		"bare private use":  {map[string]string{"en.json": `{"a": "b"}`, "x.json": `{}`}, "named after a language tag"},
		"duplicate":         {map[string]string{"en.json": `{"a": "b"}`, "fr.json": `{}`, "FR.json": `{}`}, "duplicates the language"},
		"key not in source": {map[string]string{"en.json": `{"a": "b"}`, "fr.json": `{"c": "d"}`}, `defines "c"`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := LoadCatalogs(catalogFS(test.files))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("LoadCatalogs() error = %v, want it to contain %q", err, test.want)
			}
		})
	}
}
