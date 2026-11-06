package domain

import "testing"

func TestNormalizeLocale(t *testing.T) {
	for input, want := range map[string]string{
		"":            "",
		" ":           "",
		" fr ":        "fr",
		" fr ":        "fr",
		"fr-FR":       "fr-FR",
		"pt-BR":       "pt-BR",
		"es-419":      "es-419",
		"zh-Hant":     "zh-Hant",
		"zh-Hant-TW":  "zh-Hant-TW",
		"yue-Hant-HK": "yue-Hant-HK",
		"ast":         "ast",
	} {
		if got, ok := NormalizeLocale(input); !ok || got != want {
			t.Errorf("NormalizeLocale(%q)=%q,%v want %q", input, got, ok, want)
		}
	}
	for _, input := range []string{"FR", "fr-fr", "fr_FR", "en-us", "english", "e", "fr-Latn-fr", "en-US-x-test", "zh-hant-TW", "de-CH-1996", "fr-", "-FR", "fr--FR", "fr-FR-FR", "fr-1234", "abcd-Hant-419", "fr-LATN", "fr-12", "é"} {
		if got, ok := NormalizeLocale(input); ok {
			t.Errorf("NormalizeLocale(%q)=%q accepted", input, got)
		}
	}
}
