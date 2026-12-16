package httpapi

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/ibrahim317/ums-schedule-api/internal/domain"
	"github.com/ibrahim317/ums-schedule-api/internal/service"
)

func (h *Handler) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (h *Handler) handlePublicStudentEvents(w http.ResponseWriter, r *http.Request) {
	rawID := r.PathValue("student_id")
	clientIP := ExtractClientIP(r, h.cfg.TrustProxy)

	normalizedID, valErr := domain.ValidateStudentID(rawID)
	if valErr != nil {
		// Still apply rate-limit accounting on invalid IDs so scanners cannot probe endlessly.
		if allowed, retryAfter, _ := h.limiter.Allow(clientIP, "__invalid__"); !allowed {
			writeRateLimited(w, retryAfter)
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_student_id", valErr.Error())
		return
	}

	if allowed, retryAfter, reason := h.limiter.Allow(clientIP, normalizedID); !allowed {
		h.logger.Warn("public rate limit triggered", "ip", clientIP, "reason", reason, "retry_after_sec", int(math.Ceil(retryAfter.Seconds())))
		writeRateLimited(w, retryAfter)
		return
	}

	_, payload, etag, err := h.svc.GetStudentScheduleJSON(normalizedID)
	if err != nil {
		var ve *service.ValidationError
		if errors.As(err, &ve) {
			writeError(w, http.StatusBadRequest, "invalid_student_id", ve.Message)
			return
		}
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to load schedule")
		return
	}

	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "private, max-age=300")
	w.Header().Set("Vary", "If-None-Match")

	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(payload)
}

func etagMatches(ifNoneMatch, currentETag string) bool {
	if strings.TrimSpace(ifNoneMatch) == "" || currentETag == "" {
		return false
	}
	cleanCurrent := strings.TrimPrefix(strings.TrimSpace(currentETag), "W/")
	for _, part := range strings.Split(ifNoneMatch, ",") {
		tag := strings.TrimSpace(part)
		if tag == "*" {
			return true
		}
		if strings.TrimPrefix(tag, "W/") == cleanCurrent {
			return true
		}
	}
	return false
}

func writeRateLimited(w http.ResponseWriter, retryAfter interface{ Seconds() float64 }) {
	sec := int(math.Ceil(retryAfter.Seconds()))
	if sec < 1 {
		sec = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(sec))
	writeJSON(w, http.StatusTooManyRequests, map[string]any{
		"error":               "rate_limited",
		"message":             "too many requests; please wait before refreshing again",
		"retry_after_seconds": sec,
	})
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{
		"error":   code,
		"message": msg,
	})
}
