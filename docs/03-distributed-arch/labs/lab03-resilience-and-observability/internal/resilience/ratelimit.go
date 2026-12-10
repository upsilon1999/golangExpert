package resilience

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"golang.org/x/time/rate"
)

// LocalTokenBucket 封装单机令牌桶限流器，支持按租户/IP 维度隔离配额。
// 生产注意：真实线上必须配合 LRU 或定期清理过期 key，防止海量随机 IP 打爆内存。
type LocalTokenBucket struct {
	mu       sync.Mutex
	limiters map[string]*visitorLimiter
	rps      rate.Limit
	burst    int
	ttl      time.Duration
}

type visitorLimiter struct {
	limiter  *rate.Limiter
	lastSeen time.Time
}

// NewLocalTokenBucket 创建一个按 key 隔离的单机令牌桶管理器。
// rps 表示每秒补充的令牌数（稳态 QPS），burst 表示桶容量（允许的瞬时突发量）。
func NewLocalTokenBucket(rps float64, burst int, ttl time.Duration) *LocalTokenBucket {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	return &LocalTokenBucket{
		limiters: make(map[string]*visitorLimiter),
		rps:      rate.Limit(rps),
		burst:    burst,
		ttl:      ttl,
	}
}

// Allow 非阻塞判断是否放行请求（在线 API 推荐快速失败返回 429，而非阻塞排队拖垮连接）。
func (l *LocalTokenBucket) Allow(key string) bool {
	return l.getLimiter(key).Allow()
}

// Wait 阻塞等待直到拿到令牌或 ctx 取消（适合后台批处理/爬虫/异步消费的匀速平滑削峰）。
func (l *LocalTokenBucket) Wait(ctx context.Context, key string) error {
	return l.getLimiter(key).Wait(ctx)
}

func (l *LocalTokenBucket) getLimiter(key string) *rate.Limiter {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()

	if v, ok := l.limiters[key]; ok {
		v.lastSeen = now
		return v.limiter
	}
	lim := rate.NewLimiter(l.rps, l.burst)
	l.limiters[key] = &visitorLimiter{
		limiter:  lim,
		lastSeen: now,
	}
	return lim
}

// CleanupExpired 清理超过 ttl 未活跃的限流器，避免 map 无限增长导致内存泄漏。
func (l *LocalTokenBucket) CleanupExpired(now time.Time) int {
	l.mu.Lock()
	defer l.mu.Unlock()

	removed := 0
	for k, v := range l.limiters {
		if now.Sub(v.lastSeen) > l.ttl {
			delete(l.limiters, k)
			removed++
		}
	}
	return removed
}

// redisTokenBucketLua 在 Redis 单线程内原子执行令牌桶“按时间差惰性补桶 → 判断 → 扣减”。
// 为什么必须用 Lua？如果用 Go 先 GET 再 SET，高并发多实例下会出现 TOCTOU 竞态，放行远超阈值的流量。
//
// KEYS[1]: 限流器 Redis Hash Key（例如 "ratelimit:seckill:user:1001"）
// ARGV[1]: rate（每秒补充令牌数，支持小数如 10）
// ARGV[2]: burst（桶最大容量，例如 20）
// ARGV[3]: now_ms（当前毫秒时间戳，生产也可用 redis.call('TIME') 避免多机时钟偏差）
// ARGV[4]: requested（本次请求消耗令牌数，通常为 1；TPM 场景可传预估 Token 数）
//
// 返回数组：{allowed (1/0), remaining_tokens_int, retry_after_ms}
var redisTokenBucketLua = redis.NewScript(`
local key = KEYS[1]
local rate = tonumber(ARGV[1])
local burst = tonumber(ARGV[2])
local requested = tonumber(ARGV[4])

-- 优先读取 Redis 服务器自身时钟，彻底避免不同 Go 容器宿主机时钟漂移
local t = redis.call("TIME")
local now_ms = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)

local data = redis.call("HMGET", key, "tokens", "last_ms")
local tokens = tonumber(data[1])
local last_ms = tonumber(data[2])

if tokens == nil or last_ms == nil then
    tokens = burst
    last_ms = now_ms
else
    -- 按逝去时间惰性补充令牌，封顶不超过 burst
    local elapsed_ms = math.max(0, now_ms - last_ms)
    local refill = (elapsed_ms / 1000.0) * rate
    tokens = math.min(burst, tokens + refill)
    last_ms = now_ms
end

local allowed = 0
local retry_after_ms = 0

if tokens >= requested then
    tokens = tokens - requested
    allowed = 1
else
    local deficit = requested - tokens
    retry_after_ms = math.ceil((deficit / rate) * 1000)
end

-- 自动计算合理 TTL（桶从空到充满所需时间的 2 倍，至少 60 秒），防止冷 key 永久驻留内存
local fill_sec = math.ceil(burst / rate)
local ttl_sec = math.max(60, fill_sec * 2)

redis.call("HMSET", key, "tokens", tokens, "last_ms", last_ms)
redis.call("EXPIRE", key, ttl_sec)

return {allowed, math.floor(tokens), retry_after_ms}
`)

// DistributedRateResult 分布式限流判定结果。
type DistributedRateResult struct {
	Allowed    bool
	Remaining  int64
	RetryAfter time.Duration
}

// RedisTokenBucketLimiter 基于 Redis + Lua 的集群级分布式令牌桶限流器。
type RedisTokenBucketLimiter struct {
	client *redis.Client
	prefix string
}

// NewRedisTokenBucketLimiter 创建分布式限流器。
func NewRedisTokenBucketLimiter(client *redis.Client, prefix string) *RedisTokenBucketLimiter {
	if prefix == "" {
		prefix = "ratelimit"
	}
	return &RedisTokenBucketLimiter{
		client: client,
		prefix: prefix,
	}
}

// AllowN 原子检查并扣减 n 个令牌。
func (r *RedisTokenBucketLimiter) AllowN(
	ctx context.Context,
	key string,
	ratePerSec float64,
	burst int,
	n int,
) (DistributedRateResult, error) {
	if ratePerSec <= 0 || burst <= 0 || n <= 0 {
		return DistributedRateResult{}, fmt.Errorf("invalid rate limit params: rate=%v burst=%d n=%d", ratePerSec, burst, n)
	}
	redisKey := fmt.Sprintf("%s:%s", r.prefix, key)
	raw, err := redisTokenBucketLua.Run(ctx, r.client, []string{redisKey}, ratePerSec, burst, 0, n).Int64Slice()
	if err != nil {
		return DistributedRateResult{}, fmt.Errorf("redis token bucket eval: %w", err)
	}
	if len(raw) != 3 {
		return DistributedRateResult{}, fmt.Errorf("unexpected lua result len: %d", len(raw))
	}
	return DistributedRateResult{
		Allowed:    raw[0] == 1,
		Remaining:  raw[1],
		RetryAfter: time.Duration(raw[2]) * time.Millisecond,
	}, nil
}
