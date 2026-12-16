package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"
)

// Config holds all runtime configuration loaded from environment variables.
type Config struct {
	Port               string
	DBPath             string
	AdminAPIKey        string
	DefaultTimezone    string
	Location           *time.Location
	RetentionDays      int
	CleanupInterval    time.Duration
	TrustProxy         bool
	CORSAllowedOrigins []string
	MaxIngestBodyBytes int64

	// Public rate limiting (two-tier: strict per-(IP, student_id) + per-IP anti-enumeration)
	RateLimitPairBurst        int
	RateLimitPairRefill       time.Duration
	RateLimitIPMaxDistinctIDs int
	RateLimitIPMaxRequests    int
	RateLimitIPWindow         time.Duration
}

// Load reads environment variables and validates required configuration.
func Load() (Config, error) {
	tzName := getEnv("DEFAULT_TIMEZONE", "Africa/Cairo")
	loc, err := time.LoadLocation(tzName)
	if err != nil {
		return Config{}, fmt.Errorf("invalid DEFAULT_TIMEZONE %q: %w", tzName, err)
	}

	adminKey := strings.TrimSpace(os.Getenv("ADMIN_API_KEY"))
	if adminKey == "" {
		return Config{}, fmt.Errorf("ADMIN_API_KEY environment variable is required")
	}

	retentionDays := getEnvInt("RETENTION_DAYS", 7)
	if retentionDays < 0 {
		retentionDays = 7
	}

	cleanupInterval := getEnvDuration("CLEANUP_INTERVAL", time.Hour)
	if cleanupInterval < time.Minute {
		cleanupInterval = time.Minute
	}

	maxBodyMB := getEnvInt("MAX_INGEST_BODY_MB", 10)
	if maxBodyMB < 1 {
		maxBodyMB = 10
	}

	originsRaw := getEnv("CORS_ALLOWED_ORIGINS", "*")
	var origins []string
	for _, o := range strings.Split(originsRaw, ",") {
		if trimmed := strings.TrimSpace(o); trimmed != "" {
			origins = append(origins, trimmed)
		}
	}
	if len(origins) == 0 {
		origins = []string{"*"}
	}

	cfg := Config{
		Port:                      getEnv("PORT", "8080"),
		DBPath:                    getEnv("DB_PATH", "./data/schedule.db"),
		AdminAPIKey:               adminKey,
		DefaultTimezone:           tzName,
		Location:                  loc,
		RetentionDays:             retentionDays,
		CleanupInterval:           cleanupInterval,
		TrustProxy:                getEnvBool("TRUST_PROXY", true),
		CORSAllowedOrigins:        origins,
		MaxIngestBodyBytes:        int64(maxBodyMB) * 1024 * 1024,
		RateLimitPairBurst:        getEnvInt("RL_PAIR_BURST", 3),
		RateLimitPairRefill:       time.Duration(getEnvInt("RL_PAIR_REFILL_SECONDS", 120)) * time.Second,
		RateLimitIPMaxDistinctIDs: getEnvInt("RL_IP_MAX_DISTINCT_IDS", 15),
		RateLimitIPMaxRequests:    getEnvInt("RL_IP_MAX_REQUESTS", 40),
		RateLimitIPWindow:         time.Duration(getEnvInt("RL_IP_WINDOW_SECONDS", 900)) * time.Second,
	}

	return cfg, nil
}

func getEnv(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return fallback
}

func getEnvInt(key string, fallback int) int {
	v := getEnv(key, "")
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}

func getEnvBool(key string, fallback bool) bool {
	v := strings.ToLower(getEnv(key, ""))
	if v == "" {
		return fallback
	}
	switch v {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}

func getEnvDuration(key string, fallback time.Duration) time.Duration {
	v := getEnv(key, "")
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return fallback
	}
	return d
}
