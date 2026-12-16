package httpapi

import (
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/ibrahim317/ums-schedule-api/internal/auth"
	"github.com/ibrahim317/ums-schedule-api/internal/config"
	"github.com/ibrahim317/ums-schedule-api/internal/service"
)

// Handler holds dependencies for HTTP routes.
type Handler struct {
	cfg     config.Config
	svc     *service.ScheduleService
	limiter *PublicRateLimiter
	auth    *auth.AdminAuthenticator
	adminUI fs.FS
	logger  *slog.Logger
}

// NewRouter creates the fully configured http.Handler with public routes, admin API, and embedded admin UI.
func NewRouter(cfg config.Config, svc *service.ScheduleService, limiter *PublicRateLimiter, adminUI fs.FS, logger *slog.Logger) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	h := &Handler{
		cfg:     cfg,
		svc:     svc,
		limiter: limiter,
		auth:    auth.NewAdminAuthenticator(cfg.AdminAPIKey),
		adminUI: adminUI,
		logger:  logger,
	}

	mux := http.NewServeMux()

	// Health & root
	mux.HandleFunc("GET /healthz", h.handleHealthz)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{
			"service": "ums-schedule-api",
			"status":  "ok",
			"admin":   "/admin/",
		})
	})

	// Public API (strictly rate-limited)
	mux.HandleFunc("GET /v1/students/{student_id}/events", h.handlePublicStudentEvents)

	// Back-office Admin API (protected by ADMIN_API_KEY)
	adminMux := http.NewServeMux()
	adminMux.HandleFunc("POST /admin/v1/ingest", h.handleAdminIngest)
	adminMux.HandleFunc("GET /admin/v1/events", h.handleAdminListEvents)
	adminMux.HandleFunc("GET /admin/v1/events/{id}", h.handleAdminGetEvent)
	adminMux.HandleFunc("PATCH /admin/v1/events/{id}", h.handleAdminPatchEvent)
	adminMux.HandleFunc("DELETE /admin/v1/events/{id}", h.handleAdminDeleteEvent)
	adminMux.HandleFunc("DELETE /admin/v1/events/{id}/assignments/{student_id}", h.handleAdminDeleteAssignment)
	adminMux.HandleFunc("GET /admin/v1/students/{student_id}", h.handleAdminInspectStudent)
	adminMux.HandleFunc("GET /admin/v1/stats", h.handleAdminStats)
	adminMux.HandleFunc("POST /admin/v1/maintenance/purge", h.handleAdminPurge)
	adminMux.HandleFunc("GET /admin/v1/backup/sqlite", h.handleAdminExportSQLite)
	adminMux.HandleFunc("POST /admin/v1/import/sqlite", h.handleAdminImportSQLite)

	mux.Handle("/admin/v1/", h.auth.Middleware(adminMux))

	// Embedded Web Admin Dashboard at /admin/
	if adminUI != nil {
		mux.HandleFunc("GET /admin", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/admin/", http.StatusPermanentRedirect)
		})
		fileServer := http.StripPrefix("/admin/", http.FileServer(http.FS(adminUI)))
		mux.Handle("/admin/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				w.Header().Set("Allow", "GET, HEAD")
				writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
				return
			}
			fileServer.ServeHTTP(w, r)
		}))
	}

	return h.recoverMiddleware(h.corsMiddleware(h.securityHeadersMiddleware(h.logMiddleware(mux))))
}

func (h *Handler) corsMiddleware(next http.Handler) http.Handler {
	allowAll := false
	allowedSet := make(map[string]struct{}, len(h.cfg.CORSAllowedOrigins))
	for _, o := range h.cfg.CORSAllowedOrigins {
		if o == "*" {
			allowAll = true
		}
		allowedSet[o] = struct{}{}
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" {
			if allowAll {
				w.Header().Set("Access-Control-Allow-Origin", "*")
			} else if _, ok := allowedSet[origin]; ok {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Add("Vary", "Origin")
			}
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-API-Key, If-None-Match")
			w.Header().Set("Access-Control-Expose-Headers", "ETag, Retry-After, Content-Disposition")
			w.Header().Set("Access-Control-Max-Age", "86400")
		}

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *Handler) securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func (h *Handler) recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				h.logger.Error("panic recovered", "panic", rec, "path", r.URL.Path)
				writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}

func (h *Handler) logMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)

		// Skip noisy static asset logs unless error
		if strings.HasPrefix(r.URL.Path, "/admin/") && !strings.HasPrefix(r.URL.Path, "/admin/v1/") && rec.status < 400 {
			return
		}
		h.logger.Info("http request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"duration_ms", time.Since(start).Milliseconds(),
			"ip", ExtractClientIP(r, h.cfg.TrustProxy),
		)
	})
}
