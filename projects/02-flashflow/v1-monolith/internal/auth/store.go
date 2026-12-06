package auth

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	refreshKeyPrefix   = "flashflow:v1:auth:refresh:"
	blacklistKeyPrefix = "flashflow:v1:auth:blacklist:"
)

// RedisTokenStore 基于 Redis 7 存储 Refresh Token 白名单与 Access Token 剩余寿命黑名单。
type RedisTokenStore struct {
	client *redis.Client
}

// NewRedisTokenStore 构造 Redis 令牌存储实现。
func NewRedisTokenStore(client *redis.Client) *RedisTokenStore {
	return &RedisTokenStore{client: client}
}

func (s *RedisTokenStore) SaveRefreshToken(ctx context.Context, jti string, userID int64, ttl time.Duration) error {
	return s.client.Set(ctx, refreshKeyPrefix+jti, strconv.FormatInt(userID, 10), ttl).Err()
}

// ConsumeRefreshToken 使用 Redis 6.2+ 的 GETDEL 命令原子完成“读取 + 删除”，
// 防止两个并发刷新请求同时拿着同一个 Refresh Token 换出两套合法令牌！
func (s *RedisTokenStore) ConsumeRefreshToken(ctx context.Context, jti string) (int64, bool, error) {
	val, err := s.client.GetDel(ctx, refreshKeyPrefix+jti).Result()
	if errors.Is(err, redis.Nil) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("redis getdel refresh token: %w", err)
	}
	uid, err := strconv.ParseInt(val, 10, 64)
	if err != nil {
		return 0, false, fmt.Errorf("parse refresh token uid: %w", err)
	}
	return uid, true, nil
}

func (s *RedisTokenStore) BlacklistAccessToken(ctx context.Context, jti string, ttl time.Duration) error {
	return s.client.Set(ctx, blacklistKeyPrefix+jti, "1", ttl).Err()
}

func (s *RedisTokenStore) IsAccessBlacklisted(ctx context.Context, jti string) (bool, error) {
	n, err := s.client.Exists(ctx, blacklistKeyPrefix+jti).Result()
	if err != nil {
		return false, fmt.Errorf("redis exists blacklist token: %w", err)
	}
	return n > 0, nil
}

// MemoryTokenStore 纯内存并发安全实现，仅供零依赖单元测试使用。
type MemoryTokenStore struct {
	mu        sync.Mutex
	refreshes map[string]memRefreshEntry
	blacklist map[string]time.Time
}

type memRefreshEntry struct {
	userID int64
	exp    time.Time
}

func NewMemoryTokenStore() *MemoryTokenStore {
	return &MemoryTokenStore{
		refreshes: make(map[string]memRefreshEntry),
		blacklist: make(map[string]time.Time),
	}
}

func (m *MemoryTokenStore) SaveRefreshToken(_ context.Context, jti string, userID int64, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.refreshes[jti] = memRefreshEntry{userID: userID, exp: time.Now().Add(ttl)}
	return nil
}

func (m *MemoryTokenStore) ConsumeRefreshToken(_ context.Context, jti string) (int64, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, ok := m.refreshes[jti]
	if !ok {
		return 0, false, nil
	}
	delete(m.refreshes, jti)
	if time.Now().After(entry.exp) {
		return 0, false, nil
	}
	return entry.userID, true, nil
}

func (m *MemoryTokenStore) BlacklistAccessToken(_ context.Context, jti string, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.blacklist[jti] = time.Now().Add(ttl)
	return nil
}

func (m *MemoryTokenStore) IsAccessBlacklisted(_ context.Context, jti string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	exp, ok := m.blacklist[jti]
	if !ok {
		return false, nil
	}
	if time.Now().After(exp) {
		delete(m.blacklist, jti)
		return false, nil
	}
	return true, nil
}
