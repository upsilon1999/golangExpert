-- =============================================================================
-- Migration 000001 UP: 初始化账户表与资金流水表（lab02 并发锁与 sqlc 实验）
--
-- 设计要点（初学者必读）：
-- 1. 金额一律用 BIGINT 存“最小货币单位（分）”，严禁用 FLOAT/REAL/DOUBLE PRECISION
--    （二进制浮点数会产生 0.1 + 0.2 = 0.30000000000000004 账务灾难）。
-- 2. version 字段用于乐观锁（Optimistic Locking / CAS）版本比对。
-- 3. CHECK (balance_cents >= 0) 是数据库层最后一道防线，但请注意：
--    它无法阻止“读-改-写覆盖更新（Lost Update）”导致的超卖！本实验会亲手复现这一点。
-- =============================================================================

CREATE TABLE IF NOT EXISTS accounts (
    id            BIGSERIAL    PRIMARY KEY,
    owner         TEXT         NOT NULL UNIQUE,
    balance_cents BIGINT       NOT NULL CHECK (balance_cents >= 0),
    version       BIGINT       NOT NULL DEFAULT 1,
    created_at    TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS ledger_entries (
    id            BIGSERIAL    PRIMARY KEY,
    account_id    BIGINT       NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    delta_cents   BIGINT       NOT NULL,
    reason        TEXT         NOT NULL,
    created_at    TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_ledger_entries_account_id ON ledger_entries(account_id);
