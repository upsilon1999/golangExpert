-- =============================================================================
-- golangExpert PostgreSQL 16 (pgvector) 首次初始化脚本
-- 挂载位置：/docker-entrypoint-initdb.d/01-init-databases.sql
--
-- 执行机制说明（初学者必知）：
--   PostgreSQL 官方镜像仅在数据目录（postgres_data 卷）为空的“第一次启动”时，
--   自动按文件名字母顺序执行 /docker-entrypoint-initdb.d/ 下的 .sql / .sh 文件。
--   如果后续你修改了本文件，必须先执行：
--       docker compose --profile all down -v
--   彻底删除旧数据卷再重新 up -d，本脚本才会再次执行。
-- =============================================================================

-- 1. 创建项目二（FlashFlow）与项目三（AetherGate）的独立业务数据库
--    为什么隔离为两个库而不是全塞进默认 postgres 库？
--    因为真实工程中每个独立业务域应有独立的数据库边界（权限、连接池、迁移历史互不干扰）。
CREATE DATABASE flashflow;
CREATE DATABASE aethergate;

-- 2. 在默认 postgres 库启用扩展（方便 Stage 2 快速做临时 SQL 实验）
\connect postgres
CREATE EXTENSION IF NOT EXISTS vector;
CREATE EXTENSION IF NOT EXISTS pg_stat_statements;

-- 3. 在 flashflow 库启用扩展
--    注意：PostgreSQL 的 EXTENSION 是“库级别（Database-scoped）”的！
--    在默认库执行过 CREATE EXTENSION，并不会自动继承到新建的 flashflow 库，必须 \connect 切换后分别安装。
\connect flashflow
CREATE EXTENSION IF NOT EXISTS vector;
CREATE EXTENSION IF NOT EXISTS pg_stat_statements;

-- 4. 在 aethergate 库启用扩展（支撑项目三 RAG pgvector 混合检索与慢查询观测）
\connect aethergate
CREATE EXTENSION IF NOT EXISTS vector;
CREATE EXTENSION IF NOT EXISTS pg_stat_statements;
