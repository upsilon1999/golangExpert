package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config 统一管理 FlashFlow V2 四个服务的配置，遵循 12-Factor 环境变量原则。
// 所有默认端口与连接串均严格对齐 docs/design/03-infra-and-docker-design.md：
//   - order-api HTTP :8082
//   - inventory-rpc gRPC :9091
//   - PostgreSQL :5432 (db=flashflow)
//   - Redis :6379
//   - Redpanda :19092
//   - OTel Collector OTLP gRPC :4317
type Config struct {
	ServiceName string

	// HTTP / gRPC 端口
	HTTPAddr         string
	InventoryRPCAddr string

	// PostgreSQL 连接池
	DatabaseURL      string
	DBMaxConns       int32
	DBMinConns       int32
	DBMaxConnIdle    time.Duration
	DBQueryTimeout   time.Duration

	// Redis 7
	RedisAddr     string
	RedisPassword string
	RedisDB       int

	// Redpanda (Kafka 兼容协议)
	KafkaBrokers       []string
	OrderCreatedTopic  string
	OrderDLQTopic      string
	ConsumerGroup      string
	TopicPartitions    int32

	// Outbox Relay 参数
	OutboxPollInterval time.Duration
	OutboxBatchSize    int32
	OutboxMaxRetries   int32

	// Consumer 参数
	ConsumerMaxRetries int
	ConsumerRPCTimeout time.Duration

	// 鉴权与缓存
	JWTSecret       string
	AccessTokenTTL  time.Duration
	RefreshTokenTTL time.Duration
	ProductCacheTTL time.Duration
	NullCacheTTL    time.Duration
	CORSOrigins     []string

	// 高可用保护（限流与熔断）
	RateLimitRPS   float64
	RateLimitBurst int

	// 可观测性（OpenTelemetry OTLP gRPC -> localhost:4317）
	OTLPEndpoint   string
	TracingEnabled bool

	// HTTP 服务器超时
	ShutdownTimeout time.Duration
}

// Load 从环境变量加载配置并提供开箱即用的本地默认值。
func Load(defaultServiceName string) (Config, error) {
	cfg := Config{
		ServiceName:        envString("SERVICE_NAME", defaultServiceName),
		HTTPAddr:           envString("HTTP_ADDR", ":8082"),
		InventoryRPCAddr:   envString("INVENTORY_RPC_ADDR", "127.0.0.1:9091"),
		DatabaseURL:        envString("DATABASE_URL", "postgres://postgres:postgres@127.0.0.1:5432/flashflow?sslmode=disable"),
		DBMaxConns:         int32(envInt("DB_MAX_CONNS", 15)),
		DBMinConns:         int32(envInt("DB_MIN_CONNS", 2)),
		DBMaxConnIdle:      envDuration("DB_MAX_CONN_IDLE", 5*time.Minute),
		DBQueryTimeout:     envDuration("DB_QUERY_TIMEOUT", 2*time.Second),
		RedisAddr:          envString("REDIS_ADDR", "127.0.0.1:6379"),
		RedisPassword:      envString("REDIS_PASSWORD", ""),
		RedisDB:            envInt("REDIS_DB", 0),
		KafkaBrokers:       envCSV("KAFKA_BROKERS", []string{"127.0.0.1:19092"}),
		OrderCreatedTopic:  envString("ORDER_CREATED_TOPIC", "flashflow.order.created"),
		OrderDLQTopic:      envString("ORDER_DLQ_TOPIC", "flashflow.order.dlq"),
		ConsumerGroup:      envString("CONSUMER_GROUP", "flashflow-order-fulfillment"),
		TopicPartitions:    int32(envInt("TOPIC_PARTITIONS", 3)),
		OutboxPollInterval: envDuration("OUTBOX_POLL_INTERVAL", 80*time.Millisecond),
		OutboxBatchSize:    int32(envInt("OUTBOX_BATCH_SIZE", 50)),
		OutboxMaxRetries:   int32(envInt("OUTBOX_MAX_RETRIES", 5)),
		ConsumerMaxRetries: envInt("CONSUMER_MAX_RETRIES", 3),
		ConsumerRPCTimeout: envDuration("CONSUMER_RPC_TIMEOUT", 1500*time.Millisecond),
		JWTSecret:          envString("JWT_SECRET", "flashflow-local-dev-jwt-secret-key-min-32-bytes!!"),
		AccessTokenTTL:     envDuration("ACCESS_TOKEN_TTL", 30*time.Minute),
		RefreshTokenTTL:    envDuration("REFRESH_TOKEN_TTL", 7*24*time.Hour),
		ProductCacheTTL:    envDuration("PRODUCT_CACHE_TTL", 60*time.Second),
		NullCacheTTL:       envDuration("NULL_CACHE_TTL", 15*time.Second),
		CORSOrigins:        envCSV("CORS_ORIGINS", []string{"*"}),
		RateLimitRPS:       envFloat("RATE_LIMIT_RPS", 2000),
		RateLimitBurst:     envInt("RATE_LIMIT_BURST", 400),
		OTLPEndpoint:       envString("OTEL_EXPORTER_OTLP_ENDPOINT", "127.0.0.1:4317"),
		TracingEnabled:     envBool("TRACING_ENABLED", true),
		ShutdownTimeout:    envDuration("SHUTDOWN_TIMEOUT", 10*time.Second),
	}

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Validate 校验配置关键不变量，Fail-Fast 拒绝错误启动参数。
func (c Config) Validate() error {
	if len(c.JWTSecret) < 32 {
		return fmt.Errorf("JWT_SECRET must be at least 32 bytes")
	}
	if c.DBMaxConns <= 0 {
		return fmt.Errorf("DB_MAX_CONNS must be > 0")
	}
	if c.DBMinConns < 0 || c.DBMinConns > c.DBMaxConns {
		return fmt.Errorf("DB_MIN_CONNS must be between 0 and DB_MAX_CONNS")
	}
	if len(c.KafkaBrokers) == 0 {
		return fmt.Errorf("KAFKA_BROKERS cannot be empty")
	}
	if c.OutboxBatchSize <= 0 {
		return fmt.Errorf("OUTBOX_BATCH_SIZE must be > 0")
	}
	if c.RateLimitRPS <= 0 || c.RateLimitBurst <= 0 {
		return fmt.Errorf("RATE_LIMIT_RPS and RATE_LIMIT_BURST must be > 0")
	}
	return nil
}

func envString(key, fallback string) string {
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
	n, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return n
}

func envFloat(key string, fallback float64) float64 {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	f, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return fallback
	}
	return f
}

func envBool(key string, fallback bool) bool {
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

func envDuration(key string, fallback time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return fallback
	}
	return d
}

func envCSV(key string, fallback []string) []string {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return fallback
	}
	return out
}
