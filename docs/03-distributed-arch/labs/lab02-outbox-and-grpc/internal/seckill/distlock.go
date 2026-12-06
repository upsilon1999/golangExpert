package seckill

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

var (
	ErrLockNotAcquired = errors.New("distributed lock already held by another owner")
	ErrLockNotOwned    = errors.New("lock expired or owned by another holder; refused to delete")
)

// unlockScript 原子校验并删除锁：只有当锁的 Value 等于当前持有者的唯一 token 时才允许 DEL，
// 彻底杜绝“业务超时锁已过期被他人抢走，原持有者醒来后把别人的锁误删”的致命事故。
var unlockScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then
    return redis.call("DEL", KEYS[1])
end
return 0
`)

// renewScript Watchdog 续期脚本：仅当锁仍归本持有者所有时才重置过期时间（PEXPIRE）。
var renewScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then
    return redis.call("PEXPIRE", KEYS[1], ARGV[2])
end
return 0
`)

// RedisLock 生产级 Redis 分布式锁（SET NX PX + 唯一 Token + Lua 原子解锁 + 可选 Watchdog 自动续期）。
type RedisLock struct {
	rdb   *redis.Client
	key   string
	token string
	ttl   time.Duration

	mu         sync.Mutex
	stopWatch  context.CancelFunc
	watchDone  chan struct{}
}

// AcquireRedisLock 尝试原子抢占分布式锁。
// 若 enableWatchdog 为 true，会在后台启动续期协程，每 ttl/3 续期一次，并在 Unlock 时自动优雅退出（防泄漏）。
func AcquireRedisLock(ctx context.Context, rdb *redis.Client, key string, ttl time.Duration, enableWatchdog bool) (*RedisLock, error) {
	if ttl <= 0 {
		return nil, errors.New("lock ttl must be positive")
	}
	token, err := randomToken()
	if err != nil {
		return nil, fmt.Errorf("generate lock token: %w", err)
	}

	// 单条原子命令 SET key token NX PX ttl：杜绝“SETNX 后进程崩溃导致没设 TTL 永久死锁”
	ok, err := rdb.SetNX(ctx, key, token, ttl).Result()
	if err != nil {
		return nil, fmt.Errorf("redis setnx: %w", err)
	}
	if !ok {
		return nil, ErrLockNotAcquired
	}

	lock := &RedisLock{
		rdb:   rdb,
		key:   key,
		token: token,
		ttl:   ttl,
	}
	if enableWatchdog {
		lock.startWatchdog()
	}
	return lock, nil
}

func (l *RedisLock) Token() string { return l.token }

func (l *RedisLock) startWatchdog() {
	watchCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	l.mu.Lock()
	l.stopWatch = cancel
	l.watchDone = done
	l.mu.Unlock()

	interval := l.ttl / 3
	if interval < 20*time.Millisecond {
		interval = 20 * time.Millisecond
	}

	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-watchCtx.Done():
				return
			case <-ticker.C:
				renewCtx, rCancel := context.WithTimeout(watchCtx, interval)
				ok, err := renewScript.Run(renewCtx, l.rdb, []string{l.key}, l.token, l.ttl.Milliseconds()).Int64()
				rCancel()
				// 若锁已不再属于自己（被主动释放或异常丢失），立即退出看门狗防空转泄漏
				if err != nil || ok == 0 {
					return
				}
			}
		}
	}()
}

// Unlock 停止看门狗并执行 Lua 原子解锁。
func (l *RedisLock) Unlock(ctx context.Context) error {
	l.mu.Lock()
	stop := l.stopWatch
	done := l.watchDone
	l.stopWatch = nil
	l.watchDone = nil
	l.mu.Unlock()

	if stop != nil {
		stop()
		<-done // 等待看门狗彻底退出，确保零 Goroutine 泄漏
	}

	res, err := unlockScript.Run(ctx, l.rdb, []string{l.key}, l.token).Int64()
	if err != nil {
		return fmt.Errorf("unlock lua script: %w", err)
	}
	if res == 0 {
		return ErrLockNotOwned
	}
	return nil
}

func randomToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
