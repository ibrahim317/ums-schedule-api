package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/ibrahim317/ums-schedule-api/internal/auth"
	"github.com/ibrahim317/ums-schedule-api/internal/domain"
	"github.com/ibrahim317/ums-schedule-api/internal/service"
	"github.com/ibrahim317/ums-schedule-api/internal/store"
)

func (h *Handler) handleAdminIngest(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.ActorFromContext(r.Context())
	dryRun := parseBoolQuery(r.URL.Query().Get("dry_run"))

	r.Body = http.MaxBytesReader(w, r.Body, h.cfg.MaxIngestBodyBytes)
	dec := json.NewDecoder(r.Body)
	var batch domain.IngestBatch
	if err := dec.Decode(&batch); err != nil {
		if errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "invalid_json", "request body is empty")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	result, err := h.svc.Ingest(r.Context(), batch, dryRun, actor)
	if err != nil {
		if errors.Is(err, service.ErrForbidden) {
			writeJSON(w, http.StatusForbidden, result)
			return
		}
		if errors.Is(err, service.ErrValidation) {
			writeJSON(w, http.StatusBadRequest, result)
			return
		}
		h.logger.Error("admin ingest failed", "error", err)
		writeError(w, http.StatusInternalServerError, "ingest_failed", "failed to apply ingest batch")
		return
	}

	writeJSON(w, http.StatusOK, result)
}

func (h *Handler) handleAdminListEvents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	filter := domain.EventFilter{
		Query:   q.Get("q"),
		Type:    q.Get("type"),
		Status:  q.Get("status"),
		YearTag: q.Get("year_tag"),
	}
	events, err := h.svc.ListEvents(r.Context(), filter)
	if err != nil {
		h.logger.Error("list events failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list events")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"count":  len(events),
		"events": events,
	})
}

func (h *Handler) handleAdminGetEvent(w http.ResponseWriter, r *http.Request) {
	eventID := r.PathValue("id")
	detail, err := h.svc.GetEventDetail(r.Context(), eventID)
	if err != nil {
		h.writeServiceErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

func (h *Handler) handleAdminPatchEvent(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.ActorFromContext(r.Context())
	eventID := r.PathValue("id")

	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var patch domain.EventPatch
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	updated, err := h.svc.PatchEvent(r.Context(), eventID, patch, actor)
	if err != nil {
		h.writeServiceErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (h *Handler) handleAdminDeleteEvent(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.ActorFromContext(r.Context())
	eventID := r.PathValue("id")

	if err := h.svc.DeleteEvent(r.Context(), eventID, actor); err != nil {
		h.writeServiceErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"deleted":  true,
		"event_id": eventID,
	})
}

func (h *Handler) handleAdminDeleteAssignment(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.ActorFromContext(r.Context())
	eventID := r.PathValue("id")
	studentID := r.PathValue("student_id")

	if err := h.svc.DeleteAssignment(r.Context(), eventID, studentID, actor); err != nil {
		h.writeServiceErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"deleted":    true,
		"event_id":   eventID,
		"student_id": studentID,
	})
}

func (h *Handler) handleAdminInspectStudent(w http.ResponseWriter, r *http.Request) {
	studentID := r.PathValue("student_id")
	schedule, err := h.svc.GetStudentSchedule(studentID)
	if err != nil {
		h.writeServiceErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, schedule)
}

func (h *Handler) handleAdminStats(w http.ResponseWriter, r *http.Request) {
	stats, err := h.svc.GetStats(r.Context())
	if err != nil {
		h.logger.Error("get stats failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to load stats")
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

func (h *Handler) handleAdminPurge(w http.ResponseWriter, r *http.Request) {
	deleted, err := h.svc.PurgeExpired(r.Context())
	if err != nil {
		h.logger.Error("manual purge failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to purge expired events")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"purged_rows": deleted,
	})
}

func (h *Handler) handleAdminExportSQLite(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.ActorFromContext(r.Context())

	tmp, err := os.CreateTemp("", "ums-backup-*.sqlite")
	if err != nil {
		h.logger.Error("create backup temp file failed", "error", err)
		writeError(w, http.StatusInternalServerError, "backup_failed", "failed to allocate temporary backup file")
		return
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	defer func() { _ = os.Remove(tmpPath) }()

	if err := h.svc.ExportSQLite(r.Context(), tmpPath, actor); err != nil {
		h.writeServiceErr(w, err)
		return
	}

	f, err := os.Open(tmpPath)
	if err != nil {
		h.logger.Error("open backup file failed", "error", err)
		writeError(w, http.StatusInternalServerError, "backup_failed", "failed to read backup file")
		return
	}
	defer func() { _ = f.Close() }()

	stat, err := f.Stat()
	if err != nil {
		h.logger.Error("stat backup file failed", "error", err)
		writeError(w, http.StatusInternalServerError, "backup_failed", "failed to stat backup file")
		return
	}

	filename := fmt.Sprintf("ums-schedule-%s.sqlite", time.Now().In(h.cfg.Location).Format("20060102-150405"))
	w.Header().Set("Content-Type", "application/x-sqlite3")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, filename, stat.ModTime(), f)
}

func (h *Handler) handleAdminImportSQLite(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.ActorFromContext(r.Context())

	maxBytes := h.cfg.MaxIngestBodyBytes
	if maxBytes < 50<<20 {
		maxBytes = 50 << 20
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)

	var src io.Reader = r.Body
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/form-data") {
		if err := r.ParseMultipartForm(16 << 20); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_upload", "failed to parse multipart upload: "+err.Error())
			return
		}
		if r.MultipartForm != nil {
			defer func() { _ = r.MultipartForm.RemoveAll() }()
		}
		f, _, err := r.FormFile("file")
		if err != nil {
			writeError(w, http.StatusBadRequest, "missing_file", "multipart form field 'file' is required")
			return
		}
		defer func() { _ = f.Close() }()
		src = f
	}

	tmp, err := os.CreateTemp("", "ums-import-*.sqlite")
	if err != nil {
		h.logger.Error("create import temp file failed", "error", err)
		writeError(w, http.StatusInternalServerError, "import_failed", "failed to allocate temporary import file")
		return
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()

	written, copyErr := io.Copy(tmp, src)
	closeErr := tmp.Close()
	if copyErr != nil {
		writeError(w, http.StatusBadRequest, "invalid_upload", "failed to read uploaded file: "+copyErr.Error())
		return
	}
	if closeErr != nil {
		writeError(w, http.StatusInternalServerError, "import_failed", "failed to write uploaded file")
		return
	}
	if written == 0 {
		writeError(w, http.StatusBadRequest, "empty_upload", "uploaded file is empty")
		return
	}

	eventsCount, assignmentsCount, err := h.svc.ImportSQLite(r.Context(), tmpPath, actor)
	if err != nil {
		h.writeServiceErr(w, err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"imported":    true,
		"events":      eventsCount,
		"assignments": assignmentsCount,
	})
}

func (h *Handler) writeServiceErr(w http.ResponseWriter, err error) {
	var ve *service.ValidationError
	switch {
	case errors.As(err, &ve):
		writeError(w, http.StatusBadRequest, "validation_error", ve.Message)
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "resource not found")
	case errors.Is(err, service.ErrForbidden):
		writeError(w, http.StatusForbidden, "forbidden", "insufficient permissions")
	default:
		h.logger.Error("admin handler error", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
	}
}

func parseBoolQuery(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}
