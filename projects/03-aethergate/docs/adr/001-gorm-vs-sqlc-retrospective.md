# ADR-001：为什么在 `AetherGate` 选择 `GORM`（+ 原生 SQL 逃生舱）？—— 对比 `FlashFlow` 的 `pgx/v5 + sqlc` 实战复盘

- **状态**：已采纳（Accepted）
- **所属项目**：`03-aethergate`（同时复盘对比 `02-flashflow`）
- **关联阶段**：Stage 4A & Stage 4B（项目三 `AetherGate` 阶段 A + 阶段 B）

---

## 1. 背景与约束（Context）

在本课程体系中，我们刻意在两个旗舰项目中采用了截然不同的 Go 数据访问层选型：
- **项目二 `02-flashflow`（高并发秒杀与订单系统）**：仅包含 5 张核心表（`users`、`products`、`orders`、`outbox_events`、`consumed_events`），但面临极端高并发写热点、行锁竞争（`SELECT ... FOR UPDATE`）、连接池毫秒级敏感度，因此我们在 [FlashFlow ADR-002](../../../02-flashflow/docs/adr/002-pgx-sqlc-over-orm.md) 中选择了 **`pgx/v5 + sqlc`**。
- **项目三 `03-aethergate`（AI 统一网关 + 企业级 RAG + Agent 异步平台）**：业务域从 1 个急剧膨胀到 3 个子系统，数据表增长至 **8 张核心表**（`tenants`、`api_keys`、`usage_records`、`knowledge_documents`、`document_chunks`、`agent_runs`、`agent_steps`、`agent_support_tickets`），未来还会持续叠加模型路由规则、Prompt 模板、审计日志、租户计费账单、多条件后台管理筛选等控制面表；与此同时，RAG 在线检索又依赖 PostgreSQL 深度方言（`pgvector` `<=>` 运算符、`SET LOCAL hnsw.ef_search`、`tsvector` GIN 索引、单 SQL CTE + `FULL OUTER JOIN` + RRF 窗口函数）。

我们需要回答一个真实团队每周都在争论的架构选型问题：**在业务表激增且存在复杂 PostgreSQL 扩展 SQL 的 AI 平台后端里，到底该继续全量手写 `sqlc`，全量用 `GORM`，还是走“80% GORM + 20% 原生 SQL 逃生舱”的混合范式？**

---

## 2. 备选方案对比（Options Considered）

| 维度 | 方案 A（推荐）：`GORM`（严格隔离 PO）+ 20% 原生 SQL 逃生舱 | 方案 B：全量 `pgx/v5 + sqlc` | 方案 C：全量 `GORM` + `AutoMigrate` + 模型直通业务层 |
| :--- | :--- | :--- | :--- |
| **核心思路** | `internal/domain/` 零 ORM 依赖；`gormrepo` 内部用未导出 PO 承接 80% 控制面 CRUD 与事务；`pgvector` RRF 与乐观锁 CAS 等复杂 SQL 直接用 `tx.Raw` / `tx.Exec` | 所有 8 张表的增删改查、后台多条件动态筛选与 `pgvector` CTE 全部手写 SQL 并用 `sqlc` 生成 Go 代码 | 直接把带 `gorm:"..."` tag 的结构体同时当 DB 模型、Domain 实体和 Gin JSON 响应，启动时跑 `db.AutoMigrate()` |
| **控制面 CRUD 开发效率** | **高**：8 张控制面表的分页、多条件可选筛选、关联查询开发速度极快 | **中偏低**：多条件动态 `WHERE` 筛选需写大量 `($1::text = '' OR col = $1)` 样板 SQL，改字段需重跑生成 | **表面最快**，但后期重构与排坑成本极高 |
| **PostgreSQL 专有扩展（`pgvector` / CTE / 窗口函数）支持度** | **极佳**：复杂查询直接退回原生 `tx.Raw(hybridSQL, ...)`，100% 掌控执行计划，零 ORM 妥协 | **优秀**（但需额外配置 `pgvector` 自定义类型映射覆盖 `sqlc.yaml`） | **极差**：ORM 链式 API 根本无法优雅表达 `FULL OUTER JOIN` + `ROW_NUMBER()` + `SET LOCAL hnsw.ef_search` |
| **性能与零值/反射风险** | 开启 `SkipDefaultTransaction: true` 后性能接近原生 `database/sql`（底层即 `pgx/v5`）；通过 `map[string]any` 更新 + 版本化 SQL 迁移彻底规避 GORM 6 大坑 | **极致性能**：零反射、编译期 SQL 静态类型检查，无零值更新陷阱 | **高危**：默认隐式事务平白损失 ~30% 写性能，结构体零值静默跳过（如禁用 API Key 失败！），`AutoMigrate` 生产锁表事故 |
| **架构演进与可替换性** | **高**：领域层只认 `domain.RAGRepository` 等纯接口，热点表随时可局部替换为原生 `pgxpool` | **高**：接口清晰，但控制面迭代速度略慢 | **极低**：GORM 与数据库列强耦合泄漏到全项目 |

---

## 3. 最终决策（Decision）

我们决定在 `AetherGate` 采用 **方案 A：`GORM`（严格边界隔离）+ 20% 原生 SQL 逃生舱**，并固化以下 6 条工程铁律（已在代码中 100% 落地）：

1. **领域层绝对纯净（Clean Architecture 红线）**：[`internal/domain/`](../../internal/domain/) 下所有文件**零引入 `gorm`**；所有带 GORM tag 的 PO（`tenantModel`、`apiKeyModel`、`knowledgeDocumentModel`、`agentRunModel` 等）全部未导出并封闭在 [`internal/repository/gormrepo/`](../../internal/repository/gormrepo/) 内。
2. **80/20 混合职责分工明确**：
   - **80% 控制面与常规写路径用 GORM**：租户/API Key 生命周期管理（[`tenant_repo.go`](../../internal/repository/gormrepo/tenant_repo.go)）、幂等批量账单写入（[`usage_repo.go`](../../internal/repository/gormrepo/usage_repo.go)）、文档元数据与 Agent 运行态查询。
   - **20% 高性能/强方言路径直写原生 SQL**：
     - `pgvector` HNSW + `tsvector` GIN 单 SQL CTE RRF 混合召回（[`rag_repo.go#HybridSearch`](../../internal/repository/gormrepo/rag_repo.go)）；
     - 文档切片批量向量写入 `CAST(? AS vector)`（[`rag_repo.go#ReplaceDocumentChunks`](../../internal/repository/gormrepo/rag_repo.go)）；
     - Agent 多 Worker 租约原子抢占 `UPDATE ... WHERE status='PENDING' OR lease_expires_at < ?`（[`agent_repo.go#ClaimRunLease`](../../internal/repository/gormrepo/agent_repo.go)）。
3. **生产级初始化配置（[`gormrepo/db.go`](../../internal/repository/gormrepo/db.go)）**：强制 `SkipDefaultTransaction: true`（省去 30% 单条 SQL 隐式事务往返）、`PrepareStmt: false`（兼容 PgBouncer）、显式配置 `*sql.DB` 连接池 4 大参数、自定义 `slog` 慢查询日志（> 200ms 告警）。
4. **严禁生产 `AutoMigrate()`**：所有 DDL 与索引变更统一由内嵌版本化 SQL 迁移 [`migrations/001_gateway_init.sql`](../../migrations/001_gateway_init.sql) 与 [`migrations/002_rag_and_agent.sql`](../../migrations/002_rag_and_agent.sql) 严格管理。
5. **彻底消灭零值更新静默丢失**：所有部分更新（如禁用 API Key `is_active=false`、清空 `error_message=""`、重置 `chunk_count=0`）一律使用 `map[string]any` 传参。
6. **底层错误统一翻译（[`gormrepo/models.go#mapErr`](../../internal/repository/gormrepo/models.go)）**：将 `gorm.ErrRecordNotFound` 与 `*pgconn.PgError`（`23505`/`23503`/`23514`）全部翻译为纯领域哨兵错误（`domain.ErrNotFound`、`domain.ErrConflict`、`domain.ErrInvalidArgument`）。

### 附：跨项目选型速查决策表（`FlashFlow` vs `AetherGate`）

| 业务特征 | 优先选择 `pgx/v5 + sqlc`（`FlashFlow` 范式） | 优先选择 `GORM + 原生 SQL 逃生舱`（`AetherGate` 范式） |
| :--- | :--- | :--- |
| 核心关注点 | 极致吞吐、行锁/死锁/执行计划完全掌控、零反射开销 | 多业务域快速迭代、表数量多（> 10 张）、动态管理后台筛选多 |
| 典型场景 | 秒杀扣库存、支付清结算、高频交易账务核心 | AI 网关控制面、SaaS 多租户管理、工作流/知识库元信息平台 |
| SQL 复杂度 | 固定核心交易 SQL 较少且极度敏感 | 80% 简单 CRUD + 少量复杂分析/向量检索 SQL |

---

## 4. 后果与演进触发条件（Consequences & Revisit Triggers）

- **正向收益**：
  - 兼得 GORM 在多表控制面 CRUD 上的研发效率，以及原生 SQL 在 `pgvector` RRF 与乐观锁 CAS 上的 100% 掌控力；
  - 学员通过亲手经历 `FlashFlow (sqlc)` → `AetherGate (GORM + 原生 SQL)`，真正建立起不站队、看场景做权衡的架构师选型视野。
- **接受的代价与缓解措施**：
  - **代价 1**：`PO ↔ Domain` 双向映射与 `tx.Raw` SQL 缺少编译期字段拼写校验；**缓解**：通过 `gormrepo/phaseb_repo_test.go` 与 `repo_test.go` 在真实 Docker PostgreSQL 上执行自动化集成测试覆盖每一条 SQL。
  - **代价 2**：GORM 底层依赖 `database/sql` 适配层，无法直接使用 `pgxpool` 原生 `CopyFrom` 协议；**缓解**：当前微批写入量（每批 32 条账单或单文档几十个切片）远未触及瓶颈。
- **何时推翻本决策（架构演进红线）**：
  1. 当 `usage_records` 计费写入峰值超过 **5,000 rows/sec** 或单次 RAG 批量导入超过 **100,000 chunks/min** 时，应将 `UsageRepo` 与 `RAGRepo` 两个热点仓储独立替换为原生 `pgxpool.CopyFrom`（利用 Clean Architecture 接口隔离，上层业务零改动）；
  2. 当团队规模扩大且核心数据面拆分为独立微服务时，可将高频数据面（计费/检索）切换为 `pgx/v5 + sqlc`，控制面（租户/权限/后台）继续保留 `GORM`。
