package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/ibrahim317/ums-schedule-api/internal/cache"
	"github.com/ibrahim317/ums-schedule-api/internal/domain"
	"github.com/ibrahim317/ums-schedule-api/internal/store"
)

var (
	ErrForbidden  = errors.New("forbidden")
	ErrValidation = errors.New("validation error")
)

// ValidationError wraps a user-facing validation failure.
type ValidationError struct {
	Message string
}

func (e *ValidationError) Error() string { return e.Message }
func (e *ValidationError) Unwrap() error { return ErrValidation }

// ScheduleService coordinates persistence, validation, in-memory snapshot rebuilds, and retention cleanup.
type ScheduleService struct {
	store         store.Store
	cache         *cache.SnapshotCache
	loc           *time.Location
	tzName        string
	retentionDays int
	nowFn         func() time.Time
	writeMu       sync.Mutex
}

// NewScheduleService creates a ScheduleService and performs an initial snapshot load.
func NewScheduleService(st store.Store, snap *cache.SnapshotCache, loc *time.Location, tzName string, retentionDays int) *ScheduleService {
	if loc == nil {
		loc = time.UTC
	}
	return &ScheduleService{
		store:         st,
		cache:         snap,
		loc:           loc,
		tzName:        tzName,
		retentionDays: retentionDays,
		nowFn:         time.Now,
	}
}

// SetClock overrides the clock (used in tests).
func (s *ScheduleService) SetClock(fn func() time.Time) {
	s.nowFn = fn
}

func (s *ScheduleService) now() time.Time {
	return s.nowFn().In(s.loc)
}

func (s *ScheduleService) retentionCutoff(now time.Time) time.Time {
	return now.Add(-time.Duration(s.retentionDays) * 24 * time.Hour)
}

// RefreshSnapshot reloads active events & assignments from storage into the atomic in-memory cache.
func (s *ScheduleService) RefreshSnapshot(ctx context.Context) error {
	now := s.now()
	events, assignments, err := s.store.LoadAllActiveForSnapshot(ctx, s.retentionCutoff(now))
	if err != nil {
		return err
	}
	s.cache.Rebuild(events, assignments, now, s.retentionDays)
	return nil
}

// GetStudentScheduleJSON validates studentID and returns pre-serialized JSON + ETag from the snapshot cache.
func (s *ScheduleService) GetStudentScheduleJSON(rawStudentID string) (studentID string, payload []byte, etag string, err error) {
	studentID, err = domain.ValidateStudentID(rawStudentID)
	if err != nil {
		return "", nil, "", &ValidationError{Message: err.Error()}
	}
	payload, etag = s.cache.GetStudentSchedule(studentID, s.now())
	return studentID, payload, etag, nil
}

// GetStudentSchedule returns the resolved student schedule struct for admin inspection.
func (s *ScheduleService) GetStudentSchedule(rawStudentID string) (domain.StudentScheduleResponse, error) {
	studentID, err := domain.ValidateStudentID(rawStudentID)
	if err != nil {
		return domain.StudentScheduleResponse{}, &ValidationError{Message: err.Error()}
	}
	events, builtAt := s.cache.GetStudentEvents(studentID, s.now())
	return domain.StudentScheduleResponse{
		StudentID:   studentID,
		GeneratedAt: builtAt,
		Events:      events,
	}, nil
}

// ListEvents returns admin event summaries matching filter.
func (s *ScheduleService) ListEvents(ctx context.Context, filter domain.EventFilter) ([]domain.EventSummary, error) {
	return s.store.ListEvents(ctx, filter, s.retentionDays)
}

// GetEventDetail returns full event metadata and student assignments.
func (s *ScheduleService) GetEventDetail(ctx context.Context, eventID string) (*domain.EventDetail, error) {
	id, err := domain.ValidateEventID(eventID)
	if err != nil {
		return nil, &ValidationError{Message: err.Error()}
	}
	return s.store.GetEventDetail(ctx, id, s.retentionDays)
}

// PatchEvent applies partial edits to an existing event and refreshes the snapshot.
func (s *ScheduleService) PatchEvent(ctx context.Context, eventID string, patch domain.EventPatch, actor domain.AdminActor) (*domain.EventDetail, error) {
	id, err := domain.ValidateEventID(eventID)
	if err != nil {
		return nil, &ValidationError{Message: err.Error()}
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	existing, err := s.store.GetEventDetail(ctx, id, s.retentionDays)
	if err != nil {
		return nil, err
	}
	if !actor.CanManageYear(existing.YearTag) {
		return nil, ErrForbidden
	}

	ev := existing.Event
	if patch.Title != nil {
		t := strings.TrimSpace(*patch.Title)
		if t == "" {
			return nil, &ValidationError{Message: "title cannot be empty"}
		}
		ev.Title = t
	}
	if patch.Type != nil {
		et, err := domain.ValidateEventType(*patch.Type)
		if err != nil {
			return nil, &ValidationError{Message: err.Error()}
		}
		ev.Type = et
	}
	if patch.Course != nil {
		ev.Course = strings.TrimSpace(*patch.Course)
	}
	if patch.StartsAt != nil {
		st, err := domain.ParseTimestamp(*patch.StartsAt, s.loc)
		if err != nil {
			return nil, &ValidationError{Message: fmt.Sprintf("starts_at: %v", err)}
		}
		ev.StartsAt = st
	}
	if patch.EndsAt != nil {
		trimmed := strings.TrimSpace(*patch.EndsAt)
		if trimmed == "" {
			ev.EndsAt = nil
		} else {
			et, err := domain.ParseTimestamp(trimmed, s.loc)
			if err != nil {
				return nil, &ValidationError{Message: fmt.Sprintf("ends_at: %v", err)}
			}
			ev.EndsAt = &et
		}
	}
	if ev.EndsAt != nil && ev.EndsAt.Before(ev.StartsAt) {
		return nil, &ValidationError{Message: "ends_at cannot be before starts_at"}
	}
	if patch.Location != nil {
		ev.Location = strings.TrimSpace(*patch.Location)
	}
	if patch.Committee != nil {
		ev.Committee = strings.TrimSpace(*patch.Committee)
	}
	if patch.Section != nil {
		ev.Section = strings.TrimSpace(*patch.Section)
	}
	if patch.Notes != nil {
		ev.Notes = strings.TrimSpace(*patch.Notes)
	}
	if patch.Status != nil {
		st, err := domain.ValidateEventStatus(*patch.Status)
		if err != nil {
			return nil, &ValidationError{Message: err.Error()}
		}
		ev.Status = st
	}
	if patch.YearTag != nil {
		yt := strings.TrimSpace(*patch.YearTag)
		if !actor.CanManageYear(yt) {
			return nil, ErrForbidden
		}
		ev.YearTag = yt
	}

	ev.UpdatedAt = s.now().UTC()
	if err := s.store.UpdateEvent(ctx, ev); err != nil {
		return nil, err
	}
	if err := s.RefreshSnapshot(ctx); err != nil {
		return nil, err
	}
	return s.store.GetEventDetail(ctx, id, s.retentionDays)
}

// DeleteEvent hard-deletes an event and all of its assignments.
func (s *ScheduleService) DeleteEvent(ctx context.Context, eventID string, actor domain.AdminActor) error {
	id, err := domain.ValidateEventID(eventID)
	if err != nil {
		return &ValidationError{Message: err.Error()}
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	existing, err := s.store.GetEventDetail(ctx, id, s.retentionDays)
	if err != nil {
		return err
	}
	if !actor.CanManageYear(existing.YearTag) {
		return ErrForbidden
	}

	if err := s.store.DeleteEvent(ctx, id); err != nil {
		return err
	}
	return s.RefreshSnapshot(ctx)
}

// DeleteAssignment removes a single student assignment from an event.
func (s *ScheduleService) DeleteAssignment(ctx context.Context, eventID, rawStudentID string, actor domain.AdminActor) error {
	id, err := domain.ValidateEventID(eventID)
	if err != nil {
		return &ValidationError{Message: err.Error()}
	}
	studentID, err := domain.ValidateStudentID(rawStudentID)
	if err != nil {
		return &ValidationError{Message: err.Error()}
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	existing, err := s.store.GetEventDetail(ctx, id, s.retentionDays)
	if err != nil {
		return err
	}
	if !actor.CanManageYear(existing.YearTag) {
		return ErrForbidden
	}

	if err := s.store.DeleteAssignment(ctx, id, studentID); err != nil {
		return err
	}
	return s.RefreshSnapshot(ctx)
}

// PurgeExpired removes events/assignments older than RetentionDays and refreshes the snapshot if anything was removed.
func (s *ScheduleService) PurgeExpired(ctx context.Context) (int64, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	now := s.now()
	deleted, err := s.store.PurgeExpired(ctx, s.retentionCutoff(now))
	if err != nil {
		return 0, err
	}
	if deleted > 0 {
		if err := s.RefreshSnapshot(ctx); err != nil {
			return deleted, err
		}
	}
	return deleted, nil
}

// GetStats returns operational metrics for the admin dashboard.
func (s *ScheduleService) GetStats(ctx context.Context) (domain.Stats, error) {
	active, cancelled, totalAssign, uniqueStudents, err := s.store.GetStats(ctx)
	if err != nil {
		return domain.Stats{}, err
	}
	builtAt, snapStudents := s.cache.Meta()
	return domain.Stats{
		ActiveEvents:     active,
		CancelledEvents:  cancelled,
		TotalAssignments: totalAssign,
		UniqueStudents:   uniqueStudents,
		SnapshotBuiltAt:  builtAt,
		SnapshotStudents: snapStudents,
		RetentionDays:    s.retentionDays,
		DefaultTimezone:  s.tzName,
	}, nil
}

// ExportSQLite writes a consistent backup of the SQLite database to destPath.
func (s *ScheduleService) ExportSQLite(ctx context.Context, destPath string, actor domain.AdminActor) error {
	if actor.Role != "superadmin" && len(actor.AllowedYears) > 0 {
		return ErrForbidden
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.store.ExportSQLite(ctx, destPath)
}

// ImportSQLite replaces all events and assignments from the SQLite file at srcPath and rebuilds the snapshot.
func (s *ScheduleService) ImportSQLite(ctx context.Context, srcPath string, actor domain.AdminActor) (int, int, error) {
	if actor.Role != "superadmin" && len(actor.AllowedYears) > 0 {
		return 0, 0, ErrForbidden
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	eventsCount, assignmentsCount, err := s.store.ImportSQLite(ctx, srcPath)
	if err != nil {
		if errors.Is(err, store.ErrInvalidDatabase) {
			return 0, 0, &ValidationError{Message: err.Error()}
		}
		return 0, 0, err
	}
	if err := s.RefreshSnapshot(ctx); err != nil {
		return eventsCount, assignmentsCount, err
	}
	return eventsCount, assignmentsCount, nil
}
