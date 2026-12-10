package resilience

import (
	"context"
	"time"

	"golang.org/x/sync/singleflight"
)

// SafeSingleflight 是生产级防缓存击穿合并器，重点解决裸用 singleflight.Group 的三大隐蔽坑：
//  1. 首请求取消连坐坑：内部用 context.WithoutCancel(ctx) + 独立后台超时，避免用户 A 关掉网页导致合并等待的 99 个用户一起报错；
//  2. 返回值共享指针 Data Race 坑：通过泛型值类型 T 约束（调用方传结构体值或主动深拷贝），杜绝多协程并发改写同一对象；
//  3. 慢等待卡死当前请求坑：使用 DoChan + select 监听当前调用方自己的 ctx.Done()，谁超时谁先体面撤退。
type SafeSingleflight[T any] struct {
	group       singleflight.Group
	loadTimeout time.Duration
}

// NewSafeSingleflight 创建带独立回源超时保护的泛型单飞合并器。
func NewSafeSingleflight[T any](loadTimeout time.Duration) *SafeSingleflight[T] {
	if loadTimeout <= 0 {
		loadTimeout = 3 * time.Second
	}
	return &SafeSingleflight[T]{
		loadTimeout: loadTimeout,
	}
}

// Do 合并同一时刻对相同 key 的并发回源调用。
// 返回值：结果值、是否命中了合并共享（shared）、错误。
func (s *SafeSingleflight[T]) Do(ctx context.Context, key string, fn func(loadCtx context.Context) (T, error)) (T, bool, error) {
	var zero T

	// 关键：使用 DoChan 而不是 Do，让当前请求在等待合并结果期间依然能响应自己的 ctx 超时/取消
	ch := s.group.DoChan(key, func() (any, error) {
		// 关键：剥离首个触发请求的取消信号（但保留 TraceID 等 Value），叠加独立有界超时防止永久挂死
		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.loadTimeout)
		defer cancel()

		val, err := fn(loadCtx)
		if err != nil {
			// 如果本次回源失败，尽早 Forget 允许后续请求立刻重新尝试，避免错误结果被短时间继续复用
			s.group.Forget(key)
			return zero, err
		}
		return val, nil
	})

	select {
	case <-ctx.Done():
		// 只有当前调用方自己超时退出，后台那一次真正的回源继续为其余等待者服务！
		return zero, false, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return zero, res.Shared, res.Err
		}
		return res.Val.(T), res.Shared, nil
	}
}
