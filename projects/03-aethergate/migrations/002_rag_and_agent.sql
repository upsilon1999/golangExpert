-- =============================================================================
-- AetherGate 阶段 B（M3-T4）数据库迁移脚本：企业级 RAG 混合检索与 Agent 持久化状态机
--
-- 设计原则（对齐 Stage 4B 教程 04a / 04b 与 Clean Architecture 红线）：
--   1. 严禁生产环境依赖 GORM AutoMigrate() 自动改表！由版本化纯 SQL 严格控制所有 DDL 与索引。
--   2. knowledge_documents 通过 UNIQUE(tenant_id, content_hash) 实现文档上传幂等去重，
--      避免用户连点上传造成重复切片与重复消耗 Embedding 费用。
--   3. document_chunks 同时维护：
--      - pgvector HNSW 索引（vector_cosine_ops，与查询 <=> 余弦距离运算符严格一致！）
--      - PostgreSQL GIN 全文索引（to_tsvector('simple', search_text) 配合中英双语分词）
--      两者通过单 SQL CTE + RRF（Reciprocal Rank Fusion）融合排序，强绑定 tenant_id 隔离！
--   4. agent_runs 通过 version 乐观锁 + lease_expires_at 租约字段支撑多 Worker 防重抢与
--      OOMKill 宕机断点续跑；agent_steps 通过 UNIQUE(run_id, step_no) 保证检查点幂等落库。
--   5. agent_support_tickets 通过 UNIQUE(idempotency_key) 演示写副作用工具的精确一次保障。
-- =============================================================================

CREATE EXTENSION IF NOT EXISTS vector;

-- -----------------------------------------------------------------------------
-- 1. 企业级 RAG 知识库：文档主表 + 切片向量/全文双索引表
-- -----------------------------------------------------------------------------

CREATE TABLE IF NOT EXISTS knowledge_documents (
    id            VARCHAR(64)  PRIMARY KEY,
    tenant_id     VARCHAR(64)  NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    title         VARCHAR(256) NOT NULL,
    source        VARCHAR(128) NOT NULL DEFAULT 'upload',
    content       TEXT         NOT NULL,
    content_hash  CHAR(64)     NOT NULL,
    status        VARCHAR(32)  NOT NULL DEFAULT 'PENDING'
                  CHECK (status IN ('PENDING', 'PROCESSING', 'READY', 'FAILED')),
    chunk_count   INTEGER      NOT NULL DEFAULT 0 CHECK (chunk_count >= 0),
    error_message TEXT         NOT NULL DEFAULT '',
    created_at    TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    UNIQUE (tenant_id, content_hash)
);

CREATE INDEX IF NOT EXISTS idx_knowledge_docs_tenant_created
    ON knowledge_documents (tenant_id, created_at DESC);

CREATE TABLE IF NOT EXISTS document_chunks (
    id            BIGSERIAL    PRIMARY KEY,
    document_id   VARCHAR(64)  NOT NULL REFERENCES knowledge_documents(id) ON DELETE CASCADE,
    tenant_id     VARCHAR(64)  NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    chunk_index   INTEGER      NOT NULL CHECK (chunk_index >= 0),
    section_title VARCHAR(256) NOT NULL DEFAULT '',
    content       TEXT         NOT NULL,
    search_text   TEXT         NOT NULL,
    token_count   INTEGER      NOT NULL DEFAULT 0 CHECK (token_count >= 0),
    embedding     vector(384)  NOT NULL,
    created_at    TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    UNIQUE (document_id, chunk_index)
);

CREATE INDEX IF NOT EXISTS idx_doc_chunks_tenant_doc
    ON document_chunks (tenant_id, document_id);

-- HNSW 向量近邻索引：必须使用 vector_cosine_ops 以匹配查询中的 <=> 余弦距离运算符！
CREATE INDEX IF NOT EXISTS idx_doc_chunks_embedding_hnsw
    ON document_chunks USING hnsw (embedding vector_cosine_ops)
    WITH (m = 16, ef_construction = 64);

-- PostgreSQL 原生 GIN 倒排全文索引（对 Go 预处理好的中英双语分词 search_text 建索引）
CREATE INDEX IF NOT EXISTS idx_doc_chunks_search_gin
    ON document_chunks USING gin (to_tsvector('simple', search_text));

-- -----------------------------------------------------------------------------
-- 2. Agent 持久化异步状态机：运行主表 + 每步检查点表 + 幂等工单演示表
-- -----------------------------------------------------------------------------

CREATE TABLE IF NOT EXISTS agent_runs (
    id                  VARCHAR(64)  PRIMARY KEY,
    tenant_id           VARCHAR(64)  NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    api_key_id          BIGINT       NOT NULL DEFAULT 0,
    goal                TEXT         NOT NULL,
    model               VARCHAR(128) NOT NULL DEFAULT 'gpt-4o-mini',
    status              VARCHAR(32)  NOT NULL DEFAULT 'PENDING'
                        CHECK (status IN ('PENDING', 'RUNNING', 'WAITING_TOOL', 'COMPLETED', 'FAILED', 'TIMEOUT', 'CANCELLED')),
    version             BIGINT       NOT NULL DEFAULT 1 CHECK (version >= 1),
    lease_owner         VARCHAR(128) NOT NULL DEFAULT '',
    lease_expires_at    TIMESTAMPTZ,
    cancel_requested    BOOLEAN      NOT NULL DEFAULT FALSE,
    max_steps           INTEGER      NOT NULL DEFAULT 6 CHECK (max_steps >= 1 AND max_steps <= 30),
    max_total_tokens    INTEGER      NOT NULL DEFAULT 16000 CHECK (max_total_tokens >= 100),
    timeout_sec         INTEGER      NOT NULL DEFAULT 120 CHECK (timeout_sec >= 5 AND timeout_sec <= 600),
    current_step        INTEGER      NOT NULL DEFAULT 0 CHECK (current_step >= 0),
    total_tokens        INTEGER      NOT NULL DEFAULT 0 CHECK (total_tokens >= 0),
    total_cost_micro_usd BIGINT      NOT NULL DEFAULT 0 CHECK (total_cost_micro_usd >= 0),
    final_answer        TEXT         NOT NULL DEFAULT '',
    error_message       TEXT         NOT NULL DEFAULT '',
    created_at          TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at          TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    finished_at         TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_agent_runs_tenant_created
    ON agent_runs (tenant_id, created_at DESC);

-- 部分索引：只索引活跃运行中的任务，供租约超时恢复巡检协程毫秒级捞取孤儿任务
CREATE INDEX IF NOT EXISTS idx_agent_runs_active_lease
    ON agent_runs (status, lease_expires_at)
    WHERE status IN ('RUNNING', 'WAITING_TOOL');

CREATE TABLE IF NOT EXISTS agent_steps (
    id              BIGSERIAL    PRIMARY KEY,
    run_id          VARCHAR(64)  NOT NULL REFERENCES agent_runs(id) ON DELETE CASCADE,
    step_no         INTEGER      NOT NULL CHECK (step_no >= 1),
    step_type       VARCHAR(32)  NOT NULL
                    CHECK (step_type IN ('thought', 'tool_call', 'tool_result', 'final_answer', 'error')),
    tool_name       VARCHAR(128) NOT NULL DEFAULT '',
    tool_call_id    VARCHAR(128) NOT NULL DEFAULT '',
    tool_args       TEXT         NOT NULL DEFAULT '',
    tool_output     TEXT         NOT NULL DEFAULT '',
    idempotency_key VARCHAR(256) NOT NULL DEFAULT '',
    content         TEXT         NOT NULL DEFAULT '',
    tokens_used     INTEGER      NOT NULL DEFAULT 0 CHECK (tokens_used >= 0),
    latency_ms      BIGINT       NOT NULL DEFAULT 0 CHECK (latency_ms >= 0),
    created_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    UNIQUE (run_id, step_no)
);

CREATE INDEX IF NOT EXISTS idx_agent_steps_run_step
    ON agent_steps (run_id, step_no ASC);

-- 演示写副作用工具（create_support_ticket）的数据库级幂等去重表：
-- 即使 Worker 崩溃重跑同一 step，同一 idempotency_key 也绝不会创建重复工单！
CREATE TABLE IF NOT EXISTS agent_support_tickets (
    id              VARCHAR(64)  PRIMARY KEY,
    tenant_id       VARCHAR(64)  NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    idempotency_key VARCHAR(256) NOT NULL UNIQUE,
    title           VARCHAR(256) NOT NULL,
    severity        VARCHAR(32)  NOT NULL DEFAULT 'medium',
    description     TEXT         NOT NULL,
    created_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_agent_tickets_tenant_created
    ON agent_support_tickets (tenant_id, created_at DESC);
