package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ibrahim317/ums-schedule-api/internal/domain"
	"github.com/ibrahim317/ums-schedule-api/internal/store"
	_ "modernc.org/sqlite"
)

// SQLiteStore implements store.Store backed by SQLite in WAL mode.
type SQLiteStore struct {
	db  *sql.DB
	loc *time.Location
}

// Open opens (or creates) the SQLite database at dbPath, configures WAL mode, and runs migrations.
func Open(dbPath string, defaultLoc *time.Location) (*SQLiteStore, error) {
	if defaultLoc == nil {
		defaultLoc = time.UTC
	}

	if dbPath != ":memory:" && !strings.HasPrefix(dbPath, "file:") {
		dir := filepath.Dir(dbPath)
		if dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("create db directory %q: %w", dir, err)
			}
		}
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %q: %w", dbPath, err)
	}

	// Single writer connection prevents SQLITE_BUSY under concurrent writes while reads stay fast.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	pragmas := []string{
		"PRAGMA journal_mode = WAL;",
		"PRAGMA synchronous = NORMAL;",
		"PRAGMA foreign_keys = ON;",
		"PRAGMA busy_timeout = 5000;",
		"PRAGMA temp_store = MEMORY;",
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("exec pragma %q: %w", p, err)
		}
	}

	s := &SQLiteStore{db: db, loc: defaultLoc}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *SQLiteStore) Close() error {
	return s.db.Close()
}

func (s *SQLiteStore) migrate() error {
	schema := `
CREATE TABLE IF NOT EXISTS events (
    id            TEXT PRIMARY KEY,
    title         TEXT NOT NULL,
    type          TEXT NOT NULL,
    course        TEXT NOT NULL DEFAULT '',
    starts_at     TEXT NOT NULL,
    starts_at_u   INTEGER NOT NULL,
    ends_at       TEXT,
    ends_at_u     INTEGER,
    location      TEXT NOT NULL DEFAULT '',
    committee     TEXT NOT NULL DEFAULT '',
    section       TEXT NOT NULL DEFAULT '',
    notes         TEXT NOT NULL DEFAULT '',
    status        TEXT NOT NULL DEFAULT 'active',
    year_tag      TEXT NOT NULL DEFAULT '',
    created_by    TEXT NOT NULL DEFAULT 'root',
    created_at    TEXT NOT NULL,
    updated_at    TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_events_starts_at_u ON events (starts_at_u);
CREATE INDEX IF NOT EXISTS idx_events_status ON events (status);
CREATE INDEX IF NOT EXISTS idx_events_year_tag ON events (year_tag);

CREATE TABLE IF NOT EXISTS event_assignments (
    event_id      TEXT NOT NULL,
    student_id    TEXT NOT NULL,
    starts_at     TEXT,
    starts_at_u   INTEGER,
    ends_at       TEXT,
    ends_at_u     INTEGER,
    location      TEXT NOT NULL DEFAULT '',
    committee     TEXT NOT NULL DEFAULT '',
    seat          TEXT NOT NULL DEFAULT '',
    section       TEXT NOT NULL DEFAULT '',
    note          TEXT NOT NULL DEFAULT '',
    updated_at    TEXT NOT NULL,
    PRIMARY KEY (event_id, student_id),
    FOREIGN KEY (event_id) REFERENCES events(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_assignments_student_id ON event_assignments (student_id);
`
	if _, err := s.db.Exec(schema); err != nil {
		return fmt.Errorf("run sqlite migrations: %w", err)
	}
	return nil
}

func (s *SQLiteStore) GetExistingEventsByID(ctx context.Context, ids []string) (map[string]domain.Event, error) {
	result := make(map[string]domain.Event, len(ids))
	if len(ids) == 0 {
		return result, nil
	}

	placeholders, args := buildInClause(ids)
	query := fmt.Sprintf(`
SELECT id, title, type, course, starts_at, ends_at, location, committee, section, notes,
       status, year_tag, created_by, created_at, updated_at
FROM events
WHERE id IN (%s)`, placeholders)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		ev, err := s.scanEvent(rows)
		if err != nil {
			return nil, err
		}
		result[ev.ID] = ev
	}
	return result, rows.Err()
}

func (s *SQLiteStore) GetExistingAssignmentIDsByEvent(ctx context.Context, eventIDs []string) (map[string]map[string]struct{}, error) {
	result := make(map[string]map[string]struct{}, len(eventIDs))
	if len(eventIDs) == 0 {
		return result, nil
	}

	placeholders, args := buildInClause(eventIDs)
	query := fmt.Sprintf(`SELECT event_id, student_id FROM event_assignments WHERE event_id IN (%s)`, placeholders)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var evID, stID string
		if err := rows.Scan(&evID, &stID); err != nil {
			return nil, err
		}
		if _, ok := result[evID]; !ok {
			result[evID] = make(map[string]struct{})
		}
		result[evID][stID] = struct{}{}
	}
	return result, rows.Err()
}

func (s *SQLiteStore) LoadAllActiveForSnapshot(ctx context.Context, cutoff time.Time) ([]domain.Event, []domain.Assignment, error) {
	cutoffUnix := cutoff.Unix()

	evRows, err := s.db.QueryContext(ctx, `
SELECT e.id, e.title, e.type, e.course, e.starts_at, e.ends_at, e.location, e.committee, e.section, e.notes,
       e.status, e.year_tag, e.created_by, e.created_at, e.updated_at
FROM events e
WHERE COALESCE(e.ends_at_u, e.starts_at_u) >= ?
   OR EXISTS (
       SELECT 1 FROM event_assignments a
       WHERE a.event_id = e.id
         AND COALESCE(a.ends_at_u, a.starts_at_u, e.ends_at_u, e.starts_at_u) >= ?
   )
ORDER BY e.starts_at_u ASC, e.id ASC`, cutoffUnix, cutoffUnix)
	if err != nil {
		return nil, nil, err
	}
	defer evRows.Close()

	var events []domain.Event
	for evRows.Next() {
		ev, err := s.scanEvent(evRows)
		if err != nil {
			return nil, nil, err
		}
		events = append(events, ev)
	}
	if err := evRows.Err(); err != nil {
		return nil, nil, err
	}

	aRows, err := s.db.QueryContext(ctx, `
SELECT a.event_id, a.student_id, a.starts_at, a.ends_at, a.location, a.committee, a.seat, a.section, a.note, a.updated_at
FROM event_assignments a
JOIN events e ON e.id = a.event_id
WHERE COALESCE(a.ends_at_u, a.starts_at_u, e.ends_at_u, e.starts_at_u) >= ?`, cutoffUnix)
	if err != nil {
		return nil, nil, err
	}
	defer aRows.Close()

	var assignments []domain.Assignment
	for aRows.Next() {
		a, err := s.scanAssignment(aRows)
		if err != nil {
			return nil, nil, err
		}
		assignments = append(assignments, a)
	}
	if err := aRows.Err(); err != nil {
		return nil, nil, err
	}

	return events, assignments, nil
}

func (s *SQLiteStore) ApplyIngestBatch(ctx context.Context, items []store.PreparedIngestEvent, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	upsertEventStmt, err := tx.PrepareContext(ctx, `
INSERT INTO events (
    id, title, type, course, starts_at, starts_at_u, ends_at, ends_at_u,
    location, committee, section, notes, status, year_tag, created_by, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
    title       = excluded.title,
    type        = excluded.type,
    course      = excluded.course,
    starts_at   = excluded.starts_at,
    starts_at_u = excluded.starts_at_u,
    ends_at     = excluded.ends_at,
    ends_at_u   = excluded.ends_at_u,
    location    = excluded.location,
    committee   = excluded.committee,
    section     = excluded.section,
    notes       = excluded.notes,
    status      = excluded.status,
    year_tag    = excluded.year_tag,
    updated_at  = excluded.updated_at`)
	if err != nil {
		return err
	}
	defer upsertEventStmt.Close()

	deleteAssignmentsStmt, err := tx.PrepareContext(ctx, `DELETE FROM event_assignments WHERE event_id = ?`)
	if err != nil {
		return err
	}
	defer deleteAssignmentsStmt.Close()

	upsertAssignStmt, err := tx.PrepareContext(ctx, `
INSERT INTO event_assignments (
    event_id, student_id, starts_at, starts_at_u, ends_at, ends_at_u,
    location, committee, seat, section, note, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(event_id, student_id) DO UPDATE SET
    starts_at   = excluded.starts_at,
    starts_at_u = excluded.starts_at_u,
    ends_at     = excluded.ends_at,
    ends_at_u   = excluded.ends_at_u,
    location    = excluded.location,
    committee   = excluded.committee,
    seat        = excluded.seat,
    section     = excluded.section,
    note        = excluded.note,
    updated_at  = excluded.updated_at`)
	if err != nil {
		return err
	}
	defer upsertAssignStmt.Close()

	nowStr := now.UTC().Format(time.RFC3339)

	for _, item := range items {
		ev := item.Event
		endsStr, endsUnix := nullableTime(ev.EndsAt, s.loc)
		createdAtStr := nowStr
		if !ev.CreatedAt.IsZero() {
			createdAtStr = ev.CreatedAt.UTC().Format(time.RFC3339)
		}

		if _, err := upsertEventStmt.ExecContext(ctx,
			ev.ID,
			ev.Title,
			string(ev.Type),
			ev.Course,
			ev.StartsAt.In(s.loc).Format(time.RFC3339),
			ev.StartsAt.Unix(),
			endsStr,
			endsUnix,
			ev.Location,
			ev.Committee,
			ev.Section,
			ev.Notes,
			string(ev.Status),
			ev.YearTag,
			ev.CreatedBy,
			createdAtStr,
			nowStr,
		); err != nil {
			return fmt.Errorf("upsert event %q: %w", ev.ID, err)
		}

		if item.ReplaceAssignments {
			if _, err := deleteAssignmentsStmt.ExecContext(ctx, ev.ID); err != nil {
				return fmt.Errorf("clear assignments for %q: %w", ev.ID, err)
			}
		}

		for _, a := range item.Assignments {
			aStartStr, aStartUnix := nullableTime(a.StartsAt, s.loc)
			aEndStr, aEndUnix := nullableTime(a.EndsAt, s.loc)
			if _, err := upsertAssignStmt.ExecContext(ctx,
				ev.ID,
				a.StudentID,
				aStartStr,
				aStartUnix,
				aEndStr,
				aEndUnix,
				a.Location,
				a.Committee,
				a.Seat,
				a.Section,
				a.Note,
				nowStr,
			); err != nil {
				return fmt.Errorf("upsert assignment %q/%q: %w", ev.ID, a.StudentID, err)
			}
		}
	}

	return tx.Commit()
}

func (s *SQLiteStore) UpdateEvent(ctx context.Context, ev domain.Event) error {
	endsStr, endsUnix := nullableTime(ev.EndsAt, s.loc)
	res, err := s.db.ExecContext(ctx, `
UPDATE events SET
    title = ?, type = ?, course = ?, starts_at = ?, starts_at_u = ?,
    ends_at = ?, ends_at_u = ?, location = ?, committee = ?, section = ?,
    notes = ?, status = ?, year_tag = ?, updated_at = ?
WHERE id = ?`,
		ev.Title,
		string(ev.Type),
		ev.Course,
		ev.StartsAt.In(s.loc).Format(time.RFC3339),
		ev.StartsAt.Unix(),
		endsStr,
		endsUnix,
		ev.Location,
		ev.Committee,
		ev.Section,
		ev.Notes,
		string(ev.Status),
		ev.YearTag,
		ev.UpdatedAt.UTC().Format(time.RFC3339),
		ev.ID,
	)
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *SQLiteStore) DeleteEvent(ctx context.Context, eventID string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM events WHERE id = ?`, eventID)
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *SQLiteStore) DeleteAssignment(ctx context.Context, eventID, studentID string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM event_assignments WHERE event_id = ? AND student_id = ?`, eventID, studentID)
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return store.ErrNotFound
	}
	return nil
}

// PurgeExpired removes assignments and events whose effective end time is strictly before cutoff.
func (s *SQLiteStore) PurgeExpired(ctx context.Context, cutoff time.Time) (int64, error) {
	cutoffUnix := cutoff.Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	// First purge individual assignments whose effective time expired (in case an event spans multiple days).
	aRes, err := tx.ExecContext(ctx, `
DELETE FROM event_assignments
WHERE EXISTS (
    SELECT 1 FROM events e
    WHERE e.id = event_assignments.event_id
      AND COALESCE(event_assignments.ends_at_u, event_assignments.starts_at_u, e.ends_at_u, e.starts_at_u) < ?
)`, cutoffUnix)
	if err != nil {
		return 0, err
	}

	// Then purge events whose own effective end time expired and have no remaining non-expired assignments.
	eRes, err := tx.ExecContext(ctx, `
DELETE FROM events
WHERE COALESCE(ends_at_u, starts_at_u) < ?
  AND NOT EXISTS (
      SELECT 1 FROM event_assignments a WHERE a.event_id = events.id
  )`, cutoffUnix)
	if err != nil {
		return 0, err
	}

	if err := tx.Commit(); err != nil {
		return 0, err
	}
	aDel, _ := aRes.RowsAffected()
	eDel, _ := eRes.RowsAffected()
	return aDel + eDel, nil
}

func (s *SQLiteStore) ListEvents(ctx context.Context, filter domain.EventFilter, retentionDays int) ([]domain.EventSummary, error) {
	var where []string
	var args []any

	if q := strings.TrimSpace(filter.Query); q != "" {
		like := "%" + q + "%"
		where = append(where, "(e.id LIKE ? OR e.title LIKE ? OR e.course LIKE ? OR e.location LIKE ? OR e.committee LIKE ? OR e.section LIKE ?)")
		args = append(args, like, like, like, like, like, like)
	}
	if t := strings.TrimSpace(filter.Type); t != "" {
		where = append(where, "e.type = ?")
		args = append(args, strings.ToLower(t))
	}
	if st := strings.TrimSpace(filter.Status); st != "" {
		where = append(where, "e.status = ?")
		args = append(args, strings.ToLower(st))
	}
	if y := strings.TrimSpace(filter.YearTag); y != "" {
		where = append(where, "e.year_tag = ?")
		args = append(args, y)
	}

	whereSQL := ""
	if len(where) > 0 {
		whereSQL = "WHERE " + strings.Join(where, " AND ")
	}

	query := fmt.Sprintf(`
SELECT e.id, e.title, e.type, e.course, e.starts_at, e.ends_at, e.location, e.committee, e.section, e.notes,
       e.status, e.year_tag, e.created_by, e.created_at, e.updated_at,
       COUNT(a.student_id) AS student_count
FROM events e
LEFT JOIN event_assignments a ON a.event_id = e.id
%s
GROUP BY e.id
ORDER BY e.starts_at_u ASC, e.id ASC`, whereSQL)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	retention := time.Duration(retentionDays) * 24 * time.Hour
	out := make([]domain.EventSummary, 0)
	for rows.Next() {
		var (
			ev           domain.Event
			evType       string
			evStatus     string
			startsAtStr  string
			endsAtNull   sql.NullString
			createdAtStr string
			updatedAtStr string
			studentCount int
		)
		if err := rows.Scan(
			&ev.ID, &ev.Title, &evType, &ev.Course, &startsAtStr, &endsAtNull,
			&ev.Location, &ev.Committee, &ev.Section, &ev.Notes, &evStatus,
			&ev.YearTag, &ev.CreatedBy, &createdAtStr, &updatedAtStr, &studentCount,
		); err != nil {
			return nil, err
		}
		if err := s.hydrateEventTimes(&ev, evType, evStatus, startsAtStr, endsAtNull, createdAtStr, updatedAtStr); err != nil {
			return nil, err
		}
		out = append(out, domain.EventSummary{
			Event:        ev,
			StudentCount: studentCount,
			ExpiresAt:    ev.EffectiveEnd().Add(retention),
		})
	}
	return out, rows.Err()
}

func (s *SQLiteStore) GetEventDetail(ctx context.Context, eventID string, retentionDays int) (*domain.EventDetail, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT id, title, type, course, starts_at, ends_at, location, committee, section, notes,
       status, year_tag, created_by, created_at, updated_at
FROM events WHERE id = ?`, eventID)

	ev, err := s.scanEvent(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}

	aRows, err := s.db.QueryContext(ctx, `
SELECT event_id, student_id, starts_at, ends_at, location, committee, seat, section, note, updated_at
FROM event_assignments
WHERE event_id = ?
ORDER BY student_id ASC`, eventID)
	if err != nil {
		return nil, err
	}
	defer aRows.Close()

	assignments := make([]domain.Assignment, 0)
	for aRows.Next() {
		a, err := s.scanAssignment(aRows)
		if err != nil {
			return nil, err
		}
		assignments = append(assignments, a)
	}
	if err := aRows.Err(); err != nil {
		return nil, err
	}

	retention := time.Duration(retentionDays) * 24 * time.Hour
	return &domain.EventDetail{
		EventSummary: domain.EventSummary{
			Event:        ev,
			StudentCount: len(assignments),
			ExpiresAt:    ev.EffectiveEnd().Add(retention),
		},
		Assignments: assignments,
	}, nil
}

func (s *SQLiteStore) GetStats(ctx context.Context) (activeEvents, cancelledEvents, totalAssignments, uniqueStudents int, err error) {
	err = s.db.QueryRowContext(ctx, `
SELECT
    COALESCE(SUM(CASE WHEN status = 'active' THEN 1 ELSE 0 END), 0),
    COALESCE(SUM(CASE WHEN status = 'cancelled' THEN 1 ELSE 0 END), 0)
FROM events`).Scan(&activeEvents, &cancelledEvents)
	if err != nil {
		return
	}

	err = s.db.QueryRowContext(ctx, `
SELECT COUNT(*), COUNT(DISTINCT student_id) FROM event_assignments`).Scan(&totalAssignments, &uniqueStudents)
	return
}

// ExportSQLite writes a consistent, WAL-consolidated SQLite snapshot to destPath.
func (s *SQLiteStore) ExportSQLite(ctx context.Context, destPath string) error {
	// VACUUM INTO fails if the target path already exists.
	_ = os.Remove(destPath)
	_, err := s.db.ExecContext(ctx, "VACUUM INTO ?", destPath)
	return err
}

type rawEventRow struct {
	id, title, evType, course, startsAt string
	startsAtU                           int64
	endsAt                              sql.NullString
	endsAtU                             sql.NullInt64
	location, committee, section, notes string
	status, yearTag, createdBy          string
	createdAt, updatedAt                string
}

type rawAssignmentRow struct {
	eventID, studentID                  string
	startsAt                            sql.NullString
	startsAtU                           sql.NullInt64
	endsAt                              sql.NullString
	endsAtU                             sql.NullInt64
	location, committee, seat, section  string
	note, updatedAt                     string
}

// ImportSQLite validates srcPath and atomically replaces all events and assignments from it.
func (s *SQLiteStore) ImportSQLite(ctx context.Context, srcPath string) (int, int, error) {
	f, err := os.Open(srcPath)
	if err != nil {
		return 0, 0, err
	}
	magic := make([]byte, 16)
	_, readErr := io.ReadFull(f, magic)
	_ = f.Close()
	if readErr != nil || !bytes.Equal(magic, []byte("SQLite format 3\x00")) {
		return 0, 0, fmt.Errorf("%w: file is not a SQLite database", store.ErrInvalidDatabase)
	}

	impDB, err := sql.Open("sqlite", srcPath)
	if err != nil {
		return 0, 0, fmt.Errorf("%w: %v", store.ErrInvalidDatabase, err)
	}
	impDB.SetMaxOpenConns(1)
	defer func() { _ = impDB.Close() }()

	var check string
	if err := impDB.QueryRowContext(ctx, "PRAGMA quick_check;").Scan(&check); err != nil || check != "ok" {
		return 0, 0, fmt.Errorf("%w: integrity check failed (%v)", store.ErrInvalidDatabase, err)
	}

	events, assignments, err := loadRawFromDB(ctx, impDB)
	if err != nil {
		return 0, 0, fmt.Errorf("%w: %v", store.ErrInvalidDatabase, err)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, "DELETE FROM event_assignments"); err != nil {
		return 0, 0, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM events"); err != nil {
		return 0, 0, err
	}

	evStmt, err := tx.PrepareContext(ctx, `
INSERT INTO events (
    id, title, type, course, starts_at, starts_at_u, ends_at, ends_at_u,
    location, committee, section, notes, status, year_tag, created_by, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return 0, 0, err
	}
	defer evStmt.Close()

	for _, ev := range events {
		if _, err := evStmt.ExecContext(ctx,
			ev.id, ev.title, ev.evType, ev.course, ev.startsAt, ev.startsAtU,
			ev.endsAt, ev.endsAtU, ev.location, ev.committee, ev.section, ev.notes,
			ev.status, ev.yearTag, ev.createdBy, ev.createdAt, ev.updatedAt,
		); err != nil {
			return 0, 0, fmt.Errorf("import event %q: %w", ev.id, err)
		}
	}

	aStmt, err := tx.PrepareContext(ctx, `
INSERT INTO event_assignments (
    event_id, student_id, starts_at, starts_at_u, ends_at, ends_at_u,
    location, committee, seat, section, note, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return 0, 0, err
	}
	defer aStmt.Close()

	for _, a := range assignments {
		if _, err := aStmt.ExecContext(ctx,
			a.eventID, a.studentID, a.startsAt, a.startsAtU, a.endsAt, a.endsAtU,
			a.location, a.committee, a.seat, a.section, a.note, a.updatedAt,
		); err != nil {
			return 0, 0, fmt.Errorf("import assignment %q/%q: %w", a.eventID, a.studentID, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	return len(events), len(assignments), nil
}

func loadRawFromDB(ctx context.Context, db *sql.DB) ([]rawEventRow, []rawAssignmentRow, error) {
	evRows, err := db.QueryContext(ctx, `
SELECT id, title, type, course, starts_at, starts_at_u, ends_at, ends_at_u,
       location, committee, section, notes, status, year_tag, created_by, created_at, updated_at
FROM events`)
	if err != nil {
		return nil, nil, err
	}
	defer evRows.Close()

	var events []rawEventRow
	for evRows.Next() {
		var r rawEventRow
		if err := evRows.Scan(
			&r.id, &r.title, &r.evType, &r.course, &r.startsAt, &r.startsAtU,
			&r.endsAt, &r.endsAtU, &r.location, &r.committee, &r.section, &r.notes,
			&r.status, &r.yearTag, &r.createdBy, &r.createdAt, &r.updatedAt,
		); err != nil {
			return nil, nil, err
		}
		events = append(events, r)
	}
	if err := evRows.Err(); err != nil {
		return nil, nil, err
	}

	aRows, err := db.QueryContext(ctx, `
SELECT event_id, student_id, starts_at, starts_at_u, ends_at, ends_at_u,
       location, committee, seat, section, note, updated_at
FROM event_assignments`)
	if err != nil {
		return nil, nil, err
	}
	defer aRows.Close()

	var assignments []rawAssignmentRow
	for aRows.Next() {
		var r rawAssignmentRow
		if err := aRows.Scan(
			&r.eventID, &r.studentID, &r.startsAt, &r.startsAtU, &r.endsAt, &r.endsAtU,
			&r.location, &r.committee, &r.seat, &r.section, &r.note, &r.updatedAt,
		); err != nil {
			return nil, nil, err
		}
		assignments = append(assignments, r)
	}
	if err := aRows.Err(); err != nil {
		return nil, nil, err
	}
	return events, assignments, nil
}

type scanner interface {
	Scan(dest ...any) error
}

func (s *SQLiteStore) scanEvent(sc scanner) (domain.Event, error) {
	var (
		ev           domain.Event
		evType       string
		evStatus     string
		startsAtStr  string
		endsAtNull   sql.NullString
		createdAtStr string
		updatedAtStr string
	)
	if err := sc.Scan(
		&ev.ID, &ev.Title, &evType, &ev.Course, &startsAtStr, &endsAtNull,
		&ev.Location, &ev.Committee, &ev.Section, &ev.Notes, &evStatus,
		&ev.YearTag, &ev.CreatedBy, &createdAtStr, &updatedAtStr,
	); err != nil {
		return domain.Event{}, err
	}
	if err := s.hydrateEventTimes(&ev, evType, evStatus, startsAtStr, endsAtNull, createdAtStr, updatedAtStr); err != nil {
		return domain.Event{}, err
	}
	return ev, nil
}

func (s *SQLiteStore) hydrateEventTimes(ev *domain.Event, evType, evStatus, startsAtStr string, endsAtNull sql.NullString, createdAtStr, updatedAtStr string) error {
	ev.Type = domain.EventType(evType)
	ev.Status = domain.EventStatus(evStatus)

	st, err := time.Parse(time.RFC3339, startsAtStr)
	if err != nil {
		return fmt.Errorf("parse starts_at %q: %w", startsAtStr, err)
	}
	ev.StartsAt = st.In(s.loc)

	if endsAtNull.Valid && endsAtNull.String != "" {
		et, err := time.Parse(time.RFC3339, endsAtNull.String)
		if err != nil {
			return fmt.Errorf("parse ends_at %q: %w", endsAtNull.String, err)
		}
		etLoc := et.In(s.loc)
		ev.EndsAt = &etLoc
	}

	if ct, err := time.Parse(time.RFC3339, createdAtStr); err == nil {
		ev.CreatedAt = ct.UTC()
	}
	if ut, err := time.Parse(time.RFC3339, updatedAtStr); err == nil {
		ev.UpdatedAt = ut.UTC()
	}
	return nil
}

func (s *SQLiteStore) scanAssignment(sc scanner) (domain.Assignment, error) {
	var (
		a            domain.Assignment
		startsAtNull sql.NullString
		endsAtNull   sql.NullString
		updatedAtStr string
	)
	if err := sc.Scan(
		&a.EventID, &a.StudentID, &startsAtNull, &endsAtNull,
		&a.Location, &a.Committee, &a.Seat, &a.Section, &a.Note, &updatedAtStr,
	); err != nil {
		return domain.Assignment{}, err
	}
	if startsAtNull.Valid && startsAtNull.String != "" {
		if st, err := time.Parse(time.RFC3339, startsAtNull.String); err == nil {
			stLoc := st.In(s.loc)
			a.StartsAt = &stLoc
		}
	}
	if endsAtNull.Valid && endsAtNull.String != "" {
		if et, err := time.Parse(time.RFC3339, endsAtNull.String); err == nil {
			etLoc := et.In(s.loc)
			a.EndsAt = &etLoc
		}
	}
	if ut, err := time.Parse(time.RFC3339, updatedAtStr); err == nil {
		a.UpdatedAt = ut.UTC()
	}
	return a, nil
}

func nullableTime(t *time.Time, loc *time.Location) (sql.NullString, sql.NullInt64) {
	if t == nil {
		return sql.NullString{}, sql.NullInt64{}
	}
	return sql.NullString{String: t.In(loc).Format(time.RFC3339), Valid: true}, sql.NullInt64{Int64: t.Unix(), Valid: true}
}

func buildInClause(values []string) (string, []any) {
	placeholders := make([]string, len(values))
	args := make([]any, len(values))
	for i, v := range values {
		placeholders[i] = "?"
		args[i] = v
	}
	return strings.Join(placeholders, ","), args
}
