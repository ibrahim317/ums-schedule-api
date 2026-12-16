package httpapi

import (
	"net"
	"net/http"
	"strings"
)

// ExtractClientIP extracts the caller IP address, respecting Traefik/Cloudflare proxy headers when trustProxy is true.
func ExtractClientIP(r *http.Request, trustProxy bool) string {
	if trustProxy {
		if cf := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); isValidIP(cf) {
			return cf
		}
		if realIP := strings.TrimSpace(r.Header.Get("X-Real-IP")); isValidIP(realIP) {
			return realIP
		}
		if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			parts := strings.Split(xff, ",")
			for _, p := range parts {
				candidate := strings.TrimSpace(p)
				if isValidIP(candidate) {
					return candidate
				}
			}
		}
	}

	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

func isValidIP(raw string) bool {
	if raw == "" {
		return false
	}
	return net.ParseIP(raw) != nil
}
