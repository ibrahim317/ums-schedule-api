package auth

import (
	"context"
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/ibrahim317/ums-schedule-api/internal/domain"
)

type actorContextKey struct{}

// ActorFromContext retrieves the authenticated AdminActor injected by AdminAuth middleware.
func ActorFromContext(ctx context.Context) (domain.AdminActor, bool) {
	actor, ok := ctx.Value(actorContextKey{}).(domain.AdminActor)
	return actor, ok
}

// WithActor attaches an AdminActor to ctx (also handy for tests).
func WithActor(ctx context.Context, actor domain.AdminActor) context.Context {
	return context.WithValue(ctx, actorContextKey{}, actor)
}

// AdminAuthenticator validates back-office requests.
// v1 authenticates against ADMIN_API_KEY; v2 can plug in DB-backed year-scoped tokens/sessions here.
type AdminAuthenticator struct {
	rootKey []byte
}

func NewAdminAuthenticator(adminAPIKey string) *AdminAuthenticator {
	return &AdminAuthenticator{rootKey: []byte(adminAPIKey)}
}

// Middleware protects admin routes using `Authorization: Bearer <key>` or `X-API-Key: <key>`.
func (a *AdminAuthenticator) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := extractToken(r)
		if token == "" || subtle.ConstantTimeCompare([]byte(token), a.rootKey) != 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized","message":"valid admin API key required"}`))
			return
		}

		actor := domain.AdminActor{
			ID:   "root",
			Role: "superadmin",
		}
		next.ServeHTTP(w, r.WithContext(WithActor(r.Context(), actor)))
	})
}

func extractToken(r *http.Request) string {
	authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	if authHeader != "" {
		if len(authHeader) > 7 && strings.EqualFold(authHeader[:7], "Bearer ") {
			return strings.TrimSpace(authHeader[7:])
		}
	}
	if apiKey := strings.TrimSpace(r.Header.Get("X-API-Key")); apiKey != "" {
		return apiKey
	}
	return ""
}
