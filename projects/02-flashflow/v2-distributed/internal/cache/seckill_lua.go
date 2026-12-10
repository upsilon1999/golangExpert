package cache

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// LuaPreDeductCode 表达 Redis Lua 原子预扣脚本的明确返回状态。
type LuaPreDeductCode int64

const (
	LuaCodeNotInitialized    LuaPreDeductCode = -1 // Redis 库存 Key 未预热，需由调用方 singleflight 回源初始化
	LuaCodeInsufficientStock LuaPreDeductCode = 0  // 库存不足
	LuaCodeSucceeded         LuaPreDeductCode = 1  // 预扣成功
	LuaCodeDuplicate         LuaPreDeductCode = 2  // 同一幂等键已预扣过（幂等防重）
)

// preDeductLuaScript 在 Redis 单线程事件循环中原子执行四步：
//  1. 校验幂等键是否已扣过（防并发重试重复扣库存）；
//  2. 检查库存 Key 是否已初始化；
//  3. 检查剩余库存 >= quantity；
//  4. 执行 DECRBY 并登记预扣凭证（带过期时间），彻底杜绝并发竞态超卖！
var preDeductLuaScript = redis.NewScript(`
local stockKey = KEYS[1]
local dedupKey = KEYS[2]
local qty = tonumber(ARGV[1])
local idempKey = ARGV[2]
local ttlSec = tonumber(ARGV[3])

if redis.call('HEXISTS', dedupKey, idempKey) == 1 then
    local cur = tonumber(redis.call('GET', stockKey) or '0')
    return {2, cur}
end

local raw = redis.call('GET', stockKey)
if not raw then
    return {-1, 0}
end

local stock = tonumber(raw)
if stock < qty then
    return {0, stock}
end

local rem = redis.call('DECRBY', stockKey, qty)
redis.call('HSET', dedupKey, idempKey, qty)
redis.call('EXPIRE', dedupKey, ttlSec)
return {1, rem}
`)

// rollbackLuaScript 在 PostgreSQL 写订单+Outbox 事务失败时幂等回补 Redis 库存。
// 关键安全边界：仅当 dedupKey 中存在该 idempKey 时才执行 INCRBY 并删除凭证，
// 防止因重试回滚导致库存被“虚空膨胀（Double Rollback）”！
var rollbackLuaScript = redis.NewScript(`
local stockKey = KEYS[1]
local dedupKey = KEYS[2]
local idempKey = ARGV[1]

local rawQty = redis.call('HGET', dedupKey, idempKey)
if not rawQty then
    return 0
end

redis.call('HDEL', dedupKey, idempKey)
if redis.call('EXISTS', stockKey) == 1 then
    redis.call('INCRBY', stockKey, tonumber(rawQty))
end
return 1
`)

// PreDeductResult 封装一次 Redis Lua 预扣的执行结果。
type PreDeductResult struct {
	Code           LuaPreDeductCode
	RemainingStock int64
}

// SeckillStockStore 定义秒杀内存库存预扣/补偿/预热接口（便于单测与 Fake 替换）。
type SeckillStockStore interface {
	PreDeduct(ctx context.Context, productID int64, qty int32, idempotencyKey string) (PreDeductResult, error)
	Rollback(ctx context.Context, productID int64, idempotencyKey string) (bool, error)
	InitStockIfAbsent(ctx context.Context, productID int64, stock int32) error
	ResetStock(ctx context.Context, productID int64, stock int32) error
	GetStock(ctx context.Context, productID int64) (int64, bool, error)
}

// RedisSeckillStock 基于 Redis 7 + Lua 实现微秒级零超卖库存预扣。
type RedisSeckillStock struct {
	client   *redis.Client
	dedupTTL time.Duration
}

func NewRedisSeckillStock(client *redis.Client, dedupTTL time.Duration) *RedisSeckillStock {
	if dedupTTL <= 0 {
		dedupTTL = 24 * time.Hour
	}
	return &RedisSeckillStock{client: client, dedupTTL: dedupTTL}
}

func seckillStockKey(productID int64) string {
	return fmt.Sprintf("flashflow:v2:stock:%d", productID)
}

func seckillDedupKey(productID int64) string {
	return fmt.Sprintf("flashflow:v2:deducted:%d", productID)
}

// PreDeduct 执行 Redis Lua 原子预扣。
func (r *RedisSeckillStock) PreDeduct(ctx context.Context, productID int64, qty int32, idempotencyKey string) (PreDeductResult, error) {
	vals, err := preDeductLuaScript.Run(
		ctx,
		r.client,
		[]string{seckillStockKey(productID), seckillDedupKey(productID)},
		qty,
		idempotencyKey,
		int64(r.dedupTTL.Seconds()),
	).Int64Slice()
	if err != nil {
		return PreDeductResult{}, fmt.Errorf("redis lua pre-deduct product %d: %w", productID, err)
	}
	if len(vals) < 2 {
		return PreDeductResult{}, fmt.Errorf("unexpected lua pre-deduct reply len=%d", len(vals))
	}
	return PreDeductResult{
		Code:           LuaPreDeductCode(vals[0]),
		RemainingStock: vals[1],
	}, nil
}

// Rollback 当 PG 写入失败时幂等回补 Redis 预扣库存。
func (r *RedisSeckillStock) Rollback(ctx context.Context, productID int64, idempotencyKey string) (bool, error) {
	n, err := rollbackLuaScript.Run(
		ctx,
		r.client,
		[]string{seckillStockKey(productID), seckillDedupKey(productID)},
		idempotencyKey,
	).Int64()
	if err != nil {
		return false, fmt.Errorf("redis lua rollback product %d: %w", productID, err)
	}
	return n == 1, nil
}

// InitStockIfAbsent 使用 SET NX 仅在 Key 不存在时从数据库预热库存，绝不覆盖正在进行的高并发扣减结果！
func (r *RedisSeckillStock) InitStockIfAbsent(ctx context.Context, productID int64, stock int32) error {
	return r.client.SetNX(ctx, seckillStockKey(productID), stock, 0).Err()
}

// ResetStock 管理员重置商品库存时同步重置 Redis 库存并清空旧的预扣去重 Hash。
func (r *RedisSeckillStock) ResetStock(ctx context.Context, productID int64, stock int32) error {
	pipe := r.client.TxPipeline()
	pipe.Set(ctx, seckillStockKey(productID), stock, 0)
	pipe.Del(ctx, seckillDedupKey(productID))
	_, err := pipe.Exec(ctx)
	return err
}

// GetStock 读取当前 Redis 剩余库存（用于对账接口观测）。
func (r *RedisSeckillStock) GetStock(ctx context.Context, productID int64) (int64, bool, error) {
	raw, err := r.client.Get(ctx, seckillStockKey(productID)).Result()
	if errors.Is(err, redis.Nil) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	val, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, false, err
	}
	return val, true, nil
}
