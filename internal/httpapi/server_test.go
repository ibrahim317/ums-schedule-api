package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/ibrahim317/ums-schedule-api/internal/cache"
	"github.com/ibrahim317/ums-schedule-api/internal/config"
	"github.com/ibrahim317/ums-schedule-api/internal/domain"
	"github.com/ibrahim317/ums-schedule-api/internal/httpapi"
	"github.com/ibrahim317/ums-schedule-api/internal/service"
	"github.com/ibrahim317/ums-schedule-api/internal/store/sqlite"
	"github.com/ibrahim317/ums-schedule-api/web"
)

type testEnv struct {
	handler http.Handler
	svc     *service.ScheduleService
	limiter *httpapi.PublicRateLimiter
	now     time.Time
	apiKey  string
	cleanup func()
}

func newTestEnv(t *testing.T, rlCfg *httpapi.RateLimitConfig) *testEnv {
	t.Helper()
	cairo, err := time.LoadLocation("Africa/Cairo")
	if err != nil {
		t.Fatalf("load tz: %v", err)
	}

	dbPath := filepath.Join(t.TempDir(), "test.db")
	st, err := sqlite.Open(dbPath, cairo)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}

	now := time.Date(2026, 12, 16, 12, 0, 0, 0, cairo)
	snap := cache.NewSnapshotCache(7)
	svc := service.NewScheduleService(st, snap, cairo, "Africa/Cairo", 7)

	env := &testEnv{
		svc:    svc,
		now:    now,
		apiKey: "super-secret-admin-key",
	}
	svc.SetClock(func() time.Time { return env.now })

	if err := svc.RefreshSnapshot(context.Background()); err != nil {
		t.Fatalf("initial snapshot: %v", err)
	}

	cfg := config.Config{
		AdminAPIKey:        env.apiKey,
		DefaultTimezone:    "Africa/Cairo",
		Location:           cairo,
		RetentionDays:      7,
		TrustProxy:         true,
		CORSAllowedOrigins: []string{"*"},
		MaxIngestBodyBytes: 5 << 20,
	}

	rCfg := httpapi.RateLimitConfig{
		PairBurst:        100,
		PairRefill:       time.Second,
		IPMaxDistinctIDs: 100,
		IPMaxRequests:    1000,
		IPWindow:         time.Minute,
	}
	if rlCfg != nil {
		rCfg = *rlCfg
	}
	limiter := httpapi.NewPublicRateLimiter(rCfg)
	limiter.SetClock(func() time.Time { return env.now })
	env.limiter = limiter

	adminFS, err := web.AdminFS()
	if err != nil {
		t.Fatalf("admin fs: %v", err)
	}

	env.handler = httpapi.NewRouter(cfg, svc, limiter, adminFS, nil)
	env.cleanup = func() { _ = st.Close() }
	t.Cleanup(env.cleanup)
	return env
}

func (e *testEnv) do(method, path string, body any, headers map[string]string) *httptest.ResponseRecorder {
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, path, &buf)
	req.RemoteAddr = "10.0.0.1:12345"
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec
}

func (e *testEnv) adminHeaders() map[string]string {
	return map[string]string{"Authorization": "Bearer " + e.apiKey}
}

func TestHealthAndEmbeddedAdminUI(t *testing.T) {
	env := newTestEnv(t, nil)

	rec := env.do(http.MethodGet, "/healthz", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /healthz = %d, want 200", rec.Code)
	}

	recUI := env.do(http.MethodGet, "/admin/", nil, nil)
	if recUI.Code != http.StatusOK || !strings.Contains(recUI.Body.String(), "UMS Schedule API") {
		t.Fatalf("GET /admin/ = %d, unexpected body", recUI.Code)
	}
}

func TestAdminAuthProtection(t *testing.T) {
	env := newTestEnv(t, nil)

	if rec := env.do(http.MethodGet, "/admin/v1/stats", nil, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing auth got %d, want 401", rec.Code)
	}
	if rec := env.do(http.MethodGet, "/admin/v1/stats", nil, map[string]string{"Authorization": "Bearer wrong"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong auth got %d, want 401", rec.Code)
	}
	if rec := env.do(http.MethodGet, "/admin/v1/stats", nil, map[string]string{"X-API-Key": env.apiKey}); rec.Code != http.StatusOK {
		t.Fatalf("X-API-Key auth got %d, want 200", rec.Code)
	}
}

func TestContinuousIngestOverridesETagAndCRUD(t *testing.T) {
	env := newTestEnv(t, nil)

	batch1 := domain.IngestBatch{
		Events: []domain.IngestEvent{
			{
				ID:       "2026-t1-algo-midterm",
				Title:    "Algorithms Midterm",
				Type:     "midterm",
				Course:   "Algorithms",
				StartsAt: "2026-12-20T10:00:00+02:00",
				EndsAt:   "2026-12-20T11:30:00+02:00",
				YearTag:  "2023",
				Notes:    "Bring ID",
				Assignments: []domain.IngestAssignment{
					{StudentID: "2023170008", Committee: "Committee 3", Location: "Hall B", Seat: "14"},
					{StudentID: "2023170009", Committee: "Committee 4", Location: "Hall C", Seat: "2"},
				},
			},
		},
	}

	// 1) Dry run should not persist
	dryRec := env.do(http.MethodPost, "/admin/v1/ingest?dry_run=true", batch1, env.adminHeaders())
	if dryRec.Code != http.StatusOK {
		t.Fatalf("dry run failed: %d %s", dryRec.Code, dryRec.Body.String())
	}
	var dryRes domain.IngestResult
	_ = json.Unmarshal(dryRec.Body.Bytes(), &dryRes)
	if !dryRes.DryRun || dryRes.EventsCreated != 1 || dryRes.AssignmentsAdded != 2 {
		t.Fatalf("unexpected dry run result: %+v", dryRes)
	}

	// Verify DB is still empty after dry run
	pubEmpty := env.do(http.MethodGet, "/v1/students/2023170008/events", nil, nil)
	var sched0 domain.StudentScheduleResponse
	_ = json.Unmarshal(pubEmpty.Body.Bytes(), &sched0)
	if len(sched0.Events) != 0 {
		t.Fatalf("expected 0 events after dry run, got %d", len(sched0.Events))
	}

	// 2) Live commit batch 1
	liveRec := env.do(http.MethodPost, "/admin/v1/ingest", batch1, env.adminHeaders())
	if liveRec.Code != http.StatusOK {
		t.Fatalf("live ingest failed: %d %s", liveRec.Code, liveRec.Body.String())
	}

	// Query student 2023170008 (using Arabic-Indic digits to verify normalization!)
	pub1 := env.do(http.MethodGet, "/v1/students/٢٠٢٣١٧٠٠٠٨/events", nil, nil)
	if pub1.Code != http.StatusOK {
		t.Fatalf("public GET = %d, body=%s", pub1.Code, pub1.Body.String())
	}
	etag1 := pub1.Header().Get("ETag")
	if etag1 == "" {
		t.Fatalf("expected ETag header")
	}

	var sched1 domain.StudentScheduleResponse
	_ = json.Unmarshal(pub1.Body.Bytes(), &sched1)
	if sched1.StudentID != "2023170008" || len(sched1.Events) != 1 {
		t.Fatalf("unexpected schedule: %+v", sched1)
	}
	ev := sched1.Events[0]
	if ev.Committee != "Committee 3" || ev.Seat != "14" || ev.Location != "Hall B" {
		t.Fatalf("per-student overrides not merged: %+v", ev)
	}

	// Conditional GET -> 304 Not Modified
	pub304 := env.do(http.MethodGet, "/v1/students/2023170008/events", nil, map[string]string{"If-None-Match": etag1})
	if pub304.Code != http.StatusNotModified {
		t.Fatalf("expected 304, got %d", pub304.Code)
	}

	// 3) Day 2 continuous ingest: add another subject for student 2023170009 ONLY
	batch2 := domain.IngestBatch{
		Events: []domain.IngestEvent{
			{
				ID:       "2026-t1-os-quiz",
				Title:    "OS Quiz 2",
				Type:     "quiz",
				StartsAt: "2026-12-18 09:00",
				Location: "Lab 1",
				Section:  "Section 2",
				Students: []string{"2023170009"},
			},
		},
	}
	if rec := env.do(http.MethodPost, "/admin/v1/ingest", batch2, env.adminHeaders()); rec.Code != http.StatusOK {
		t.Fatalf("batch2 ingest failed: %d %s", rec.Code, rec.Body.String())
	}

	// Unrelated ingest MUST preserve 2023170008's ETag!
	pubStill304 := env.do(http.MethodGet, "/v1/students/2023170008/events", nil, map[string]string{"If-None-Match": etag1})
	if pubStill304.Code != http.StatusNotModified {
		t.Fatalf("expected unrelated ingest to preserve ETag (304), got %d", pubStill304.Code)
	}

	// Student 2023170009 should now see BOTH events sorted chronologically (Dec 18 before Dec 20)
	pubOther := env.do(http.MethodGet, "/v1/students/2023170009/events", nil, nil)
	var schedOther domain.StudentScheduleResponse
	_ = json.Unmarshal(pubOther.Body.Bytes(), &schedOther)
	if len(schedOther.Events) != 2 || schedOther.Events[0].ID != "2026-t1-os-quiz" || schedOther.Events[0].Section != "Section 2" {
		t.Fatalf("unexpected student 2023170009 schedule: %+v", schedOther.Events)
	}

	// 4) PATCH event (cancel + change location) updates snapshot immediately
	patchRec := env.do(http.MethodPatch, "/admin/v1/events/2026-t1-algo-midterm", map[string]string{
		"status": "cancelled",
	}, env.adminHeaders())
	if patchRec.Code != http.StatusOK {
		t.Fatalf("PATCH failed: %d %s", patchRec.Code, patchRec.Body.String())
	}

	pubCancelled := env.do(http.MethodGet, "/v1/students/2023170008/events", nil, map[string]string{"If-None-Match": etag1})
	if pubCancelled.Code != http.StatusOK {
		t.Fatalf("expected 200 after status change, got %d", pubCancelled.Code)
	}
	var schedCancelled domain.StudentScheduleResponse
	_ = json.Unmarshal(pubCancelled.Body.Bytes(), &schedCancelled)
	if schedCancelled.Events[0].Status != domain.EventStatusCancelled {
		t.Fatalf("expected cancelled status, got %s", schedCancelled.Events[0].Status)
	}

	// 5) Delete single assignment
	delARec := env.do(http.MethodDelete, "/admin/v1/events/2026-t1-algo-midterm/assignments/2023170008", nil, env.adminHeaders())
	if delARec.Code != http.StatusOK {
		t.Fatalf("DELETE assignment failed: %d", delARec.Code)
	}
	pubAfterDel := env.do(http.MethodGet, "/v1/students/2023170008/events", nil, nil)
	var schedAfterDel domain.StudentScheduleResponse
	_ = json.Unmarshal(pubAfterDel.Body.Bytes(), &schedAfterDel)
	if len(schedAfterDel.Events) != 0 {
		t.Fatalf("expected 0 events after assignment delete, got %d", len(schedAfterDel.Events))
	}
}

func TestSevenDayAutoCleanup(t *testing.T) {
	env := newTestEnv(t, nil)

	// Event starts Dec 16, 2026 10:00 (2 hours ago relative to env.now Dec 16 12:00)
	// Student A has default time (Dec 16 10:00); Student B has practical slot on Dec 20 10:00
	batch := domain.IngestBatch{
		Events: []domain.IngestEvent{
			{
				ID:       "2026-t1-lab-practical",
				Title:    "Networks Practical",
				Type:     "practical",
				StartsAt: "2026-12-16T10:00:00+02:00",
				Assignments: []domain.IngestAssignment{
					{StudentID: "2023170001", Section: "S1"},
					{StudentID: "2023170002", Section: "S2", StartsAt: "2026-12-20T10:00:00+02:00"},
				},
			},
		},
	}
	if rec := env.do(http.MethodPost, "/admin/v1/ingest", batch, env.adminHeaders()); rec.Code != http.StatusOK {
		t.Fatalf("ingest failed: %d %s", rec.Code, rec.Body.String())
	}

	// Day +6 (Dec 22 12:00): both still visible
	env.now = env.now.Add(6 * 24 * time.Hour)
	for _, sid := range []string{"2023170001", "2023170002"} {
		rec := env.do(http.MethodGet, "/v1/students/"+sid+"/events", nil, nil)
		var resp domain.StudentScheduleResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		if len(resp.Events) != 1 {
			t.Fatalf("day +6: student %s expected 1 event, got %d", sid, len(resp.Events))
		}
	}

	// Day +8 (Dec 24 12:00): Student A's slot (Dec 16) expired (>7 days), Student B's slot (Dec 20) still active!
	env.now = env.now.Add(2 * 24 * time.Hour)

	// Even BEFORE purge runs, snapshot dynamically hides expired event for Student A
	recA := env.do(http.MethodGet, "/v1/students/2023170001/events", nil, nil)
	var respA domain.StudentScheduleResponse
	_ = json.Unmarshal(recA.Body.Bytes(), &respA)
	if len(respA.Events) != 0 {
		t.Fatalf("day +8 before purge: student A should have 0 events, got %d", len(respA.Events))
	}

	// Student B must STILL see their Dec 20 practical
	recB := env.do(http.MethodGet, "/v1/students/2023170002/events", nil, nil)
	var respB domain.StudentScheduleResponse
	_ = json.Unmarshal(recB.Body.Bytes(), &respB)
	if len(respB.Events) != 1 {
		t.Fatalf("day +8: student B should still have 1 event, got %d", len(respB.Events))
	}

	// Run purge: should delete Student A's assignment but preserve event for Student B
	deleted, err := env.svc.PurgeExpired(context.Background())
	if err != nil {
		t.Fatalf("purge 1 failed: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("expected 1 assignment purged, got %d", deleted)
	}

	// Advance past Dec 27 10:00 -> now Student B also expires and event itself is purged
	env.now = env.now.Add(4 * 24 * time.Hour)
	deleted2, err := env.svc.PurgeExpired(context.Background())
	if err != nil {
		t.Fatalf("purge 2 failed: %v", err)
	}
	if deleted2 != 2 { // 1 assignment + 1 event
		t.Fatalf("expected 2 rows purged (assignment + event), got %d", deleted2)
	}
}

func TestStrictTwoTierRateLimiting(t *testing.T) {
	rl := &httpapi.RateLimitConfig{
		PairBurst:        2,
		PairRefill:       2 * time.Minute,
		IPMaxDistinctIDs: 3,
		IPMaxRequests:    10,
		IPWindow:         15 * time.Minute,
	}
	env := newTestEnv(t, rl)
	headers := map[string]string{"X-Real-IP": "198.51.100.42"}

	// Tier 1: same (IP, student_id) allowed twice (burst=2), 3rd blocked with 429 + Retry-After
	for i := 0; i < 2; i++ {
		if rec := env.do(http.MethodGet, "/v1/students/2023170001/events", nil, headers); rec.Code != http.StatusOK {
			t.Fatalf("req %d got %d, want 200", i+1, rec.Code)
		}
	}
	blocked := env.do(http.MethodGet, "/v1/students/2023170001/events", nil, headers)
	if blocked.Code != http.StatusTooManyRequests || blocked.Header().Get("Retry-After") == "" {
		t.Fatalf("expected 429 with Retry-After, got %d (Retry-After=%q)", blocked.Code, blocked.Header().Get("Retry-After"))
	}

	// Advance clock by 2 minutes -> 1 token refilled -> allowed again
	env.now = env.now.Add(2 * time.Minute)
	if rec := env.do(http.MethodGet, "/v1/students/2023170001/events", nil, headers); rec.Code != http.StatusOK {
		t.Fatalf("after refill got %d, want 200", rec.Code)
	}

	// Tier 2: anti-enumeration (max 3 distinct student IDs per IP)
	// Already used 2023170001; try 0002 and 0003 -> allowed; 4th distinct ID (0004) -> 429!
	for _, sid := range []string{"2023170002", "2023170003"} {
		if rec := env.do(http.MethodGet, "/v1/students/"+sid+"/events", nil, headers); rec.Code != http.StatusOK {
			t.Fatalf("distinct id %s got %d, want 200", sid, rec.Code)
		}
	}
	enumBlocked := env.do(http.MethodGet, "/v1/students/2023170004/events", nil, headers)
	if enumBlocked.Code != http.StatusTooManyRequests {
		t.Fatalf("4th distinct ID from same IP got %d, want 429", enumBlocked.Code)
	}

	// Different IP behind Traefik is unaffected
	otherIP := map[string]string{"X-Real-IP": "198.51.100.99"}
	if rec := env.do(http.MethodGet, "/v1/students/2023170004/events", nil, otherIP); rec.Code != http.StatusOK {
		t.Fatalf("different IP got %d, want 200", rec.Code)
	}
}

func TestSQLiteBackupAndImport(t *testing.T) {
	env := newTestEnv(t, nil)

	// 1. Seed data
	batch := domain.IngestBatch{
		Events: []domain.IngestEvent{
			{
				ID:       "2026-t1-db-test",
				Title:    "DB Backup Test",
				Type:     "quiz",
				Course:   "Testing",
				StartsAt: "2026-12-20T10:00:00+02:00",
				Students: []string{"2023170008", "2023170009"},
			},
		},
	}
	if rec := env.do(http.MethodPost, "/admin/v1/ingest", batch, env.adminHeaders()); rec.Code != http.StatusOK {
		t.Fatalf("ingest = %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Download SQLite backup
	bakRec := env.do(http.MethodGet, "/admin/v1/backup/sqlite", nil, env.adminHeaders())
	if bakRec.Code != http.StatusOK {
		t.Fatalf("backup = %d: %s", bakRec.Code, bakRec.Body.String())
	}
	bakBytes := bakRec.Body.Bytes()
	if !bytes.HasPrefix(bakBytes, []byte("SQLite format 3\x00")) {
		t.Fatalf("backup missing SQLite magic header")
	}
	if !strings.Contains(bakRec.Header().Get("Content-Disposition"), ".sqlite") {
		t.Fatalf("missing .sqlite Content-Disposition: %q", bakRec.Header().Get("Content-Disposition"))
	}

	// 3. Delete event and verify snapshot is empty
	if rec := env.do(http.MethodDelete, "/admin/v1/events/2026-t1-db-test", nil, env.adminHeaders()); rec.Code != http.StatusOK {
		t.Fatalf("delete = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := env.do(http.MethodGet, "/v1/students/2023170008/events", nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("student get = %d", rec.Code)
	} else if strings.Contains(rec.Body.String(), "2026-t1-db-test") {
		t.Fatalf("expected event deleted before restore")
	}

	// 4. Import backup via multipart/form-data
	var mpBody bytes.Buffer
	mw := multipart.NewWriter(&mpBody)
	fw, err := mw.CreateFormFile("file", "backup.sqlite")
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := fw.Write(bakBytes); err != nil {
		t.Fatalf("write form file: %v", err)
	}
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/admin/v1/import/sqlite", &mpBody)
	req.RemoteAddr = "10.0.0.1:12345"
	req.Header.Set("Authorization", "Bearer "+env.apiKey)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	impRec := httptest.NewRecorder()
	env.handler.ServeHTTP(impRec, req)
	if impRec.Code != http.StatusOK {
		t.Fatalf("import = %d: %s", impRec.Code, impRec.Body.String())
	}
	var impResp struct {
		Imported    bool `json:"imported"`
		Events      int  `json:"events"`
		Assignments int  `json:"assignments"`
	}
	if err := json.Unmarshal(impRec.Body.Bytes(), &impResp); err != nil {
		t.Fatalf("decode import resp: %v", err)
	}
	if !impResp.Imported || impResp.Events != 1 || impResp.Assignments != 2 {
		t.Fatalf("unexpected import response: %+v", impResp)
	}

	// 5. Verify restored event is immediately served by public endpoint
	if rec := env.do(http.MethodGet, "/v1/students/2023170008/events", nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("restored student get = %d", rec.Code)
	} else if !strings.Contains(rec.Body.String(), "2026-t1-db-test") {
		t.Fatalf("restored event missing from public student endpoint: %s", rec.Body.String())
	}

	// 6. Reject invalid sqlite upload without harming existing DB
	badReq := httptest.NewRequest(http.MethodPost, "/admin/v1/import/sqlite", strings.NewReader("not a sqlite db"))
	badReq.RemoteAddr = "10.0.0.1:12345"
	badReq.Header.Set("Authorization", "Bearer "+env.apiKey)
	badRec := httptest.NewRecorder()
	env.handler.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid sqlite import got %d, want 400", badRec.Code)
	}
	if rec := env.do(http.MethodGet, "/v1/students/2023170008/events", nil, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "2026-t1-db-test") {
		t.Fatalf("existing data damaged after invalid import")
	}
}
