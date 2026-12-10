package gateway

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// ErrQuotaExceeded 表示租户触发了 RPM 或 TPM 限流。
var ErrQuotaExceeded = errors.New("quota exceeded: RPM or TPM limit reached")

// QuotaPolicy 定义某个租户（或 API Key）的分钟级双维度限流配额。
type QuotaPolicy struct {
	RPM int // Requests Per Minute（每分钟最大请求数）
	TPM int // Tokens Per Minute（每分钟最大 Token 数）
}

// QuotaReservation 记录一次预扣凭证，流式结束后必须用它调用 Reconcile 进行多退少补！
type QuotaReservation struct {
	TenantID       string
	WindowBucket   int64 // 固定/对齐的分钟时间槽，确保预扣与回补命中同一个窗口键
	ReservedTokens int
}

// QuotaDecision 是限流器的判定结果，可用于向客户端回填 X-RateLimit-* 响应头。
type QuotaDecision struct {
	Allowed         bool
	Reason          string // "rpm_exceeded" / "tpm_exceeded" / ""
	RemainingRPM    int
	RemainingTPM    int
	RetryAfterSec   int
	Reservation     QuotaReservation
}

// QuotaLimiter 抽象“预估预扣（Reserve）+ 流后回补校正（Reconcile）”两阶段 Token 限流接口。
type QuotaLimiter interface {
	Reserve(ctx context.Context, tenantID string, estimatedTokens int, policy QuotaPolicy) (QuotaDecision, error)
	Reconcile(ctx context.Context, res QuotaReservation, actualTokens int) error
}

// -----------------------------------------------------------------------------
// 实现 A：零依赖内存版 RPM + TPM 限流器（用于离线单元测试与单机演示）
// -----------------------------------------------------------------------------

type memBucket struct {
	rpmUsed int
	tpmUsed int
}

// MemoryQuotaLimiter 并发安全的内存双维度限流器。
type MemoryQuotaLimiter struct {
	mu      sync.Mutex
	buckets map[string]*memBucket
	nowFn   func() time.Time
}

func NewMemoryQuotaLimiter() *MemoryQuotaLimiter {
	return &MemoryQuotaLimiter{
		buckets: make(map[string]*memBucket),
		nowFn:   time.Now,
	}
}

func (l *MemoryQuotaLimiter) Reserve(_ context.Context, tenantID string, estimatedTokens int, policy QuotaPolicy) (QuotaDecision, error) {
	if estimatedTokens < 1 {
		estimatedTokens = 1
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.nowFn()
	minuteBucket := now.Unix() / 60
	key := fmt.Sprintf("%s:%d", tenantID, minuteBucket)
	b, ok := l.buckets[key]
	if !ok {
		b = &memBucket{}
		l.buckets[key] = b
	}

	retryAfter := int(60 - (now.Unix() % 60))
	if retryAfter <= 0 {
		retryAfter = 1
	}

	if policy.RPM > 0 && b.rpmUsed+1 > policy.RPM {
		return QuotaDecision{
			Allowed:       false,
			Reason:        "rpm_exceeded",
			RemainingRPM:  max(0, policy.RPM-b.rpmUsed),
			RemainingTPM:  max(0, policy.TPM-b.tpmUsed),
			RetryAfterSec: retryAfter,
		}, nil
	}
	if policy.TPM > 0 && b.tpmUsed+estimatedTokens > policy.TPM {
		return QuotaDecision{
			Allowed:       false,
			Reason:        "tpm_exceeded",
			RemainingRPM:  max(0, policy.RPM-b.rpmUsed),
			RemainingTPM:  max(0, policy.TPM-b.tpmUsed),
			RetryAfterSec: retryAfter,
		}, nil
	}

	b.rpmUsed++
	b.tpmUsed += estimatedTokens

	return QuotaDecision{
		Allowed:      true,
		RemainingRPM: max(0, policy.RPM-b.rpmUsed),
		RemainingTPM: max(0, policy.TPM-b.tpmUsed),
		Reservation: QuotaReservation{
			TenantID:       tenantID,
			WindowBucket:   minuteBucket,
			ReservedTokens: estimatedTokens,
		},
	}, nil
}

func (l *MemoryQuotaLimiter) Reconcile(_ context.Context, res QuotaReservation, actualTokens int) error {
	if res.TenantID == "" || res.ReservedTokens <= 0 {
		return nil
	}
	if actualTokens < 0 {
		actualTokens = 0
	}
	diff := actualTokens - res.ReservedTokens // 负数表示退还多预扣的额度，正数表示补扣超额部分
	if diff == 0 {
		return nil
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	key := fmt.Sprintf("%s:%d", res.TenantID, res.WindowBucket)
	b, ok := l.buckets[key]
	if !ok {
		return nil
	}
	b.tpmUsed += diff
	if b.tpmUsed < 0 {
		b.tpmUsed = 0
	}
	return nil
}

// -----------------------------------------------------------------------------
// 实现 B：生产级 Redis Lua 原子 RPM + TPM 限流器（多实例网关共享配额）
// -----------------------------------------------------------------------------

// reserveQuotaLua 原子地检查并同时扣减 RPM 与 TPM，杜绝“先查再扣”并发竞态穿透，
// 也杜绝“RPM 扣成功了但 TPM 失败导致 RPM 泄漏”的脏状态。
var reserveQuotaLua = redis.NewScript(`
local rpm_key = KEYS[1]
local tpm_key = KEYS[2]
local rpm_limit = tonumber(ARGV[1])
local tpm_limit = tonumber(ARGV[2])
local est_tokens = tonumber(ARGV[3])
local ttl_sec = tonumber(ARGV[4])

local cur_rpm = tonumber(redis.call("GET", rpm_key) or "0")
local cur_tpm = tonumber(redis.call("GET", tpm_key) or "0")

if rpm_limit > 0 and (cur_rpm + 1) > rpm_limit then
    return {0, "rpm_exceeded", math.max(0, rpm_limit - cur_rpm), math.max(0, tpm_limit - cur_tpm)}
end

if tpm_limit > 0 and (cur_tpm + est_tokens) > tpm_limit then
    return {0, "tpm_exceeded", math.max(0, rpm_limit - cur_rpm), math.max(0, tpm_limit - cur_tpm)}
end

local new_rpm = redis.call("INCR", rpm_key)
if new_rpm == 1 then
    redis.call("EXPIRE", rpm_key, ttl_sec)
end

local new_tpm = redis.call("INCRBY", tpm_key, est_tokens)
if cur_tpm == 0 then
    redis.call("EXPIRE", tpm_key, ttl_sec)
end

return {1, "", math.max(0, rpm_limit - new_rpm), math.max(0, tpm_limit - new_tpm)}
`)

// reconcileQuotaLua 流式结束后按真实消耗多退少补（若窗口键已过期则忽略，避免凭空建新键）。
var reconcileQuotaLua = redis.NewScript(`
local tpm_key = KEYS[1]
local diff = tonumber(ARGV[1])

if redis.call("EXISTS", tpm_key) == 0 then
    return 0
end

local cur = tonumber(redis.call("GET", tpm_key) or "0")
local next_val = cur + diff
if next_val < 0 then
    next_val = 0
end
redis.call("SET", tpm_key, next_val, "KEEPTTL")
return next_val
`)

// RedisQuotaLimiter 基于 Redis 7 + Lua 的分布式 RPM/TPM 限流器。
type RedisQuotaLimiter struct {
	rdb    *redis.Client
	prefix string
}

func NewRedisQuotaLimiter(rdb *redis.Client, prefix string) *RedisQuotaLimiter {
	if prefix == "" {
		prefix = "aethergate:quota"
	}
	return &RedisQuotaLimiter{rdb: rdb, prefix: prefix}
}

func (l *RedisQuotaLimiter) Reserve(ctx context.Context, tenantID string, estimatedTokens int, policy QuotaPolicy) (QuotaDecision, error) {
	if estimatedTokens < 1 {
		estimatedTokens = 1
	}
	now := time.Now()
	minuteBucket := now.Unix() / 60
	retryAfter := int(60 - (now.Unix() % 60))
	if retryAfter <= 0 {
		retryAfter = 1
	}

	rpmKey := fmt.Sprintf("%s:%s:rpm:%d", l.prefix, tenantID, minuteBucket)
	tpmKey := fmt.Sprintf("%s:%s:tpm:%d", l.prefix, tenantID, minuteBucket)

	// TTL 设为 120 秒（略大于 60 秒窗口），防止跨分钟边界时刚结束的流来不及做 Reconcile。
	raw, err := reserveQuotaLua.Run(ctx, l.rdb, []string{rpmKey, tpmKey},
		policy.RPM, policy.TPM, estimatedTokens, 120,
	).Slice()
	if err != nil {
		return QuotaDecision{}, fmt.Errorf("redis reserve quota lua: %w", err)
	}
	if len(raw) != 4 {
		return QuotaDecision{}, fmt.Errorf("unexpected lua response length: %d", len(raw))
	}

	allowed := toInt64(raw[0]) == 1
	reason, _ := raw[1].(string)
	remRPM := int(toInt64(raw[2]))
	remTPM := int(toInt64(raw[3]))

	dec := QuotaDecision{
		Allowed:       allowed,
		Reason:        reason,
		RemainingRPM:  remRPM,
		RemainingTPM:  remTPM,
		RetryAfterSec: retryAfter,
	}
	if allowed {
		dec.Reservation = QuotaReservation{
			TenantID:       tenantID,
			WindowBucket:   minuteBucket,
			ReservedTokens: estimatedTokens,
		}
	}
	return dec, nil
}

func (l *RedisQuotaLimiter) Reconcile(ctx context.Context, res QuotaReservation, actualTokens int) error {
	if res.TenantID == "" || res.ReservedTokens <= 0 {
		return nil
	}
	if actualTokens < 0 {
		actualTokens = 0
	}
	diff := actualTokens - res.ReservedTokens
	if diff == 0 {
		return nil
	}
	tpmKey := fmt.Sprintf("%s:%s:tpm:%d", l.prefix, res.TenantID, res.WindowBucket)
	if err := reconcileQuotaLua.Run(ctx, l.rdb, []string{tpmKey}, diff).Err(); err != nil {
		return fmt.Errorf("redis reconcile quota lua: %w", err)
	}
	return nil
}

func toInt64(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	default:
		return 0
	}
}
