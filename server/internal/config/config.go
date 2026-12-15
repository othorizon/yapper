package config

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds all runtime settings for the Blurt Cloud Team server.
type Config struct {
	Port          int
	PublicBaseURL string
	DatabaseURL   string

	// Security keys
	JWTSigningKey string
	EncryptionKey string // 32-byte key (or任意 passphrase hashed to 32 bytes) for AES-256-GCM

	// OIDC (EAT Portal / Casdoor)
	OIDCIssuerURL      string
	OIDCClientID       string
	OIDCClientSecret   string
	OIDCScopes         []string
	InitialAdminEmails map[string]struct{}
	InitialAdminSubs   map[string]struct{}
	DevLocalAuth       bool

	// Session TTLs
	AccessTokenTTL  time.Duration
	RefreshTokenTTL time.Duration
	DesktopCodeTTL  time.Duration
	HandoffTokenTTL time.Duration

	// Default per-user quotas (DashScope native usage units)
	DefaultTokenLimit      int64
	DefaultASRSecondsLimit int64

	// Bailian (DashScope) provider defaults
	DashScopeBaseURL          string
	DashScopeAPIKey           string
	DefaultASRModel           string
	DefaultTextModel          string
	DefaultStructureHighModel string
	DefaultVisionModel        string
	DefaultEmbeddingModel     string

	// Alibaba Cloud OSS (server-exclusive credentials for presigning & voice asset archival)
	OSSRegion          string
	OSSEndpoint        string
	OSSBucket          string
	OSSAccessKeyID     string
	OSSAccessKeySecret string
	OSSPresignTTL      time.Duration
	OSSPrefix          string
	// OSSReleasesPrefix holds desktop app releases (docs/design/updates.md).
	OSSReleasesPrefix string

	// Hindsight memory sidecar, daily reports & background workers
	HindsightBaseURL        string
	HindsightInternalToken  string
	TeamTimezone            string
	DailyReportFinalizeHour int
	MemoryWindowIdle        time.Duration
	MemoryWindowMaxSpan     time.Duration
	MemoryWorkerEnabled     bool

	// Worker tuning
	AssetWorkers    int
	OrganizeWorkers int
}

// Load reads configuration from environment variables with sensible defaults.
func Load() (*Config, error) {
	cfg := &Config{
		Port:                      envInt("PORT", 8080),
		PublicBaseURL:             strings.TrimRight(envStr("PUBLIC_BASE_URL", "http://localhost:8080"), "/"),
		DatabaseURL:               envStr("DATABASE_URL", "postgres://blurt:blurt_dev_password@127.0.0.1:54329/blurt_team?sslmode=disable"),
		JWTSigningKey:             envStr("JWT_SIGNING_KEY", "dev-insecure-jwt-signing-key-change-me"),
		EncryptionKey:             envStr("ENCRYPTION_KEY", "dev-insecure-encryption-key-change-me"),
		OIDCIssuerURL:             strings.TrimRight(envStr("OIDC_ISSUER_URL", ""), "/"),
		OIDCClientID:              envStr("OIDC_CLIENT_ID", ""),
		OIDCClientSecret:          envStr("OIDC_CLIENT_SECRET", ""),
		OIDCScopes:                splitCSV(envStr("OIDC_SCOPES", "openid,profile,email")),
		InitialAdminEmails:        toLowerSet(splitCSV(envStr("INITIAL_ADMIN_EMAILS", ""))),
		InitialAdminSubs:          toSet(splitCSV(envStr("INITIAL_ADMIN_SUBS", ""))),
		DevLocalAuth:              envBool("DEV_LOCAL_AUTH_ENABLED", false),
		AccessTokenTTL:            time.Duration(envInt("ACCESS_TOKEN_TTL_MINUTES", 15)) * time.Minute,
		RefreshTokenTTL:           time.Duration(envInt("REFRESH_TOKEN_TTL_DAYS", 30)) * 24 * time.Hour,
		DesktopCodeTTL:            60 * time.Second,
		HandoffTokenTTL:           time.Duration(envInt("HANDOFF_TOKEN_TTL_HOURS", 24)) * time.Hour,
		DefaultTokenLimit:         envInt64("DEFAULT_TOKEN_LIMIT", 50_000_000),
		DefaultASRSecondsLimit:    envInt64("DEFAULT_ASR_SECONDS_LIMIT", 360_000),
		DashScopeBaseURL:          strings.TrimRight(envStr("DASHSCOPE_BASE_URL", "https://dashscope.aliyuncs.com/compatible-mode/v1"), "/"),
		DashScopeAPIKey:           envStr("DASHSCOPE_API_KEY", ""),
		DefaultASRModel:           envStr("DEFAULT_ASR_MODEL", "qwen3-asr-flash"),
		DefaultTextModel:          envStr("DEFAULT_TEXT_MODEL", "deepseek-v4.1-flash"),
		DefaultStructureHighModel: envStr("DEFAULT_STRUCTURE_HIGH_MODEL", "qwen3.8-max"),
		DefaultVisionModel:        envStr("DEFAULT_VISION_MODEL", "qwen3.6-flash"),
		DefaultEmbeddingModel:     envStr("DEFAULT_EMBEDDING_MODEL", "text-embedding-v3"),
		OSSRegion:                 envStr("OSS_REGION", "cn-hangzhou"),
		OSSEndpoint:               strings.TrimRight(envStr("OSS_ENDPOINT", "https://oss-cn-hangzhou.aliyuncs.com"), "/"),
		OSSBucket:                 envStr("OSS_BUCKET", ""),
		OSSAccessKeyID:            envStr("OSS_ACCESS_KEY_ID", ""),
		OSSAccessKeySecret:        envStr("OSS_ACCESS_KEY_SECRET", ""),
		OSSPresignTTL:             time.Duration(envInt("OSS_PRESIGN_TTL_SECONDS", 600)) * time.Second,
		OSSPrefix:                 strings.Trim(envStr("OSS_PREFIX", ""), "/"),
		HindsightBaseURL:          strings.TrimRight(envStr("HINDSIGHT_BASE_URL", ""), "/"),
		HindsightInternalToken:    envStr("HINDSIGHT_INTERNAL_TOKEN", ""),
		TeamTimezone:              envStr("TEAM_TIMEZONE", "Asia/Shanghai"),
		DailyReportFinalizeHour:   envInt("DAILY_REPORT_FINALIZE_HOUR", 2),
		MemoryWindowIdle:          time.Duration(envInt("MEMORY_WINDOW_IDLE_MINUTES", 10)) * time.Minute,
		MemoryWindowMaxSpan:       time.Duration(envInt("MEMORY_WINDOW_MAX_SPAN_MINUTES", 15)) * time.Minute,
		MemoryWorkerEnabled:       envBool("MEMORY_WORKER_ENABLED", true),
		AssetWorkers:              envInt("ASSET_WORKERS", 4),
		OrganizeWorkers:           envInt("ORGANIZE_WORKERS", 2),
	}

	cfg.OSSReleasesPrefix = ReleasesPrefix(envStr("OSS_RELEASES_PREFIX", ""), cfg.OSSPrefix)

	if cfg.HindsightInternalToken == "" {
		mac := hmac.New(sha256.New, []byte(cfg.EncryptionKey))
		mac.Write([]byte("yapper-hindsight-internal-llm-v1"))
		cfg.HindsightInternalToken = "blt_int_" + hex.EncodeToString(mac.Sum(nil))[:32]
	}
	if cfg.DailyReportFinalizeHour < 0 || cfg.DailyReportFinalizeHour > 23 {
		cfg.DailyReportFinalizeHour = 2
	}
	if cfg.MemoryWindowIdle < time.Second {
		cfg.MemoryWindowIdle = 10 * time.Minute
	}
	if cfg.MemoryWindowMaxSpan < cfg.MemoryWindowIdle {
		cfg.MemoryWindowMaxSpan = 15 * time.Minute
	}

	if cfg.Port <= 0 || cfg.Port > 65535 {
		return nil, fmt.Errorf("invalid PORT: %d", cfg.Port)
	}
	if cfg.OSSPresignTTL < 60*time.Second {
		cfg.OSSPresignTTL = 60 * time.Second
	}
	if cfg.HandoffTokenTTL < time.Minute {
		cfg.HandoffTokenTTL = 24 * time.Hour
	}
	if cfg.HandoffTokenTTL > 7*24*time.Hour {
		cfg.HandoffTokenTTL = 7 * 24 * time.Hour
	}
	return cfg, nil
}

// ReleasesPrefix returns the OSS prefix for desktop app releases: the explicit
// value when set, else "<ossPrefix>/releases" (or "releases"). Slashes are trimmed.
func ReleasesPrefix(explicit, ossPrefix string) string {
	if p := strings.Trim(strings.TrimSpace(explicit), "/"); p != "" {
		return p
	}
	if p := strings.Trim(strings.TrimSpace(ossPrefix), "/"); p != "" {
		return p + "/releases"
	}
	return "releases"
}

// IsInitialAdmin checks whether an email or OIDC subject is configured as an initial admin.
func (c *Config) IsInitialAdmin(email, sub string) bool {
	if email != "" {
		if _, ok := c.InitialAdminEmails[strings.ToLower(strings.TrimSpace(email))]; ok {
			return true
		}
	}
	if sub != "" {
		if _, ok := c.InitialAdminSubs[strings.TrimSpace(sub)]; ok {
			return true
		}
	}
	return false
}

// OSSConfigured reports whether OSS credentials and bucket are present.
func (c *Config) OSSConfigured() bool {
	return c.OSSBucket != "" && c.OSSEndpoint != "" && c.OSSAccessKeyID != "" && c.OSSAccessKeySecret != ""
}

// OIDCConfigured reports whether an upstream OIDC provider is configured.
func (c *Config) OIDCConfigured() bool {
	return c.OIDCIssuerURL != "" && c.OIDCClientID != ""
}

func envStr(key, def string) string {
	if v, ok := os.LookupEnv(key); ok {
		return strings.TrimSpace(v)
	}
	return def
}

func envInt(key string, def int) int {
	v := envStr(key, "")
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

func envInt64(key string, def int64) int64 {
	v := envStr(key, "")
	if v == "" {
		return def
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return def
	}
	return n
}

func envBool(key string, def bool) bool {
	v := strings.ToLower(envStr(key, ""))
	if v == "" {
		return def
	}
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

func splitCSV(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func toSet(items []string) map[string]struct{} {
	m := make(map[string]struct{}, len(items))
	for _, s := range items {
		m[s] = struct{}{}
	}
	return m
}

func toLowerSet(items []string) map[string]struct{} {
	m := make(map[string]struct{}, len(items))
	for _, s := range items {
		m[strings.ToLower(s)] = struct{}{}
	}
	return m
}
