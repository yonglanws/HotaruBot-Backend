package config

import (
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

// Config is the complete runtime configuration. Every field can be set through
// the environment variable named in the struct tag; .env is loaded first.
type Config struct {
	ListenAddr string

	// APIKey protects every /v1 route. AdminKey protects /v1/admin.
	APIKey   string
	AdminKey string

	DataDir string
	DBPath  string

	// Self-hosted moenotes-api gateway.
	MoenotesAPIBase string
	MoenotesAPIKey  string

	// StarMoe Open Platform (bdon.moe). Used for saves and as a query fallback.
	OpenPlatformBase     string
	OpenPlatformAppKey   string
	OpenPlatformClientID string
	OpenPlatformInvite   string

	// gateway | openplatform | hybrid
	UpstreamMode           string
	UpstreamTimeout        time.Duration
	UpstreamMaxConcurrency int

	// Client-side rate limits in requests per second. 0 disables the limiter.
	// UpstreamRPS is the shared default; GatewayRPS / OpenPlatformRPS override
	// it per upstream (the two upstreams have different quotas).
	UpstreamRPS     float64
	GatewayRPS      float64
	OpenPlatformRPS float64

	CacheTTLProfile      time.Duration
	CacheTTLEvent        time.Duration
	CacheTTLGacha        time.Duration
	CacheTTLAnnouncement time.Duration
	CacheTTLCard         time.Duration

	// Arena personal lookup uses the public Haneoka game-records API. Empty
	// ArenaLookupBase disables GET /v1/arena/.../player/... with 503.
	ArenaLookupBase    string
	ArenaLookupTimeout time.Duration

	// Standalone ranking history service (cmd/moenotes-ranking). An empty
	// RankingBase disables /v1/ranking/* with 503 ranking_disabled.
	RankingBase            string
	RankingAPIKey          string
	RankingAdminKey        string
	RankingClientTimeout   time.Duration
	RankingCacheTTLLine    time.Duration
	RankingCacheTTLHistory time.Duration
	RankingCacheTTLPredict time.Duration
	RankingCacheTTLEvents  time.Duration

	// SAVE_ENCRYPTION_KEY is a base64-encoded 32-byte AES-GCM key. When empty a
	// key is generated under DataDir/save.key on first start.
	SaveEncryptionKey string

	// Save owner verifier settings. Production defaults to "disabled" (fail-closed).
	OwnerVerifierMode             string
	OwnerVerifierBase             string
	OwnerVerifierPath             string
	OwnerVerifierAuthHeader       string
	OwnerVerifierAuthPrefix       string
	OwnerVerifierAuthPrefixSet    bool
	OwnerVerifierToken            string
	OwnerVerifierTimeout          time.Duration
	OwnerVerifierMockVerified     bool
	OwnerVerifierMockAccountID    string
	OwnerVerifierMockProofVersion string

	MaxBindingsPerRegion int
	BindingLinkCooldown  time.Duration

	// Legacy names retained for deployment compatibility; they point at the
	// ournotes-deck worker.
	HaneokaWorkerURL      string
	HaneokaWorkerToken    string
	DeckMaxConcurrent     int
	DeckQueueSize         int
	DeckMaxPendingPerUser int
	DeckJobTTL            time.Duration
	DeckJobKeep           int

	LogLevel string
}

func isPlaceholderSecret(value string) bool {
	lower := strings.ToLower(strings.TrimSpace(value))
	if lower == "" {
		return false
	}
	for _, marker := range []string{
		"change-me", "changeme", "replace-me", "replace_me", "placeholder",
		"your-secret", "your-api-key", "your-token",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	if strings.HasPrefix(lower, "sm_live_") {
		rest := strings.TrimPrefix(lower, "sm_live_")
		if rest != "" && strings.Trim(rest, "x") == "" {
			return true
		}
	}
	return false
}

func Load() (Config, error) {
	_ = godotenv.Load()
	for _, key := range durationEnvKeys {
		raw := env(key, "")
		if raw == "" {
			continue
		}
		value, err := parseDurationValue(raw)
		if err != nil || value < 0 {
			return Config{}, fmt.Errorf("%s must be a non-negative duration (got %q)", key, raw)
		}
	}
	for _, key := range intEnvKeys {
		raw := env(key, "")
		if raw == "" {
			continue
		}
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || int64(int(value)) != value {
			return Config{}, fmt.Errorf("%s must be an integer (got %q)", key, raw)
		}
	}

	cfg := Config{
		ListenAddr:                    env("LISTEN_ADDR", ":8081"),
		APIKey:                        env("CLOUD_API_KEY", ""),
		AdminKey:                      env("CLOUD_ADMIN_KEY", ""),
		DataDir:                       env("DATA_DIR", "./data"),
		DBPath:                        env("DB_PATH", ""),
		MoenotesAPIBase:               strings.TrimRight(env("MOENOTES_API_BASE", "http://127.0.0.1:8080"), "/"),
		MoenotesAPIKey:                env("MOENOTES_API_KEY", ""),
		OpenPlatformBase:              strings.TrimRight(env("OPEN_PLATFORM_BASE", "https://passport.bdon.moe/api/open/v1"), "/"),
		OpenPlatformAppKey:            env("OPEN_PLATFORM_APP_KEY", ""),
		OpenPlatformClientID:          env("OPEN_PLATFORM_CLIENT_ID", ""),
		OpenPlatformInvite:            strings.TrimRight(env("OPEN_PLATFORM_INVITE", ""), "/"),
		UpstreamMode:                  strings.ToLower(env("UPSTREAM_MODE", "hybrid")),
		UpstreamTimeout:               envDuration("UPSTREAM_TIMEOUT", 12*time.Second),
		UpstreamMaxConcurrency:        envInt("UPSTREAM_MAX_CONCURRENCY", 8),
		CacheTTLProfile:               envDuration("CACHE_TTL_PROFILE", 10*time.Minute),
		CacheTTLEvent:                 envDuration("CACHE_TTL_EVENT", 30*time.Second),
		CacheTTLGacha:                 envDuration("CACHE_TTL_GACHA", time.Hour),
		CacheTTLAnnouncement:          envDuration("CACHE_TTL_ANNOUNCEMENT", 10*time.Minute),
		CacheTTLCard:                  envDuration("CACHE_TTL_CARD", 24*time.Hour),
		ArenaLookupTimeout:            envDuration("ARENA_LOOKUP_TIMEOUT", 10*time.Second),
		RankingBase:                   strings.TrimRight(env("RANKING_BASE", ""), "/"),
		RankingAPIKey:                 env("RANKING_API_KEY", ""),
		RankingAdminKey:               env("RANKING_ADMIN_KEY", ""),
		RankingClientTimeout:          envDuration("RANKING_CLIENT_TIMEOUT", 5*time.Second),
		RankingCacheTTLLine:           envDuration("RANKING_CACHE_TTL_LINE", 10*time.Second),
		RankingCacheTTLHistory:        envDuration("RANKING_CACHE_TTL_HISTORY", 60*time.Second),
		RankingCacheTTLPredict:        envDuration("RANKING_CACHE_TTL_PREDICT", 60*time.Second),
		RankingCacheTTLEvents:         envDuration("RANKING_CACHE_TTL_EVENTS", 300*time.Second),
		SaveEncryptionKey:             env("SAVE_ENCRYPTION_KEY", ""),
		OwnerVerifierMode:             strings.ToLower(env("OWNER_VERIFIER_MODE", "disabled")),
		OwnerVerifierBase:             strings.TrimRight(env("OWNER_VERIFIER_BASE", ""), "/"),
		OwnerVerifierPath:             env("OWNER_VERIFIER_PATH", "/v1/saves/verify-owner"),
		OwnerVerifierAuthHeader:       env("OWNER_VERIFIER_AUTH_HEADER", "Authorization"),
		OwnerVerifierToken:            env("OWNER_VERIFIER_TOKEN", ""),
		OwnerVerifierTimeout:          envDuration("OWNER_VERIFIER_TIMEOUT", 5*time.Second),
		OwnerVerifierMockVerified:     envBool("OWNER_VERIFIER_MOCK_VERIFIED", false),
		OwnerVerifierMockAccountID:    env("OWNER_VERIFIER_MOCK_ACCOUNT_ID", ""),
		OwnerVerifierMockProofVersion: env("OWNER_VERIFIER_MOCK_PROOF_VERSION", "mock-v1"),
		MaxBindingsPerRegion:          envInt("MAX_BINDINGS_PER_REGION", 5),
		BindingLinkCooldown:           envDuration("BINDING_LINK_COOLDOWN", 30*time.Second),
		HaneokaWorkerURL:              strings.TrimRight(env("HANEOKA_WORKER_URL", ""), "/"),
		HaneokaWorkerToken:            env("HANEOKA_WORKER_TOKEN", ""),
		DeckMaxConcurrent:             envInt("DECK_MAX_CONCURRENT", 2),
		DeckQueueSize:                 envInt("DECK_QUEUE_SIZE", 0),
		DeckMaxPendingPerUser:         envInt("DECK_MAX_PENDING_PER_USER", 4),
		DeckJobTTL:                    envDuration("DECK_JOB_TTL", 7*24*time.Hour),
		DeckJobKeep:                   envInt("DECK_JOB_KEEP", 20),
		LogLevel:                      strings.ToLower(env("LOG_LEVEL", "info")),
	}

	if cfg.DBPath == "" {
		cfg.DBPath = filepath.Join(cfg.DataDir, "ournotes.db")
	}
	if raw, set := os.LookupEnv("ARENA_LOOKUP_BASE"); set {
		cfg.ArenaLookupBase = strings.TrimRight(strings.TrimSpace(raw), "/")
	} else {
		cfg.ArenaLookupBase = "https://haneoka.org"
	}
	for _, secret := range []struct {
		name  string
		value string
	}{
		{"CLOUD_API_KEY", cfg.APIKey},
		{"CLOUD_ADMIN_KEY", cfg.AdminKey},
		{"MOENOTES_API_KEY", cfg.MoenotesAPIKey},
		{"OPEN_PLATFORM_APP_KEY", cfg.OpenPlatformAppKey},
		{"OWNER_VERIFIER_TOKEN", cfg.OwnerVerifierToken},
		{"RANKING_API_KEY", cfg.RankingAPIKey},
		{"RANKING_ADMIN_KEY", cfg.RankingAdminKey},
		{"HANEOKA_WORKER_TOKEN", cfg.HaneokaWorkerToken},
	} {
		if secret.value != "" && isPlaceholderSecret(secret.value) {
			return cfg, fmt.Errorf("%s still contains a placeholder value; replace it before starting", secret.name)
		}
	}
	if cfg.ArenaLookupBase != "" {
		if err := validateHTTPBaseURL("ARENA_LOOKUP_BASE", cfg.ArenaLookupBase); err != nil {
			return cfg, fmt.Errorf("ARENA_LOOKUP_BASE must be an http(s) base URL or empty")
		}
	}
	if cfg.APIKey == "" {
		if envBool("ALLOW_DEV_API_KEY", false) {
			cfg.APIKey = "dev-key-change-me"
			slog.Warn("CLOUD_API_KEY is empty; development fallback enabled via ALLOW_DEV_API_KEY")
		} else {
			return cfg, fmt.Errorf("CLOUD_API_KEY is required (set ALLOW_DEV_API_KEY=1 only for local development)")
		}
	}
	if cfg.AdminKey != "" && cfg.APIKey == cfg.AdminKey {
		return cfg, fmt.Errorf("CLOUD_API_KEY and CLOUD_ADMIN_KEY must be different")
	}
	cfg.ListenAddr = strings.TrimSpace(cfg.ListenAddr)
	if cfg.ListenAddr == "" {
		// http.Server treats an empty Addr as ":http" (port 80), not :8081.
		cfg.ListenAddr = ":8081"
	}
	if cfg.UpstreamMaxConcurrency > maxUpstreamMaxConcurrency {
		return cfg, fmt.Errorf("UPSTREAM_MAX_CONCURRENCY must be at most %d (got %d)", maxUpstreamMaxConcurrency, cfg.UpstreamMaxConcurrency)
	}
	if cfg.UpstreamMaxConcurrency < 0 {
		return cfg, fmt.Errorf("UPSTREAM_MAX_CONCURRENCY must not be negative (got %d)", cfg.UpstreamMaxConcurrency)
	}
	if cfg.UpstreamMaxConcurrency < 1 {
		cfg.UpstreamMaxConcurrency = 1
	}
	if cfg.DeckMaxConcurrent > maxDeckMaxConcurrent {
		return cfg, fmt.Errorf("DECK_MAX_CONCURRENT must be at most %d (got %d)", maxDeckMaxConcurrent, cfg.DeckMaxConcurrent)
	}
	if cfg.DeckMaxConcurrent < 0 {
		return cfg, fmt.Errorf("DECK_MAX_CONCURRENT must not be negative (got %d)", cfg.DeckMaxConcurrent)
	}
	if cfg.DeckQueueSize > maxDeckQueueSize {
		return cfg, fmt.Errorf("DECK_QUEUE_SIZE must be at most %d (got %d)", maxDeckQueueSize, cfg.DeckQueueSize)
	}
	if cfg.DeckQueueSize < 0 {
		return cfg, fmt.Errorf("DECK_QUEUE_SIZE must not be negative (got %d)", cfg.DeckQueueSize)
	}
	if cfg.DeckMaxPendingPerUser > maxDeckMaxPendingPerUser {
		return cfg, fmt.Errorf("DECK_MAX_PENDING_PER_USER must be at most %d (got %d)", maxDeckMaxPendingPerUser, cfg.DeckMaxPendingPerUser)
	}
	if cfg.DeckMaxPendingPerUser < 0 {
		return cfg, fmt.Errorf("DECK_MAX_PENDING_PER_USER must not be negative (got %d)", cfg.DeckMaxPendingPerUser)
	}
	if cfg.DeckJobKeep < 0 {
		return cfg, fmt.Errorf("DECK_JOB_KEEP must not be negative (got %d)", cfg.DeckJobKeep)
	}
	if cfg.DeckJobKeep > maxDeckJobKeep {
		return cfg, fmt.Errorf("DECK_JOB_KEEP must be at most %d (got %d)", maxDeckJobKeep, cfg.DeckJobKeep)
	}
	if cfg.MaxBindingsPerRegion > maxBindingsPerRegion {
		return cfg, fmt.Errorf("MAX_BINDINGS_PER_REGION must be at most %d (got %d)", maxBindingsPerRegion, cfg.MaxBindingsPerRegion)
	}
	if cfg.MaxBindingsPerRegion < 0 {
		return cfg, fmt.Errorf("MAX_BINDINGS_PER_REGION must not be negative (got %d)", cfg.MaxBindingsPerRegion)
	}
	// Rate limits are resolved strictly: a typo must fail startup instead of
	// silently leaving the limiter disabled.
	sharedRPS, err := overrideRPS("UPSTREAM_RPS", 0)
	if err != nil {
		return cfg, err
	}
	cfg.UpstreamRPS = sharedRPS
	// An unset per-upstream override inherits UPSTREAM_RPS; an explicit 0 turns
	// that upstream's limiter off.
	gatewayRPS, err := overrideRPS("GATEWAY_RPS", sharedRPS)
	if err != nil {
		return cfg, err
	}
	openRPS, err := overrideRPS("OPEN_PLATFORM_RPS", sharedRPS)
	if err != nil {
		return cfg, err
	}
	cfg.GatewayRPS = gatewayRPS
	cfg.OpenPlatformRPS = openRPS
	switch cfg.UpstreamMode {
	case "gateway", "openplatform", "hybrid":
	default:
		return cfg, fmt.Errorf("UPSTREAM_MODE must be gateway, openplatform or hybrid (got %q)", cfg.UpstreamMode)
	}
	if cfg.UpstreamMode != "openplatform" && cfg.MoenotesAPIKey == "" {
		return cfg, fmt.Errorf("MOENOTES_API_KEY is required for UPSTREAM_MODE=%s", cfg.UpstreamMode)
	}
	if cfg.UpstreamMode != "gateway" && cfg.OpenPlatformAppKey == "" {
		return cfg, fmt.Errorf("OPEN_PLATFORM_APP_KEY is required for UPSTREAM_MODE=%s", cfg.UpstreamMode)
	}
	// Validate every non-empty base URL regardless of the selected mode: a
	// malformed inactive value is still a configuration typo, while modes that
	// consume a base require it to be non-empty.
	if cfg.MoenotesAPIBase != "" {
		if err := validateHTTPBaseURL("MOENOTES_API_BASE", cfg.MoenotesAPIBase); err != nil {
			return cfg, err
		}
	} else if cfg.UpstreamMode != "openplatform" {
		return cfg, fmt.Errorf("MOENOTES_API_BASE must not be empty for UPSTREAM_MODE=%s", cfg.UpstreamMode)
	}
	if cfg.OpenPlatformBase != "" {
		if err := validateHTTPBaseURL("OPEN_PLATFORM_BASE", cfg.OpenPlatformBase); err != nil {
			return cfg, err
		}
	} else if cfg.UpstreamMode != "gateway" {
		return cfg, fmt.Errorf("OPEN_PLATFORM_BASE must not be empty for UPSTREAM_MODE=%s", cfg.UpstreamMode)
	}
	if cfg.RankingBase != "" {
		if err := validateHTTPBaseURL("RANKING_BASE", cfg.RankingBase); err != nil {
			return cfg, err
		}
		if cfg.RankingAPIKey == "" {
			return cfg, fmt.Errorf("RANKING_API_KEY is required when RANKING_BASE is set")
		}
	}
	if cfg.OwnerVerifierBase != "" {
		if err := validateHTTPBaseURL("OWNER_VERIFIER_BASE", cfg.OwnerVerifierBase); err != nil {
			return cfg, err
		}
	}
	if cfg.HaneokaWorkerURL != "" {
		if err := validateHTTPBaseURL("HANEOKA_WORKER_URL", cfg.HaneokaWorkerURL); err != nil {
			return cfg, err
		}
	}
	if v, ok := os.LookupEnv("OWNER_VERIFIER_AUTH_PREFIX"); ok {
		cfg.OwnerVerifierAuthPrefix = v
		cfg.OwnerVerifierAuthPrefixSet = true
	}
	if cfg.OwnerVerifierMode == "" {
		cfg.OwnerVerifierMode = "disabled"
	}
	// Older deployment templates sent players to the developer console.
	if cfg.OpenPlatformInvite == "" || cfg.OpenPlatformInvite == "https://bdon.moe/open-platform" {
		cfg.OpenPlatformInvite = "https://bdon.moe/account"
	}
	switch cfg.OwnerVerifierMode {
	case "disabled", "http", "mock":
	case "starmoe":
		if cfg.OpenPlatformClientID == "" {
			return cfg, fmt.Errorf("OPEN_PLATFORM_CLIENT_ID is required for OWNER_VERIFIER_MODE=starmoe")
		}
		if cfg.OpenPlatformAppKey == "" || cfg.OpenPlatformBase == "" {
			return cfg, fmt.Errorf("OPEN_PLATFORM_APP_KEY and OPEN_PLATFORM_BASE are required for OWNER_VERIFIER_MODE=starmoe")
		}
		u, err := url.Parse(cfg.OpenPlatformInvite)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.ContainsAny(cfg.OpenPlatformInvite, "?#") {
			return cfg, fmt.Errorf("OPEN_PLATFORM_INVITE must be an HTTPS account page without credentials, query or fragment")
		}
	default:
		return cfg, fmt.Errorf("OWNER_VERIFIER_MODE must be disabled, starmoe, http or mock")
	}
	if cfg.OwnerVerifierMode == "http" {
		if cfg.OwnerVerifierBase == "" {
			return cfg, fmt.Errorf("OWNER_VERIFIER_BASE is required for OWNER_VERIFIER_MODE=http")
		}
		if strings.TrimSpace(cfg.OpenPlatformClientID) == "" {
			return cfg, fmt.Errorf("OPEN_PLATFORM_CLIENT_ID is required for OWNER_VERIFIER_MODE=http (used as verifier appId)")
		}
		if strings.TrimSpace(cfg.OwnerVerifierToken) == "" && strings.TrimSpace(cfg.OpenPlatformAppKey) == "" {
			return cfg, fmt.Errorf("OWNER_VERIFIER_TOKEN (or OPEN_PLATFORM_APP_KEY) is required for OWNER_VERIFIER_MODE=http")
		}
	}
	if cfg.MaxBindingsPerRegion < 1 {
		cfg.MaxBindingsPerRegion = 5
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return cfg, fmt.Errorf("create DATA_DIR: %w", err)
	}
	return cfg, nil
}

func (c Config) LogLevelValue() slog.Level {
	switch c.LogLevel {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func validateHTTPBaseURL(name, raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fmt.Errorf("%s must not be empty for the configured UPSTREAM_MODE", name)
	}
	parsed, err := url.Parse(raw)
	if err != nil ||
		(parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.Hostname() == "" ||
		parsed.User != nil ||
		parsed.Opaque != "" ||
		parsed.RawQuery != "" ||
		parsed.ForceQuery ||
		parsed.Fragment != "" ||
		strings.ContainsAny(raw, "?#") {
		return fmt.Errorf("%s must be a valid http(s) base URL with a host and without credentials, query or fragment", name)
	}
	return nil
}

func env(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok {
		return strings.TrimSpace(v)
	}
	return fallback
}

func envInt(key string, fallback int) int {
	raw := env(key, "")
	if raw == "" {
		return fallback
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return v
}

// overrideRPS resolves an optional rate limit. An unset or blank variable
// inherits fallback; an explicit value (including 0, which disables the
// limiter) must be a valid non-negative number.
func overrideRPS(key string, fallback float64) (float64, error) {
	raw, ok := os.LookupEnv(key)
	if !ok {
		return fallback, nil
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback, nil
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("%s must be a finite number (got %q)", key, raw)
	}
	if v < 0 {
		return 0, fmt.Errorf("%s must not be negative (got %v)", key, v)
	}
	return v, nil
}

var durationEnvKeys = []string{
	"UPSTREAM_TIMEOUT",
	"CACHE_TTL_PROFILE", "CACHE_TTL_EVENT", "CACHE_TTL_GACHA", "CACHE_TTL_ANNOUNCEMENT", "CACHE_TTL_CARD",
	"ARENA_LOOKUP_TIMEOUT",
	"RANKING_CLIENT_TIMEOUT", "RANKING_CACHE_TTL_LINE", "RANKING_CACHE_TTL_HISTORY",
	"RANKING_CACHE_TTL_PREDICT", "RANKING_CACHE_TTL_EVENTS",
	"OWNER_VERIFIER_TIMEOUT", "BINDING_LINK_COOLDOWN", "DECK_JOB_TTL",
}

// Upper bounds keep a typo or malicious env value from allocating an
// enormous worker pool, queue channel or per-binding retention cap at startup.
const (
	maxUpstreamMaxConcurrency = 1024
	maxDeckMaxConcurrent      = 1024
	maxDeckQueueSize          = 100000
	maxDeckMaxPendingPerUser  = 10000
	maxDeckJobKeep            = 10000
	maxBindingsPerRegion      = 1000
)

var intEnvKeys = []string{
	"UPSTREAM_MAX_CONCURRENCY", "MAX_BINDINGS_PER_REGION",
	"DECK_MAX_CONCURRENT", "DECK_QUEUE_SIZE", "DECK_MAX_PENDING_PER_USER", "DECK_JOB_KEEP",
}

func parseDurationValue(raw string) (time.Duration, error) {
	if seconds, err := strconv.ParseInt(raw, 10, 64); err == nil {
		if seconds > math.MaxInt64/int64(time.Second) || seconds < math.MinInt64/int64(time.Second) {
			return 0, fmt.Errorf("duration overflows")
		}
		return time.Duration(seconds) * time.Second, nil
	}
	return time.ParseDuration(raw)
}

func envDuration(key string, fallback time.Duration) time.Duration {
	raw := env(key, "")
	if raw == "" {
		return fallback
	}
	value, err := parseDurationValue(raw)
	if err != nil || value < 0 {
		return fallback
	}
	return value
}

func envBool(key string, fallback bool) bool {
	raw := strings.ToLower(env(key, ""))
	if raw == "" {
		return fallback
	}
	switch raw {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}

// secretConfigFields lists Config fields that must never appear in formatted
// logs, panics or error dumps via fmt (%v, %+v, %s, %q, %#v) or slog.
var secretConfigFields = map[string]bool{
	"APIKey":             true,
	"AdminKey":           true,
	"MoenotesAPIKey":     true,
	"OpenPlatformAppKey": true,
	"SaveEncryptionKey":  true,
	"OwnerVerifierToken": true,
	"HaneokaWorkerToken": true,
	"RankingAPIKey":      true,
	"RankingAdminKey":    true,
}

// String returns a non-sensitive summary so Config cannot leak credentials when
// formatted with %v, %+v or slog.
func (c Config) String() string {
	return redactedConfigString(reflect.ValueOf(c), secretConfigFields)
}

// GoString redacts credentials for %#v as well.
func (c Config) GoString() string { return c.String() }

func redactedConfigString(v reflect.Value, secrets map[string]bool) string {
	t := v.Type()
	var b strings.Builder
	b.WriteString("Config{")
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(f.Name)
		b.WriteByte(':')
		fv := v.Field(i)
		if secrets[f.Name] {
			s := fv.String()
			if s == "" {
				b.WriteString("<empty>")
			} else {
				b.WriteString("<redacted:set>")
			}
			continue
		}
		switch fv.Kind() {
		case reflect.String:
			fmt.Fprintf(&b, "%q", fv.String())
		case reflect.Bool:
			fmt.Fprintf(&b, "%t", fv.Bool())
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			if fv.Type() == reflect.TypeOf(time.Duration(0)) {
				b.WriteString(time.Duration(fv.Int()).String())
			} else {
				fmt.Fprintf(&b, "%d", fv.Int())
			}
		case reflect.Float64:
			fmt.Fprintf(&b, "%g", fv.Float())
		default:
			fmt.Fprintf(&b, "%v", fv.Interface())
		}
	}
	b.WriteByte('}')
	return b.String()
}
