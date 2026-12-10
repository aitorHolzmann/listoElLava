package domain_test

import (
	"testing"

	"github.com/aitorHolzmann/listoElLava/internal/domain"
)

func TestNormalizePhone(t *testing.T) {
	tests := []struct {
		name          string
		raw           string
		defaultPrefix string
		want          string
	}{
		{
			name:          "empty string returns empty",
			raw:           "",
			defaultPrefix: "549",
			want:          "",
		},
		{
			name:          "whitespace and punctuation only returns empty",
			raw:           "  +()- . ",
			defaultPrefix: "549",
			want:          "",
		},
		{
			name:          "zeros only returns empty",
			raw:           "00",
			defaultPrefix: "549",
			want:          "",
		},
		{
			name:          "already has +549 prefix with spaces and dashes",
			raw:           "+54 9 11 1234-5678",
			defaultPrefix: "549",
			want:          "5491112345678",
		},
		{
			name:          "already has 00549 international prefix",
			raw:           "005491112345678",
			defaultPrefix: "549",
			want:          "5491112345678",
		},
		{
			name:          "local 10-digit number without leading zero prepends default prefix",
			raw:           "11 1234-5678",
			defaultPrefix: "549",
			want:          "5491112345678",
		},
		{
			name:          "local number with leading trunk zero strips zero before prepending",
			raw:           "011 1234-5678",
			defaultPrefix: "549",
			want:          "5491112345678",
		},
		{
			name:          "interior local number with leading zero",
			raw:           "(0351) 456-7890",
			defaultPrefix: "549",
			want:          "5493514567890",
		},
		{
			name:          "empty default prefix defaults to 549",
			raw:           "11 2222-3333",
			defaultPrefix: "",
			want:          "5491122223333",
		},
		{
			name:          "custom default prefix",
			raw:           "099 123 456",
			defaultPrefix: "598",
			want:          "59899123456",
		},
		{
			name:          "international number over 10 digits kept intact",
			raw:           "+1 (415) 555-0199",
			defaultPrefix: "549",
			want:          "14155550199",
		},
		{
			name:          "54 without 9 over 10 digits kept intact",
			raw:           "541112345678",
			defaultPrefix: "549",
			want:          "541112345678",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := domain.NormalizePhone(tt.raw, tt.defaultPrefix)
			if got != tt.want {
				t.Fatalf("NormalizePhone(%q, %q) = %q, want %q", tt.raw, tt.defaultPrefix, got, tt.want)
			}
		})
	}
}
