package domain

import (
	"strings"
	"unicode"
)

// DefaultPhonePrefix is the default country+mobile prefix used when normalizing local phone numbers.
const DefaultPhonePrefix = "549"

// NormalizePhone strips whitespace and punctuation, removes leading '+' or '00',
// and prepends defaultPrefix (default "549") to local numbers (<= 10 digits after stripping leading '0').
func NormalizePhone(raw, defaultPrefix string) string {
	prefix := digitsOnly(defaultPrefix)
	if prefix == "" {
		prefix = DefaultPhonePrefix
	}

	cleaned := strings.TrimSpace(raw)
	cleaned = strings.TrimPrefix(cleaned, "+")
	digits := digitsOnly(cleaned)
	digits = strings.TrimPrefix(digits, "00")
	digits = strings.TrimLeft(digits, "0")
	if digits == "" {
		return ""
	}

	if strings.HasPrefix(digits, prefix) {
		return digits
	}

	if len(digits) <= 10 {
		return prefix + digits
	}

	return digits
}

func digitsOnly(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}
