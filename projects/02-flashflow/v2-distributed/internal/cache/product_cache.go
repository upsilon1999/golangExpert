package cache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/redis/go-redis/v9"

	"example.com/flashflow-v2/internal/domain"
)

const (
	productKeyPrefix = "flashflow:v2:product:"
	nullSentinel     = "__NULL__"
)

type LookupStatus int

const (
	LookupMiss LookupStatus = iota
	LookupHit
	LookupNullHit
)

type KVClient interface {
	Get(ctx context.Context, key string) *redis.StringCmd
	Set(ctx context.Context, key string, value any, expiration time.Duration) *redis.StatusCmd
	Del(ctx context.Context, keys ...string) *redis.IntCmd
}

// ProductCache 实现 Cache-Aside + Null Cache（防穿透）+ 随机 TTL 抖动（防雪崩）。
type ProductCache struct {
	client  KVClient
	baseTTL time.Duration
	nullTTL time.Duration
}

func NewProductCache(client KVClient, baseTTL, nullTTL time.Duration) *ProductCache {
	if baseTTL <= 0 {
		baseTTL = 60 * time.Second
	}
	if nullTTL <= 0 {
		nullTTL = 15 * time.Second
	}
	return &ProductCache{client: client, baseTTL: baseTTL, nullTTL: nullTTL}
}

func productCacheKey(productID int64) string {
	return fmt.Sprintf("%s%d", productKeyPrefix, productID)
}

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

func (c *ProductCache) SetNull(ctx context.Context, productID int64) error {
	if c == nil || c.client == nil {
		return nil
	}
	return c.client.Set(ctx, productCacheKey(productID), nullSentinel, c.nullTTL).Err()
}

func (c *ProductCache) Delete(ctx context.Context, productID int64) error {
	if c == nil || c.client == nil {
		return nil
	}
	return c.client.Del(ctx, productCacheKey(productID)).Err()
}
