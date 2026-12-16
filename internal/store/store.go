package store

import (
	"context"
	"errors"
	"time"

	"github.com/ibrahim317/ums-schedule-api/internal/domain"
)

var (
	ErrNotFound        = errors.New("not found")
	ErrInvalidDatabase = errors.New("invalid sqlite database")
)

// PreparedIngestEvent holds a fully validated event and its deduplicated assignments ready to persist.
type PreparedIngestEvent struct {
	Event              domain.Event
	Assignments        []domain.Assignment
	ReplaceAssignments bool
}

// Store defines the persistence contract for events and student assignments.
type Store interface {
	Close() error

	// Read state for dry-run diffs & snapshot construction
	GetExistingEventsByID(ctx context.Context, ids []string) (map[string]domain.Event, error)
	GetExistingAssignmentIDsByEvent(ctx context.Context, eventIDs []string) (map[string]map[string]struct{}, error)
	LoadAllActiveForSnapshot(ctx context.Context, cutoff time.Time) ([]domain.Event, []domain.Assignment, error)

	// Writes
	ApplyIngestBatch(ctx context.Context, items []PreparedIngestEvent, now time.Time) error
	UpdateEvent(ctx context.Context, ev domain.Event) error
	DeleteEvent(ctx context.Context, eventID string) error
	DeleteAssignment(ctx context.Context, eventID, studentID string) error
	PurgeExpired(ctx context.Context, cutoff time.Time) (int64, error)

	// Admin queries
	ListEvents(ctx context.Context, filter domain.EventFilter, retentionDays int) ([]domain.EventSummary, error)
	GetEventDetail(ctx context.Context, eventID string, retentionDays int) (*domain.EventDetail, error)
	GetStats(ctx context.Context) (activeEvents, cancelledEvents, totalAssignments, uniqueStudents int, err error)

	// SQLite backup & restore
	ExportSQLite(ctx context.Context, destPath string) error
	ImportSQLite(ctx context.Context, srcPath string) (eventsCount, assignmentsCount int, err error)
}
