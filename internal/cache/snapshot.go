package cache

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"sync/atomic"
	"time"

	"github.com/ibrahim317/ums-schedule-api/internal/domain"
)

type cachedStudent struct {
	events     []domain.ResolvedStudentEvent
	payload    []byte
	etag       string
	nextExpiry time.Time
}

type snapshotState struct {
	builtAt       time.Time
	retention     time.Duration
	byStudent     map[string]cachedStudent
	emptyTagToken string
}

// SnapshotCache stores a pre-serialized read-only snapshot swapped atomically on writes.
type SnapshotCache struct {
	state atomic.Pointer[snapshotState]
}

// NewSnapshotCache creates an initialized empty SnapshotCache.
func NewSnapshotCache(retentionDays int) *SnapshotCache {
	c := &SnapshotCache{}
	c.Rebuild(nil, nil, time.Now().UTC(), retentionDays)
	return c
}

// Rebuild computes a fresh immutable snapshot from events & assignments and swaps it atomically.
func (c *SnapshotCache) Rebuild(events []domain.Event, assignments []domain.Assignment, now time.Time, retentionDays int) {
	retention := time.Duration(retentionDays) * 24 * time.Hour
	cutoff := now.Add(-retention)

	eventMap := make(map[string]domain.Event, len(events))
	for _, ev := range events {
		eventMap[ev.ID] = ev
	}

	grouped := make(map[string][]domain.ResolvedStudentEvent)
	for _, a := range assignments {
		ev, ok := eventMap[a.EventID]
		if !ok {
			continue
		}
		resolved := domain.MergeResolved(ev, a)
		if resolved.EffectiveEnd().Before(cutoff) {
			continue
		}
		grouped[a.StudentID] = append(grouped[a.StudentID], resolved)
	}

	byStudent := make(map[string]cachedStudent, len(grouped))
	for studentID, list := range grouped {
		sort.Slice(list, func(i, j int) bool {
			if list[i].StartsAt.Equal(list[j].StartsAt) {
				return list[i].ID < list[j].ID
			}
			return list[i].StartsAt.Before(list[j].StartsAt)
		})

		var earliestExpiry time.Time
		for _, item := range list {
			exp := item.EffectiveEnd().Add(retention)
			if earliestExpiry.IsZero() || exp.Before(earliestExpiry) {
				earliestExpiry = exp
			}
		}

		payload, etag := marshalStudentSchedule(studentID, now, list)
		byStudent[studentID] = cachedStudent{
			events:     list,
			payload:    payload,
			etag:       etag,
			nextExpiry: earliestExpiry,
		}
	}

	c.state.Store(&snapshotState{
		builtAt:       now.UTC(),
		retention:     retention,
		byStudent:     byStudent,
		emptyTagToken: fmt.Sprintf("empty-%d", now.UnixNano()),
	})
}

// GetStudentSchedule returns the pre-marshaled JSON payload and ETag for a student ID.
// If any event crossed its 7-day expiry since the last rebuild, it filters dynamically so expired events never leak.
func (c *SnapshotCache) GetStudentSchedule(studentID string, now time.Time) (payload []byte, etag string) {
	st := c.state.Load()
	entry, ok := st.byStudent[studentID]
	if !ok {
		return marshalEmptySchedule(studentID, st.builtAt)
	}

	if entry.nextExpiry.IsZero() || now.Before(entry.nextExpiry) {
		return entry.payload, entry.etag
	}

	// Edge window: one or more events expired since the last hourly cleaner run.
	cutoff := now.Add(-st.retention)
	filtered := make([]domain.ResolvedStudentEvent, 0, len(entry.events))
	for _, ev := range entry.events {
		if !ev.EffectiveEnd().Before(cutoff) {
			filtered = append(filtered, ev)
		}
	}
	return marshalStudentSchedule(studentID, st.builtAt, filtered)
}

// GetStudentEvents returns the resolved slice for admin inspection.
func (c *SnapshotCache) GetStudentEvents(studentID string, now time.Time) ([]domain.ResolvedStudentEvent, time.Time) {
	st := c.state.Load()
	entry, ok := st.byStudent[studentID]
	if !ok {
		return []domain.ResolvedStudentEvent{}, st.builtAt
	}
	cutoff := now.Add(-st.retention)
	filtered := make([]domain.ResolvedStudentEvent, 0, len(entry.events))
	for _, ev := range entry.events {
		if !ev.EffectiveEnd().Before(cutoff) {
			filtered = append(filtered, ev)
		}
	}
	return filtered, st.builtAt
}

// Meta returns snapshot build time and unique student count currently cached.
func (c *SnapshotCache) Meta() (builtAt time.Time, studentCount int) {
	st := c.state.Load()
	return st.builtAt, len(st.byStudent)
}

func marshalEmptySchedule(studentID string, generatedAt time.Time) ([]byte, string) {
	return marshalStudentSchedule(studentID, generatedAt, []domain.ResolvedStudentEvent{})
}

func marshalStudentSchedule(studentID string, generatedAt time.Time, events []domain.ResolvedStudentEvent) ([]byte, string) {
	if events == nil {
		events = []domain.ResolvedStudentEvent{}
	}
	// Hash only student_id + events (not generated_at) so ETag stays stable across unrelated rebuilds!
	hashInput, _ := json.Marshal(struct {
		StudentID string                        `json:"s"`
		Events    []domain.ResolvedStudentEvent `json:"e"`
	}{StudentID: studentID, Events: events})
	sum := sha256.Sum256(hashInput)
	etag := `"` + hex.EncodeToString(sum[:12]) + `"`

	resp := domain.StudentScheduleResponse{
		StudentID:   studentID,
		GeneratedAt: generatedAt.UTC(),
		Events:      events,
	}
	payload, _ := json.Marshal(resp)
	return payload, etag
}
