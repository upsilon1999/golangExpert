-- =============================================================================
-- Lab 4 真实 PostgreSQL 16 双会话 SQLSTATE 40P01 死锁复现与诊断脚本
-- 请打开两个 PowerShell 窗口分别连入：
--   docker exec -it gx-postgres psql -U postgres -d flashflow
-- =============================================================================

-- [步骤 0：在窗口 A 初始化两张账户行]
DROP TABLE IF EXISTS ts_lab04_accounts;
CREATE TABLE ts_lab04_accounts (
    id            BIGINT PRIMARY KEY,
    balance_cents BIGINT NOT NULL
);
INSERT INTO ts_lab04_accounts (id, balance_cents) VALUES (1, 100000), (2, 100000);

-- [步骤 1：窗口 A 锁住 1 号账户（不提交）]
-- BEGIN;
-- SELECT id, balance_cents FROM ts_lab04_accounts WHERE id = 1 FOR UPDATE;

-- [步骤 2：窗口 B 锁住 2 号账户（不提交）]
-- BEGIN;
-- SELECT id, balance_cents FROM ts_lab04_accounts WHERE id = 2 FOR UPDATE;

-- [步骤 3：窗口 A 尝试锁 2 号账户（此时窗口 A 卡住等待窗口 B）]
-- SELECT id, balance_cents FROM ts_lab04_accounts WHERE id = 2 FOR UPDATE;

-- [步骤 4：窗口 B 尝试锁 1 号账户 -> 约 1 秒后 PG 死锁检测器触发 ERROR: deadlock detected (40P01)！]
-- SELECT id, balance_cents FROM ts_lab04_accounts WHERE id = 1 FOR UPDATE;

-- [诊断 SQL：在窗口 C（锁等待期间）瞬间抓出谁锁住了谁！]
SELECT pid,
       state,
       wait_event_type,
       wait_event,
       now() - xact_start AS xact_duration,
       pg_blocking_pids(pid) AS blocked_by_pids,
       left(query, 80) AS query_preview
FROM pg_stat_activity
WHERE datname = current_database()
  AND pid <> pg_backend_pid()
  AND state <> 'idle'
ORDER BY xact_start ASC;

-- [修复示范：双会话无论 1->2 还是 2->1，一律按 id ASC 固定顺序加锁，彻底消灭环路等待！]
-- BEGIN;
-- SELECT id, balance_cents FROM ts_lab04_accounts WHERE id IN (1, 2) ORDER BY id ASC FOR UPDATE;
-- UPDATE ts_lab04_accounts SET balance_cents = balance_cents - 100 WHERE id = 1;
-- UPDATE ts_lab04_accounts SET balance_cents = balance_cents + 100 WHERE id = 2;
-- COMMIT;
