-- =============================================================================
-- queries/accounts.sql — 供 sqlc 编译期校验并生成 Go 代码的 SQL 集合
--
-- sqlc 注释语法：-- name: <Go方法名> <:one | :many | :exec | :execrows>
-- =============================================================================

-- name: CreateAccount :one
INSERT INTO accounts (owner, balance_cents)
VALUES ($1, $2)
RETURNING id, owner, balance_cents, version, created_at, updated_at;

-- name: GetAccount :one
SELECT id, owner, balance_cents, version, created_at, updated_at
FROM accounts
WHERE id = $1;

-- name: GetAccountByOwner :one
SELECT id, owner, balance_cents, version, created_at, updated_at
FROM accounts
WHERE owner = $1;

-- name: GetAccountForUpdate :one
-- 悲观行锁：在当前事务结束（COMMIT/ROLLBACK）前，阻塞其他事务对该行的 FOR UPDATE 或 UPDATE。
-- 使用 NO KEY UPDATE 在不修改主键时可进一步降低外键检查锁冲突；这里使用最经典的 FOR UPDATE 方便教学。
SELECT id, owner, balance_cents, version, created_at, updated_at
FROM accounts
WHERE id = $1
FOR UPDATE;

-- name: UpdateAccountBalanceUnsafe :one
-- 【仅用于教学反例】直接覆盖余额，不检查版本也不做相对增减，并发下必然触发“更新丢失（Lost Update）”！
UPDATE accounts
SET balance_cents = $2,
    updated_at    = NOW()
WHERE id = $1
RETURNING id, owner, balance_cents, version, created_at, updated_at;

-- name: UpdateAccountBalanceOptimistic :execrows
-- 乐观锁（CAS）：仅当 id 匹配且 version 与刚读到的版本号一致、且余额足够时才更新，同时 version + 1。
-- 返回受影响行数（execrows）：1 表示抢锁更新成功，0 表示中途已被别人修改（版本号过期）或余额不足。
UPDATE accounts
SET balance_cents = balance_cents - $2,
    version       = version + 1,
    updated_at    = NOW()
WHERE id = $1
  AND version = $3
  AND balance_cents >= $2;

-- name: DeductAccountBalanceAtomic :one
-- 原子条件扣款（单行场景最推荐）：把“检查余额 >= 扣款额”和“扣减余额”合并到数据库内部同一条原子 UPDATE 中，
-- PostgreSQL 执行 UPDATE 时会自动对该行加排他行锁，并在条件不满足时返回 pgx.ErrNoRows。
UPDATE accounts
SET balance_cents = balance_cents - $2,
    version       = version + 1,
    updated_at    = NOW()
WHERE id = $1
  AND balance_cents >= $2
RETURNING id, owner, balance_cents, version, created_at, updated_at;

-- name: AddAccountBalance :one
-- 相对增减余额（用于已持有 FOR UPDATE 行锁后的安全入账/扣款）
UPDATE accounts
SET balance_cents = balance_cents + $2,
    version       = version + 1,
    updated_at    = NOW()
WHERE id = $1
RETURNING id, owner, balance_cents, version, created_at, updated_at;

-- name: InsertLedgerEntry :one
INSERT INTO ledger_entries (account_id, delta_cents, reason)
VALUES ($1, $2, $3)
RETURNING id, account_id, delta_cents, reason, created_at;

-- name: SumLedgerByAccount :one
SELECT
    COUNT(*)::BIGINT                         AS entry_count,
    COALESCE(SUM(delta_cents), 0)::BIGINT    AS total_delta_cents
FROM ledger_entries
WHERE account_id = $1;

-- name: ResetLabTables :exec
TRUNCATE TABLE ledger_entries, accounts RESTART IDENTITY CASCADE;
