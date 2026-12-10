-- =============================================================================
-- FlashFlow V2 分布式演进版数据库 Schema（PostgreSQL 16）
-- 100% 向下兼容 V1 基础表（users / products / inventory / orders），
-- 允许 V1 (:8081) 与 V2 (:8082) 共享同一 PostgreSQL 实例并排对比压测。
-- 新增三张分布式一致性核心表：
--   1. outbox_events        : Transactional Outbox 本地消息表（彻底解决 DB+MQ 双写不一致）
--   2. consumed_events      : Order Consumer 消费者幂等去重表（防 At-least-once 重复履约）
--   3. inventory_deductions : Inventory gRPC 服务幂等核销流水表（防 RPC 重试重复扣减库存）
-- =============================================================================

CREATE TABLE IF NOT EXISTS users (
    id            BIGSERIAL    PRIMARY KEY,
    email         VARCHAR(255) NOT NULL UNIQUE,
    username      VARCHAR(64)  NOT NULL,
    password_hash TEXT         NOT NULL,
    role          VARCHAR(32)  NOT NULL DEFAULT 'user' CHECK (role IN ('user', 'admin')),
    created_at    TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS products (
    id            BIGSERIAL    PRIMARY KEY,
    sku           VARCHAR(64)  NOT NULL UNIQUE,
    name          VARCHAR(255) NOT NULL,
    description   TEXT         NOT NULL DEFAULT '',
    price_cents   BIGINT       NOT NULL CHECK (price_cents > 0),
    is_flash_sale BOOLEAN      NOT NULL DEFAULT TRUE,
    status        VARCHAR(32)  NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'inactive')),
    created_at    TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_products_status_id
    ON products (status, id DESC);

CREATE TABLE IF NOT EXISTS inventory (
    product_id      BIGINT      PRIMARY KEY REFERENCES products(id) ON DELETE CASCADE,
    total_stock     INT         NOT NULL CHECK (total_stock >= 0),
    available_stock INT         NOT NULL CHECK (available_stock >= 0),
    reserved_stock  INT         NOT NULL DEFAULT 0 CHECK (reserved_stock >= 0),
    version         BIGINT      NOT NULL DEFAULT 1,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS orders (
    id               BIGSERIAL    PRIMARY KEY,
    order_no         VARCHAR(64)  NOT NULL UNIQUE,
    user_id          BIGINT       NOT NULL REFERENCES users(id),
    product_id       BIGINT       NOT NULL REFERENCES products(id),
    quantity         INT          NOT NULL CHECK (quantity > 0),
    unit_price_cents BIGINT       NOT NULL CHECK (unit_price_cents > 0),
    total_cents      BIGINT       NOT NULL CHECK (total_cents > 0),
    status           VARCHAR(32)  NOT NULL DEFAULT 'pending_confirm',
    idempotency_key  VARCHAR(128) NOT NULL UNIQUE,
    created_at       TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

-- 幂等扩展 orders.status 约束：同时兼容 V1 状态（created/paid/cancelled）与 V2 异步状态机（pending_confirm/confirmed/failed）
ALTER TABLE orders DROP CONSTRAINT IF EXISTS orders_status_check;
ALTER TABLE orders
    ADD CONSTRAINT orders_status_check
    CHECK (status IN ('created', 'paid', 'pending_confirm', 'confirmed', 'cancelled', 'failed'));

CREATE INDEX IF NOT EXISTS idx_orders_user_id_id
    ON orders (user_id, id DESC);

CREATE INDEX IF NOT EXISTS idx_orders_product_id
    ON orders (product_id);

-- =============================================================================
-- V2 核心表 1：Transactional Outbox 本地消息表
-- 与 orders 表同处于 order-api 的一个本地 PostgreSQL 事务中写入，
-- 杜绝“订单写库成功但发 Redpanda 失败/进程崩溃”导致的静默丢单！
-- =============================================================================
CREATE TABLE IF NOT EXISTS outbox_events (
    id             BIGSERIAL    PRIMARY KEY,
    event_id       VARCHAR(64)  NOT NULL UNIQUE,
    aggregate_type VARCHAR(64)  NOT NULL,
    aggregate_id   VARCHAR(64)  NOT NULL,
    topic          VARCHAR(128) NOT NULL,
    partition_key  VARCHAR(128) NOT NULL,
    payload        JSONB        NOT NULL,
    -- 存储 W3C traceparent（例如 00-<trace_id>-<span_id>-01），打通跨异步 MQ 的 Jaeger 分布式链路！
    trace_parent   VARCHAR(128) NOT NULL DEFAULT '',
    status         VARCHAR(16)  NOT NULL DEFAULT 'PENDING'
                   CHECK (status IN ('PENDING', 'PROCESSING', 'SENT', 'DEAD')),
    retry_count    INT          NOT NULL DEFAULT 0,
    last_error     TEXT         NOT NULL DEFAULT '',
    next_retry_at  TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    sent_at        TIMESTAMPTZ,
    created_at     TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at     TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

-- 部分索引（Partial Index）：只索引尚未发完的事件，保证 Relay 扫描永远保持在极小热集合内（微秒级）
CREATE INDEX IF NOT EXISTS idx_outbox_pending_scan
    ON outbox_events (status, next_retry_at, id)
    WHERE status IN ('PENDING', 'PROCESSING');

CREATE INDEX IF NOT EXISTS idx_outbox_aggregate
    ON outbox_events (aggregate_id);

-- =============================================================================
-- V2 核心表 2：Consumer 消费者幂等去重表
-- 利用 event_id 唯一主键兜底：即使 Redpanda 发生 Rebalance 导致同一条消息重复投递，
-- 消费者在事务内插入该表冲突时自动识别为重复消息，保证“精确一次（Exactly-once）”业务效果。
-- =============================================================================
CREATE TABLE IF NOT EXISTS consumed_events (
    event_id       VARCHAR(64) PRIMARY KEY,
    consumer_group VARCHAR(64) NOT NULL,
    order_no       VARCHAR(64) NOT NULL,
    product_id     BIGINT      NOT NULL,
    result_status  VARCHAR(32) NOT NULL,
    processed_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_consumed_events_product_id
    ON consumed_events (product_id);

-- =============================================================================
-- V2 核心表 3：Inventory gRPC 服务幂等核销流水表
-- 独立库存服务自身的防重边界：当 order-consumer 调用 DeductStock 遭遇网络超时后发起重试，
-- inventory-rpc 依靠 idempotency_key 唯一约束绝不重复扣减 PostgreSQL 库存！
-- =============================================================================
CREATE TABLE IF NOT EXISTS inventory_deductions (
    id              BIGSERIAL   PRIMARY KEY,
    idempotency_key VARCHAR(128) NOT NULL UNIQUE,
    order_no        VARCHAR(64) NOT NULL,
    product_id      BIGINT      NOT NULL REFERENCES products(id) ON DELETE CASCADE,
    quantity        INT         NOT NULL CHECK (quantity > 0),
    status          VARCHAR(32) NOT NULL DEFAULT 'deducted' CHECK (status IN ('deducted', 'released')),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_inventory_deductions_product_id
    ON inventory_deductions (product_id);
