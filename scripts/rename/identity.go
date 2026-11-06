package main

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const manifestName = ".rename.json"

var (
	slugPattern       = regexp.MustCompile(`^[a-z][a-z0-9]*(?:-[a-z0-9]+)*$`)
	envPrefixPattern  = regexp.MustCompile(`^[A-Z][A-Z0-9]*(?:_[A-Z0-9]+)*_$`)
	postgresIDPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	modulePartPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._~-]*$`)
)

type identity struct {
	DisplayName        string `json:"display_name"`
	ModulePath         string `json:"module_path"`
	BinarySlug         string `json:"binary_slug"`
	EnvPrefix          string `json:"env_prefix"`
	PostgresIdentifier string `json:"postgres_identifier"`
}

func (id identity) validate() error {
	validations := []struct {
		name  string
		value string
		check func(string) error
	}{
		{name: "display_name", value: id.DisplayName, check: validateDisplayName},
		{name: "module_path", value: id.ModulePath, check: validateModulePath},
		{name: "binary_slug", value: id.BinarySlug, check: validateSlug},
		{name: "env_prefix", value: id.EnvPrefix, check: validateEnvPrefix},
		{name: "postgres_identifier", value: id.PostgresIdentifier, check: validatePostgresIdentifier},
	}
	for _, validation := range validations {
		if err := validation.check(validation.value); err != nil {
			return fmt.Errorf("%s: %w", validation.name, err)
		}
	}
	return nil
}

func (id identity) json() ([]byte, error) {
	data, err := json.MarshalIndent(id, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode rename manifest: %w", err)
	}
	return append(data, '\n'), nil
}

func validateDisplayName(value string) error {
	if value == "" || strings.TrimSpace(value) != value {
		return fmt.Errorf("must not be empty or have leading or trailing whitespace")
	}
	if !utf8.ValidString(value) {
		return fmt.Errorf("must be valid UTF-8")
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return fmt.Errorf("must not contain control characters")
		}
		if r == '/' || r == '\\' {
			return fmt.Errorf("must not contain path separators")
		}
	}
	if len(splitDisplayWords(value)) == 0 {
		return fmt.Errorf("must contain at least one letter or digit")
	}
	return nil
}

func validateModulePath(value string) error {
	if value == "" || strings.TrimSpace(value) != value {
		return fmt.Errorf("must not be empty or have surrounding whitespace")
	}
	if strings.Contains(value, "\\") || strings.HasPrefix(value, "/") || strings.HasSuffix(value, "/") {
		return fmt.Errorf("must be a slash-separated Go module path")
	}
	parts := strings.Split(value, "/")
	if len(parts) < 2 || !strings.Contains(parts[0], ".") {
		return fmt.Errorf("must start with a domain and contain at least one slash")
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || !modulePartPattern.MatchString(part) {
			return fmt.Errorf("contains invalid path element %q", part)
		}
	}
	return nil
}

func validateSlug(value string) error {
	if !slugPattern.MatchString(value) {
		return fmt.Errorf("must be kebab-case starting with a lowercase letter")
	}
	return nil
}

func validateEnvPrefix(value string) error {
	if !envPrefixPattern.MatchString(value) {
		return fmt.Errorf("must use uppercase words and include one trailing underscore")
	}
	return nil
}

func validatePostgresIdentifier(value string) error {
	if len(value) > 63 {
		return fmt.Errorf("must be at most 63 bytes")
	}
	if !postgresIDPattern.MatchString(value) {
		return fmt.Errorf("must be lowercase snake_case starting with a letter")
	}
	return nil
}

func splitDisplayWords(value string) []string {
	return strings.FieldsFunc(value, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

func kebabFromDisplay(value string) string {
	words := splitDisplayWords(value)
	for index := range words {
		words[index] = strings.ToLower(words[index])
	}
	return strings.Join(words, "-")
}

func suggestModule(currentModule, displayName string) string {
	slug := kebabFromDisplay(displayName)
	if slug == "" {
		return currentModule
	}
	parent := path.Dir(currentModule)
	if parent == "." || parent == "/" {
		return slug
	}
	return parent + "/" + slug
}

func suggestSlug(modulePath, displayName string) string {
	base := path.Base(modulePath)
	if validateSlug(base) == nil {
		return base
	}
	return kebabFromDisplay(displayName)
}

func suggestEnvPrefix(slug string) string {
	return strings.ToUpper(strings.ReplaceAll(slug, "-", "_")) + "_"
}

func suggestPostgresIdentifier(slug string) string {
	return strings.ReplaceAll(slug, "-", "_")
}

type nameForms struct {
	spacedLower string
	spacedUpper string
	pascal      string
	camel       string
	compactLow  string
	compactUp   string
}

func formsForDisplay(value string) nameForms {
	words := splitDisplayWords(value)
	lowerWords := make([]string, len(words))
	pascalWords := make([]string, len(words))
	for index, word := range words {
		lowerWords[index] = strings.ToLower(word)
		pascalWords[index] = pascalWord(word)
	}
	pascal := strings.Join(pascalWords, "")
	camel := pascal
	if len(pascalWords) > 0 {
		first := pascalWords[0]
		if isAcronym(first) {
			first = strings.ToLower(first)
		} else {
			first = lowerFirst(first)
		}
		camel = first + strings.Join(pascalWords[1:], "")
	}
	compactLower := strings.Join(lowerWords, "")
	return nameForms{
		spacedLower: strings.Join(lowerWords, " "),
		spacedUpper: strings.ToUpper(strings.Join(lowerWords, " ")),
		pascal:      pascal,
		camel:       camel,
		compactLow:  compactLower,
		compactUp:   strings.ToUpper(compactLower),
	}
}

func pascalWord(word string) string {
	if isAcronym(word) {
		return word
	}
	runes := []rune(strings.ToLower(word))
	if len(runes) == 0 {
		return ""
	}
	runes[0] = unicode.ToUpper(runes[0])
	return string(runes)
}

func isAcronym(word string) bool {
	uppercase := 0
	for _, r := range word {
		if unicode.IsUpper(r) {
			uppercase++
		}
	}
	return uppercase > 1
}

func lowerFirst(value string) string {
	runes := []rune(value)
	if len(runes) > 0 {
		runes[0] = unicode.ToLower(runes[0])
	}
	return string(runes)
}

type replacement struct {
	old string
	new string
}

func replacementsFor(oldIdentity, newIdentity identity) []replacement {
	oldForms := formsForDisplay(oldIdentity.DisplayName)
	newForms := formsForDisplay(newIdentity.DisplayName)
	candidates := []replacement{
		{old: oldIdentity.ModulePath, new: newIdentity.ModulePath},
		{old: oldIdentity.EnvPrefix, new: newIdentity.EnvPrefix},
		{old: oldIdentity.DisplayName, new: newIdentity.DisplayName},
		{old: oldForms.spacedLower, new: newForms.spacedLower},
		{old: oldForms.spacedUpper, new: newForms.spacedUpper},
		{old: oldIdentity.BinarySlug, new: newIdentity.BinarySlug},
		{old: oldIdentity.PostgresIdentifier, new: newIdentity.PostgresIdentifier},
		{old: oldForms.pascal, new: newForms.pascal},
		{old: oldForms.camel, new: newForms.camel},
		{old: oldForms.compactLow, new: newForms.compactLow},
		{old: oldForms.compactUp, new: newForms.compactUp},
	}

	seen := make(map[string]struct{}, len(candidates))
	replacements := make([]replacement, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate.old == "" || candidate.old == candidate.new {
			continue
		}
		if _, exists := seen[candidate.old]; exists {
			continue
		}
		seen[candidate.old] = struct{}{}
		replacements = append(replacements, candidate)
	}
	sort.SliceStable(replacements, func(i, j int) bool {
		return len(replacements[i].old) > len(replacements[j].old)
	})
	return replacements
}

func newStringReplacer(replacements []replacement) *strings.Replacer {
	pairs := make([]string, 0, len(replacements)*2)
	for _, replacement := range replacements {
		pairs = append(pairs, replacement.old, replacement.new)
	}
	return strings.NewReplacer(pairs...)
}
