package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config 严格遵循 12-Factor 原则：所有运行期配置通过环境变量注入，并在启动时 Fail-Fast 校验。
// 默认端口严格对齐 docs/design/03-infra-and-docker-design.md：FlashFlow V1 固定监听 :8081。
type Config struct {
	AppEnv         string
	HTTPAddr       string
	DatabaseURL    string
	RedisAddr      string
	RedisPassword  string
	RedisDB        int
	JWTSecret      string
	AccessTTL      time.Duration
	RefreshTTL     time.Duration
	DBMaxConns     int32
	DBMinConns     int32
	DBAcquireLimit time.Duration
	ProductCacheTT time.Duration
	NullCacheTTL   time.Duration
	AllowLabModes  bool
	CORSOrigins    []string
	// SimulatedTxWork 用于压测诊断实验：模拟在数据库事务内误放耗时逻辑（如风控/发通知/慢SQL），
	// 默认 0ms；通过环境变量 SIMULATED_TX_WORK_MS 或实验参数开启，可极速复现连接池耗尽故障。
	SimulatedTxWork time.Duration
}

// LoadFromEnv 从环境变量加载配置，提供开箱即用的本地开发默认值。
func LoadFromEnv() (Config, error) {
	cfg := Config{
		AppEnv:          envOrDefault("APP_ENV", "development"),
		HTTPAddr:        envOrDefault("HTTP_ADDR", ":8081"),
		DatabaseURL:     envOrDefault("DATABASE_URL", "postgres://postgres:postgres@localhost:5432/flashflow?sslmode=disable"),
		RedisAddr:       envOrDefault("REDIS_ADDR", "localhost:6379"),
		RedisPassword:   os.Getenv("REDIS_PASSWORD"),
		RedisDB:         envInt("REDIS_DB", 0),
		JWTSecret:       envOrDefault("JWT_SECRET", "flashflow-v1-local-dev-secret-change-me-32bytes!"),
		AccessTTL:       envDuration("JWT_ACCESS_TTL", 15*time.Minute),
		RefreshTTL:      envDuration("JWT_REFRESH_TTL", 7*24*time.Hour),
		DBMaxConns:      int32(envInt("DB_MAX_CONNS", 15)),
		DBMinConns:      int32(envInt("DB_MIN_CONNS", 2)),
		DBAcquireLimit:  envDuration("DB_QUERY_TIMEOUT", 3*time.Second),
		ProductCacheTT:  envDuration("PRODUCT_CACHE_TTL", 60*time.Second),
		NullCacheTTL:    envDuration("NULL_CACHE_TTL", 15*time.Second),
		AllowLabModes:   envBool("ALLOW_LAB_MODES", true),
		CORSOrigins:     splitCSV(envOrDefault("CORS_ORIGINS", "http://localhost:3000,http://localhost:5173")),
		SimulatedTxWork: time.Duration(envInt("SIMULATED_TX_WORK_MS", 0)) * time.Millisecond,
	}

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Validate 启动前强校验，拒绝不安全的生产配置带病启动。
func (c Config) Validate() error {
	if strings.TrimSpace(c.HTTPAddr) == "" {
		return fmt.Errorf("HTTP_ADDR cannot be empty")
	}
	if strings.TrimSpace(c.DatabaseURL) == "" {
		return fmt.Errorf("DATABASE_URL cannot be empty")
	}
	if len(c.JWTSecret) < 32 {
		return fmt.Errorf("JWT_SECRET must be at least 32 bytes for HS256 security, got %d", len(c.JWTSecret))
	}
	if c.AppEnv == "production" {
		if strings.Contains(c.JWTSecret, "local-dev-secret") {
			return fmt.Errorf("JWT_SECRET cannot use default dev secret in production")
		}
		if c.AllowLabModes {
			return fmt.Errorf("ALLOW_LAB_MODES must be false in production")
		}
	}
	if c.DBMaxConns < 1 {
		return fmt.Errorf("DB_MAX_CONNS must be >= 1, got %d", c.DBMaxConns)
	}
	if c.DBMinConns < 0 || c.DBMinConns > c.DBMaxConns {
		return fmt.Errorf("DB_MIN_CONNS (%d) must be in [0, DB_MAX_CONNS (%d)]", c.DBMinConns, c.DBMaxConns)
	}
	if c.AccessTTL <= 0 || c.RefreshTTL <= c.AccessTTL {
		return fmt.Errorf("invalid token TTLs: refresh (%s) must be greater than access (%s)", c.RefreshTTL, c.AccessTTL)
	}
	return nil
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return v
}

func envBool(key string, fallback bool) bool {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	v, err := strconv.ParseBool(raw)
	if err != nil {
		return fallback
	}
	return v
}

func envDuration(key string, fallback time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	v, err := time.ParseDuration(raw)
	if err != nil {
		return fallback
	}
	return v
}

func splitCSV(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
