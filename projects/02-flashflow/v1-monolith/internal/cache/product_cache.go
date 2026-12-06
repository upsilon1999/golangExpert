package cache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/redis/go-redis/v9"

	"example.com/flashflow-v1/internal/domain"
)

const (
	productKeyPrefix = "flashflow:v1:product:"
	nullSentinel     = "__NULL__"
)

// LookupStatus 表示商品缓存查询的三态结果，便于精准区分“命中商品 / 命中防穿透空值 / 未命中”。
type LookupStatus int

const (
	LookupMiss LookupStatus = iota
	LookupHit
	LookupNullHit
)

// KVClient 最小化 Redis 操作接口，让缓存层可以在零 Docker 环境下做完整单元测试。
type KVClient interface {
	Get(ctx context.Context, key string) *redis.StringCmd
	Set(ctx context.Context, key string, value any, expiration time.Duration) *redis.StatusCmd
	Del(ctx context.Context, keys ...string) *redis.IntCmd
}

// ProductCache 实现 Stage 2B 讲授的 Cache-Aside + Null Cache（防穿透）+ 随机 TTL 抖动（防雪崩）。
type ProductCache struct {
	client   KVClient
	baseTTL  time.Duration
	nullTTL  time.Duration
}

// NewProductCache 构造商品缓存适配器。
func NewProductCache(client KVClient, baseTTL, nullTTL time.Duration) *ProductCache {
	if baseTTL <= 0 {
		baseTTL = 60 * time.Second
	}
	if nullTTL <= 0 {
		nullTTL = 15 * time.Second
	}
	return &ProductCache{
		client:  client,
		baseTTL: baseTTL,
		nullTTL: nullTTL,
	}
}

func productCacheKey(productID int64) string {
	return fmt.Sprintf("%s%d", productKeyPrefix, productID)
}

// Get 读取商品缓存，支持识别空值占位符（防缓存穿透）。
func (c *ProductCache) Get(ctx context.Context, productID int64) (domain.ProductWithStock, LookupStatus, error) {
	if c == nil || c.client == nil {
		return domain.ProductWithStock{}, LookupMiss, nil
	}
	raw, err := c.client.Get(ctx, productCacheKey(productID)).Result()
	if errors.Is(err, redis.Nil) {
		return domain.ProductWithStock{}, LookupMiss, nil
	}
	if err != nil {
		return domain.ProductWithStock{}, LookupMiss, fmt.Errorf("redis get product %d: %w", productID, err)
	}
	if raw == nullSentinel {
		return domain.ProductWithStock{}, LookupNullHit, nil
	}
	var item domain.ProductWithStock
	if err := json.Unmarshal([]byte(raw), &item); err != nil {
		return domain.ProductWithStock{}, LookupMiss, fmt.Errorf("unmarshal cached product %d: %w", productID, err)
	}
	return item, LookupHit, nil
}

// Set 回写商品缓存，并自动叠加 [0, 20%] 的随机 TTL 抖动防止批量商品同时过期引发缓存雪崩。
func (c *ProductCache) Set(ctx context.Context, item domain.ProductWithStock) error {
	if c == nil || c.client == nil {
		return nil
	}
	raw, err := json.Marshal(item)
	if err != nil {
		return fmt.Errorf("marshal product %d: %w", item.ID, err)
	}
	jitter := time.Duration(rand.Int64N(int64(c.baseTTL/5 + 1)))
	return c.client.Set(ctx, productCacheKey(item.ID), raw, c.baseTTL+jitter).Err()
}

// SetNull 对数据库查无此物的商品 ID 写入短 TTL 空值标记，拦截恶意随机 ID 缓存穿透攻击。
func (c *ProductCache) SetNull(ctx context.Context, productID int64) error {
	if c == nil || c.client == nil {
		return nil
	}
	return c.client.Set(ctx, productCacheKey(productID), nullSentinel, c.nullTTL).Err()
}

// Delete 遵循 Cache-Aside 写后失效原则：商品库存变动或重置后主动删除旧缓存。
func (c *ProductCache) Delete(ctx context.Context, productID int64) error {
	if c == nil || c.client == nil {
		return nil
	}
	return c.client.Del(ctx, productCacheKey(productID)).Err()
}
