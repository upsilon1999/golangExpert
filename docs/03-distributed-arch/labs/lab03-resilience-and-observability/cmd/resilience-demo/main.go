package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/golangExpert/lab03-resilience-and-observability/internal/resilience"
)

func main() {
	fmt.Println("======================================================================")
	fmt.Println("Lab 03 — 高可用稳定性五大核心模式一键演示（无需 Docker，纯 Go 本地验证）")
	fmt.Println("======================================================================")

	demoTokenBucket()
	demoCircuitBreaker()
	demoSafeSingleflight()
	demoRetryWithJitter()
	demoErrgroupFanout()
}

func demoTokenBucket() {
	fmt.Println("\n[1/5] 单机令牌桶限流（rps=2, burst=3）")
	limiter := resilience.NewLocalTokenBucket(2, 3, time.Minute)
	for i := 1; i <= 5; i++ {
		allowed := limiter.Allow("user:1001")
		fmt.Printf("  瞬时请求 #%d -> allowed=%v\n", i, allowed)
	}
}

func demoCircuitBreaker() {
	fmt.Println("\n[2/5] 三态熔断器（CLOSED -> OPEN -> HALF-OPEN -> CLOSED）")
	cb := resilience.NewCircuitBreaker(resilience.BreakerConfig{
		Name:             "inventory-rpc",
		MinRequests:      4,
		FailureRatio:     0.5,
		OpenTimeout:      120 * time.Millisecond,
		HalfOpenMaxProbe: 2,
		OnStateChange: func(name string, from, to resilience.BreakerState) {
			fmt.Printf("  ⚡ 状态切换 [%s]: %s -> %s\n", name, from, to)
		},
	})

	// 模拟 2 成功 + 2 失败触发跳闸
	for i := 1; i <= 4; i++ {
		err := cb.Execute(func() error {
			if i >= 3 {
				return errors.New("rpc timeout")
			}
			return nil
		})
		fmt.Printf("  调用 #%d -> err=%v, 当前状态=%s\n", i, err, cb.State())
	}

	// 熔断期直接快速失败（耗时微秒级，根本不打下游）
	err := cb.Execute(func() error { return nil })
	fmt.Printf("  熔断期调用 -> 快速失败 err=%v\n", err)

	// 等待冷却期结束进入半开态，连续 2 次探针成功自动恢复
	time.Sleep(150 * time.Millisecond)
	fmt.Printf("  冷却期后状态=%s\n", cb.State())
	for p := 1; p <= 2; p++ {
		_ = cb.Execute(func() error { return nil })
		fmt.Printf("  半开探针 #%d 成功 -> 当前状态=%s\n", p, cb.State())
	}
}

func demoSafeSingleflight() {
	fmt.Println("\n[3/5] SafeSingleflight 防缓存击穿 + 首请求取消不连坐")
	sf := resilience.NewSafeSingleflight[string](time.Second)
	var dbHits atomic.Int32

	loader := func(loadCtx context.Context) (string, error) {
		dbHits.Add(1)
		select {
		case <-loadCtx.Done():
			return "", loadCtx.Err()
		case <-time.After(60 * time.Millisecond):
			return "SKU-4090:stock=99", nil
		}
	}

	const concurrency = 50
	var wg sync.WaitGroup
	var okCount atomic.Int32

	// 第 1 个请求 15ms 后就主动取消，其余 49 个并发请求不受影响
	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ctx := context.Background()
			if idx == 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 15*time.Millisecond)
				defer cancel()
			}
			val, _, err := sf.Do(ctx, "hot:sku:4090", loader)
			if err == nil && val != "" {
				okCount.Add(1)
			}
		}(i)
	}
	wg.Wait()
	fmt.Printf("  并发请求总数=%d | 首请求中途取消=1 | 其余成功返回=%d | 实际打到 DB 次数=%d（防击穿拦截率 %.1f%%）\n",
		concurrency, okCount.Load(), dbHits.Load(), float64(concurrency-int(dbHits.Load()))/float64(concurrency)*100)
}

func demoRetryWithJitter() {
	fmt.Println("\n[4/5] 指数退避 + Full Jitter 安全重试")
	start := time.Now()
	err := resilience.RetryWithJitter(context.Background(), resilience.RetryConfig{
		MaxAttempts: 4,
		BaseDelay:   25 * time.Millisecond,
		MaxDelay:    200 * time.Millisecond,
	}, func(_ context.Context, attempt int) error {
		fmt.Printf("  第 %d 次尝试（已耗时 %v）\n", attempt, time.Since(start).Round(time.Millisecond))
		if attempt < 3 {
			return errors.New("503 service unavailable")
		}
		return nil
	})
	fmt.Printf("  最终结果 err=%v（第 3 次重试成功）\n", err)
}

type demoDeps struct{}

func (demoDeps) FetchBaseInfo(ctx context.Context, _ string) (string, int64, error) {
	time.Sleep(80 * time.Millisecond)
	return "Go Architecture Handbook", 9900, nil
}
func (demoDeps) FetchInventory(ctx context.Context, _ string) (int, error) {
	time.Sleep(60 * time.Millisecond)
	return 128, nil
}
func (demoDeps) FetchRecommendations(ctx context.Context, _ string) ([]string, error) {
	time.Sleep(90 * time.Millisecond)
	return nil, errors.New("recommendation engine 504 timeout")
}

func demoErrgroupFanout() {
	fmt.Println("\n[5/5] errgroup 并发扇出（80ms + 60ms + 90ms）+ 弱依赖优雅降级")
	t1 := time.Now()
	_, _ = resilience.FetchProductDetailSerial(context.Background(), demoDeps{}, "SKU-BOOK")
	dSerial := time.Since(t1).Round(time.Millisecond)

	t2 := time.Now()
	detail, err := resilience.FetchProductDetailFanout(context.Background(), demoDeps{}, "SKU-BOOK", 3)
	dFanout := time.Since(t2).Round(time.Millisecond)

	fmt.Printf("  串行总耗时=%v vs 并发扇出总耗时=%v | err=%v | 推荐弱依赖已降级=%v | 主数据正常返回=%q(库存=%d)\n",
		dSerial, dFanout, err, detail.DegradedRecs, detail.ProductName, detail.Stock)
}
