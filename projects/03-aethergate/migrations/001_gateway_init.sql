-- =============================================================================
-- AetherGate 阶段 A（M3-T3）数据库迁移脚本：LLM Gateway 核心控制面与异步计费账本
--
-- 设计原则（对齐 Stage 4A 教程《01-gorm-in-production-and-orm-vs-sqlc.md》）：
--   1. 严禁生产环境依赖 GORM AutoMigrate() 自动改表！所有 DDL 统一由版本化 SQL 管理。
--   2. 严格幂等（CREATE TABLE IF NOT EXISTS / ON CONFLICT DO NOTHING），支持服务重启重复校验。
--   3. API Key 绝不存明文！仅保存 SHA-256 十六进制哈希与前 12 位展示前缀（key_prefix）。
--   4. 金额统一使用 BIGINT 整数 MicroUSD（1 USD = 1,000,000 MicroUSD），严禁使用 FLOAT/DOUBLE。
--   5. usage_records 通过 UNIQUE(request_id) 实现异步计费幂等落库，重放不重复扣费。
-- =============================================================================

CREATE TABLE IF NOT EXISTS tenants (
    id              VARCHAR(64) PRIMARY KEY,
    name            VARCHAR(128) NOT NULL,
    rpm_limit       INTEGER      NOT NULL DEFAULT 60 CHECK (rpm_limit >= 0),
    tpm_limit       INTEGER      NOT NULL DEFAULT 100000 CHECK (tpm_limit >= 0),
    is_active       BOOLEAN      NOT NULL DEFAULT TRUE,
    created_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS api_keys (
    id              BIGSERIAL PRIMARY KEY,
    tenant_id       VARCHAR(64)  NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    name            VARCHAR(128) NOT NULL,
    key_prefix      VARCHAR(24)  NOT NULL,
    key_hash        CHAR(64)     NOT NULL UNIQUE,
    is_active       BOOLEAN      NOT NULL DEFAULT TRUE,
    last_used_at    TIMESTAMPTZ,
    expires_at      TIMESTAMPTZ,
    created_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_api_keys_tenant_id ON api_keys (tenant_id);

CREATE TABLE IF NOT EXISTS usage_records (
    id                BIGSERIAL PRIMARY KEY,
    request_id        VARCHAR(128) NOT NULL UNIQUE,
    tenant_id         VARCHAR(64)  NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    api_key_id        BIGINT       NOT NULL DEFAULT 0,
    endpoint          VARCHAR(64)  NOT NULL,
    model             VARCHAR(128) NOT NULL,
    provider          VARCHAR(64)  NOT NULL,
    prompt_tokens     INTEGER      NOT NULL DEFAULT 0 CHECK (prompt_tokens >= 0),
    completion_tokens INTEGER      NOT NULL DEFAULT 0 CHECK (completion_tokens >= 0),
    total_tokens      INTEGER      NOT NULL DEFAULT 0 CHECK (total_tokens >= 0),
    cost_micro_usd    BIGINT       NOT NULL DEFAULT 0 CHECK (cost_micro_usd >= 0),
    ttft_ms           BIGINT       NOT NULL DEFAULT 0,
    latency_ms        BIGINT       NOT NULL DEFAULT 0,
    status_code       INTEGER      NOT NULL DEFAULT 200,
    is_stream         BOOLEAN      NOT NULL DEFAULT FALSE,
    estimated         BOOLEAN      NOT NULL DEFAULT FALSE,
    client_canceled   BOOLEAN      NOT NULL DEFAULT FALSE,
    fallback_used     BOOLEAN      NOT NULL DEFAULT FALSE,
    created_at        TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

-- 高频租户账单按时间倒序分页查询复合索引（消除 Filesort 与全表扫描）
CREATE INDEX IF NOT EXISTS idx_usage_records_tenant_created
    ON usage_records (tenant_id, created_at DESC);

-- =============================================================================
-- 内置演示租户与演示 API Key 种子数据（幂等写入，方便零基础学员开箱即测）
--
-- 演示租户 1（默认标准配额）：
--   tenant_id = "tenant-demo"  (RPM=60, TPM=100000)
--   明文 Key  = "ag-demo-key-2026"
--   SHA-256   = sha256("ag-demo-key-2026")
--
-- 演示租户 2（紧配额，用于 5 秒触发 HTTP 429 限流实验）：
--   tenant_id = "tenant-tight" (RPM=3, TPM=600)
--   明文 Key  = "ag-tight-key-2026"
--   SHA-256   = sha256("ag-tight-key-2026")
-- =============================================================================

INSERT INTO tenants (id, name, rpm_limit, tpm_limit, is_active)
VALUES
    ('tenant-demo',  'Demo Standard Tenant', 60, 100000, TRUE),
    ('tenant-tight', 'Tight Quota Lab Tenant', 3, 600, TRUE)
ON CONFLICT (id) DO NOTHING;
