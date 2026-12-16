package domain

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

var (
	// Student ID: starts with 4-digit year (20xx), 2 college digits, then variable student number (1-10 digits).
	// Example: 2023170008 (10 digits), total allowed length 7..16 digits.
	studentIDRegex = regexp.MustCompile(`^20\d{2}\d{2}\d{1,10}$`)

	// Deterministic event slug: starts with alphanumeric, allows letters, digits, dot, dash, underscore.
	eventIDRegex = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{1,127}$`)

	validEventTypes = map[EventType]struct{}{
		EventTypeQuiz:       {},
		EventTypeMidterm:    {},
		EventTypeFinal:      {},
		EventTypePractical:  {},
		EventTypeDiscussion: {},
		EventTypeDeadline:   {},
		EventTypeOther:      {},
	}

	validEventStatuses = map[EventStatus]struct{}{
		EventStatusActive:    {},
		EventStatusCancelled: {},
	}
)

// NormalizeStudentID trims whitespace and converts Arabic-Indic / Persian digits to ASCII digits.
func NormalizeStudentID(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	for _, r := range trimmed {
		switch {
		case r >= '٠' && r <= '٩':
			b.WriteRune('0' + (r - '٠'))
		case r >= '۰' && r <= '۹':
			b.WriteRune('0' + (r - '۰'))
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// ValidateStudentID normalizes and validates a student ID (e.g. 2023170008).
func ValidateStudentID(raw string) (string, error) {
	norm := NormalizeStudentID(raw)
	if !studentIDRegex.MatchString(norm) {
		return "", fmt.Errorf("invalid student_id %q: must be digits starting with year (20xx) + 2 college digits + student number (7-16 digits)", raw)
	}
	return norm, nil
}

// ValidateEventID trims and validates an event identifier slug.
func ValidateEventID(raw string) (string, error) {
	id := strings.TrimSpace(raw)
	if !eventIDRegex.MatchString(id) {
		return "", fmt.Errorf("invalid event id %q: must be 2-128 chars using letters, digits, '.', '-', '_'", raw)
	}
	return id, nil
}

// ValidateEventType parses and validates an event type.
func ValidateEventType(raw string) (EventType, error) {
	t := EventType(strings.ToLower(strings.TrimSpace(raw)))
	if _, ok := validEventTypes[t]; !ok {
		return "", fmt.Errorf("invalid event type %q: allowed values are quiz, midterm, final, practical, discussion, deadline, other", raw)
	}
	return t, nil
}

// ValidateEventStatus parses and validates an event status (defaults to active if empty).
func ValidateEventStatus(raw string) (EventStatus, error) {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "" {
		return EventStatusActive, nil
	}
	s := EventStatus(trimmed)
	if _, ok := validEventStatuses[s]; !ok {
		return "", fmt.Errorf("invalid event status %q: allowed values are active, cancelled", raw)
	}
	return s, nil
}

// ParseTimestamp parses RFC3339 timestamps or local date/time strings in defaultLoc.
func ParseTimestamp(raw string, defaultLoc *time.Location) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, fmt.Errorf("timestamp is required")
	}
	if defaultLoc == nil {
		defaultLoc = time.UTC
	}

	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.In(defaultLoc), nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.In(defaultLoc), nil
	}

	localLayouts := []string{
		"2006-01-02T15:04:05",
		"2006-01-02T15:04",
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		"2006-01-02",
	}
	for _, layout := range localLayouts {
		if t, err := time.ParseInLocation(layout, s, defaultLoc); err == nil {
			return t, nil
		}
	}

	return time.Time{}, fmt.Errorf("invalid timestamp %q: expected RFC3339 or YYYY-MM-DD[THH:MM[:SS]]", raw)
}
