package ratelimit

import (
	"context"
	"fmt"
	"time"

	"github.com/golangExpert/aethergate/internal/domain"
	"github.com/redis/go-redis/v9"
)

// reserveLuaScript 在单个 Redis Lua 事务内原子校验并扣减 RPM 与 TPM：
//   - 两个维度全部校验通过才一起修改计数器；
//   - 若 TPM 超限，绝不会污染已扣减的 RPM 计数（反之亦然）！
// KEYS[1] = rpmKey, KEYS[2] = tpmKey
// ARGV[1] = rpmLimit, ARGV[2] = tpmLimit, ARGV[3] = estimatedTokens, ARGV[4] = ttlSeconds
// 返回：{allowed(0/1), reasonCode(0=ok,1=rpm,2=tpm), remainingRPM, remainingTPM}
var reserveLuaScript = redis.NewScript(`
local rpm_key = KEYS[1]
local tpm_key = KEYS[2]
local rpm_limit = tonumber(ARGV[1])
local tpm_limit = tonumber(ARGV[2])
local est_tokens = tonumber(ARGV[3])
local ttl_sec = tonumber(ARGV[4])

local cur_rpm = tonumber(redis.call("GET", rpm_key) or "0")
local cur_tpm = tonumber(redis.call("GET", tpm_key) or "0")

if rpm_limit > 0 and (cur_rpm + 1) > rpm_limit then
	local rem_rpm = math.max(0, rpm_limit - cur_rpm)
	local rem_tpm = math.max(0, tpm_limit - cur_tpm)
	return {0, 1, rem_rpm, rem_tpm}
end

if tpm_limit > 0 and (cur_tpm + est_tokens) > tpm_limit then
	local rem_rpm = math.max(0, rpm_limit - cur_rpm)
	local rem_tpm = math.max(0, tpm_limit - cur_tpm)
	return {0, 2, rem_rpm, rem_tpm}
end

local new_rpm = redis.call("INCR", rpm_key)
if new_rpm == 1 then
	redis.call("EXPIRE", rpm_key, ttl_sec)
end

local new_tpm = redis.call("INCRBY", tpm_key, est_tokens)
if new_tpm == est_tokens then
	redis.call("EXPIRE", tpm_key, ttl_sec)
end

local rem_rpm = 0
if rpm_limit > 0 then
	rem_rpm = math.max(0, rpm_limit - new_rpm)
end
local rem_tpm = 0
if tpm_limit > 0 then
	rem_tpm = math.max(0, tpm_limit - new_tpm)
end

return {1, 0, rem_rpm, rem_tpm}
`)

// reconcileLuaScript 在流式结束后按原分钟槽键多退少补 TPM，并用 KEEPTTL 保持窗口过期时间不变。
// 若原窗口已过期（EXISTS == 0），直接忽略，绝不复活脏键。
// KEYS[1] = tpmKey, ARGV[1] = diff (actualTokens - reservedTokens)
var reconcileLuaScript = redis.NewScript(`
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

// RedisLimiter 是基于 Redis Lua 原子脚本的分布式 RPM + TPM 两阶段限流器。
type RedisLimiter struct {
	rdb       *redis.Client
	keyPrefix string
	nowFn     func() time.Time
}

var _ domain.QuotaLimiter = (*RedisLimiter)(nil)

func NewRedisLimiter(rdb *redis.Client, keyPrefix string) *RedisLimiter {
	if keyPrefix == "" {
		keyPrefix = "aethergate:rl"
	}
	return &RedisLimiter{
		rdb:       rdb,
		keyPrefix: keyPrefix,
		nowFn:     time.Now,
	}
}

func (l *RedisLimiter) Reserve(ctx context.Context, tenantID string, estimatedTokens int, policy domain.QuotaPolicy) (domain.QuotaDecision, error) {
	if estimatedTokens < 1 {
		estimatedTokens = 1
	}
	now := l.nowFn()
	minuteBucket := now.Unix() / 60
	rpmKey := fmt.Sprintf("%s:rpm:%s:%d", l.keyPrefix, tenantID, minuteBucket)
	tpmKey := fmt.Sprintf("%s:tpm:%s:%d", l.keyPrefix, tenantID, minuteBucket)

	retryAfter := int(60 - (now.Unix() % 60))
	if retryAfter <= 0 {
		retryAfter = 1
	}

	raw, err := reserveLuaScript.Run(ctx, l.rdb, []string{rpmKey, tpmKey},
		policy.RPM, policy.TPM, estimatedTokens, 120,
	).Int64Slice()
	if err != nil {
		return domain.QuotaDecision{}, fmt.Errorf("redis reserve lua: %w", err)
	}
	if len(raw) < 4 {
		return domain.QuotaDecision{}, fmt.Errorf("unexpected lua result length: %d", len(raw))
	}

	allowed := raw[0] == 1
	reason := ""
	if !allowed {
		if raw[1] == 1 {
			reason = "rpm_exceeded"
		} else {
			reason = "tpm_exceeded"
		}
		return domain.QuotaDecision{
			Allowed:       false,
			Reason:        reason,
			RemainingRPM:  int(raw[2]),
			RemainingTPM:  int(raw[3]),
			RetryAfterSec: retryAfter,
		}, nil
	}

	return domain.QuotaDecision{
		Allowed:      true,
		RemainingRPM: int(raw[2]),
		RemainingTPM: int(raw[3]),
		Reservation: domain.QuotaReservation{
			TenantID:       tenantID,
			WindowBucket:   minuteBucket,
			ReservedTokens: estimatedTokens,
		},
	}, nil
}

func (l *RedisLimiter) Reconcile(ctx context.Context, res domain.QuotaReservation, actualTokens int) error {
	if res.TenantID == "" {
		return nil
	}
	if actualTokens < 0 {
		actualTokens = 0
	}
	diff := actualTokens - res.ReservedTokens
	if diff == 0 {
		return nil
	}
	tpmKey := fmt.Sprintf("%s:tpm:%s:%d", l.keyPrefix, res.TenantID, res.WindowBucket)
	if err := reconcileLuaScript.Run(ctx, l.rdb, []string{tpmKey}, diff).Err(); err != nil {
		return fmt.Errorf("redis reconcile lua: %w", err)
	}
	return nil
}
