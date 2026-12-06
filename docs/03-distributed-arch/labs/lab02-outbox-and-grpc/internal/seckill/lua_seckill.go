package seckill

import (
	"context"
	"errors"
	"fmt"

	"github.com/redis/go-redis/v9"
)

// SeckillCode 定义 Lua 秒杀脚本的原子返回码（避免字符串比对带来的解析开销）。
type SeckillCode int64

const (
	CodeSuccess          SeckillCode = 1  // 预扣成功，获得下单资格
	CodeStockNotFound    SeckillCode = -1 // 商品库存 Key 未预热
	CodeInsufficient     SeckillCode = -2 // 库存不足
	CodeDuplicateUser    SeckillCode = -3 // 该用户已抢购过（一人一单限购）
	CodeInvalidQuantity  SeckillCode = -4 // 非法购买数量
)

func (c SeckillCode) String() string {
	switch c {
	case CodeSuccess:
		return "SUCCESS"
	case CodeStockNotFound:
		return "STOCK_NOT_FOUND"
	case CodeInsufficient:
		return "INSUFFICIENT_STOCK"
	case CodeDuplicateUser:
		return "DUPLICATE_USER"
	case CodeInvalidQuantity:
		return "INVALID_QUANTITY"
	default:
		return fmt.Sprintf("UNKNOWN(%d)", int64(c))
	}
}

// seckillDeductScript 使用 redis.NewScript 封装：
// go-redis 会自动优先使用 EVALSHA（只传 40 字节 SHA1 摘要，省网络带宽），
// 若 Redis 重启导致脚本缓存丢失返回 NOSCRIPT，会自动降级执行 EVAL 并重新缓存。
//
// KEYS[1]: 库存 Key，例如 "seckill:stock:SKU-1001"
// KEYS[2]: 已抢购用户集合 Key，例如 "seckill:buyers:SKU-1001"
// ARGV[1]: userID
// ARGV[2]: quantity（正整数）
//
// 【重要架构约束】：脚本中严禁拼接业务参数字符串（如把 userID 写进脚本源码），
// 所有动态变量必须通过 KEYS / ARGV 传入，否则每个请求都会生成一份新的 Lua 脚本缓存，直接打爆 Redis 内存！
var seckillDeductScript = redis.NewScript(`
local stockKey = KEYS[1]
local buyersKey = KEYS[2]
local userID = ARGV[1]
local qty = tonumber(ARGV[2])

if (not qty) or (qty <= 0) then
    return -4
end

-- 1. 一人一单防重检查（原子执行，杜绝并发连点绕过）
if redis.call("SISMEMBER", buyersKey, userID) == 1 then
    return -3
end

-- 2. 读取当前库存
local current = redis.call("GET", stockKey)
if not current then
    return -1
end

-- 3. 库存充足性校验
if tonumber(current) < qty then
    return -2
end

-- 4. 原子扣减库存 + 记录已购用户（两步在 Redis 单线程中不可分割）
redis.call("DECRBY", stockKey, qty)
redis.call("SADD", buyersKey, userID)
return 1
`)

// seckillRollbackScript 用于“Redis 预扣成功但后续 PostgreSQL 写订单事务失败”时的逆向补偿回补。
// 必须先判断 userID 确实在 buyers 集合里才加回库存，确保补偿本身严格幂等！
var seckillRollbackScript = redis.NewScript(`
local stockKey = KEYS[1]
local buyersKey = KEYS[2]
local userID = ARGV[1]
local qty = tonumber(ARGV[2])

if redis.call("SREM", buyersKey, userID) == 1 then
    redis.call("INCRBY", stockKey, qty)
    return 1
end
return 0
`)

// RedisSeckillEngine 封装基于真实 Redis 7 的原子秒杀预扣引擎。
type RedisSeckillEngine struct {
	rdb *redis.Client
}

func NewRedisSeckillEngine(rdb *redis.Client) *RedisSeckillEngine {
	return &RedisSeckillEngine{rdb: rdb}
}

func StockKey(skuID string) string  { return "seckill:stock:" + skuID }
func BuyersKey(skuID string) string { return "seckill:buyers:" + skuID }

// InitStock 预热秒杀商品库存并清空历史抢购名单。
func (e *RedisSeckillEngine) InitStock(ctx context.Context, skuID string, stock int) error {
	pipe := e.rdb.TxPipeline()
	pipe.Set(ctx, StockKey(skuID), stock, 0)
	pipe.Del(ctx, BuyersKey(skuID))
	_, err := pipe.Exec(ctx)
	return err
}

// DeductAtomic 使用 Lua 脚本在 Redis 服务端单线程原子完成“查重 + 判库存 + 扣减 + 记名”。
func (e *RedisSeckillEngine) DeductAtomic(ctx context.Context, skuID, userID string, qty int) (SeckillCode, error) {
	res, err := seckillDeductScript.Run(
		ctx,
		e.rdb,
		[]string{StockKey(skuID), BuyersKey(skuID)},
		userID,
		qty,
	).Int64()
	if err != nil {
		return 0, fmt.Errorf("run seckill lua script: %w", err)
	}
	return SeckillCode(res), nil
}

// RollbackAtomic 当下游 PostgreSQL 事务失败时，幂等回补 Redis 预扣库存。
func (e *RedisSeckillEngine) RollbackAtomic(ctx context.Context, skuID, userID string, qty int) (bool, error) {
	res, err := seckillRollbackScript.Run(
		ctx,
		e.rdb,
		[]string{StockKey(skuID), BuyersKey(skuID)},
		userID,
		qty,
	).Int64()
	if err != nil {
		return false, fmt.Errorf("run rollback lua script: %w", err)
	}
	return res == 1, nil
}

// DeductNaive 反面教材（❌）：在 Go 进程里拆成 GET → 判断 → DECRBY 两步非原子操作。
// 在高并发下，多个 Goroutine 同时读到 stock=1，全部通过判断并执行 DECRBY，必然导致库存扣成负数（严重超卖）！
func (e *RedisSeckillEngine) DeductNaive(ctx context.Context, skuID string, qty int) (bool, error) {
	current, err := e.rdb.Get(ctx, StockKey(skuID)).Int()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return false, nil
		}
		return false, err
	}
	if current < qty {
		return false, nil
	}
	// 竞态时间窗（TOCTOU）就在上面 Get 和下面 DecrBy 之间！
	if err := e.rdb.DecrBy(ctx, StockKey(skuID), int64(qty)).Err(); err != nil {
		return false, err
	}
	return true, nil
}
