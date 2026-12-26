package ranking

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

	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

// Bounds prevent pathological worker pools or retry loops (and int overflow
// in MaxRetries+1) from env values.
const (
	maxRankingSampleWorkers = 256
	maxRankingRetryMax      = 100
)

// Config is the moenotes-ranking process configuration. Every field comes from
// an environment variable; values are never written to logs.
type Config struct {
	ListenAddr  string
	MetricsAddr string
	DataDir     string
	DBPath      string

	APIKey   string
	AdminKey string

	UpstreamMode     string
	GatewayBase      string
	GatewayKey       string
	OpenPlatformBase string
	OpenPlatformKey  string

	MaxRPS        float64
	SampleWorkers int
	Timeout       time.Duration
	RetryMax      int

	SampleInterval time.Duration
	FastInterval   time.Duration
	FinalInterval  time.Duration
	MinInterval    time.Duration
	MaxInterval    time.Duration
	Heartbeat      time.Duration

	Tiers []int

	RetentionRaw     time.Duration
	RetentionPollLog time.Duration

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

// LoadConfig reads RANKING_* environment variables. Invalid numbers fail
// startup instead of silently degrading the sampler to an unsafe default.
func LoadConfig() (Config, error) {
	dataDir := envString("RANKING_DATA_DIR", "./data")
	cfg := Config{
		ListenAddr:       envString("RANKING_LISTEN_ADDR", "127.0.0.1:8083"),
		MetricsAddr:      envString("RANKING_METRICS_ADDR", ""),
		DataDir:          dataDir,
		DBPath:           envString("RANKING_DB_PATH", filepath.Join(dataDir, "ranking.db")),
		APIKey:           strings.TrimSpace(os.Getenv("RANKING_API_KEY")),
		AdminKey:         strings.TrimSpace(os.Getenv("RANKING_ADMIN_KEY")),
		UpstreamMode:     strings.ToLower(envString("RANKING_UPSTREAM_MODE", "gateway")),
		GatewayBase:      strings.TrimRight(envString("RANKING_GATEWAY_BASE", "http://127.0.0.1:8080"), "/"),
		GatewayKey:       strings.TrimSpace(os.Getenv("RANKING_GATEWAY_KEY")),
		OpenPlatformBase: strings.TrimRight(envString("RANKING_OPEN_PLATFORM_BASE", "https://passport.bdon.moe/api/open/v1"), "/"),
		OpenPlatformKey:  strings.TrimSpace(os.Getenv("RANKING_OPEN_PLATFORM_KEY")),
		LogLevel:         envString("RANKING_LOG_LEVEL", "info"),
	}

	for _, secret := range []struct {
		name  string
		value string
	}{
		{"RANKING_API_KEY", cfg.APIKey},
		{"RANKING_ADMIN_KEY", cfg.AdminKey},
		{"RANKING_GATEWAY_KEY", cfg.GatewayKey},
		{"RANKING_OPEN_PLATFORM_KEY", cfg.OpenPlatformKey},
	} {
		if secret.value != "" && isPlaceholderSecret(secret.value) {
			return Config{}, fmt.Errorf("%s still contains a placeholder value; replace it before starting", secret.name)
		}
	}
	if cfg.APIKey == "" {
		return Config{}, fmt.Errorf("RANKING_API_KEY is required")
	}
	if cfg.AdminKey != "" && cfg.APIKey == cfg.AdminKey {
		return Config{}, fmt.Errorf("RANKING_API_KEY and RANKING_ADMIN_KEY must be different")
	}
	switch cfg.UpstreamMode {
	case "gateway", "openplatform", "hybrid":
	default:
		return Config{}, fmt.Errorf("RANKING_UPSTREAM_MODE must be gateway, openplatform or hybrid")
	}
	if err := validateRankingBaseURL("RANKING_GATEWAY_BASE", cfg.GatewayBase); err != nil {
		return Config{}, err
	}
	if err := validateRankingBaseURL("RANKING_OPEN_PLATFORM_BASE", cfg.OpenPlatformBase); err != nil {
		return Config{}, err
	}

	var err error
	if cfg.MaxRPS, err = envFloat("RANKING_MAX_RPS", 0.25); err != nil {
		return Config{}, err
	}
	if cfg.MaxRPS <= 0 {
		return Config{}, fmt.Errorf("RANKING_MAX_RPS must be greater than 0")
	}
	if cfg.SampleWorkers, err = envInt("RANKING_SAMPLE_WORKERS", 2); err != nil {
		return Config{}, err
	}
	if cfg.SampleWorkers < 1 || cfg.SampleWorkers > maxRankingSampleWorkers {
		return Config{}, fmt.Errorf("RANKING_SAMPLE_WORKERS must be between 1 and %d", maxRankingSampleWorkers)
	}
	if cfg.Timeout, err = envDuration("RANKING_TIMEOUT", 10*time.Second); err != nil {
		return Config{}, err
	}
	if cfg.RetryMax, err = envInt("RANKING_RETRY_MAX", 3); err != nil {
		return Config{}, err
	}
	if cfg.RetryMax < 0 || cfg.RetryMax > maxRankingRetryMax {
		return Config{}, fmt.Errorf("RANKING_RETRY_MAX must be between 0 and %d", maxRankingRetryMax)
	}
	defaultSample := 60 * time.Second
	defaultFast := 30 * time.Second
	defaultFinal := 15 * time.Second
	defaultMax := 300 * time.Second
	if cfg.UpstreamMode == "openplatform" {
		// Keep Open Platform daily quota comfortable by default (480 req/day/region).
		defaultSample = 180 * time.Second
		defaultFast = 90 * time.Second
		defaultFinal = 60 * time.Second
		defaultMax = 600 * time.Second
	}
	if cfg.SampleInterval, err = envDuration("RANKING_SAMPLE_INTERVAL", defaultSample); err != nil {
		return Config{}, err
	}
	if cfg.FastInterval, err = envDuration("RANKING_SAMPLE_FAST_INTERVAL", defaultFast); err != nil {
		return Config{}, err
	}
	if cfg.FinalInterval, err = envDuration("RANKING_SAMPLE_FINAL_INTERVAL", defaultFinal); err != nil {
		return Config{}, err
	}
	if cfg.MinInterval, err = envDuration("RANKING_MIN_INTERVAL", 10*time.Second); err != nil {
		return Config{}, err
	}
	if cfg.MaxInterval, err = envDuration("RANKING_MAX_INTERVAL", defaultMax); err != nil {
		return Config{}, err
	}
	if cfg.Heartbeat, err = envDuration("RANKING_HEARTBEAT", 30*time.Minute); err != nil {
		return Config{}, err
	}
	if cfg.RetentionRaw, err = envDuration("RANKING_RETENTION_RAW", 1440*time.Hour); err != nil {
		return Config{}, err
	}
	if cfg.RetentionPollLog, err = envDuration("RANKING_RETENTION_POLL_LOG", 1440*time.Hour); err != nil {
		return Config{}, err
	}

	cfg.Tiers = CopyRanks(DefaultTiers)
	if raw := strings.TrimSpace(os.Getenv("RANKING_TIERS")); raw != "" {
		tiers, err := ParseRanks(raw, MaxRanks)
		if err != nil {
			return Config{}, fmt.Errorf("RANKING_TIERS must contain up to %d positive ranks separated by commas", MaxRanks)
		}
		cfg.Tiers = tiers
	}
	if cfg.MinInterval > cfg.MaxInterval {
		return Config{}, fmt.Errorf("RANKING_MIN_INTERVAL must not exceed RANKING_MAX_INTERVAL")
	}
	for _, interval := range []time.Duration{cfg.SampleInterval, cfg.FastInterval, cfg.FinalInterval} {
		if interval < cfg.MinInterval || interval > cfg.MaxInterval {
			return Config{}, fmt.Errorf("sampling intervals must be within RANKING_MIN_INTERVAL..RANKING_MAX_INTERVAL")
		}
	}
	return cfg, nil
}

// NewSamplerProvider builds the ranking sampler's upstream provider according
// to cfg.UpstreamMode ("gateway", "openplatform", or "hybrid"). It returns
// (nil, reason, false) when the selected mode has no usable credentials so
// the process can still serve already-imported history read-only.
func NewSamplerProvider(cfg Config) (RankingProvider, string, bool) {
	timeout := upstream.CeilTimeoutSeconds(cfg.Timeout)
	if timeout < 1 {
		timeout = 1
	}
	gateway := upstream.NewGateway(cfg.GatewayBase, cfg.GatewayKey, timeout, cfg.SampleWorkers, 0)
	open := upstream.NewOpenPlatform(cfg.OpenPlatformBase, cfg.OpenPlatformKey, timeout, cfg.SampleWorkers, 0)

	switch cfg.UpstreamMode {
	case "openplatform":
		if !open.Configured() {
			return nil, "RANKING_OPEN_PLATFORM_KEY is empty", false
		}
		return upstream.NewRouter("openplatform", gateway, open), "openplatform", true
	case "hybrid":
		if !gateway.Configured() && !open.Configured() {
			return nil, "both RANKING_GATEWAY_KEY and RANKING_OPEN_PLATFORM_KEY are empty", false
		}
		return upstream.NewRouter("hybrid", gateway, open), "hybrid", true
	default:
		if !gateway.Configured() {
			return nil, "RANKING_GATEWAY_KEY is empty", false
		}
		return upstream.NewRouter("gateway", gateway, open), "gateway", true
	}
}

// SamplerConfig projects the process config onto the sampler.
func (c Config) SamplerConfig() SamplerConfig {
	return SamplerConfig{
		Tiers:           CopyRanks(c.Tiers),
		DefaultInterval: c.SampleInterval,
		FastInterval:    c.FastInterval,
		FinalInterval:   c.FinalInterval,
		MinInterval:     c.MinInterval,
		MaxInterval:     c.MaxInterval,
		Heartbeat:       c.Heartbeat,
		MaxRetries:      c.RetryMax,
		RetryBase:       5 * time.Second,
		MaxRPS:          c.MaxRPS,
		Workers:         c.SampleWorkers,
		JitterRatio:     0.1,
		EnableMetrics:   c.MetricsAddr != "",
	}
}

// LogLevelValue maps RANKING_LOG_LEVEL to slog.Level.
func (c Config) LogLevelValue() slog.Level {
	switch strings.ToLower(strings.TrimSpace(c.LogLevel)) {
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

func validateRankingBaseURL(name, raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fmt.Errorf("%s must not be empty", name)
	}
	// envString defaults empty values, so a malformed value always comes from
	// an explicit environment setting and should fail startup.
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

func envString(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func envInt(key string, fallback int) (int, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer", key)
	}
	return value, nil
}

func envFloat(key string, fallback float64) (float64, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, fmt.Errorf("%s must be a finite number", key)
	}
	return value, nil
}

func envDuration(key string, fallback time.Duration) (time.Duration, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback, nil
	}
	value, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("%s must be a duration such as 60s or 10m", key)
	}
	if value <= 0 {
		return 0, fmt.Errorf("%s must be greater than 0", key)
	}
	return value, nil
}

var secretRankingConfigFields = map[string]bool{
	"APIKey":          true,
	"AdminKey":        true,
	"GatewayKey":      true,
	"OpenPlatformKey": true,
}

// String returns a non-sensitive summary so Config credentials are never
// exposed through fmt (%v, %+v, %s, %q) or slog.
func (c Config) String() string {
	t := reflect.TypeOf(c)
	v := reflect.ValueOf(c)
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
		if secretRankingConfigFields[f.Name] {
			if fv.String() == "" {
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

// GoString redacts credentials for %#v as well.
func (c Config) GoString() string { return c.String() }
