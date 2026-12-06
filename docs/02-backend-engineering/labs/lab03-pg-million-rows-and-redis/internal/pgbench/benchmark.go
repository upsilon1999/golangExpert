package pgbench

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// OrderRow 表示订单列表接口返回的核心字段。
type OrderRow struct {
	ID          int64
	UserID      int64
	Status      string
	AmountCents int64
	ItemSKU     string
	CreatedAt   time.Time
}

// PlanSummary 保存 EXPLAIN (ANALYZE, BUFFERS) 解析出的关键诊断指标。
type PlanSummary struct {
	Lines         []string
	PrimaryScan   string
	ExecutionMS   float64
	BuffersShared string
	HeapFetches   string
}

// SlowQueryStat 对应 pg_stat_statements 视图中的核心慢查询指标。
type SlowQueryStat struct {
	Calls      int64
	MeanExecMS float64
	TotalMS    float64
	Rows       int64
	Query      string
}

type cursorPayload struct {
	CreatedAtUnixNano int64 `json:"t"`
	ID                int64 `json:"id"`
}

// EncodeCursor 把 (created_at, id) 复合排序键编码为对前端不透明的 Base64URL 游标。
// 为什么不能只用 created_at？因为高并发下同一微秒内可能产生多笔订单，必须引入唯一主键 id 打破平局（tie-breaker），
// 否则翻页时会出现“漏数据”或“重复数据”！
func EncodeCursor(createdAt time.Time, id int64) string {
	raw, _ := json.Marshal(cursorPayload{
		CreatedAtUnixNano: createdAt.UTC().UnixNano(),
		ID:                id,
	})
	return base64.RawURLEncoding.EncodeToString(raw)
}

// DecodeCursor 解析并校验前端回传的游标令牌。
func DecodeCursor(token string) (time.Time, int64, error) {
	if token == "" {
		return time.Time{}, 0, errors.New("empty cursor")
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return time.Time{}, 0, fmt.Errorf("invalid base64 cursor: %w", err)
	}
	var p cursorPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return time.Time{}, 0, fmt.Errorf("invalid cursor json: %w", err)
	}
	if p.ID <= 0 || p.CreatedAtUnixNano <= 0 {
		return time.Time{}, 0, errors.New("cursor fields must be positive")
	}
	return time.Unix(0, p.CreatedAtUnixNano).UTC(), p.ID, nil
}

// SeedOrders 建表并灌入指定规模（默认 100 万行）的仿真电商订单数据。
// 当表已存在且行数匹配（且 reseed=false）时跳过重复灌库，节省重复实验时间。
func SeedOrders(ctx context.Context, pool *pgxpool.Pool, targetRows int, reseed bool) (bool, time.Duration, error) {
	if targetRows <= 0 {
		return false, 0, fmt.Errorf("targetRows must be > 0, got %d", targetRows)
	}

	const createTableSQL = `
CREATE TABLE IF NOT EXISTS lab03_orders (
    id           BIGSERIAL PRIMARY KEY,
    user_id      BIGINT NOT NULL,
    status       TEXT NOT NULL,
    amount_cents BIGINT NOT NULL,
    item_sku     TEXT NOT NULL,
    payload      TEXT NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL
);`
	if _, err := pool.Exec(ctx, createTableSQL); err != nil {
		return false, 0, fmt.Errorf("create lab03_orders: %w", err)
	}

	if !reseed {
		var existing int64
		// 用精确计数或快速判定：仅检查目标行数是否一致
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM lab03_orders`).Scan(&existing); err == nil && existing == int64(targetRows) {
			return false, 0, nil
		}
	}

	start := time.Now()
	// 先删二级索引再 TRUNCATE + 批量灌库：
	// 工业界大批量导数据的铁律——“先灌数据，后建索引”比边插边维护 B-Tree 快 3~5 倍。
	if err := DropSecondaryIndexes(ctx, pool); err != nil {
		return false, 0, err
	}
	if _, err := pool.Exec(ctx, `TRUNCATE TABLE lab03_orders RESTART IDENTITY`); err != nil {
		return false, 0, fmt.Errorf("truncate lab03_orders: %w", err)
	}

	// 利用 PostgreSQL 内置集合生成函数 generate_series 在服务端一次性高速生成百万行数据：
	// - user_id 分布在 1..20000 之间（每个用户约 50 笔订单，高基数典型电商模型）
	// - status 分为 paid(60%) / pending(20%) / cancelled(20%)
	// - payload 填充约 120 字节模拟真实订单收货地址/扩展 JSON，让表体积达到 ~200MB 级别
	// - created_at 均匀分布在过去约 365 天内，且随序列递增
	const insertSQL = `
INSERT INTO lab03_orders (user_id, status, amount_cents, item_sku, payload, created_at)
SELECT
    ((g - 1) % 20000) + 1 AS user_id,
    CASE
        WHEN g % 5 IN (0, 1, 2) THEN 'paid'
        WHEN g % 5 = 3 THEN 'pending'
        ELSE 'cancelled'
    END AS status,
    ((g * 37) % 50000) + 100 AS amount_cents,
    'SKU-' || lpad(((g % 5000) + 1)::text, 5, '0') AS item_sku,
    repeat('addr_snapshot_meta_', 6) || g::text AS payload,
    TIMESTAMPTZ '2026-01-01 00:00:00+00' + (g * interval '30 seconds') AS created_at
FROM generate_series(1, $1::int) AS g;`

	if _, err := pool.Exec(ctx, insertSQL, targetRows); err != nil {
		return false, 0, fmt.Errorf("seed %d rows into lab03_orders: %w", targetRows, err)
	}

	// 灌库后立刻执行 ANALYZE 更新统计信息（pg_statistic），让查询优化器准确知道表规模与列分布。
	if _, err := pool.Exec(ctx, `ANALYZE lab03_orders`); err != nil {
		return false, 0, fmt.Errorf("analyze lab03_orders: %w", err)
	}

	return true, time.Since(start), nil
}

// DropSecondaryIndexes 删除全部实验二级索引，还原为“只有主键 id”的朴素状态。
func DropSecondaryIndexes(ctx context.Context, pool *pgxpool.Pool) error {
	stmts := []string{
		`DROP INDEX IF EXISTS idx_lab03_orders_user_status_created_id`,
		`DROP INDEX IF EXISTS idx_lab03_orders_status_created_id`,
	}
	for _, s := range stmts {
		if _, err := pool.Exec(ctx, s); err != nil {
			return fmt.Errorf("drop index (%s): %w", s, err)
		}
	}
	if _, err := pool.Exec(ctx, `ANALYZE lab03_orders`); err != nil {
		return fmt.Errorf("analyze after drop: %w", err)
	}
	return nil
}

// CreateOptimizedIndexes 创建联合覆盖索引，并执行 VACUUM ANALYZE 刷新可见性映射（Visibility Map）。
// 关键原理：PostgreSQL 只有在数据页被 VACUUM 标记为“全员可见（all-visible）”后，
// Index Only Scan 才能真正做到 Heap Fetches: 0（零回表）！
func CreateOptimizedIndexes(ctx context.Context, pool *pgxpool.Pool) (time.Duration, error) {
	start := time.Now()
	stmts := []string{
		// 索引 1：服务“按用户 + 状态查最新订单列表”，把 amount_cents / item_sku 放进 INCLUDE 叶子页实现零回表覆盖扫描
		`CREATE INDEX IF NOT EXISTS idx_lab03_orders_user_status_created_id
		 ON lab03_orders (user_id, status, created_at DESC, id DESC)
		 INCLUDE (amount_cents, item_sku)`,
		// 索引 2：服务“全局按状态翻页查最新订单”（用于深分页 OFFSET vs Keyset 游标对比）
		`CREATE INDEX IF NOT EXISTS idx_lab03_orders_status_created_id
		 ON lab03_orders (status, created_at DESC, id DESC)
		 INCLUDE (user_id, amount_cents, item_sku)`,
	}
	for _, s := range stmts {
		if _, err := pool.Exec(ctx, s); err != nil {
			return 0, fmt.Errorf("create index: %w", err)
		}
	}
	if _, err := pool.Exec(ctx, `VACUUM ANALYZE lab03_orders`); err != nil {
		return 0, fmt.Errorf("vacuum analyze lab03_orders: %w", err)
	}
	return time.Since(start), nil
}

// ExplainAnalyze 执行真实 SQL 并返回 EXPLAIN (ANALYZE, BUFFERS) 的结构化摘要与原始计划文本。
func ExplainAnalyze(ctx context.Context, pool *pgxpool.Pool, query string, args ...any) (PlanSummary, error) {
	rows, err := pool.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+query, args...)
	if err != nil {
		return PlanSummary{}, fmt.Errorf("explain analyze: %w", err)
	}
	defer rows.Close()

	var summary PlanSummary
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return PlanSummary{}, fmt.Errorf("scan explain line: %w", err)
		}
		summary.Lines = append(summary.Lines, line)
		trimmed := strings.TrimSpace(line)

		if summary.PrimaryScan == "" {
			for _, node := range []string{"Index Only Scan", "Index Scan", "Bitmap Heap Scan", "Parallel Seq Scan", "Seq Scan"} {
				if strings.Contains(trimmed, node) {
					summary.PrimaryScan = node
					break
				}
			}
		}
		if strings.HasPrefix(trimmed, "Execution Time:") {
			parts := strings.Fields(trimmed)
			if len(parts) >= 3 {
				if v, parseErr := strconv.ParseFloat(parts[2], 64); parseErr == nil {
					summary.ExecutionMS = v
				}
			}
		}
		if strings.HasPrefix(trimmed, "Buffers:") && summary.BuffersShared == "" {
			summary.BuffersShared = trimmed
		}
		if strings.HasPrefix(trimmed, "Heap Fetches:") && summary.HeapFetches == "" {
			summary.HeapFetches = trimmed
		}
	}
	if err := rows.Err(); err != nil {
		return PlanSummary{}, fmt.Errorf("iterate explain rows: %w", err)
	}
	return summary, nil
}

// ListOrdersOffset 传统深分页写法（OFFSET 越大越慢，因为 PG 必须先扫描并丢弃前 OFFSET 行）。
func ListOrdersOffset(ctx context.Context, pool *pgxpool.Pool, status string, limit, offset int) ([]OrderRow, error) {
	const q = `
SELECT id, user_id, status, amount_cents, item_sku, created_at
FROM lab03_orders
WHERE status = $1
ORDER BY created_at DESC, id DESC
LIMIT $2 OFFSET $3`
	rows, err := pool.Query(ctx, q, status, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list orders offset: %w", err)
	}
	defer rows.Close()

	result := make([]OrderRow, 0, limit)
	for rows.Next() {
		var r OrderRow
		if err := rows.Scan(&r.ID, &r.UserID, &r.Status, &r.AmountCents, &r.ItemSKU, &r.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan order row: %w", err)
		}
		result = append(result, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate order rows: %w", err)
	}
	return result, nil
}

// ListOrdersKeyset 生产级游标分页（Keyset Pagination）：
// 利用 Postgres 行值比较 (created_at, id) < ($2, $3) 直接在 B-Tree 上精准定位起点，
// 无论翻到第 1 页还是第 20000 页，始终只读取 limit 行，耗时恒定在亚毫秒级！
func ListOrdersKeyset(ctx context.Context, pool *pgxpool.Pool, status string, cursorToken string, limit int) ([]OrderRow, string, error) {
	var (
		q    string
		args []any
	)
	if cursorToken == "" {
		q = `
SELECT id, user_id, status, amount_cents, item_sku, created_at
FROM lab03_orders
WHERE status = $1
ORDER BY created_at DESC, id DESC
LIMIT $2`
		args = []any{status, limit}
	} else {
		cursorTime, cursorID, err := DecodeCursor(cursorToken)
		if err != nil {
			return nil, "", fmt.Errorf("decode cursor: %w", err)
		}
		q = `
SELECT id, user_id, status, amount_cents, item_sku, created_at
FROM lab03_orders
WHERE status = $1
  AND (created_at, id) < ($2, $3)
ORDER BY created_at DESC, id DESC
LIMIT $4`
		args = []any{status, cursorTime, cursorID, limit}
	}

	rows, err := pool.Query(ctx, q, args...)
	if err != nil {
		return nil, "", fmt.Errorf("list orders keyset: %w", err)
	}
	defer rows.Close()

	result := make([]OrderRow, 0, limit)
	for rows.Next() {
		var r OrderRow
		if err := rows.Scan(&r.ID, &r.UserID, &r.Status, &r.AmountCents, &r.ItemSKU, &r.CreatedAt); err != nil {
			return nil, "", fmt.Errorf("scan keyset row: %w", err)
		}
		result = append(result, r)
	}
	if err := rows.Err(); err != nil {
		return nil, "", fmt.Errorf("iterate keyset rows: %w", err)
	}

	var nextCursor string
	if len(result) == limit {
		last := result[len(result)-1]
		nextCursor = EncodeCursor(last.CreatedAt, last.ID)
	}
	return result, nextCursor, nil
}

// StreamOrdersKeysetBatches 使用游标分批流式扫描大结果集，内存占用始终保持 O(batchSize)，
// 彻底规避一次性 SELECT 全量加载到 Go 切片触发 OOMKill，也避免单条长查询拖住数据库快照！
func StreamOrdersKeysetBatches(
	ctx context.Context,
	pool *pgxpool.Pool,
	status string,
	batchSize int,
	maxRows int,
	handle func(OrderRow) error,
) (int, error) {
	if batchSize <= 0 {
		batchSize = 500
	}
	var (
		cursor    string
		processed int
	)
	for processed < maxRows {
		remaining := maxRows - processed
		limit := batchSize
		if remaining < limit {
			limit = remaining
		}
		batch, next, err := ListOrdersKeyset(ctx, pool, status, cursor, limit)
		if err != nil {
			return processed, err
		}
		if len(batch) == 0 {
			break
		}
		for _, row := range batch {
			if err := handle(row); err != nil {
				return processed, err
			}
			processed++
		}
		if next == "" {
			break
		}
		cursor = next
	}
	return processed, nil
}

// EstimateOrderCount 利用 PostgreSQL 系统表 pg_class.reltuples 亚毫秒级估算大表总行数。
func EstimateOrderCount(ctx context.Context, pool *pgxpool.Pool) (int64, time.Duration, error) {
	start := time.Now()
	var est float64
	err := pool.QueryRow(ctx, `SELECT reltuples FROM pg_class WHERE oid = 'lab03_orders'::regclass`).Scan(&est)
	if err != nil {
		return 0, 0, fmt.Errorf("estimate count from pg_class: %w", err)
	}
	return int64(est), time.Since(start), nil
}

// ExactOrderCount 执行精确 COUNT(*)，用于与估算行数耗时对比。
func ExactOrderCount(ctx context.Context, pool *pgxpool.Pool) (int64, time.Duration, error) {
	start := time.Now()
	var cnt int64
	err := pool.QueryRow(ctx, `SELECT count(*) FROM lab03_orders`).Scan(&cnt)
	if err != nil {
		return 0, 0, fmt.Errorf("exact count: %w", err)
	}
	return cnt, time.Since(start), nil
}

// TopSlowQueries 查询 pg_stat_statements 返回当前数据库中平均耗时最高的慢 SQL 榜单。
func TopSlowQueries(ctx context.Context, pool *pgxpool.Pool, limit int) ([]SlowQueryStat, error) {
	if limit <= 0 {
		limit = 5
	}
	const q = `
SELECT calls,
       round(mean_exec_time::numeric, 2)::float8 AS mean_ms,
       round(total_exec_time::numeric, 2)::float8 AS total_ms,
       rows,
       left(regexp_replace(query, E'[\\n\\r\\t]+', ' ', 'g'), 110) AS short_query
FROM pg_stat_statements
WHERE query NOT LIKE '%pg_stat_statements%'
  AND query LIKE '%lab03_orders%'
  AND upper(ltrim(query)) LIKE 'SELECT%'
ORDER BY mean_exec_time DESC
LIMIT $1`
	rows, err := pool.Query(ctx, q, limit)
	if err != nil {
		return nil, fmt.Errorf("query pg_stat_statements: %w", err)
	}
	defer rows.Close()

	stats := make([]SlowQueryStat, 0, limit)
	for rows.Next() {
		var s SlowQueryStat
		if err := rows.Scan(&s.Calls, &s.MeanExecMS, &s.TotalMS, &s.Rows, &s.Query); err != nil {
			return nil, fmt.Errorf("scan pg_stat_statements: %w", err)
		}
		stats = append(stats, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate pg_stat_statements: %w", err)
	}
	return stats, nil
}
