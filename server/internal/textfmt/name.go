package textfmt

import (
	"errors"
	"strings"
	"unicode"
)

// bidiFormat: r is a bidirectional formatting character (marks, embeddings, overrides, isolates).
func bidiFormat(r rune) bool {
	switch {
	case r == 0x061C, r == 0x200E, r == 0x200F, r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069:
		return true
	}
	return false
}

// ValidateName checks a person-facing name: 1–40 characters, no control characters (C0 and C1) and no bidirectional
// formatting characters (they would let a name show as another in the apps), and returns its trimmed form.
func ValidateName(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", errors.New("name is required")
	}
	if len([]rune(s)) > 40 {
		return "", errors.New("name is longer than 40 characters")
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return "", errors.New("name has a control character")
		}
		if bidiFormat(r) {
			return "", errors.New("name has a bidirectional formatting character")
		}
	}
	return s, nil
}
