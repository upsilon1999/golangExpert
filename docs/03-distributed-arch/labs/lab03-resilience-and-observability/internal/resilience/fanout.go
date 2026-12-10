package resilience

import (
	"context"
	"fmt"

	"golang.org/x/sync/errgroup"
)

// ProductDetail 聚合接口返回结果（类似电商商品详情页 BFF 聚合）。
type ProductDetail struct {
	ProductName     string
	PriceCents      int64
	Stock           int
	Recommendations []string
	DegradedRecs    bool // 标记弱依赖“猜你喜欢推荐”是否触发了优雅降级
}

// ProductDeps 定义消费方极小接口，便于并发编排与单元测试解耦。
type ProductDeps interface {
	FetchBaseInfo(ctx context.Context, skuID string) (name string, priceCents int64, err error)
	FetchInventory(ctx context.Context, skuID string) (stock int, err error)
	FetchRecommendations(ctx context.Context, skuID string) ([]string, error)
}

// FetchProductDetailSerial 朴素串行写法：总耗时 = RT1 + RT2 + RT3。
func FetchProductDetailSerial(ctx context.Context, deps ProductDeps, skuID string) (ProductDetail, error) {
	name, price, err := deps.FetchBaseInfo(ctx, skuID)
	if err != nil {
		return ProductDetail{}, fmt.Errorf("fetch base info: %w", err)
	}
	stock, err := deps.FetchInventory(ctx, skuID)
	if err != nil {
		return ProductDetail{}, fmt.Errorf("fetch inventory: %w", err)
	}
	recs, err := deps.FetchRecommendations(ctx, skuID)
	if err != nil {
		// 弱依赖降级为空列表，不拖垮核心页面
		return ProductDetail{
			ProductName:     name,
			PriceCents:      price,
			Stock:           stock,
			Recommendations: []string{},
			DegradedRecs:    true,
		}, nil
	}
	return ProductDetail{
		ProductName:     name,
		PriceCents:      price,
		Stock:           stock,
		Recommendations: recs,
	}, nil
}

// FetchProductDetailFanout 使用 errgroup 并发扇出聚合：总耗时 ≈ max(RT1, RT2, RT3)。
// 架构要点：
//  1. 强依赖（商品基础信息 + 库存）任一失败立即通过 gctx 取消其余在途调用（Fail-Fast）；
//  2. 弱依赖（猜你喜欢推荐）在协程内部消化错误并降级为空切片，绝不 return err 导致误杀主流程；
//  3. 每个协程只写自己专属的局部变量，等 g.Wait() 完成后统一汇总，天然零锁、零 Data Race！
func FetchProductDetailFanout(ctx context.Context, deps ProductDeps, skuID string, concurrencyLimit int) (ProductDetail, error) {
	g, gctx := errgroup.WithContext(ctx)
	if concurrencyLimit > 0 {
		// 显式施加并发上限背压，防止大批量扇出打爆下游连接池
		g.SetLimit(concurrencyLimit)
	}

	var (
		name         string
		price        int64
		stock        int
		recs         []string
		degradedRecs bool
	)

	// 强依赖 1：商品基本信息
	g.Go(func() error {
		var err error
		name, price, err = deps.FetchBaseInfo(gctx, skuID)
		if err != nil {
			return fmt.Errorf("fetch base info: %w", err)
		}
		return nil
	})

	// 强依赖 2：实时库存
	g.Go(func() error {
		var err error
		stock, err = deps.FetchInventory(gctx, skuID)
		if err != nil {
			return fmt.Errorf("fetch inventory: %w", err)
		}
		return nil
	})

	// 弱依赖 3：推荐商品列表（允许失败降级，绝不把错误返给 errgroup 取消主流程！）
	g.Go(func() error {
		items, err := deps.FetchRecommendations(gctx, skuID)
		if err != nil {
			recs = []string{} // 返回空切片而非 nil，避免对外 JSON 变成 null
			degradedRecs = true
			return nil
		}
		recs = items
		return nil
	})

	if err := g.Wait(); err != nil {
		return ProductDetail{}, err
	}

	return ProductDetail{
		ProductName:     name,
		PriceCents:      price,
		Stock:           stock,
		Recommendations: recs,
		DegradedRecs:    degradedRecs,
	}, nil
}
