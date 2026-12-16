package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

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
