package domain

import "strings"

// MaxLocaleBytes bounds a canonical tag: a 3-letter language, a script and a
// 3-digit region.
const MaxLocaleBytes = 12

// NormalizeLocale trims a member's preferred interface language and reports
// whether it is empty or a canonical language tag: 2-3 lowercase letters,
// then optionally a script with only its first letter uppercase, then
// optionally a 2-letter uppercase or 3-digit region. Case is significant and
// never rewritten, and variants, extensions and private-use subtags are
// refused. A valid tag is kept whether or not the interface offers it.
func NormalizeLocale(value string) (string, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", true
	}
	if len(value) > MaxLocaleBytes {
		return "", false
	}
	subtags := strings.Split(value, "-")
	if len(subtags[0]) < 2 || len(subtags[0]) > 3 || !every(subtags[0], isLower) {
		return "", false
	}
	rest := subtags[1:]
	if len(rest) > 0 && len(rest[0]) == 4 {
		if !isUpper(rest[0][0]) || !every(rest[0][1:], isLower) {
			return "", false
		}
		rest = rest[1:]
	}
	if len(rest) > 0 {
		region := rest[0]
		if !(len(region) == 2 && every(region, isUpper)) && !(len(region) == 3 && every(region, isDigit)) {
			return "", false
		}
		rest = rest[1:]
	}
	if len(rest) > 0 {
		return "", false
	}
	return value, true
}

func every(value string, accept func(byte) bool) bool {
	for i := range len(value) {
		if !accept(value[i]) {
			return false
		}
	}
	return true
}

func isLower(c byte) bool { return c >= 'a' && c <= 'z' }
func isUpper(c byte) bool { return c >= 'A' && c <= 'Z' }
func isDigit(c byte) bool { return c >= '0' && c <= '9' }
