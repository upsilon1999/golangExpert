-- =============================================================================
-- Lab 3 真实 PostgreSQL 16 百万级大表慢接口专项诊断脚本
-- 执行方式（Windows PowerShell，需先启动 infra core Profile）：
--   Get-Content .\scripts\lab03_million_rows.sql -Raw | docker exec -i gx-postgres psql -U postgres -d flashflow
-- =============================================================================

\timing on

CREATE EXTENSION IF NOT EXISTS pg_stat_statements;

DROP TABLE IF EXISTS ts_lab03_order_items;
DROP TABLE IF EXISTS ts_lab03_orders;

CREATE TABLE ts_lab03_orders (
    id           BIGSERIAL PRIMARY KEY,
    user_id      BIGINT      NOT NULL,
    status       TEXT        NOT NULL,
    amount_cents BIGINT      NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL,
    raw_payload  TEXT        NOT NULL
);

CREATE TABLE ts_lab03_order_items (
    id       BIGSERIAL PRIMARY KEY,
    order_id BIGINT NOT NULL,
    sku      TEXT   NOT NULL,
    qty      INT    NOT NULL
);

-- 1. 高速灌入 1,000,000 行订单（user_id=42 占约 10%，故意制造同一秒多单平局）
INSERT INTO ts_lab03_orders (user_id, status, amount_cents, created_at, raw_payload)
SELECT
    CASE WHEN g % 10 = 0 THEN 42 ELSE (g % 5000) + 1 END,
    (ARRAY['paid', 'paid', 'pending', 'cancelled'])[1 + (g % 4)],
    1990 + (g % 50) * 100,
    TIMESTAMPTZ '2025-01-01 00:00:00+00' + ((g / 2) * INTERVAL '1 second'),
    repeat('x', 120)
FROM generate_series(1, 1000000) AS g;

-- 为 user_id=42 的订单写入明细（用于对比 N+1 vs ANY($1)）
INSERT INTO ts_lab03_order_items (order_id, sku, qty)
SELECT id, 'SKU-' || (id % 500), 1 + (id % 3)
FROM ts_lab03_orders
WHERE user_id = 42 AND status = 'paid'
LIMIT 20000;

ANALYZE ts_lab03_orders;
ANALYZE ts_lab03_order_items;
SELECT pg_stat_statements_reset();

-- 2. 【优化前】无二级索引 + SELECT * + 深分页 OFFSET 40000（观察 Parallel Seq Scan 与海量 Buffers！）
EXPLAIN (ANALYZE, BUFFERS)
SELECT *
FROM ts_lab03_orders
WHERE user_id = 42 AND status = 'paid'
ORDER BY created_at DESC, id DESC
LIMIT 20 OFFSET 40000;

-- 3. 查看 pg_stat_statements Top 慢 SQL（模拟线上排障第 1 斧）
SELECT calls,
       round(total_exec_time::numeric, 2) AS total_ms,
       round(mean_exec_time::numeric, 2)  AS mean_ms,
       rows,
       left(query, 95) AS sql_preview
FROM pg_stat_statements
WHERE query LIKE '%ts_lab03_orders%'
ORDER BY total_exec_time DESC
LIMIT 5;

-- 4. 【核心优化】创建联合覆盖索引（生产大表线上执行必须写 CREATE INDEX CONCURRENTLY！）
CREATE INDEX idx_ts_lab03_orders_cov
    ON ts_lab03_orders (user_id, status, created_at DESC, id DESC)
    INCLUDE (amount_cents);

CREATE INDEX idx_ts_lab03_items_order_id
    ON ts_lab03_order_items (order_id);

-- 刷新 Visibility Map，让 Index Only Scan 做到 Heap Fetches: 0
VACUUM ANALYZE ts_lab03_orders;
VACUUM ANALYZE ts_lab03_order_items;

-- 5. 【对比：有索引但仍用深 OFFSET 40000】（虽然走了 Index Only Scan，仍需空扫 40020 条！）
EXPLAIN (ANALYZE, BUFFERS)
SELECT id, status, amount_cents, created_at
FROM ts_lab03_orders
WHERE user_id = 42 AND status = 'paid'
ORDER BY created_at DESC, id DESC
LIMIT 20 OFFSET 40000;

-- 6. 【终极优化】Keyset 游标分页 + 覆盖索引（只扫 20 行，Buffers 骤降至个位数，Heap Fetches = 0！）
EXPLAIN (ANALYZE, BUFFERS)
SELECT id, status, amount_cents, created_at
FROM ts_lab03_orders
WHERE user_id = 42
  AND status = 'paid'
  AND (created_at, id) < (TIMESTAMPTZ '2025-01-03 00:00:00+00', 500000)
ORDER BY created_at DESC, id DESC
LIMIT 20;

-- 7. 【消灭 N+1】一次性批量拉取 20 个订单的全部明细
EXPLAIN (ANALYZE, BUFFERS)
SELECT id, order_id, sku, qty
FROM ts_lab03_order_items
WHERE order_id = ANY(ARRAY[10, 30, 50, 70, 90, 110, 130, 150, 170, 190]::bigint[]);
