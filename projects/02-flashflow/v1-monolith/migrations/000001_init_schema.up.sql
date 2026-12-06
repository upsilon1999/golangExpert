-- =============================================================================
-- FlashFlow V1 模块化单体核心业务表（PostgreSQL 16）
-- 严格对齐 docs/design/02-projects-architecture.md 的数据模型规划，
-- 并为 V2 演进预留 reserved_stock 与 version 字段。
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
    -- 金额一律使用整数“分（cents）”存储，杜绝 IEEE-754 浮点数精度灾难
    price_cents   BIGINT       NOT NULL CHECK (price_cents > 0),
    is_flash_sale BOOLEAN      NOT NULL DEFAULT TRUE,
    status        VARCHAR(32)  NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'inactive')),
    created_at    TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

-- 游标分页（Keyset Pagination）联合索引：支撑 WHERE status = 'active' AND id < $cursor ORDER BY id DESC LIMIT $n
CREATE INDEX IF NOT EXISTS idx_products_status_id
    ON products (status, id DESC);

CREATE TABLE IF NOT EXISTS inventory (
    product_id      BIGINT      PRIMARY KEY REFERENCES products(id) ON DELETE CASCADE,
    total_stock     INT         NOT NULL CHECK (total_stock >= 0),
    available_stock INT         NOT NULL CHECK (available_stock >= 0),
    -- 预留库存字段：V1 单体直接扣减 available_stock，V2 分布式演进时用于两阶段预扣核销
    reserved_stock  INT         NOT NULL DEFAULT 0 CHECK (reserved_stock >= 0),
    -- 乐观锁版本号：每次库存变更单调递增，用于乐观锁 CAS 对比实验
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
    status           VARCHAR(32)  NOT NULL DEFAULT 'created' CHECK (status IN ('created', 'paid', 'cancelled')),
    -- 全局唯一幂等键：同一用户重试提交同一幂等键时，依靠数据库唯一约束兜底防重复下单
    idempotency_key  VARCHAR(128) NOT NULL UNIQUE,
    created_at       TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

-- 用户订单游标分页索引：彻底避免深分页 OFFSET 全扫描，单页查询恒定毫秒级
CREATE INDEX IF NOT EXISTS idx_orders_user_id_id
    ON orders (user_id, id DESC);

-- 商品维度订单核对索引：方便压测结束后秒级统计某 SKU 真实成交总件数（验证是否 0 超卖）
CREATE INDEX IF NOT EXISTS idx_orders_product_id
    ON orders (product_id);
