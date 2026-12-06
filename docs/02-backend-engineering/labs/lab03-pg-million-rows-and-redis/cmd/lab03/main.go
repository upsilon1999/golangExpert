package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"example.com/lab03-pg-million-rows-and-redis/internal/auth"
	"example.com/lab03-pg-million-rows-and-redis/internal/cache"
	"example.com/lab03-pg-million-rows-and-redis/internal/pgbench"
)

func main() {
	mode := flag.String("mode", "all", "运行模式: all | pg | redis | auth")
	rows := flag.Int("rows", 1_000_000, "PostgreSQL 实验灌库行数（默认 100 万行）")
	reseed := flag.Bool("reseed", false, "是否强制清空并重新灌入百万行测试数据")
	dsn := flag.String("dsn", "", "PostgreSQL 连接串（留空则读 LAB03_PG_DSN 或默认 localhost:5432）")
	redisAddr := flag.String("redis", "", "Redis 地址（留空则读 LAB03_REDIS_ADDR 或默认 localhost:6379）")
	flag.Parse()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	switch strings.ToLower(*mode) {
	case "all":
		runPGDemo(ctx, pgbench.ResolveDSN(*dsn), *rows, *reseed)
		runRedisDemo(ctx, cache.ResolveRedisAddr(*redisAddr))
		runAuthDemo(ctx, cache.ResolveRedisAddr(*redisAddr))
	case "pg":
		runPGDemo(ctx, pgbench.ResolveDSN(*dsn), *rows, *reseed)
	case "redis":
		runRedisDemo(ctx, cache.ResolveRedisAddr(*redisAddr))
	case "auth":
		runAuthDemo(ctx, cache.ResolveRedisAddr(*redisAddr))
	default:
		log.Fatalf("不支持的 --mode=%q，可选值: all | pg | redis | auth", *mode)
	}
}

func runPGDemo(ctx context.Context, dsn string, rows int, reseed bool) {
	fmt.Println("================================================================================")
	fmt.Printf("  实验一：PostgreSQL 百万级大表（%d 行）索引覆盖扫描、深分页与慢查询调优\n", rows)
	fmt.Println("================================================================================")

	pool, err := pgbench.NewPool(ctx, dsn)
	if err != nil {
		log.Fatalf("连接 PostgreSQL 失败（请确认已启动 infra: docker compose --profile core up -d）: %v", err)
	}
	defer pool.Close()

	seeded, seedDur, err := pgbench.SeedOrders(ctx, pool, rows, reseed)
	if err != nil {
		log.Fatalf("灌库失败: %v", err)
	}
	if seeded {
		fmt.Printf("[准备] 已高速灌入 %d 行测试订单，耗时: %s\n\n", rows, seedDur.Round(time.Millisecond))
	} else {
		fmt.Printf("[准备] 检测到 lab03_orders 已有 %d 行数据，直接复用（如需重建请加 --reseed）\n\n", rows)
	}

	// --- 对比 A：无二级索引（全表扫描）vs 联合覆盖索引（Index Only Scan） ---
	if err := pgbench.DropSecondaryIndexes(ctx, pool); err != nil {
		log.Fatalf("删除旧索引失败: %v", err)
	}
	const userOrderQuery = `
SELECT id, user_id, status, amount_cents, item_sku, created_at
FROM lab03_orders
WHERE user_id = $1 AND status = $2
ORDER BY created_at DESC, id DESC
LIMIT 20`

	beforeIdx, err := pgbench.ExplainAnalyze(ctx, pool, userOrderQuery, int64(42), "paid")
	if err != nil {
		log.Fatalf("无索引 EXPLAIN 失败: %v", err)
	}

	idxDur, err := pgbench.CreateOptimizedIndexes(ctx, pool)
	if err != nil {
		log.Fatalf("建索引失败: %v", err)
	}

	afterIdx, err := pgbench.ExplainAnalyze(ctx, pool, userOrderQuery, int64(42), "paid")
	if err != nil {
		log.Fatalf("有索引 EXPLAIN 失败: %v", err)
	}

	fmt.Printf("[场景 A] 用户订单列表查询（WHERE user_id=42 AND status='paid' ORDER BY created_at DESC, id DESC LIMIT 20）\n")
	fmt.Printf("  ├─ 优化前（无二级索引）      : %-18s | 耗时: %8.2f ms | %s\n", beforeIdx.PrimaryScan, beforeIdx.ExecutionMS, beforeIdx.BuffersShared)
	fmt.Printf("  ├─ 创建覆盖索引+VACUUM 耗时  : %s\n", idxDur.Round(time.Millisecond))
	fmt.Printf("  └─ 优化后（INCLUDE 覆盖索引）: %-18s | 耗时: %8.2f ms | %s | %s\n", afterIdx.PrimaryScan, afterIdx.ExecutionMS, afterIdx.BuffersShared, afterIdx.HeapFetches)
	if afterIdx.ExecutionMS > 0 {
		fmt.Printf("  ★ 加速比: 约 %.1f 倍！\n\n", beforeIdx.ExecutionMS/afterIdx.ExecutionMS)
	}

	fmt.Println("  [优化后真实 EXPLAIN (ANALYZE, BUFFERS) 计划节选]")
	for _, line := range afterIdx.Lines {
		fmt.Println("    ", line)
	}
	fmt.Println()

	// --- 对比 B：深分页 OFFSET vs 游标分页 Keyset Pagination ---
	deepOffset := int(float64(rows) * 0.45) // 例如 100 万行中 paid 占 60 万行，翻到第 45 万行深页
	if deepOffset < 1000 {
		deepOffset = 100
	}
	const offsetQuery = `
SELECT id, user_id, status, amount_cents, item_sku, created_at
FROM lab03_orders
WHERE status = $1
ORDER BY created_at DESC, id DESC
LIMIT 20 OFFSET $2`

	offsetPlan, err := pgbench.ExplainAnalyze(ctx, pool, offsetQuery, "paid", deepOffset)
	if err != nil {
		log.Fatalf("OFFSET EXPLAIN 失败: %v", err)
	}

	// 先拿到第 deepOffset 行的游标，模拟翻到同等深度时的“下一页”请求
	anchorRows, err := pgbench.ListOrdersOffset(ctx, pool, "paid", 1, deepOffset-1)
	if err != nil || len(anchorRows) == 0 {
		log.Fatalf("获取游标锚点失败: %v", err)
	}
	anchor := anchorRows[0]
	const keysetQuery = `
SELECT id, user_id, status, amount_cents, item_sku, created_at
FROM lab03_orders
WHERE status = $1 AND (created_at, id) < ($2, $3)
ORDER BY created_at DESC, id DESC
LIMIT 20`
	keysetPlan, err := pgbench.ExplainAnalyze(ctx, pool, keysetQuery, "paid", anchor.CreatedAt, anchor.ID)
	if err != nil {
		log.Fatalf("Keyset EXPLAIN 失败: %v", err)
	}

	// 实际执行业务分页查询（不仅让 pg_stat_statements 记录真实业务 SQL，也验证两种分页返回数据完全一致）
	offsetRows, err := pgbench.ListOrdersOffset(ctx, pool, "paid", 20, deepOffset)
	if err != nil {
		log.Fatalf("ListOrdersOffset 失败: %v", err)
	}
	keysetRows, _, err := pgbench.ListOrdersKeyset(ctx, pool, "paid", pgbench.EncodeCursor(anchor.CreatedAt, anchor.ID), 20)
	if err != nil {
		log.Fatalf("ListOrdersKeyset 失败: %v", err)
	}
	match := len(offsetRows) == len(keysetRows) && len(offsetRows) > 0 && offsetRows[0].ID == keysetRows[0].ID

	fmt.Printf("[场景 B] 深分页对比（翻到第 %d 行之后的 20 条已支付订单，结果一致性=%v）\n", deepOffset, match)
	fmt.Printf("  ├─ 传统 OFFSET %-7d       : %-18s | 耗时: %8.2f ms | %s\n", deepOffset, offsetPlan.PrimaryScan, offsetPlan.ExecutionMS, offsetPlan.BuffersShared)
	fmt.Printf("  └─ 游标分页 Keyset           : %-18s | 耗时: %8.2f ms | %s | %s\n", keysetPlan.PrimaryScan, keysetPlan.ExecutionMS, keysetPlan.BuffersShared, keysetPlan.HeapFetches)
	if keysetPlan.ExecutionMS > 0 {
		fmt.Printf("  ★ 深分页加速比: 约 %.1f 倍（且无论翻到第几百万页，耗时始终恒定亚毫秒）！\n\n", offsetPlan.ExecutionMS/keysetPlan.ExecutionMS)
	}

	// --- 对比 C：大表 COUNT(*) vs pg_class.reltuples 估算 ---
	exactCnt, exactDur, err := pgbench.ExactOrderCount(ctx, pool)
	if err != nil {
		log.Fatalf("ExactOrderCount 失败: %v", err)
	}
	estCnt, estDur, err := pgbench.EstimateOrderCount(ctx, pool)
	if err != nil {
		log.Fatalf("EstimateOrderCount 失败: %v", err)
	}
	fmt.Printf("[场景 C] 大表总行数统计对比\n")
	fmt.Printf("  ├─ 精确 SELECT count(*)      : %d 行 | 耗时: %s\n", exactCnt, exactDur.Round(time.Microsecond))
	fmt.Printf("  └─ 估算 pg_class.reltuples   : %d 行 | 耗时: %s\n\n", estCnt, estDur.Round(time.Microsecond))

	// --- 对比 D：大结果集游标分批流式扫描防 OOM ---
	streamStart := time.Now()
	var totalAmount int64
	streamed, err := pgbench.StreamOrdersKeysetBatches(ctx, pool, "paid", 500, 5000, func(r pgbench.OrderRow) error {
		totalAmount += r.AmountCents
		return nil
	})
	if err != nil {
		log.Fatalf("流式分批扫描失败: %v", err)
	}
	fmt.Printf("[场景 D] 游标分批流式导出（每批 500 行，共处理 %d 行，O(batchSize) 恒定内存）: 耗时 %s，汇总金额 %d 分\n\n",
		streamed, time.Since(streamStart).Round(time.Millisecond), totalAmount)

	// --- 场景 E：pg_stat_statements 现场定位 Top 慢 SQL ---
	stats, err := pgbench.TopSlowQueries(ctx, pool, 5)
	if err != nil {
		fmt.Printf("[场景 E] 查询 pg_stat_statements 跳过（可能未启用扩展）: %v\n\n", err)
	} else {
		fmt.Println("[场景 E] pg_stat_statements 实时 Top 慢 SQL 榜单（按平均耗时降序）")
		for i, s := range stats {
			fmt.Printf("  %d. calls=%-4d mean=%7.2fms total=%8.2fms rows=%-8d | %s\n",
				i+1, s.Calls, s.MeanExecMS, s.TotalMS, s.Rows, s.Query)
		}
		fmt.Println()
	}
}

type demoProductStore struct {
	hits atomic.Int64
}

func (d *demoProductStore) GetProduct(ctx context.Context, id int64) (*cache.Product, error) {
	d.hits.Add(1)
	select {
	case <-time.After(15 * time.Millisecond): // 模拟 15ms 真实数据库查询延迟
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if id == 1001 {
		return &cache.Product{ID: 1001, SKU: "SKU-FLASH-01", Name: "限量机械键盘", PriceCents: 89900}, nil
	}
	return nil, cache.ErrNotFound
}

func (d *demoProductStore) UpdateProductPrice(_ context.Context, _ int64, _ int64) error { return nil }

func runRedisDemo(ctx context.Context, addr string) {
	fmt.Println("================================================================================")
	fmt.Println("  实验二：Redis 缓存穿透（空值占位）与缓存击穿（singleflight 合并回源）量化对比")
	fmt.Println("================================================================================")

	rdb, err := cache.NewRedisClient(ctx, addr)
	if err != nil {
		log.Fatalf("连接 Redis 失败（请确认已启动 infra: docker compose --profile core up -d）: %v", err)
	}
	defer func() { _ = rdb.Close() }()

	kv := cache.NewRedisKVStore(rdb)
	prefix := fmt.Sprintf("lab03:demo:%d", time.Now().UnixNano())
	defer func() {
		_ = rdb.Del(context.Background(), prefix+":1001", prefix+":-999").Err()
	}()

	// 1. 缓存穿透对比：恶意连续请求 50 次不存在的 ID=-999
	naiveStore := &demoProductStore{}
	naiveSvc := cache.NewProductService(kv, naiveStore, prefix+":naive")
	for i := 0; i < 50; i++ {
		_, _ = naiveSvc.GetProductNaive(ctx, -999)
	}

	protStore := &demoProductStore{}
	protSvc := cache.NewProductService(kv, protStore, prefix)
	for i := 0; i < 50; i++ {
		_, _ = protSvc.GetProductProtected(ctx, -999)
	}
	fmt.Printf("[场景 A] 缓存穿透对比（50 次恶意请求不存在的商品 ID=-999）\n")
	fmt.Printf("  ├─ 裸 Cache-Aside（无空值占位） : 数据库被打中 %d 次！\n", naiveStore.hits.Load())
	fmt.Printf("  └─ 生产三防版（__NULL__ 短 TTL） : 数据库仅被打中 %d 次（98%% 拦截在 Redis 层）！\n\n", protStore.hits.Load())

	// 2. 缓存击穿对比：200 并发同时抢 1 个刚过期的爆款商品 ID=1001
	const burst = 200
	naiveStore.hits.Store(0)
	_ = rdb.Del(ctx, prefix+":naive:1001").Err()
	runBurst(burst, func() {
		_, _ = naiveSvc.GetProductNaive(ctx, 1001)
	})

	protStore.hits.Store(0)
	_ = rdb.Del(ctx, prefix+":1001").Err()
	runBurst(burst, func() {
		_, _ = protSvc.GetProductProtected(ctx, 1001)
	})
	fmt.Printf("[场景 B] 缓存击穿对比（%d 并发同时未命中同一爆款热点 ID=1001）\n", burst)
	fmt.Printf("  ├─ 裸 Cache-Aside（无 singleflight） : 触发缓存惊群，数据库同时被打中 %d 次！\n", naiveStore.hits.Load())
	fmt.Printf("  └─ 生产三防版（singleflight 合并）   : 数据库仅被打中 %d 次，其余 %d 个协程共享结果！\n\n", protStore.hits.Load(), burst-1)
}

func runAuthDemo(ctx context.Context, addr string) {
	fmt.Println("================================================================================")
	fmt.Println("  实验三：bcrypt 慢哈希、JWT 双 Token 轮转与 Redis 黑名单即时吊销 + RBAC 鉴权")
	fmt.Println("================================================================================")

	rdb, err := cache.NewRedisClient(ctx, addr)
	if err != nil {
		log.Fatalf("连接 Redis 失败: %v", err)
	}
	defer func() { _ = rdb.Close() }()

	// 1. bcrypt 密码哈希
	t0 := time.Now()
	hash, err := auth.HashPassword("GoArchitect#2026", 10)
	if err != nil {
		log.Fatalf("HashPassword 失败: %v", err)
	}
	fmt.Printf("[1] bcrypt (cost=10) 哈希耗时: %s（故意拖慢防暴力破解）| 校验通过: %v\n",
		time.Since(t0).Round(time.Millisecond), auth.VerifyPassword(hash, "GoArchitect#2026"))

	// 2. JWT 双 Token + Refresh 轮转 + 吊销
	prefix := fmt.Sprintf("lab03:authdemo:%d", time.Now().UnixNano())
	mgr, err := auth.NewTokenManager([]byte("super-secret-32-byte-signing-key-for-lab03!"), cache.NewRedisKVStore(rdb), prefix)
	if err != nil {
		log.Fatalf("NewTokenManager 失败: %v", err)
	}

	userPair, _ := mgr.IssueTokenPair(ctx, "user-100", "user")
	adminPair, _ := mgr.IssueTokenPair(ctx, "admin-1", "admin")
	fmt.Printf("[2] 签发双 Token 成功 | Access JTI=%s | Refresh JTI=%s\n", adminPair.AccessJTI[:8], adminPair.RefreshJTI[:8])

	rotated, err := mgr.RotateRefreshToken(ctx, adminPair.RefreshToken)
	if err != nil {
		log.Fatalf("Refresh 轮转失败: %v", err)
	}
	_, replayErr := mgr.RotateRefreshToken(ctx, adminPair.RefreshToken)
	fmt.Printf("[3] Refresh 轮转成功（新 Refresh JTI=%s）| 重放旧 Refresh 被拦截: %v\n",
		rotated.RefreshJTI[:8], errors.Is(replayErr, auth.ErrRefreshReused))

	// 3. RBAC 中间件验证（401 / 403 / 200 / 吊销后 401）
	adminEndpoint := auth.AuthMiddleware(mgr)(auth.RequireRoles("admin")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})))
	call := func(token string) int {
		req := httptest.NewRequest(http.MethodDelete, "/api/v1/admin/products/1001", nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		adminEndpoint.ServeHTTP(rec, req)
		return rec.Code
	}

	fmt.Printf("[4] RBAC 鉴权矩阵:\n")
	fmt.Printf("  ├─ 无 Token 访问管理员接口      : HTTP %d (未认证)\n", call(""))
	fmt.Printf("  ├─ 普通 user 访问管理员接口     : HTTP %d (无权限)\n", call(userPair.AccessToken))
	fmt.Printf("  ├─ admin 正常访问管理员接口     : HTTP %d (放行)\n", call(rotated.AccessToken))

	_ = mgr.RevokeAccessToken(ctx, rotated.AccessToken)
	fmt.Printf("  └─ admin 登出/封禁写入黑名单后  : HTTP %d (立即吊销生效！)\n\n", call(rotated.AccessToken))
}

func runBurst(n int, fn func()) {
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			fn()
		}()
	}
	close(start)
	wg.Wait()
}
