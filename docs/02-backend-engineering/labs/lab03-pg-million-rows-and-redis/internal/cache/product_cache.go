package cache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"golang.org/x/sync/singleflight"
)

var (
	// ErrNotFound 表示底层数据库（数据源）中不存在该记录。
	ErrNotFound = errors.New("product not found")
	// ErrCacheMiss 表示缓存层未命中（区别于“命中了空值占位符”）。
	ErrCacheMiss = errors.New("cache miss")
)

const nullSentinel = "__NULL__"

// Product 表示商品详情实体。
type Product struct {
	ID         int64  `json:"id"`
	SKU        string `json:"sku"`
	Name       string `json:"name"`
	PriceCents int64  `json:"price_cents"`
}

// ProductStore 定义数据源最小接口（消费方定义小接口原则）。
type ProductStore interface {
	GetProduct(ctx context.Context, id int64) (*Product, error)
	UpdateProductPrice(ctx context.Context, id int64, priceCents int64) error
}

// KVStore 抽象最小缓存读写接口，便于真实 Redis 与纯内存单测无缝切换。
type KVStore interface {
	Get(ctx context.Context, key string) (string, error)
	Set(ctx context.Context, key string, val string, ttl time.Duration) error
	Del(ctx context.Context, keys ...string) error
}

// RedisKVStore 基于 go-redis/v9 的生产实现。
type RedisKVStore struct {
	client *redis.Client
}

// NewRedisKVStore 包装 *redis.Client。
func NewRedisKVStore(client *redis.Client) *RedisKVStore {
	return &RedisKVStore{client: client}
}

func (r *RedisKVStore) Get(ctx context.Context, key string) (string, error) {
	val, err := r.client.Get(ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		return "", ErrCacheMiss
	}
	if err != nil {
		return "", err
	}
	return val, nil
}

func (r *RedisKVStore) Set(ctx context.Context, key string, val string, ttl time.Duration) error {
	return r.client.Set(ctx, key, val, ttl).Err()
}

func (r *RedisKVStore) Del(ctx context.Context, keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	return r.client.Del(ctx, keys...).Err()
}

// WarmupPipeline 演示 Redis Pipeline 批量预热：将 N 次 SET 打包为 1 次网络往返（RTT）。
func (r *RedisKVStore) WarmupPipeline(ctx context.Context, prefix string, products []Product, baseTTL, jitter time.Duration) error {
	pipe := r.client.Pipeline()
	for _, p := range products {
		raw, err := json.Marshal(p)
		if err != nil {
			return fmt.Errorf("marshal product %d: %w", p.ID, err)
		}
		pipe.Set(ctx, fmt.Sprintf("%s:%d", prefix, p.ID), string(raw), WithTTLJitter(baseTTL, jitter))
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("exec warmup pipeline: %w", err)
	}
	return nil
}

// WithTTLJitter 为基础 TTL 增加 [0, maxJitter] 的随机抖动，防止批量热点 Key 在同一秒集体过期引发缓存雪崩。
func WithTTLJitter(base, maxJitter time.Duration) time.Duration {
	if maxJitter <= 0 {
		return base
	}
	return base + time.Duration(rand.Int64N(int64(maxJitter)+1))
}

// ProductService 演示“裸 Cache-Aside”与“生产级三防（防穿透/防击穿/防雪崩）Cache-Aside”的鲜明对比。
type ProductService struct {
	kv        KVStore
	store     ProductStore
	keyPrefix string
	baseTTL   time.Duration
	ttlJitter time.Duration
	nullTTL   time.Duration
	sfGroup   singleflight.Group
}

// NewProductService 创建商品缓存服务。
func NewProductService(kv KVStore, store ProductStore, keyPrefix string) *ProductService {
	if keyPrefix == "" {
		keyPrefix = "lab03:product"
	}
	return &ProductService{
		kv:        kv,
		store:     store,
		keyPrefix: keyPrefix,
		baseTTL:   5 * time.Minute,
		ttlJitter: 60 * time.Second,
		nullTTL:   30 * time.Second,
	}
}

func (s *ProductService) cacheKey(id int64) string {
	return fmt.Sprintf("%s:%d", s.keyPrefix, id)
}

// GetProductNaive ❌ 反例：最朴素的 Cache-Aside 实现。
// 它存在两大上线必炸隐患：
//  1. 缓存穿透：恶意查询不存在的 id（如 -999），缓存永远不写空值，100% 穿透直打数据库；
//  2. 缓存击穿：1 个爆款热点 Key 刚过期时，200 个并发请求全部判定 Miss，同时涌向数据库回源！
func (s *ProductService) GetProductNaive(ctx context.Context, id int64) (*Product, error) {
	key := s.cacheKey(id)
	raw, err := s.kv.Get(ctx, key)
	if err == nil {
		var p Product
		if unmarshalErr := json.Unmarshal([]byte(raw), &p); unmarshalErr == nil {
			return &p, nil
		}
	}

	p, err := s.store.GetProduct(ctx, id)
	if err != nil {
		return nil, err
	}
	if b, marshalErr := json.Marshal(p); marshalErr == nil {
		// ❌ 固定 TTL 无随机抖动，批量写入时存在雪崩隐患
		_ = s.kv.Set(ctx, key, string(b), s.baseTTL)
	}
	return p, nil
}

// GetProductProtected ✅ 生产级三防 Cache-Aside 实现：
//  1. 防穿透（Penetration）：DB 明确返回 ErrNotFound 时，写入短 TTL（带抖动）的 "__NULL__" 空值占位符；
//  2. 防击穿（Breakdown）：用 singleflight.Group 将同一进程内并发回源同一 Key 的 N 个请求合并为 1 次 DB 查询；
//  3. 防雪崩（Avalanche）：所有写入 TTL 统一叠加随机抖动，错峰过期。
func (s *ProductService) GetProductProtected(ctx context.Context, id int64) (*Product, error) {
	key := s.cacheKey(id)

	// Step 1: 优先读缓存
	raw, err := s.kv.Get(ctx, key)
	if err == nil {
		if raw == nullSentinel {
			// 命中空值占位符：直接拦截，保护数据库！
			return nil, ErrNotFound
		}
		var p Product
		if unmarshalErr := json.Unmarshal([]byte(raw), &p); unmarshalErr == nil {
			return &p, nil
		}
	}

	// Step 2: 未命中（或 Redis 短暂故障降级），通过 singleflight 合并同 Key 并发回源。
	// 注意：singleflight 回调内使用 context.WithoutCancel(ctx) + 独立短超时，
	// 防止“第一个发起请求的客户端中途断连取消”，连坐拖死后面 199 个正在等待结果的无辜请求！
	v, err, _ := s.sfGroup.Do(key, func() (any, error) {
		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()

		p, dbErr := s.store.GetProduct(loadCtx, id)
		if errors.Is(dbErr, ErrNotFound) {
			// 写入短 TTL 空值占位符防穿透（带抖动）
			_ = s.kv.Set(loadCtx, key, nullSentinel, WithTTLJitter(s.nullTTL, 10*time.Second))
			return nil, ErrNotFound
		}
		if dbErr != nil {
			return nil, dbErr
		}
		if b, marshalErr := json.Marshal(p); marshalErr == nil {
			_ = s.kv.Set(loadCtx, key, string(b), WithTTLJitter(s.baseTTL, s.ttlJitter))
		}
		return p, nil
	})
	if err != nil {
		return nil, err
	}
	// 返回值拷贝，避免多个共享 singleflight 结果的调用方互相修改指针字段造成 Data Race！
	src := v.(*Product)
	copied := *src
	return &copied, nil
}

// UpdateProductPrice 演示 Cache-Aside 写路径标准顺序：先更新数据库，再删除缓存（绝不“先删缓存再改 DB”，也尽量不“改 DB 后直接写缓存”）。
func (s *ProductService) UpdateProductPrice(ctx context.Context, id int64, priceCents int64) error {
	if err := s.store.UpdateProductPrice(ctx, id, priceCents); err != nil {
		return fmt.Errorf("update db price: %w", err)
	}
	if err := s.kv.Del(ctx, s.cacheKey(id)); err != nil {
		// 缓存删除失败时记录告警；有 TTL 兜底，但生产高一致性场景可通过异步重试/Binlog 订阅补偿。
		return fmt.Errorf("invalidate cache key %s: %w", s.cacheKey(id), err)
	}
	return nil
}

// MemoryKVStore 线程安全的纯内存 KV 实现，用于离线单元测试与 -race 竞态验证。
type MemoryKVStore struct {
	mu    sync.RWMutex
	items map[string]memEntry
}

type memEntry struct {
	val      string
	expireAt time.Time
}

func NewMemoryKVStore() *MemoryKVStore {
	return &MemoryKVStore{items: make(map[string]memEntry)}
}

func (m *MemoryKVStore) Get(_ context.Context, key string) (string, error) {
	m.mu.RLock()
	entry, ok := m.items[key]
	m.mu.RUnlock()
	if !ok {
		return "", ErrCacheMiss
	}
	if !entry.expireAt.IsZero() && time.Now().After(entry.expireAt) {
		m.mu.Lock()
		delete(m.items, key)
		m.mu.Unlock()
		return "", ErrCacheMiss
	}
	return entry.val, nil
}

func (m *MemoryKVStore) Set(_ context.Context, key string, val string, ttl time.Duration) error {
	var exp time.Time
	if ttl > 0 {
		exp = time.Now().Add(ttl)
	}
	m.mu.Lock()
	m.items[key] = memEntry{val: val, expireAt: exp}
	m.mu.Unlock()
	return nil
}

func (m *MemoryKVStore) Del(_ context.Context, keys ...string) error {
	m.mu.Lock()
	for _, k := range keys {
		delete(m.items, k)
	}
	m.mu.Unlock()
	return nil
}
