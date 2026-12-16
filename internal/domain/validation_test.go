package domain

import (
	"testing"
	"time"
)

func TestValidateStudentID(t *testing.T) {
	validCases := []struct {
		in   string
		want string
	}{
		{"2023170008", "2023170008"},
		{"  2023170008  ", "2023170008"},
		{"2023171", "2023171"},               // 1-digit college number
		{"20231700001234", "20231700001234"}, // longer college number
		{"٢٠٢٣١٧٠٠٠٨", "2023170008"},         // Arabic-Indic digits
		{"۲۰۲۳۱۷۰۰۰۸", "2023170008"},         // Persian digits
	}
	for _, tc := range validCases {
		got, err := ValidateStudentID(tc.in)
		if err != nil {
			t.Errorf("ValidateStudentID(%q) unexpected error: %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ValidateStudentID(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	invalidCases := []string{
		"",
		"abc123456",
		"1999170008",           // doesn't start with 20xx
		"202317",               // missing student college number
		"2023-17-0008",         // dashes not allowed
		"20231700000000000001", // too long (>16 digits)
	}
	for _, raw := range invalidCases {
		if _, err := ValidateStudentID(raw); err == nil {
			t.Errorf("ValidateStudentID(%q) expected error, got nil", raw)
		}
	}
}

func TestParseTimestamp(t *testing.T) {
	cairo, err := time.LoadLocation("Africa/Cairo")
	if err != nil {
		t.Fatalf("load Cairo tz: %v", err)
	}

	inputs := []string{
		"2026-12-20T10:00:00+02:00",
		"2026-12-20T08:00:00Z",
		"2026-12-20T10:00:00",
		"2026-12-20 10:00",
		"2026-12-20",
	}
	for _, in := range inputs {
		if _, err := ParseTimestamp(in, cairo); err != nil {
			t.Errorf("ParseTimestamp(%q) unexpected error: %v", in, err)
		}
	}

	if _, err := ParseTimestamp("not-a-date", cairo); err == nil {
		t.Errorf("expected error for invalid timestamp")
	}
}
