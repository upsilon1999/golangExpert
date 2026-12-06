# 03a — PostgreSQL 零基础工程化：`pgxpool` 连接池、`golang-migrate` 与 `pgx/v5 + sqlc`

> **所属阶段**：Stage 2B（上）— PostgreSQL 零基础工程化  
> **建议学习时长**：3.5 ~ 4.5 小时  
> **前置阅读**：
> - [02 — 从 `net/http` 到 Gin 生产架构、Clean Architecture 与手动依赖注入](./02-gin-production-architecture.md)
> - [`infra/` — 本机 Docker 基础设施底座与零基础操作指南](../../infra/README.md)
> - [08 — `context.Context` 树形取消与防泄漏](../01-go-internals/08-context-propagation-and-lifecycle.md)  
> **下一篇**：[03b — PostgreSQL 事务 ACID、MVCC 多版本快照、行锁与死锁实战](./03b-postgresql-transactions-mvcc-and-locks.md)  
> **配套实验**：[Mini-Lab 2 — PostgreSQL + `pgx/v5 + sqlc` 并发超卖、MVCC 与死锁实战](./labs/lab02-pg-lock-and-sqlc/README.md)

---

## 1. 学习目标（学完本篇你能做到什么？）

- [ ] 能够从 PostgreSQL **一连接一操作系统进程（Process-per-Connection）** 的底层架构出发，准确配置 `pgxpool` 的 5 大核心调优参数，并解释为什么把连接池 `MaxConns` 调成 500 反而会把数据库打崩。
- [ ] 能够说清 Go 标准库 `database/sql` 与 **`jackc/pgx/v5` 原生驱动** 的核心差异，写出带启动期 `Ping` 校验和防泄漏保护的生产级连接池初始化代码。
- [ ] 能够独立运用 **`golang-migrate`（版本化 `up/down` SQL 迁移）** 与 **`sqlc`（编译期 SQL 解析与强类型 Go 代码生成）** 完成从建表到强类型 CRUD 的端到端工作流，并安全处理迁移 `dirty` 状态。
- [ ] 能够在 Clean Architecture 下用 **`TxRunner` + `sqlc.Querier` 接口** 实现零数据库依赖的单元测试，并精准映射 `pgx.ErrNoRows` 与 PostgreSQL `SQLSTATE` 底层错误码。

---

## 2. TS / Python 心智对照（从你已知的世界切入）

> **一句话建立直觉**：在 TypeScript（Prisma / TypeORM）或 Python（SQLAlchemy / Django ORM）世界里，大家习惯**先写代码里的 Class/Model，再让 ORM 在运行时拼接出你看不见的 SQL**；而在 Go 的高并发核心业务（如本项目二 `FlashFlow` 秒杀与账务系统）中，工业界极力推崇 **`SQL-First` 范式（`pgx/v5 + sqlc`）**——你直接写最清晰、最可控的原生 SQL，然后由 `sqlc` 编译器在**写完代码的瞬间（编译期）**帮你核对表结构、参数类型，并自动生成零反射开销的强类型 Go 函数！

| 数据层工程维度 | TypeScript（Prisma / TypeORM） | Python（SQLAlchemy / Alembic） | Go（`pgx/v5 + sqlc` 现代工程心智） |
| :--- | :--- | :--- | :--- |
| **数据库客户端模型** | `new PrismaClient()` 单例，连接池隐藏在内部引擎中 | `create_engine(pool_size=...)` | **`*pgxpool.Pool` 全局单例**，显式掌控连接数上限、生命周期与健康检查 |
| **Schema 变更管理** | `schema.prisma` + `prisma migrate dev` | `Alembic` 自动对比生成脚本 | **`golang-migrate` 版本化纯 SQL 文件**（`000001_*.up.sql` / `.down.sql`），每条 **DDL（Data Definition Language，数据定义语言，如 `CREATE/ALTER/DROP TABLE`）** 可审计、可回滚 |
| **写查询的方式** | `prisma.account.findUnique({ where: { id } })` | `session.query(Account).filter_by(id=id)` | **原生 `.sql` 文件 + `sqlc generate`**，生成 `q.GetAccount(ctx, id)`，SQL 写错直接编不过 |
| **空结果与约束报错** | `findUnique` 返回 `null`；唯一键冲突抛 `P2002` 异常 | 返回 `None`；抛 `IntegrityError` | 返回哨兵错误 **`pgx.ErrNoRows`**；约束/死锁通过 `errors.As` 提取 **`*pgconn.PgError.Code`**（标准 SQLSTATE） |
| **金钱字段类型** | 容易误用 JS `number`（双精度浮点精度丢失！） | `Decimal` | **数据库用 `BIGINT` 存“分”（最小货币单位）或 `NUMERIC`**，Go 用 `int64`，彻底杜绝 `0.1 + 0.2 != 0.3` |

> **课程架构预告**：本仓库刻意做了**架构师级对照设计**——Stage 2 与项目二 `FlashFlow` 使用 **`pgx/v5 + sqlc`** 逼你直面 SQL、行锁与执行计划；到了 Stage 4 与项目三 `AetherGate`，我们会切换为 **`GORM`** 并写一份深度 ADR 复盘《什么时候用 `sqlc`，什么时候用 `GORM`》。两种主流武器你都会彻底掌握！

---

## 3. 核心原理深度剖析

### 3.1 零基础看懂 PostgreSQL 连接架构：为什么连接池不是“越大越好”？

前端工程师第一次连数据库，最容易产生一个直觉误区：“我的 Go 服务能同时跑 1 万个 Goroutine，那我把数据库连接池 `MaxConns` 设成 500 或 1000，岂不是并发越快？”

**错！而且会直接把生产数据库打到 CPU 100% 假死！**

要理解原因，必须先看清 PostgreSQL 内部的**进程模型（Process-per-Connection）**：
- 在 Go 里，1 个 Goroutine 初始只占 **2 KB** 内存，由 Go 运行时在用户态轻巧调度；
- 但在 PostgreSQL 服务端，**每当你建立 1 条 TCP 数据库连接**，主进程（`postmaster`）就会向操作系统申请 `fork` 出 **1 个独立的操作系统后端进程（Backend Process）**！
  - 每个连接进程大约吃掉 **5 ~ 10 MB 内存**（排序/哈希缓存还没算）；
  - 当 500 个连接同时跑查询时，一台 4 核或 8 核的数据库服务器不得不在 500 个 OS 进程之间疯狂做**上下文切换（Context Switch）**，同时这 500 个进程还会剧烈争抢同一份内存缓冲区（**Shared Buffers，共享内存页缓存**）的内部锁和磁盘 I/O！

**连接池（Connection Pool）的真正作用**，不是“开尽可能多的连接”，而是充当**“银行柜台叫号机”**：
- 哪怕大厅里有 1000 个顾客（1000 个并发 HTTP 请求 Goroutine），柜台（PostgreSQL 活跃连接）只开 **20 ~ 30 个**；
- 每次查询只占用柜台 1 ~ 5 毫秒就归还连接，25 个柜台一秒就能丝滑处理上万次查询，而且 CPU 永远运行在高效吞吐甜点区！

```mermaid
flowchart LR
    subgraph GoApp["Go 后端服务进程（可同时处理上千并发请求）"]
        G1["Goroutine 1"]
        G2["Goroutine 2"]
        GN["Goroutine 1000"]
        Pool["pgxpool.Pool 连接池<br/>MaxConns=25 / MinConns=5<br/>长连接复用 + 内部排队（受 ctx 超时保护）"]
        G1 & G2 & GN --> Pool
    end

    subgraph PG["PostgreSQL 16 容器 (gx-postgres, max_connections=200)"]
        PM["postmaster 主监听进程 :5432"]
        B1["Backend 进程 #1 (~5-10MB)"]
        B2["Backend 进程 #2 (~5-10MB)"]
        B25["Backend 进程 #25 (~5-10MB)"]
        SB["Shared Buffers 共享内存页缓存"]
        DISK[("磁盘数据文件 + WAL 预写日志")]

        PM -. "新连接建立时 fork" .-> B1 & B2 & B25
        B1 & B2 & B25 <--> SB
        SB <--> DISK
    end

    Pool -- "复用 25 条持久 TCP 连接" --> B1 & B2 & B25

    style Pool fill:#e8f0fe,stroke:#1967d2
    style SB fill:#e6f4ea,stroke:#1e8e3e
```

#### 资深架构师的连接池估算公式（拿来即用）
1. **全局预算约束**：先看 PostgreSQL 的 `max_connections`（我们在 [infra/docker-compose.yml](../../infra/docker-compose.yml#L44) 中配的是 `200`）。永远预留 20% 给迁移脚本、监控采集和 DBA 紧急排障，留给业务的总预算约 `160`。
2. **按实例平分**：假设你部署 4 个 Go 服务副本（Pod），每个副本的 `MaxConns` 上限不应超过 `160 / 4 = 40`，通常从 **`20 ~ 30`** 起步最稳健（经验起点：`CPU 核数 × 2 ~ 4`，单机开发/压测设 `25` 极佳）。
3. **超过数千实例怎么办？** 当微服务扩到上百个 Pod 时，不再把连接直连 PG，而是在应用与 PG 之间加一层轻量级连接复用代理（如 **PgBouncer** 事务级池化），把几千条应用连接收敛成几十条真实 PG 后端连接。

---

### 3.2 `database/sql` vs `pgx/v5` 原生 `pgxpool` 与 5 大调优参数

Go 标准库内置了通用数据库接口 `database/sql`（类似 Java 的 JDBC）。但在生产级 PostgreSQL 开发中，为什么主流大厂几乎一律直接采用 **`github.com/jackc/pgx/v5` + `pgxpool`**，而不是绕道 `database/sql`？

| 对比维度 | `database/sql` + 老旧 `lib/pq` | **`pgx/v5` 原生 `pgxpool`（本体系选型）** |
| :--- | :--- | :--- |
| **维护状态与性能** | `lib/pq` 官方已明确进入维护模式（不再开发新特性）；`database/sql` 通用抽象层存在额外类型装箱开销 | 社区最活跃，直接走 **PostgreSQL 二进制传输协议**，零额外适配层，性能显著领先 |
| **PostgreSQL 高级特性** | 受限于通用接口，难以原生使用 PG 特色能力 | 原生支持 **`CopyFrom`（百万行秒级灌库，Stage 2B 下半篇会用到！）**、**`pgx.Batch`（合并网络往返）**、`LISTEN/NOTIFY`、数组/JSONB/Vector 扩展 |
| **连接池精细控制** | `SetMaxOpenConns` / `SetMaxIdleConns` 无最小连接预热与独立健康检查周期 | 提供完整的 `MaxConns`、`MinConns`、`MaxConnLifetime`、`MaxConnIdleTime`、`HealthCheckPeriod`、`AfterConnect` 钩子 |

> **零基础必知细节——占位符语法差异**：
> 如果你以前在 Node/Python 用过 MySQL 或 SQLite，习惯写 `WHERE id = ?`。但在 PostgreSQL 中，**参数化查询占位符是带序号的 `$1, $2, $3`**（同一参数甚至可以在一条 SQL 里复用多次，例如 `$2` 在 `SET balance = balance - $2 WHERE balance >= $2` 里用了两次！）。
> 参数化查询会把 **SQL 结构** 和 **用户输入的值** 分成两步通过 PostgreSQL 协议发给数据库（Parse → Bind → Execute），数据库引擎永远只把 `$1` 当作纯数据字符串，**从根源上 100% 免疫 SQL 注入攻击**！

#### 生产级 `pgxpool` 5 大参数逐项解析（完整代码见 [pool.go](./labs/lab02-pg-lock-and-sqlc/internal/db/pool.go#L53-L102)）

```go
// 核心片段：生产级 pgxpool 初始化与防呆配置（完整可运行代码见 lab02/internal/db/pool.go）
pgCfg, err := pgxpool.ParseConfig(cfg.DatabaseURL)
if err != nil {
    return nil, fmt.Errorf("parse database url: %w", err)
}

pgCfg.MaxConns = 25                        // 1. 最大连接数：保护 PG 不被高并发打垮
pgCfg.MinConns = 5                         // 2. 最小常驻连接：冷启动预热，避免首个请求临时 TCP 握手抖动
pgCfg.MaxConnLifetime = 30 * time.Minute   // 3. 单连接最长寿命：定期优雅重建，适配主从切换/DNS 变更/防服务端内存缓慢增长
pgCfg.MaxConnIdleTime = 5 * time.Minute    // 4. 空闲超时回收：流量低谷时释放多余连接，省出 PG 内存
pgCfg.HealthCheckPeriod = 1 * time.Minute  // 5. 后台健康探活：提前踢掉被防火墙或重启断开的“僵尸半开连接”
pgCfg.ConnConfig.ConnectTimeout = 5 * time.Second

// 生产级数据库会话保命护栏（每个新建连接自动注入）：
// - lock_timeout: 等行锁超过 5 秒立刻报错放弃，防止一条慢事务把整个服务线程池拖死
// - idle_in_transaction_session_timeout: 开了 BEGIN 却忘提交/回滚的事务，闲置 15 秒自动踢掉！
pgCfg.ConnConfig.RuntimeParams["lock_timeout"] = "5000"
pgCfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = "15000"

pool, err := pgxpool.NewWithConfig(ctx, pgCfg)
if err != nil {
    return nil, fmt.Errorf("create pgxpool: %w", err)
}

// 关键！pgxpool.NewWithConfig 是懒连接的，必须显式 Ping 做到启动期 Fail-Fast
pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
defer cancel()
if err := pool.Ping(pingCtx); err != nil {
    pool.Close()
    return nil, fmt.Errorf("ping postgres failed: %w", err)
}
```

---

### 3.3 Schema 迁移工程化（`golang-migrate`）：把数据库表结构纳入 Git 版本控制

很多初学者做个人项目时，习惯打开 DBeaver / Navicat / pgAdmin 手动点几下鼠标建表、加字段。这在团队工程里是一场灾难：
- 测试环境加了个字段，上线时 DBA 忘了同步，新代码一发布接口全线 500；
- 新同事拉下代码，不知道该建哪几张表、哪些索引；
- 某次发布失败要回滚，根本说不清改过哪些表结构。

**数据库迁移（Database Migration）** 就是“表结构的 Git Commit 历史”。在 Go 生态中，工业界最常用的轻量工具是 **`golang-migrate`**，核心规则极其直白：

1. **成对递增编号命名**：
   - `migrations/000001_init_accounts.up.sql`（升级脚本：建表、加索引、加字段）
   - `migrations/000001_init_accounts.down.sql`（回滚脚本：按**先子表后主表**的逆序安全撤销变更）
2. **元数据账本表 `schema_migrations`**：
   - `golang-migrate` 会在数据库里自动维护一张只有 1 行记录的 `schema_migrations(version bigint, dirty boolean)` 表。
   - 每次执行 `migrate up`，它只运行版本号大于当前 `version` 的 `.up.sql` 文件。
3. **高发事故处理——什么是 `dirty = true`？**
   - 如果 `000002_add_orders.up.sql` 里有 3 条 SQL，执行到第 2 条语法报错中断，PostgreSQL 之外的迁移工具会把 `schema_migrations` 标记为 `version=2, dirty=true`，并**拒绝后续所有迁移**（防止在半残状态上雪上加霜）。
   - **正确排障恢复三步走**：
     1. 先登录数据库检查到底执行到哪一步，手动清理半成品或修好 SQL 文件；
     2. 用 `migrate -path migrations -database $DSN force 1` 把版本号强行拨回上一个干净版本 `1`（清除 `dirty` 标志）；
     3. 重新执行 `migrate up`！

#### `golang-migrate` 日常高频命令速查（Windows PowerShell）
```powershell
# 设置连接串（与 infra/docker-compose.yml 默认值一致）
$env:DATABASE_URL="postgres://postgres:postgres@localhost:5432/postgres?sslmode=disable"

# 1. 创建一对新的递增迁移脚本（自动生成 000002_add_orders.up.sql 与 .down.sql）
migrate create -ext sql -dir migrations -seq add_orders

# 2. 向上执行全部未应用的迁移
migrate -path migrations -database $env:DATABASE_URL up

# 3. 向下精确回滚最近 1 个版本（注意带数字 1，切勿手抖不带参数全量 down 删库！）
migrate -path migrations -database $env:DATABASE_URL down 1

# 4. 查看当前迁移版本号（若末尾显示 dirty 则需按上述三步修复后 force）
migrate -path migrations -database $env:DATABASE_URL version
```

#### PostgreSQL 建表四大新手铁律（对照 [000001_init_accounts.up.sql](./labs/lab02-pg-lock-and-sqlc/migrations/000001_init_accounts.up.sql)）

```sql
CREATE TABLE IF NOT EXISTS accounts (
    id            BIGSERIAL    PRIMARY KEY,                    -- 铁律1：永远用 64位 BIGSERIAL，别用 32位 SERIAL（21亿上限）
    owner         TEXT         NOT NULL UNIQUE,                -- 铁律2：PG 中 TEXT 与 VARCHAR(N) 性能完全一致，推荐 TEXT + CHECK 长度约束
    balance_cents BIGINT       NOT NULL CHECK (balance_cents >= 0), -- 铁律3：金额一律 BIGINT 存分（或 NUMERIC），严禁 FLOAT！
    version       BIGINT       NOT NULL DEFAULT 1,             -- 为下一篇乐观锁（CAS，Compare-And-Swap 比较并交换）预留版本号列
    created_at    TIMESTAMPTZ  NOT NULL DEFAULT NOW(),         -- 铁律4：时间一律用 TIMESTAMPTZ（存储 UTC 瞬时点，跨时区绝不乱套）
    updated_at    TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);
```

> **为什么 PG 里 `TEXT` 和 `VARCHAR(255)` 性能完全一样？**
> 很多从 MySQL 转过来的开发者执着于写 `VARCHAR(255)`，但在 PostgreSQL 底层存储引擎里，`TEXT`、`VARCHAR(N)` 和 `VARCHAR` 用的全是同一种变长字符串结构（`varlena`），没有任何性能差距！用 `TEXT` 省去了日后“用户名超 50 字要改表锁表”的麻烦；若真要限制业务长度，直接加 `CHECK (char_length(owner) <= 64)` 即可。

---

### 3.4 `pgx/v5 + sqlc` 编译期 SQL 校验工作流（彻底解放生产力）

如果你用原生 `pgx` 手写全部 DAO 代码，很快会遇到两个极度折磨人的痛点：
1. **海量样板代码**：每张表 8 个字段，每条查询都要手写 `row.Scan(&a.ID, &a.Owner, &a.BalanceCents, ...)`，一不小心把第 3 列和第 4 列写反，或者表里加了一列漏扫，**直到线上跑到那一行才报错崩溃**！
2. **SQL 拼写错误拖到运行时才暴露**：把 `balance_cents` 拼成 `balance_cent`，Go 编译器对字符串里的 SQL 一无所知。

**`sqlc`（SQL Compiler）的魔法极其优雅**：它内置了一个真正的 PostgreSQL SQL 解析器，直接读取你的 `migrations/*.sql`（了解每张表有哪些列、什么类型）和 `queries/*.sql`（你的手写 SQL），**在编译前就把所有 SQL 语法、列名、类型全部校验一遍，并生成干净、零反射、100% 符合 `pgx/v5` 惯用法的 Go 代码！**

```mermaid
flowchart LR
    M["migrations/*.up.sql<br/>（真实建表 Schema）"] --> SQLC["sqlc generate<br/>内置 PG SQL 解析与类型推断器"]
    Q["queries/accounts.sql<br/>（手写原生 SQL + 注解）"] --> SQLC
    C["sqlc.yaml<br/>（pgx/v5 + emit_interface + overrides）"] --> SQLC

    SQLC -- "SQL 写错列名/类型不匹配" --> ERR["❌ 编译前直接报错拦截！"]
    SQLC -- "校验全部通过" --> GEN["internal/db/sqlc/<br/>• models.go (结构体)<br/>• querier.go (Querier 接口)<br/>• db.go (DBTX + WithTx)<br/>• accounts.sql.go (强类型方法)"]

    GEN --> SVC["internal/wallet/Service<br/>依赖 db.TxRunner & sqlc.Querier<br/>（零 *pgxpool.Pool 耦合！）"]

    style SQLC fill:#e8f0fe,stroke:#1967d2
    style GEN fill:#e6f4ea,stroke:#1e8e3e
    style ERR fill:#fce8e6,stroke:#c5221f
```

#### 必会四条 `sqlc` 注解命令（对照 [queries/accounts.sql](./labs/lab02-pg-lock-and-sqlc/queries/accounts.sql)）

在每条 SQL 上方写一行固定格式的注释 `-- name: <Go方法名> <指令>`：

| 注解指令 | 语义与适用场景 | 生成的 Go 方法返回值示例 |
| :--- | :--- | :--- |
| **`:one`** | 预期严格返回 1 行（`SELECT ... WHERE id = $1` 或 `INSERT/UPDATE ... RETURNING ...`） | `(Account, error)`（没查到时 `error` 为 `pgx.ErrNoRows`） |
| **`:many`** | 返回 0~N 行列表（自动帮你写完 `defer rows.Close()` 和 `rows.Err()` 检查！） | `([]Account, error)` |
| **`:exec`** | 只执行不关心返回内容（如 `DELETE` / `TRUNCATE`） | `error` |
| **`:execrows`** | 执行并返回**受影响行数**（**乐观锁 CAS 判断是否更新成功的核心神器！**） | `(int64, error)` |

#### 直观感受：你写的 SQL vs `sqlc` 自动生成的强类型 Go 代码
在 [queries/accounts.sql](./labs/lab02-pg-lock-and-sqlc/queries/accounts.sql) 里，你只需写干净的原汁原味 SQL：
```sql
-- name: CreateAccount :one
INSERT INTO accounts (owner, balance_cents)
VALUES ($1, $2)
RETURNING id, owner, balance_cents, version, created_at, updated_at;
```
执行 `sqlc generate` 后，[accounts.sql.go](./labs/lab02-pg-lock-and-sqlc/internal/db/sqlc/accounts.sql.go#L41-L65) 自动生成零反射、强类型的 Go 代码（再也不用自己手敲 6 个 `&i.Xxx` 扫描字段）：
```go
// 业务层调用极其清爽，传错类型或漏字段连 Go 编译都过不去！
acc, err := q.CreateAccount(ctx, sqlc.CreateAccountParams{
    Owner:        "alice",
    BalanceCents: 10000, // 单位：分（¥100.00）
})
```

> **TS / Python 转型必读——PostgreSQL 的 `NULL` 在 `pgx/v5 + sqlc` 里怎么处理？**
> 在 TS 里习惯写 `nickname: string | null`，但 Go 基础类型（`string`、`int64`）不能为 `nil`！如果表里某列**允许为 `NULL`**，`sqlc` + `pgx/v5` 默认会把它生成为 **`pgtype.Text{String: "...", Valid: true}`** 结构体（`Valid == false` 表示 SQL `NULL`）。工程上有三条黄金简化法则：
> 1. **建表优先 `NOT NULL DEFAULT ''`**（如备注、昵称），90% 的字段根本不需要三态 `NULL`；
> 2. **聚合查询善用 `COALESCE`**（见我们 [SumLedgerByAccount](./labs/lab02-pg-lock-and-sqlc/queries/accounts.sql#L74-L79) 中的 `COALESCE(SUM(delta_cents), 0)::BIGINT`，避免空表求总和返回 `NULL` 导致扫进 `int64` 报错！）；
> 3. 如果业务确实需要可空字段（例如 `deleted_at TIMESTAMPTZ`），既可以直接判 `pgtype.Timestamptz.Valid`，也可以在 `sqlc.yaml` 中开启 `emit_pointers_for_null_types: true` 让其生成为 `*time.Time`。

#### 拆解 `sqlc` 生成代码里的两个“神级架构设计”（见 [db.go](./labs/lab02-pg-lock-and-sqlc/internal/db/sqlc/db.go)）

打开我们生成的 `internal/db/sqlc/db.go`，你会发现 `sqlc` 的作者是把 Go 隐式接口玩到极致的大师：

```go
// 1. DBTX 极简接口：无论是 *pgxpool.Pool（非事务）还是 pgx.Tx（事务中），都隐式实现了这三个方法！
type DBTX interface {
    Exec(context.Context, string, ...interface{}) (pgconn.CommandTag, error)
    Query(context.Context, string, ...interface{}) (pgx.Rows, error)
    QueryRow(context.Context, string, ...interface{}) pgx.Row
}

// 2. Queries 内部只持有 DBTX；调用 WithTx(tx) 即可把同一套 CRUD 方法无缝切换到事务中执行！
func (q *Queries) WithTx(tx pgx.Tx) *Queries {
    return &Queries{db: tx}
}
```

#### 兑现上一篇（`02` 思考题 3）的承诺：Clean Architecture 下的事务边界 `TxRunner`！
还记得在 [02-gin-production-architecture.md](./02-gin-production-architecture.md#L371) 里留下的架构师难题吗？——“如何让 `Service` 层掌控多表原子事务，同时又不污染它去 `import *pgxpool.Pool`，还能秒跑纯内存单元测试？”

看我们在 [internal/db/pool.go](./labs/lab02-pg-lock-and-sqlc/internal/db/pool.go#L104-L165) 落地的生产级 **`TxRunner` 闭包事务模式**：

```go
// 在消费方/接口层定义的事务边界抽象
type TxRunner interface {
    Queries() sqlc.Querier
    WithTx(ctx context.Context, fn func(q sqlc.Querier) error) error
    WithTxOptions(ctx context.Context, opts pgx.TxOptions, fn func(q sqlc.Querier) error) error
}

// 生产实现 PGStore.WithTxOptions（黄金防泄漏事务模板！）
func (s *PGStore) WithTxOptions(ctx context.Context, opts pgx.TxOptions, fn func(q sqlc.Querier) error) error {
    tx, err := s.pool.BeginTx(ctx, opts)
    if err != nil {
        return fmt.Errorf("begin tx: %w", err)
    }
    defer func() {
        // 关键细节：用 context.WithoutCancel(ctx)！
        // 哪怕外部 HTTP 请求刚取消，也要保证 Rollback 指令能发给 PG 释放锁与归还连接！
        // 如果下面已经成功 Commit，这里调用 Rollback 会返回 pgx.ErrTxClosed，安全忽略。
        _ = tx.Rollback(context.WithoutCancel(ctx))
    }()

    qtx := s.queries.WithTx(tx)
    if err := fn(qtx); err != nil {
        return err // 返回前自动触发 defer Rollback！
    }
    if err := tx.Commit(ctx); err != nil {
        return fmt.Errorf("commit tx: %w", err)
    }
    return nil
}
```

这套模式的威力在 [service_test.go](./labs/lab02-pg-lock-and-sqlc/internal/wallet/service_test.go) 里体现得淋漓尽致：
- **生产环境**：注入 `*db.PGStore`，所有 `q.GetAccountForUpdate` + `q.AddAccountBalance` + `q.InsertLedgerEntry` 都在同一个原子 `pgx.Tx` 内执行；
- **单元测试**：注入纯内存 `fakeStore`，不需要启动 Docker，**1 毫秒**就能把余额校验、乐观锁重试、死锁防序全部测完！

---

### 3.5 生产级错误处理：`pgx.ErrNoRows` 与 PostgreSQL `SQLSTATE` 翻译

永远不要把 PostgreSQL 原生报错（如 `ERROR: duplicate key value violates unique constraint "accounts_owner_key" (SQLSTATE 23505)`）直接透传给前端用户或让上层 Gin 去字符串匹配 `"duplicate key"`！
正确做法是在数据访问边界建立一层统一的 **`TranslatePGError`**（见 [internal/wallet/errors.go](./labs/lab02-pg-lock-and-sqlc/internal/wallet/errors.go)），基于 PostgreSQL 国际标准 **5 位 `SQLSTATE` 码**精准翻译为领域哨兵错误：

| 底层数据库错误 | SQLSTATE 码 | 语义含义 | 翻译后的领域错误 / 推荐 HTTP 状态码 |
| :--- | :--- | :--- | :--- |
| `pgx.ErrNoRows` | （驱动哨兵） | `QueryRow` 查无此行 | `ErrAccountNotFound` → `404 Not Found` |
| `unique_violation` | **`23505`** | 违反唯一索引（如重复注册邮箱/重复 SKU） | `ErrDuplicateOwner` → `409 Conflict` |
| `foreign_key_violation` | **`23503`** | 外键引用不存在 | `ErrInvalidReference` → `400 Bad Request` |
| `check_violation` | **`23514`** | 违反 `CHECK` 约束（如 `balance_cents >= 0`） | `ErrInsufficientBalance` → `422 / 409` |
| `serialization_failure` | **`40001`** | `REPEATABLE READ` / `SERIALIZABLE` 并发写冲突 | `ErrSerializationFail` → **可安全重试事务** |
| `deadlock_detected` | **`40P01`** | PostgreSQL 检测到环形死锁并主动牺牲当前事务 | `ErrDeadlockDetected` → 告警排查锁序 / 有限重试 |
| `lock_not_available` | **`55P03`** | 触发 `lock_timeout` 或 `FOR UPDATE NOWAIT` 拿不到锁 | `ErrLockTimeout` → `503` 或提示稍后重试 |

---

## 4. 高发踩坑与反模式（红黑榜）

### 坑 1：每个 HTTP 请求里调用 `pgxpool.New`，或把 `MaxConns` 设成 500
- **❌ 错误写法**：
  ```go
  func (h *Handler) GetAccount(c *gin.Context) {
      // 致命灾难：每次请求都新建一个连接池，几百次请求后直接把 PostgreSQL max_connections 打爆！
      pool, _ := pgxpool.New(c.Request.Context(), dsn)
      defer pool.Close()
      ...
  }
  ```
- **✅ 正确写法**：在 `cmd/server/main.go`（Composition Root）全局只创建 **1 个 `*pgxpool.Pool`**，通过构造函数注入各仓储，并在进程优雅停机时（`http.Server.Shutdown` 完成之后！）再调用 `defer pool.Close()`。

### 坑 2：手写 `pool.Query` 忘记 `defer rows.Close()` 或漏检查 `rows.Err()`
- **❌ 错误写法**：
  ```go
  rows, err := pool.Query(ctx, "SELECT id, owner FROM accounts")
  if err != nil {
      return nil, err
  }
  // ❌ 致命泄漏 1：少了 defer rows.Close()！如果中途 return 或 Scan 报错，这条底层 PG 连接永远不会归还给连接池！
  var out []Account
  for rows.Next() {
      var a Account
      if err := rows.Scan(&a.ID, &a.Owner); err != nil {
          return nil, err
      }
      out = append(out, a)
  }
  // ❌ 致命隐患 2：忘了检查 rows.Err()！网络中途闪断导致只读了一半数据时，你会静默返回“截断后的假成功列表”！
  return out, nil
  ```
- **✅ 正确写法**：优先用 **`sqlc` 的 `:many`**（自动帮你生成 `defer rows.Close()` + `rows.Err()`），或者使用 `pgx/v5` 官方工具 `pgx.CollectRows(rows, pgx.RowToStructByName[Account])`（内部自动关闭并检查错误）。

### 坑 3：拼接字符串拼 SQL（SQL 注入灾难）或把 PG 占位符写成 `?`
- **❌ 错误写法**：
  ```go
  // ❌ 灾难：如果 owner 传入 "' OR '1'='1"，整张表数据直接被脱库或删表！
  sql := fmt.Sprintf("SELECT id FROM accounts WHERE owner = '%s'", owner)
  pool.QueryRow(ctx, sql)
  ```
- **✅ 正确写法**：永远使用 `$1, $2` 参数化占位符传递用户输入；只有动态表名/排序字段（无法用参数占位符）才允许通过**严格白名单 `switch`** 映射成硬编码常量，绝不直接拼接用户输入！

### 坑 4：事务里忘记 `defer tx.Rollback`，或直接传已取消的 `ctx` 给 `Rollback`
- **❌ 错误写法**：
  ```go
  tx, err := pool.Begin(ctx)
  if err != nil { return err }
  if err := doStep1(ctx, tx); err != nil {
      // ❌ 如果 doStep1 里面 panic 了，或者后面新增分支忘了写 Rollback，连接就一直卡在 idle in transaction 锁死数据！
      _ = tx.Rollback(ctx) // ❌ 更隐蔽的坑：如果是因为 ctx 超时取消导致报错，用同一个已取消的 ctx 去 Rollback 会直接失败！
      return err
  }
  return tx.Commit(ctx)
  ```
- **✅ 正确写法**：统一收口到 [WithTxOptions](./labs/lab02-pg-lock-and-sqlc/internal/db/pool.go#L145-L165) 闭包模板，开启事务后第一行就写 `defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()`。

### 坑 5：用 `float64` / `DOUBLE PRECISION` 存金额，或 `SELECT *` 裸扫
- **❌ 错误写法**：
  - 表里建 `balance DOUBLE PRECISION`，Go 用 `float64`：`0.1 + 0.2 = 0.30000000000000004`，财务对账永远平不了！
  - SQL 里写 `SELECT * FROM accounts`：一旦未来迁移给表加了一列，手写 `Scan` 瞬间参数个数不匹配报错；且 `SELECT *` 会拉回不需要的大字段（如 `TEXT`/`JSONB`）拖垮网络和阻止覆盖索引（`03c` 精讲）。
- **✅ 正确写法**：金额一律用 **`BIGINT`（分）** 或精确十进制 `NUMERIC`；每条 SQL **显式列出需要的列名**。

---

## 5. 架构权衡与 AI 代码审计提示

### 5.1 没有银弹：`pgx/v5 + sqlc` vs `GORM` vs 手写 `database/sql`

| 方案 | 适用场景 | 代价与风险 |
| :--- | :--- | :--- |
| **`pgx/v5 + sqlc`**（Stage 2 & 项目二） | 核心交易、资金账务、高并发热点、复杂统计 SQL、对性能与执行计划高度敏感的业务 | 动态多条件拼接查询（如后台 15 个可选筛选框组合）略繁琐（可用 `CASE WHEN` / `sqlc.narg` 或局部辅以 `squirrel` 构造器） |
| **`GORM`**（Stage 4 & 项目三） | 几十张表的中后台 CRUD、多租户配置、追求极速迭代的业务 | 运行时反射黑盒；容易踩 N+1 查询、零值字段更新丢失、隐式预加载慢 SQL 等坑（Stage 4 专题拆解） |
| **手写 `database/sql`** | 极小型 1~2 张表的脚本工具，或必须同时兼容多款非 PG 数据库的通用中间件 | `Scan` 样板代码极多，列名/顺序错位只能等到运行时才暴雷，缺少 PG 原生高速特性 |

### 5.2 AI 生成代码审查哨兵
> 如果你让 AI（ChatGPT / Claude / Copilot）帮你生成 Go + PostgreSQL 数据层代码，**审代码时必须盯紧这 4 处高频暗雷**：
> 1. **驱动选错老古董**：AI 经常惯性生成 `import _ "github.com/lib/pq"` + `sql.Open("postgres", ...)`。**红线要求**：新项目统一用 `github.com/jackc/pgx/v5/pgxpool`！
> 2. **遗漏连接池参数与 `Ping`**：AI 经常只写一行 `pgxpool.New(ctx, dsn)`，既不设 `MaxConns`/`MaxConnLifetime`/`lock_timeout`，也不调用 `pool.Ping(ctx)`，导致服务“假启动成功”，第一个真实流量进来才 500。
> 3. **漏掉 `defer rows.Close()` 与 `rows.Err()`**：凡是 AI 手写了 `pool.Query(...)`，立刻逐行检查有没有紧跟 `defer rows.Close()` 以及循环结束后的 `if err := rows.Err(); err != nil`。
> 4. **错误判断靠字符串包含**：AI 很爱写 `strings.Contains(err.Error(), "duplicate key")`——一旦数据库语言环境（locale，如中英文报错文案）切换或报错措辞微调直接失效！必须改用 `errors.Is(err, pgx.ErrNoRows)` 和 `errors.As(err, &pgErr)` 判断标准 5 位 `SQLSTATE`（如 `"23505"`）。

---

## 6. 动手实验（Hands-on）

本篇对应 [Mini-Lab 2（`lab02-pg-lock-and-sqlc`）](./labs/lab02-pg-lock-and-sqlc/README.md) 的工程化前半部分（下半部分并发锁与死锁将在 `03b` 展开）：

1. **体验零数据库依赖的 `sqlc.Querier` 单元测试（Windows PowerShell）**：
   ```powershell
   Set-Location E:\workspace\golangExpert\docs\02-backend-engineering\labs\lab02-pg-lock-and-sqlc
   go vet ./...
   go test -v -race -run TestUnit ./...
   ```
   **预期输出**：`TestUnit_TranslatePGError`、`TestUnit_TransferOrderedLocksAscendingID`、`TestUnit_DeductOptimisticRetriesOnConflict`、`TestUnit_DeductAtomicDistinguishesNotFoundVsInsufficient` 全部 `PASS`，耗时仅几十毫秒！

2. **启动本地 Docker PostgreSQL 16 并用 `psql` 亲眼查看建表结构**：
   ```powershell
   Set-Location E:\workspace\golangExpert\infra
   docker compose --profile core up -d

   # 运行一次 lab02 初始化建表（仅跑 mvcc 即可触发自动迁移建表）
   Set-Location E:\workspace\golangExpert\docs\02-backend-engineering\labs\lab02-pg-lock-and-sqlc
   go run ./cmd/labdemo -mode=mvcc

   # 用容器内置 psql 查看刚刚建好的表结构、约束和索引
   docker exec -it gx-postgres psql -U postgres -d postgres -c "\d+ accounts"
   ```
   **预期输出**：在 `\d+ accounts` 中能清晰看到 `balance_cents bigint not null`、`CHECK (balance_cents >= 0)` 约束以及 `accounts_owner_key` 唯一索引。

3. **进阶挑战（感受 `sqlc` 编译期抓 Bug 的爽感，可选）**：
   - 若已按 [lab02 README](./labs/lab02-pg-lock-and-sqlc/README.md#4-可选进阶亲手体验-sqlc-generate-与-golang-migrate-cli) 安装了 `sqlc`（或使用 Docker 镜像 `sqlc/sqlc:1.27.0`），试着把 `queries/accounts.sql` 里的 `balance_cents` 故意改成拼错的 `balance_cent`，再执行 `sqlc generate`——亲眼看看 `sqlc` 如何在你运行 Go 代码之前就精准指出 `column "balance_cent" does not exist`！看完后记得改回原样。

---

## 7. 思考题与自测（Check Your Understanding）

1. **连接池架构题**：假设你维护的 `FlashFlow` 后端部署在 5 台服务器上，底层 PostgreSQL 16 的 `max_connections = 200`。新来的同事看到高并发接口有点慢，准备把 Go 代码里的 `pgCfg.MaxConns` 从 `25` 调大到 `100` 来“提速”。请用本篇的底层原理解释：**为什么这个改动不但不能提速，反而会立刻引发线上雪崩事故？**
2. **代码安全审计题**：在 `WithTxOptions` 里，我们明明已经把外部请求的 `ctx` 传给了 `s.pool.BeginTx(ctx, opts)` 和业务 SQL，为什么偏偏在 `defer` 里的 `tx.Rollback(...)` 要刻意包一层 **`context.WithoutCancel(ctx)`**？如果直接写 `tx.Rollback(ctx)`，在客户端超时断开请求时会发生什么可怕的连锁反应？
3. **迁移工程题**：团队准备上线一个新需求，需要给一张有 5000 万行数据的表新增一个带默认值的列，同时旧代码还在运行（滚动发布期间新旧版本并存）。为什么在 `golang-migrate` 工程规范里，**“先发破坏性删除旧列（`DROP COLUMN`）的迁移再发代码”**是绝对禁止的？正确的零停机演进顺序（Expand-and-Contract）应该怎么分步做？

<details>
<summary>点击展开：架构师参考分析思路（建议先独立思考 3 分钟再看）</summary>

1. **参考思路 1**：
   - **第一层硬撞墙**：5 台服务器 × 每台 100 连接 = 500 个连接，远超 PostgreSQL 的 `max_connections = 200`！第 201 个连接开始全线报 `FATAL: sorry, too many clients already`，连 DBA 登录排障和健康检查都会被拒之门外。
   - **第二层性能退化**：即使把 PG 的 `max_connections` 强行改大到 1000，PostgreSQL 是每连接一 OS 进程模型，几百个活跃进程会疯狂抢占 CPU 上下文切换和共享内存锁，吞吐量反而断崖式暴跌。接口慢的根因通常是**慢 SQL 缺索引（`03c` 精讲）或长事务持锁阻塞（`03b` 精讲）**，盲目调大连接池只会加速雪崩！
2. **参考思路 2**：
   - 假设用户发来一个 HTTP 请求（带 2 秒超时 `ctx`），在第 1.9 秒时执行完第 1 条 `UPDATE` 锁住了一行数据，在第 2.0 秒时客户端断开连接导致 `ctx` 被取消（`context.Canceled`），第 2 条 SQL 报错退出函数，进入 `defer`。
   - 如果写的是 `tx.Rollback(ctx)`，由于 `ctx` **已经处于取消态**，`pgx` 根本发不出 `ROLLBACK` 报文就直接失败返回！结果虽然 `pgxpool` 最终会发现连接处于异常事务态而尝试销毁重建，但在此窗口期（或使用裸连接时）极易产生连接抖动甚至事务残留锁！
   - 使用 `context.WithoutCancel(ctx)`（或再叠加一个独立短超时如 3 秒 `context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)`），既保留了 `ctx` 里的 Trace ID 等元数据，又保证 `ROLLBACK` 指令稳稳发达数据库、瞬间释放行锁并无损回收连接！
3. **参考思路 3**：
   - 滚动发布（Rolling Update）期间，旧版本 Go 实例和新版本 Go 实例会同时在线跑几分钟。如果你先跑了 `DROP COLUMN old_col`，还在线的旧版本代码执行的 `SELECT old_col` 立刻全线报错 500！
   - 工业界标准零停机迁移法叫 **Expand-and-Contract（先扩后缩）**：
     1. **Expand（扩张迁移）**：先只做**向后兼容的增量迁移**（加新列、加索引 `CREATE INDEX CONCURRENTLY`），此时新旧代码都能正常跑；
     2. **部署新代码**：新代码不再读写即将废弃的旧列，开始读写新列；
     3. **Contract（收缩清理）**：确认旧版本彻底下线且无需快速回滚后，再在下一个版本单独发一个迁移脚本安全删除旧列。

</details>
