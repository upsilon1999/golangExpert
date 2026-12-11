package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/golangExpert/aethergate/internal/domain"
)

// ServerConfig 保存 AetherGate 主网关（:8083）的所有运行配置。
type ServerConfig struct {
	ListenAddr       string // 默认 ":8083"（对齐 docs/design/03-infra-and-docker-design.md）
	StoreMode        string // "postgres"（默认生产模式）| "memory"（零外设快速离线演练模式）
	PostgresDSN      string
	RedisAddr        string
	RedisPassword    string
	RedisDB          int
	OTLPEndpoint     string
	EnableOTel       bool
	AdminKey         string
	DefaultMaxTokens int
	ChunkIdleTimeout time.Duration
	BillingBufSize    int
	BillingBatchSize  int
	BillingFlushInt   time.Duration
	EmbeddingModel    string
	WorkerAddr        string
	WorkerConcurrency int
	Providers         []domain.ProviderConfig
}

// providerJSONDTO 用于从环境变量 AETHERGATE_PROVIDERS_JSON 反序列化自定义多路由配置。
type providerJSONDTO struct {
	Name                  string   `json:"name"`
	BaseURL               string   `json:"base_url"`
	APIKey                string   `json:"api_key"`
	ModelOverride         string   `json:"model_override"`
	Models                []string `json:"models"`
	Priority              int      `json:"priority"`
	Weight                int      `json:"weight"`
	TTFTTimeoutMs         int      `json:"ttft_timeout_ms"`
	CooldownSec           int      `json:"cooldown_sec"`
	InputPriceMicroPer1M  int64    `json:"input_price_micro_per_1m"`
	OutputPriceMicroPer1M int64    `json:"output_price_micro_per_1m"`
}

// LoadServerConfig 从环境变量加载配置并提供对齐 infra/ 默认值的开箱即用默认配置。
func LoadServerConfig() (ServerConfig, error) {
	cfg := ServerConfig{
		ListenAddr:       envOr("AETHERGATE_ADDR", ":8083"),
		StoreMode:        strings.ToLower(envOr("AETHERGATE_STORE_MODE", "postgres")),
		PostgresDSN:      envOr("AETHERGATE_PG_DSN", "postgres://postgres:postgres@127.0.0.1:5432/aethergate?sslmode=disable"),
		RedisAddr:        envOr("AETHERGATE_REDIS_ADDR", "127.0.0.1:6379"),
		RedisPassword:    os.Getenv("AETHERGATE_REDIS_PASSWORD"),
		RedisDB:          envIntOr("AETHERGATE_REDIS_DB", 0),
		OTLPEndpoint:     envOr("AETHERGATE_OTLP_ENDPOINT", "127.0.0.1:4317"),
		EnableOTel:       envBoolOr("AETHERGATE_ENABLE_OTEL", false),
		AdminKey:         envOr("AETHERGATE_ADMIN_KEY", "ag-admin-2026"),
		DefaultMaxTokens: envIntOr("AETHERGATE_DEFAULT_MAX_TOKENS", 256),
		ChunkIdleTimeout: time.Duration(envIntOr("AETHERGATE_CHUNK_IDLE_SEC", 15)) * time.Second,
		BillingBufSize:    envIntOr("AETHERGATE_BILLING_BUFFER", 1024),
		BillingBatchSize:  envIntOr("AETHERGATE_BILLING_BATCH_SIZE", 32),
		BillingFlushInt:   time.Duration(envIntOr("AETHERGATE_BILLING_FLUSH_MS", 500)) * time.Millisecond,
		EmbeddingModel:    envOr("AETHERGATE_EMBEDDING_MODEL", "text-embedding-3-small"),
		WorkerAddr:        envOr("AETHERGATE_WORKER_ADDR", ":8086"),
		WorkerConcurrency: envIntOr("AETHERGATE_WORKER_CONCURRENCY", 4),
	}

	providers, err := loadProviders()
	if err != nil {
		return ServerConfig{}, err
	}
	cfg.Providers = providers
	return cfg, nil
}

func loadProviders() ([]domain.ProviderConfig, error) {
	// 优先级 1：显式提供完整 JSON 路由表（生产多云/多厂商编排方式）
	if raw := strings.TrimSpace(os.Getenv("AETHERGATE_PROVIDERS_JSON")); raw != "" {
		var dtos []providerJSONDTO
		if err := json.Unmarshal([]byte(raw), &dtos); err != nil {
			return nil, fmt.Errorf("parse AETHERGATE_PROVIDERS_JSON: %w", err)
		}
		out := make([]domain.ProviderConfig, 0, len(dtos))
		for _, d := range dtos {
			ttft := time.Duration(d.TTFTTimeoutMs) * time.Millisecond
			if ttft <= 0 {
				ttft = 10 * time.Second
			}
			cd := time.Duration(d.CooldownSec) * time.Second
			if cd <= 0 {
				cd = 15 * time.Second
			}
			prio := d.Priority
			if prio <= 0 {
				prio = 1
			}
			w := d.Weight
			if w <= 0 {
				w = 100
			}
			out = append(out, domain.ProviderConfig{
				Name:                  d.Name,
				BaseURL:               strings.TrimRight(d.BaseURL, "/"),
				APIKey:                d.APIKey,
				ModelOverride:         d.ModelOverride,
				Models:                d.Models,
				Priority:              prio,
				Weight:                w,
				TTFTTimeout:           ttft,
				Cooldown:              cd,
				InputPriceMicroPer1M:  d.InputPriceMicroPer1M,
				OutputPriceMicroPer1M: d.OutputPriceMicroPer1M,
			})
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("AETHERGATE_PROVIDERS_JSON must contain at least one provider")
		}
		return out, nil
	}

	mockBase := strings.TrimRight(envOr("AETHERGATE_MOCKLLM_URL", "http://127.0.0.1:8084"), "/")

	// 优先级 2：如果用户配置了真实 OpenAI / DeepSeek / Ollama BaseURL，一键无缝切换！
	if realBase := strings.TrimSpace(os.Getenv("AETHERGATE_OPENAI_BASE_URL")); realBase != "" {
		providers := []domain.ProviderConfig{
			{
				Name:                  envOr("AETHERGATE_OPENAI_NAME", "real-primary"),
				BaseURL:               strings.TrimRight(realBase, "/"),
				APIKey:                os.Getenv("AETHERGATE_OPENAI_API_KEY"),
				ModelOverride:         os.Getenv("AETHERGATE_OPENAI_MODEL"),
				Models:                []string{"*"},
				Priority:              1,
				Weight:                100,
				TTFTTimeout:           time.Duration(envIntOr("AETHERGATE_TTFT_MS", 15000)) * time.Millisecond,
				Cooldown:              15 * time.Second,
				InputPriceMicroPer1M:  150_000, // 默认参考 $0.15 / 1M input tokens
				OutputPriceMicroPer1M: 600_000, // 默认参考 $0.60 / 1M output tokens
			},
		}
		if backupBase := strings.TrimSpace(os.Getenv("AETHERGATE_BACKUP_BASE_URL")); backupBase != "" {
			providers = append(providers, domain.ProviderConfig{
				Name:                  envOr("AETHERGATE_BACKUP_NAME", "real-backup"),
				BaseURL:               strings.TrimRight(backupBase, "/"),
				APIKey:                os.Getenv("AETHERGATE_BACKUP_API_KEY"),
				ModelOverride:         os.Getenv("AETHERGATE_BACKUP_MODEL"),
				Models:                []string{"*"},
				Priority:              2,
				Weight:                100,
				TTFTTimeout:           15 * time.Second,
				Cooldown:              15 * time.Second,
				InputPriceMicroPer1M:  100_000,
				OutputPriceMicroPer1M: 400_000,
			})
		}
		return providers, nil
	}

	// 优先级 3（默认零成本学习模式）：指向内置 mockllm (:8084) 的双通道拓扑
	// - Priority 1: mock-primary（主通道，支持故障注入）
	// - Priority 2: mock-backup（备用降级通道，主通道触发 429/5xx/TTFT 超时时无缝接管）
	ttft := time.Duration(envIntOr("AETHERGATE_TTFT_MS", 5000)) * time.Millisecond
	cooldown := time.Duration(envIntOr("AETHERGATE_COOLDOWN_SEC", 15)) * time.Second

	return []domain.ProviderConfig{
		{
			Name:                  "mock-primary",
			BaseURL:               mockBase + "/primary",
			APIKey:                "mock-primary-secret",
			Models:                []string{"*"},
			Priority:              1,
			Weight:                100,
			TTFTTimeout:           ttft,
			Cooldown:              cooldown,
			InputPriceMicroPer1M:  150_000, // $0.15 / 1M input tokens
			OutputPriceMicroPer1M: 600_000, // $0.60 / 1M output tokens
		},
		{
			Name:                  "mock-backup",
			BaseURL:               mockBase + "/backup",
			APIKey:                "mock-backup-secret",
			Models:                []string{"*"},
			Priority:              2,
			Weight:                100,
			TTFTTimeout:           ttft,
			Cooldown:              cooldown,
			InputPriceMicroPer1M:  100_000, // $0.10 / 1M input tokens
			OutputPriceMicroPer1M: 400_000, // $0.40 / 1M output tokens
		},
	}, nil
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envIntOr(key string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return n
}

func envBoolOr(key string, fallback bool) bool {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	b, err := strconv.ParseBool(raw)
	if err != nil {
		return fallback
	}
	return b
}
