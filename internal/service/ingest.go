package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/ibrahim317/ums-schedule-api/internal/domain"
	"github.com/ibrahim317/ums-schedule-api/internal/store"
)

// Ingest validates a batch of events, computes an exact diff preview, and commits when dryRun is false.
func (s *ScheduleService) Ingest(ctx context.Context, batch domain.IngestBatch, dryRun bool, actor domain.AdminActor) (domain.IngestResult, error) {
	res := domain.IngestResult{
		DryRun: dryRun,
		Events: make([]domain.IngestEventPreview, 0, len(batch.Events)),
	}

	if len(batch.Events) == 0 {
		res.Errors = append(res.Errors, "batch must contain at least one event in \"events\"")
		return res, &ValidationError{Message: "empty events batch"}
	}

	now := s.now()
	cutoff := s.retentionCutoff(now)

	seenEventIDs := make(map[string]struct{}, len(batch.Events))
	prepared := make([]store.PreparedIngestEvent, 0, len(batch.Events))
	eventIDs := make([]string, 0, len(batch.Events))

	for i, raw := range batch.Events {
		prefix := fmt.Sprintf("events[%d]", i)

		evID, err := domain.ValidateEventID(raw.ID)
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", prefix, err))
			continue
		}
		if _, dup := seenEventIDs[evID]; dup {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: duplicate event id %q in the same batch", prefix, evID))
			continue
		}
		seenEventIDs[evID] = struct{}{}

		title := strings.TrimSpace(raw.Title)
		if title == "" {
			res.Errors = append(res.Errors, fmt.Sprintf("%s (%s): title is required", prefix, evID))
			continue
		}

		evType, err := domain.ValidateEventType(raw.Type)
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s (%s): %v", prefix, evID, err))
			continue
		}

		evStatus, err := domain.ValidateEventStatus(raw.Status)
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s (%s): %v", prefix, evID, err))
			continue
		}

		yearTag := strings.TrimSpace(raw.YearTag)
		if !actor.CanManageYear(yearTag) {
			res.Errors = append(res.Errors, fmt.Sprintf("%s (%s): actor is not allowed to manage year_tag %q", prefix, evID, yearTag))
			continue
		}

		startsAt, err := domain.ParseTimestamp(raw.StartsAt, s.loc)
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s (%s): starts_at: %v", prefix, evID, err))
			continue
		}

		var endsAt *time.Time
		if strings.TrimSpace(raw.EndsAt) != "" {
			et, err := domain.ParseTimestamp(raw.EndsAt, s.loc)
			if err != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("%s (%s): ends_at: %v", prefix, evID, err))
				continue
			}
			if et.Before(startsAt) {
				res.Errors = append(res.Errors, fmt.Sprintf("%s (%s): ends_at cannot be before starts_at", prefix, evID))
				continue
			}
			endsAt = &et
		}

		// Merge shorthand `students` and detailed `assignments`, deduplicating by student_id.
		// Detailed `assignments` override shorthand entries if a student appears in both.
		byStudent := make(map[string]domain.Assignment, len(raw.Students)+len(raw.Assignments))
		order := make([]string, 0, len(raw.Students)+len(raw.Assignments))

		for j, rawSID := range raw.Students {
			sid, err := domain.ValidateStudentID(rawSID)
			if err != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("%s (%s).students[%d]: %v", prefix, evID, j, err))
				continue
			}
			if _, exists := byStudent[sid]; exists {
				res.Warnings = append(res.Warnings, fmt.Sprintf("%s (%s): duplicate student_id %s deduplicated", prefix, evID, sid))
				continue
			}
			byStudent[sid] = domain.Assignment{
				EventID:   evID,
				StudentID: sid,
				UpdatedAt: now.UTC(),
			}
			order = append(order, sid)
		}

		for j, rawA := range raw.Assignments {
			sid, err := domain.ValidateStudentID(rawA.StudentID)
			if err != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("%s (%s).assignments[%d]: %v", prefix, evID, j, err))
				continue
			}

			var aStart, aEnd *time.Time
			if strings.TrimSpace(rawA.StartsAt) != "" {
				st, err := domain.ParseTimestamp(rawA.StartsAt, s.loc)
				if err != nil {
					res.Errors = append(res.Errors, fmt.Sprintf("%s (%s).assignments[%d] (%s): starts_at: %v", prefix, evID, j, sid, err))
					continue
				}
				aStart = &st
			}
			if strings.TrimSpace(rawA.EndsAt) != "" {
				et, err := domain.ParseTimestamp(rawA.EndsAt, s.loc)
				if err != nil {
					res.Errors = append(res.Errors, fmt.Sprintf("%s (%s).assignments[%d] (%s): ends_at: %v", prefix, evID, j, sid, err))
					continue
				}
				aEnd = &et
			}
			effStart := startsAt
			if aStart != nil {
				effStart = *aStart
			}
			if aEnd != nil && aEnd.Before(effStart) {
				res.Errors = append(res.Errors, fmt.Sprintf("%s (%s).assignments[%d] (%s): ends_at cannot be before starts_at", prefix, evID, j, sid))
				continue
			}

			if _, exists := byStudent[sid]; !exists {
				order = append(order, sid)
			} else {
				res.Warnings = append(res.Warnings, fmt.Sprintf("%s (%s): duplicate assignment for student_id %s (last entry kept)", prefix, evID, sid))
			}

			byStudent[sid] = domain.Assignment{
				EventID:   evID,
				StudentID: sid,
				StartsAt:  aStart,
				EndsAt:    aEnd,
				Location:  strings.TrimSpace(rawA.Location),
				Committee: strings.TrimSpace(rawA.Committee),
				Seat:      strings.TrimSpace(rawA.Seat),
				Section:   strings.TrimSpace(rawA.Section),
				Note:      strings.TrimSpace(rawA.Note),
				UpdatedAt: now.UTC(),
			}
		}

		assignments := make([]domain.Assignment, 0, len(order))
		hasNonExpiredAssignment := false
		for _, sid := range order {
			a := byStudent[sid]
			assignments = append(assignments, a)
			effEnd := startsAt
			if endsAt != nil {
				effEnd = *endsAt
			}
			if a.EndsAt != nil {
				effEnd = *a.EndsAt
			} else if a.StartsAt != nil {
				effEnd = *a.StartsAt
			}
			if !effEnd.Before(cutoff) {
				hasNonExpiredAssignment = true
			}
		}

		ev := domain.Event{
			ID:        evID,
			Title:     title,
			Type:      evType,
			Course:    strings.TrimSpace(raw.Course),
			StartsAt:  startsAt,
			EndsAt:    endsAt,
			Location:  strings.TrimSpace(raw.Location),
			Committee: strings.TrimSpace(raw.Committee),
			Section:   strings.TrimSpace(raw.Section),
			Notes:     strings.TrimSpace(raw.Notes),
			Status:    evStatus,
			YearTag:   yearTag,
			CreatedBy: actor.ID,
			CreatedAt: now.UTC(),
			UpdatedAt: now.UTC(),
		}

		if ev.EffectiveEnd().Before(cutoff) && !hasNonExpiredAssignment {
			res.Warnings = append(res.Warnings, fmt.Sprintf("%s (%s): event is already older than %d days and will be hidden/auto-purged", prefix, evID, s.retentionDays))
		}
		if len(assignments) == 0 && !raw.ReplaceAssignments {
			res.Warnings = append(res.Warnings, fmt.Sprintf("%s (%s): no students or assignments provided (only event metadata will be upserted)", prefix, evID))
		}

		prepared = append(prepared, store.PreparedIngestEvent{
			Event:              ev,
			Assignments:        assignments,
			ReplaceAssignments: raw.ReplaceAssignments,
		})
		eventIDs = append(eventIDs, evID)
	}

	if len(res.Errors) > 0 {
		return res, &ValidationError{Message: fmt.Sprintf("ingest validation failed with %d error(s)", len(res.Errors))}
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	existingEvents, err := s.store.GetExistingEventsByID(ctx, eventIDs)
	if err != nil {
		return res, err
	}
	existingAssignMap, err := s.store.GetExistingAssignmentIDsByEvent(ctx, eventIDs)
	if err != nil {
		return res, err
	}

	for idx, item := range prepared {
		evID := item.Event.ID
		oldEv, exists := existingEvents[evID]
		action := "create"
		if exists {
			action = "update"
			if !actor.CanManageYear(oldEv.YearTag) {
				res.Errors = append(res.Errors, fmt.Sprintf("event %q belongs to year_tag %q which actor cannot modify", evID, oldEv.YearTag))
				return res, ErrForbidden
			}
			prepared[idx].Event.CreatedAt = oldEv.CreatedAt
			res.EventsUpdated++
		} else {
			res.EventsCreated++
		}

		existingSIDs := existingAssignMap[evID]
		incomingSIDs := make(map[string]struct{}, len(item.Assignments))
		added, updated, removed := 0, 0, 0

		for _, a := range item.Assignments {
			incomingSIDs[a.StudentID] = struct{}{}
			if _, had := existingSIDs[a.StudentID]; had {
				updated++
			} else {
				added++
			}
		}
		if item.ReplaceAssignments && len(existingSIDs) > 0 {
			for sid := range existingSIDs {
				if _, kept := incomingSIDs[sid]; !kept {
					removed++
				}
			}
		}

		res.AssignmentsAdded += added
		res.AssignmentsUpdated += updated
		res.AssignmentsRemoved += removed
		res.Events = append(res.Events, domain.IngestEventPreview{
			EventID:             evID,
			Title:               item.Event.Title,
			Action:              action,
			ReplaceAssignments:  item.ReplaceAssignments,
			AssignmentsReceived: len(item.Assignments),
			AssignmentsAdded:    added,
			AssignmentsUpdated:  updated,
			AssignmentsRemoved:  removed,
		})
	}

	if dryRun {
		return res, nil
	}

	if err := s.store.ApplyIngestBatch(ctx, prepared, now); err != nil {
		return res, err
	}
	if err := s.RefreshSnapshot(ctx); err != nil {
		return res, err
	}
	return res, nil
}
