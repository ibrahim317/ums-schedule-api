package domain

import "time"

// EventType enumerates supported academic event categories.
type EventType string

const (
	EventTypeQuiz       EventType = "quiz"
	EventTypeMidterm    EventType = "midterm"
	EventTypeFinal      EventType = "final"
	EventTypePractical  EventType = "practical"
	EventTypeDiscussion EventType = "discussion"
	EventTypeDeadline   EventType = "deadline"
	EventTypeOther      EventType = "other"
)

// EventStatus controls whether an event is active or marked cancelled.
type EventStatus string

const (
	EventStatusActive    EventStatus = "active"
	EventStatusCancelled EventStatus = "cancelled"
)

// Event represents a shared schedule announcement (e.g. a midterm, quiz, practical, or discussion).
type Event struct {
	ID        string      `json:"id"`
	Title     string      `json:"title"`
	Type      EventType   `json:"type"`
	Course    string      `json:"course,omitempty"`
	StartsAt  time.Time   `json:"starts_at"`
	EndsAt    *time.Time  `json:"ends_at,omitempty"`
	Location  string      `json:"location,omitempty"`
	Committee string      `json:"committee,omitempty"`
	Section   string      `json:"section,omitempty"`
	Notes     string      `json:"notes,omitempty"`
	Status    EventStatus `json:"status"`
	YearTag   string      `json:"year_tag,omitempty"`
	CreatedBy string      `json:"created_by,omitempty"`
	CreatedAt time.Time   `json:"created_at"`
	UpdatedAt time.Time   `json:"updated_at"`
}

// EffectiveEnd returns EndsAt when set, otherwise StartsAt. Used for 7-day retention checks.
func (e Event) EffectiveEnd() time.Time {
	if e.EndsAt != nil {
		return *e.EndsAt
	}
	return e.StartsAt
}

// Assignment links a specific student_id to an Event, with optional per-student overrides.
type Assignment struct {
	EventID   string     `json:"event_id"`
	StudentID string     `json:"student_id"`
	StartsAt  *time.Time `json:"starts_at,omitempty"`
	EndsAt    *time.Time `json:"ends_at,omitempty"`
	Location  string     `json:"location,omitempty"`
	Committee string     `json:"committee,omitempty"`
	Seat      string     `json:"seat,omitempty"`
	Section   string     `json:"section,omitempty"`
	Note      string     `json:"note,omitempty"`
	UpdatedAt time.Time  `json:"updated_at"`
}

// ResolvedStudentEvent is the merged view returned to a student for a single event.
type ResolvedStudentEvent struct {
	ID        string      `json:"id"`
	Title     string      `json:"title"`
	Type      EventType   `json:"type"`
	Course    string      `json:"course,omitempty"`
	StartsAt  time.Time   `json:"starts_at"`
	EndsAt    *time.Time  `json:"ends_at,omitempty"`
	Location  string      `json:"location,omitempty"`
	Committee string      `json:"committee,omitempty"`
	Seat      string      `json:"seat,omitempty"`
	Section   string      `json:"section,omitempty"`
	Notes     string      `json:"notes,omitempty"`
	Status    EventStatus `json:"status"`
	UpdatedAt time.Time   `json:"updated_at"`
}

// EffectiveEnd returns EndsAt when set, otherwise StartsAt.
func (r ResolvedStudentEvent) EffectiveEnd() time.Time {
	if r.EndsAt != nil {
		return *r.EndsAt
	}
	return r.StartsAt
}

// MergeResolved combines shared Event defaults with optional per-student Assignment overrides.
func MergeResolved(ev Event, a Assignment) ResolvedStudentEvent {
	startsAt := ev.StartsAt
	if a.StartsAt != nil {
		startsAt = *a.StartsAt
	}

	endsAt := ev.EndsAt
	if a.EndsAt != nil {
		endsAt = a.EndsAt
	}

	location := ev.Location
	if a.Location != "" {
		location = a.Location
	}

	committee := ev.Committee
	if a.Committee != "" {
		committee = a.Committee
	}

	section := ev.Section
	if a.Section != "" {
		section = a.Section
	}

	notes := ev.Notes
	if a.Note != "" {
		if notes != "" {
			notes = notes + "\n" + a.Note
		} else {
			notes = a.Note
		}
	}

	updatedAt := ev.UpdatedAt
	if a.UpdatedAt.After(updatedAt) {
		updatedAt = a.UpdatedAt
	}

	return ResolvedStudentEvent{
		ID:        ev.ID,
		Title:     ev.Title,
		Type:      ev.Type,
		Course:    ev.Course,
		StartsAt:  startsAt,
		EndsAt:    endsAt,
		Location:  location,
		Committee: committee,
		Seat:      a.Seat,
		Section:   section,
		Notes:     notes,
		Status:    ev.Status,
		UpdatedAt: updatedAt,
	}
}

// StudentScheduleResponse is the public API response payload for a student.
type StudentScheduleResponse struct {
	StudentID   string                 `json:"student_id"`
	GeneratedAt time.Time              `json:"generated_at"`
	Events      []ResolvedStudentEvent `json:"events"`
}

// IngestBatch is the JSON batch format accepted by POST /admin/v1/ingest.
type IngestBatch struct {
	Events []IngestEvent `json:"events"`
}

// IngestEvent describes a single event and its linked students in an ingest batch.
type IngestEvent struct {
	ID                 string             `json:"id"`
	Title              string             `json:"title"`
	Type               string             `json:"type"`
	Course             string             `json:"course,omitempty"`
	StartsAt           string             `json:"starts_at"`
	EndsAt             string             `json:"ends_at,omitempty"`
	Location           string             `json:"location,omitempty"`
	Committee          string             `json:"committee,omitempty"`
	Section            string             `json:"section,omitempty"`
	Notes              string             `json:"notes,omitempty"`
	Status             string             `json:"status,omitempty"`
	YearTag            string             `json:"year_tag,omitempty"`
	ReplaceAssignments bool               `json:"replace_assignments,omitempty"`
	Students           []string           `json:"students,omitempty"`
	Assignments        []IngestAssignment `json:"assignments,omitempty"`
}

// IngestAssignment describes a per-student assignment with optional overrides.
type IngestAssignment struct {
	StudentID string `json:"student_id"`
	StartsAt  string `json:"starts_at,omitempty"`
	EndsAt    string `json:"ends_at,omitempty"`
	Location  string `json:"location,omitempty"`
	Committee string `json:"committee,omitempty"`
	Seat      string `json:"seat,omitempty"`
	Section   string `json:"section,omitempty"`
	Note      string `json:"note,omitempty"`
}

// IngestEventPreview summarizes what will happen (or happened) to one event in a batch.
type IngestEventPreview struct {
	EventID             string `json:"event_id"`
	Title               string `json:"title"`
	Action              string `json:"action"` // "create" | "update"
	ReplaceAssignments  bool   `json:"replace_assignments"`
	AssignmentsReceived int    `json:"assignments_received"`
	AssignmentsAdded    int    `json:"assignments_added"`
	AssignmentsUpdated  int    `json:"assignments_updated"`
	AssignmentsRemoved  int    `json:"assignments_removed"`
}

// IngestResult is returned by POST /admin/v1/ingest (both dry-run and live commit).
type IngestResult struct {
	DryRun             bool                 `json:"dry_run"`
	EventsCreated      int                  `json:"events_created"`
	EventsUpdated      int                  `json:"events_updated"`
	AssignmentsAdded   int                  `json:"assignments_added"`
	AssignmentsUpdated int                  `json:"assignments_updated"`
	AssignmentsRemoved int                  `json:"assignments_removed"`
	Events             []IngestEventPreview `json:"events"`
	Warnings           []string             `json:"warnings,omitempty"`
	Errors             []string             `json:"errors,omitempty"`
}

// EventSummary is returned by admin list endpoints with student count and retention metadata.
type EventSummary struct {
	Event
	StudentCount int       `json:"student_count"`
	ExpiresAt    time.Time `json:"expires_at"`
}

// EventDetail includes an event and its student assignments for admin inspection.
type EventDetail struct {
	EventSummary
	Assignments []Assignment `json:"assignments"`
}

// EventFilter controls filtering on GET /admin/v1/events.
type EventFilter struct {
	Query   string
	Type    string
	Status  string
	YearTag string
}

// EventPatch supports partial updates on PATCH /admin/v1/events/{id}.
type EventPatch struct {
	Title     *string `json:"title,omitempty"`
	Type      *string `json:"type,omitempty"`
	Course    *string `json:"course,omitempty"`
	StartsAt  *string `json:"starts_at,omitempty"`
	EndsAt    *string `json:"ends_at,omitempty"`
	Location  *string `json:"location,omitempty"`
	Committee *string `json:"committee,omitempty"`
	Section   *string `json:"section,omitempty"`
	Notes     *string `json:"notes,omitempty"`
	Status    *string `json:"status,omitempty"`
	YearTag   *string `json:"year_tag,omitempty"`
}

// Stats provides operational visibility for the admin dashboard.
type Stats struct {
	ActiveEvents     int       `json:"active_events"`
	CancelledEvents  int       `json:"cancelled_events"`
	TotalAssignments int       `json:"total_assignments"`
	UniqueStudents   int       `json:"unique_students"`
	SnapshotBuiltAt  time.Time `json:"snapshot_built_at"`
	SnapshotStudents int       `json:"snapshot_students"`
	RetentionDays    int       `json:"retention_days"`
	DefaultTimezone  string    `json:"default_timezone"`
}

// AdminActor represents the authenticated back-office principal.
// Designed as a clean v2 seam for future year-scoped admin accounts.
type AdminActor struct {
	ID           string   `json:"id"`
	Role         string   `json:"role"` // "superadmin" | "year_admin" (future)
	AllowedYears []string `json:"allowed_years,omitempty"`
}

// CanManageYear checks whether this actor is permitted to modify an event tagged with yearTag.
func (a AdminActor) CanManageYear(yearTag string) bool {
	if a.Role == "superadmin" || len(a.AllowedYears) == 0 {
		return true
	}
	for _, y := range a.AllowedYears {
		if y == yearTag {
			return true
		}
	}
	return false
}
