package cache

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/redis/go-redis/v9"
)

// DefaultRedisAddr 与 infra/docker-compose.yml 保持 100% 一致（宿主机 6379）。
const DefaultRedisAddr = "localhost:6379"

// ResolveRedisAddr 优先读取显式入参，其次读取环境变量 LAB03_REDIS_ADDR，最后回退本地默认值。
func ResolveRedisAddr(explicit string) string {
	if explicit != "" {
		return explicit
	}
	if v := os.Getenv("LAB03_REDIS_ADDR"); v != "" {
		return v
	}
	return DefaultRedisAddr
}

// NewRedisClient 创建生产级 go-redis/v9 客户端。
// 为什么不直接用默认空配置？因为默认超时和连接池参数在高并发或网络抖动时极易诱发级联雪崩，
// 显式配置 Dial/Read/Write 超时 + 启动期 Ping 校验是后端基本功。
func NewRedisClient(ctx context.Context, addr string) (*redis.Client, error) {
	rdb := redis.NewClient(&redis.Options{
		Addr:         addr,
		PoolSize:     30,
		MinIdleConns: 5,
		DialTimeout:  2 * time.Second,
		ReadTimeout:  1 * time.Second,
		WriteTimeout: 1 * time.Second,
		PoolTimeout:  2 * time.Second,
	})

	pingCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := rdb.Ping(pingCtx).Err(); err != nil {
		_ = rdb.Close()
		return nil, fmt.Errorf("ping redis (%s): %w", addr, err)
	}
	return rdb, nil
}
