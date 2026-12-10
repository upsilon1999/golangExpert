# 01 — GORM 生产级架构实践与 `GORM` vs `pgx+sqlc` 深度选型 ADR

> **所属阶段**：Stage 4A — AI 时代后端数据层双武器对照  
> **建议学习时长**：4 ~ 5 小时  
> **前置阅读**：
> - [02 — 从 `net/http` 到 Gin 生产架构、Clean Architecture 与手动依赖注入](../02-backend-engineering/02-gin-production-architecture.md)
> - [03a — PostgreSQL 零基础工程化：`pgxpool`、`golang-migrate` 与 `pgx/v5 + sqlc`](../02-backend-engineering/03a-postgresql-basics-and-pgx-sqlc.md)
> - [03b — PostgreSQL 事务 ACID、MVCC 多版本快照、行锁与死锁实战](../02-backend-engineering/03b-postgresql-transactions-mvcc-and-locks.md)
> - [ADR-002：为什么在 `FlashFlow` 中选择 `pgx/v5 + sqlc`](../../projects/02-flashflow/docs/adr/002-pgx-sqlc-over-orm.md)  
> **下一篇**：[02 — 轻量级异步作业队列（`asynq` / Redis Streams）与 Kafka/Redpanda 架构选型](./02-task-queue-vs-event-stream.md)  
> **配套实验**：[Mini-Lab 1 — GORM 生产 6 大坑现形记、`pgx` 性能基准与 Redis 异步作业队列实战](./labs/lab01-gorm-and-task-queue/README.md)

---

## 1. 学习目标（学完本篇你能做到什么？）

- [ ] 能够讲透 **GORM 内部执行管线**（链式克隆、`Statement` 组装、反射 `Schema` 缓存、`Callbacks` 钩子与底层 `pgx/v5` 驱动），并正确配置 `SkipDefaultTransaction: true` 与底层 `*sql.DB` 连接池参数。
- [ ] 能够在 **Clean Architecture** 中通过“未导出持久化对象（PO）+ 显式双向映射 + 领域错误翻译”，彻底阻断 GORM Tag 和 `gorm.ErrRecordNotFound` 向 Service/HTTP 层泄漏。
- [ ] 能够亲手复现、定位并彻底规避 **GORM 生产 6 大血坑**（零值更新丢失、N+1 查询雪崩、Context 漏传与事务句柄逃逸、`Find`/`First` 静默错误、生产滥用 `AutoMigrate`、Hook 隐藏副作用）以及 **软删除唯一索引冲突坑**。
- [ ] 能够结合本机真实 Benchmark 数据与项目二 `FlashFlow` / 项目三 `AetherGate` 业务特征，清晰输出 **`pgx/v5 + sqlc` vs `GORM` 选型决策矩阵与 ADR**，掌握“80% GORM CRUD + 20% 原生 SQL”的生产混合范式。

---

## 2. TS / Python 心智对照（从你已知的世界切入）

> **一句话建立直觉**：在 TypeScript（Prisma / TypeORM）或 Python（SQLAlchemy / Django ORM）中，ORM 往往是整套框架的“世界中心”，模型类顺理成章地同时充当数据库表、业务对象和 API 响应体；但在 Go 的生产工程里，**ORM（Object-Relational Mapping，对象关系映射）** 只是**持久层的一个可替换实现细节**——因为 Go 的**结构体零值语义**（`0` / `false` / `""` 与“未传值”无法区分）和**显式指针/并发模型**，直接照搬前端/Python 的 ORM 习惯写 GORM，几乎必然踩进静默丢更新、事务漏回滚和 N+1 拖垮数据库的深坑！

| 工程维度 | TypeScript（Prisma / TypeORM） | Python（SQLAlchemy / Django ORM） | Go + GORM（生产级心智） |
| :--- | :--- | :--- | :--- |
| **“没传值” vs “传零值”** | JS 有 `undefined` 与 `0`/`false`/`""` 的明确区分，更新传 `{ quota: 0 }` 稳妥写入 `0` | Python 有 `None` 区分，传 `quota=0` 稳妥写入 `0` | **Go 结构体字段没有 `undefined`！** `Updates(struct{Quota: 0})` 会被 GORM 误以为“没传该字段”而**静默跳过**！必须用 `map[string]any`、`Select` 或指针字段 |
| **查询不到记录时** | Prisma `findUnique` 返回 `null`；`findUniqueOrThrow` 抛异常 | Django `get()` 抛 `DoesNotExist`；`filter().first()` 返回 `None` | **`Take(&m)` / `First(&m)` 返回 `gorm.ErrRecordNotFound`；而 `Find(&m)` 返回 `nil` 和一个零值空结构体！** |
| **关联加载与懒加载** | Prisma 必须显式写 `include: { keys: true }`（较安全） | SQLAlchemy / Django 默认支持访问 `user.keys` 时**隐式发 SQL（极易触发 N+1）** | GORM 不支持属性访问隐式查库，但新手常在 `for` 循环里手动查子表触发 N+1；必须用显式 **`Preload`**（批量 `IN` 查询）或 **`Joins`** |
| **Schema 迁移方式** | `prisma migrate dev` 生成 SQL 迁移文件 | Alembic / Django Migrations 生成版本化迁移脚本 | **严禁生产依赖 `db.AutoMigrate()`！** 必须继续使用 Stage 2 学的 **`golang-migrate` 版本化纯 SQL 文件**，GORM 只负责运行期 **DML（Data Manipulation Language，数据操纵语言，即 `SELECT/INSERT/UPDATE/DELETE`）** |
| **模型与业务层边界** | 常见做法直接把 Prisma 生成的类型透传到 Service 甚至 Controller | Django Model 常承载大量业务逻辑（Fat Model） | **严格隔离**：GORM 模型（PO）仅允许存活在 `internal/repository/gormrepo` 包内（建议未导出），向外一律转换为纯 `internal/domain` 结构体 |

> **为什么前面项目二学了 `pgx+sqlc`，这里又要系统学 `GORM`？**  
> 真正的资深架构师**绝不做“技术宗教信徒”**（既不是“一切手写 SQL 原教旨主义者”，也不是“无脑全家桶 ORM 吹捧者”）。
> - 在 **项目二 `FlashFlow`（高并发秒杀/订单）** 中，表少（5 张表）但并发锁与延迟极度敏感，`pgx/v5 + sqlc` 让你直面每一条 `SELECT ... FOR UPDATE` 与执行计划，打牢数据库内功；
> - 在即将开发的 **项目三 `AetherGate`（AI 网关 + RAG + Agent 平台）** 中，控制面业务表激增（租户、API Key、上游模型 Provider、路由规则、用量账单、知识库、文档切片、Agent 运行态与步骤表），且存在大量后台管理多条件动态筛选——**这正是 GORM 发挥开发效率优势的主战场**（而在 `pgvector` 向量混合检索等核心热点查询上，我们会优雅退回原生 SQL）！

---

## 3. 核心原理深度剖析

### 3.1 GORM 内部执行管线：一条 `db.Where(...).Take(&m)` 背后发生了什么？

很多新手把 GORM 当魔法黑盒，一旦遇到“并发下查询条件串了”“为什么明明只写了一条 `Create` 数据库日志里却冒出 `BEGIN ... COMMIT`”就彻底懵了。只要看懂下面这张 **GORM 内部执行管线图**，80% 的怪现象都会瞬间透明：

```mermaid
flowchart LR
    Root["全局单例 *gorm.DB<br/>(clone=1 模板实例，并发安全)"] -- "WithContext(ctx) / Where()<br/>触发 clone() 派生新实例" --> Chain["链式查询 *gorm.DB<br/>(clone=2, 仅限本次请求临时使用!)"]
    Chain --> Stmt["gorm.Statement<br/>(收集 Clauses: WHERE / ORDER / LIMIT / PRELOAD)"]
    Stmt --> Schema["Schema 反射解析与缓存<br/>(sync.Map 缓存结构体字段 ↔ 数据库列映射)"]
    Schema --> CB["Callbacks 钩子管线<br/>BeforeCreate → 组装 SQL → Exec/Query → Scan → AfterCreate"]
    CB --> Driver["gorm.io/driver/postgres<br/>(底层驱动即 jackc/pgx/v5 stdlib 适配)"]
    Driver --> Pool["database/sql *sql.DB 连接池<br/>(MaxOpenConns / MaxIdleConns)"]
    Pool --> PG[("PostgreSQL 16 :5432")]

    style Root fill:#e6f4ea,stroke:#1e8e3e
    style Chain fill:#fef7e0,stroke:#f9ab00
    style CB fill:#e8f0fe,stroke:#1967d2
```

请重点吃透图中 **3 个决定生产成败的底层机制**：

1. **链式 API 的 `clone` 机制（为什么复用中间查询变量会出并发事故？）**
   - 当你用 `gorm.Open(...)` 创建根实例 `db` 时，其内部标记 `clone = 1`。当你调用 `db.WithContext(ctx)` 或 `db.Where("is_active = ?", true)` 时，GORM 会克隆出一个新 `*gorm.DB`（标记 `clone = 2`），不会污染根实例 `db`。
   - **但是！** 一旦你把 `q := db.Where("is_active = ?", true)` 存成变量，并且**在两个分支或两个 Goroutine 中复用同一个 `q`**（比如 `q.Where("a = 1").Find(...)` 和 `q.Where("b = 2").Find(...)`），因为 `q` 已经带有共享的 `Statement` 切片引用，条件可能互相污染甚至触发并发 Data Race！
   - **铁律**：永远以根 `r.db.WithContext(ctx)` 作为每一次独立查询的起点；若确实要复用预构建查询模板，必须显式调用 `q.Session(&gorm.Session{})` 克隆全新隔离会话！

2. **默认隐式事务（`SkipDefaultTransaction`）—— 藏在默认值里的 30% 性能税**
   - 为了保证 Hook（如 `BeforeCreate` / `AfterCreate`）和关联保存的原子性，GORM **默认会对每一条单条写操作（`Create` / `Update` / `Delete`）自动包裹 `BEGIN; <SQL>; COMMIT;`**！
   - 这意味着哪怕你只是更新一个租户的 `updated_at`，GORM 也要向 PostgreSQL 发送 **3 次网络往返（Round-Trip）** 而不是 1 次！官方 Benchmark 明确指出，关闭默认隐式事务可带来 **30%+ 的写性能提升**。
   - **生产铁律**：初始化 GORM 时一律显式配置 **`SkipDefaultTransaction: true`**，需要多表原子性时，一律显式调用 `r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error { ... })`！

3. **底层驱动真相：GORM for PostgreSQL 底层就是 `pgx/v5`！**
   - 自 `gorm.io/driver/postgres v1.5+` 起，GORM 官方 PostgreSQL 驱动底层默认封装的就是我们在 Stage 2 学过的 **`github.com/jackc/pgx/v5`**（通过 `pgx/v5/stdlib` 适配 `database/sql` 接口）。
   - 这带来两个直接的工程推论：
     1. 底层错误对象依然是 **`*pgconn.PgError`**，你在 Stage 2 学的 `SQLSTATE`（`23505` 唯一冲突、`23514` 检查约束冲突、`40P01` 死锁）提取代码在 GORM 里 **100% 通用**！
     2. GORM 默认不会帮你调优底层 `*sql.DB` 的连接池参数（`MaxOpenConns` 默认为 `0` 即**无上限**，高并发下会直接把 PostgreSQL `max_connections=200` 打穿！）。因此打开 GORM 后**必须立刻 `sqlDB, _ := db.DB()` 并显式设置连接池 4 大参数**！

---

### 3.2 生产级 GORM 初始化配置（带连接池调优与 Fail-Fast 探活）

> **零基础术语速懂——什么是 `PrepareStmt`（预编译语句缓存）？**  
> 平时发 SQL 给数据库，PostgreSQL 每次都要经历“语法解析 → 生成执行计划 → 执行”三步。开启 **预编译语句（Prepared Statement）** 后，PostgreSQL 会把解析好的 SQL 模板缓存在**当前这一条 TCP 连接**的内存里，下次执行同结构 SQL 时只需传参数值，省去重复解析开销。  
> **为什么前置有 PgBouncer（事务级连接复用代理）时必须设 `PrepareStmt: false`？** 因为 PgBouncer 可能把你的第 1 条事务路由到物理连接 A（模板缓存在 A 上），第 2 条事务切到物理连接 B，结果去 B 上按编号调用模板时直接报错 `prepared statement does not exist`！

请对照完整可运行源码 [internal/gormrepo/repo.go](./labs/lab01-gorm-and-task-queue/internal/gormrepo/repo.go#L24-L55)：

```go
func OpenDB(ctx context.Context, dsn string, customLogger logger.Interface) (*gorm.DB, error) {
	if customLogger == nil {
		customLogger = logger.Default.LogMode(logger.Warn)
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{
		// 1. 必开！禁止为单条写操作偷偷套 BEGIN/COMMIT，写性能提升 ~30%
		SkipDefaultTransaction: true,
		// 2. 预编译缓存：直连 PG 且查询模板固定时可评估开启 true；
		//    但如果前方部署了 PgBouncer（事务级池化），必须设为 false，否则会报 prepared statement does not exist！
		PrepareStmt: false,
		// 3. 生产应接入基于 slog 的慢查询 Logger（仅记录 Error 和超阈值慢 SQL，严禁 Info 打印全量敏感数据）
		Logger: customLogger,
	})
	if err != nil {
		return nil, fmt.Errorf("open gorm postgres: %w", err)
	}

	// 4. 解包底层 *sql.DB，严格对齐 Stage 2 连接池预算公式
	sqlDB, err := db.DB()
	if err != nil {
		return nil, fmt.Errorf("unwrap sql.DB from gorm: %w", err)
	}
	sqlDB.SetMaxOpenConns(25)
	sqlDB.SetMaxIdleConns(5)
	sqlDB.SetConnMaxLifetime(30 * time.Minute)
	sqlDB.SetConnMaxIdleTime(5 * time.Minute)

	// 5. 启动期 Fail-Fast 探活：数据库连不上直接启动失败，绝不带病监听流量
	pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := sqlDB.PingContext(pingCtx); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("ping postgres via gorm: %w", err)
	}
	return db, nil
}
```

---

### 3.3 Clean Architecture 中的 GORM 模型隔离艺术（PO vs Domain Entity）

前端工程师初用 ORM 时，90% 都会写出这种**“一把梭结构体”**：

```go
// ❌ 反模式：一个结构体同时承担数据库表、业务领域模型、HTTP 入参和 JSON 响应！
type Tenant struct {
	gorm.Model                        // 暴露了 DeletedAt、裸自增 ID 到前端！
	Name       string `gorm:"size:120" json:"name" binding:"required"`
	Password   string `gorm:"size:255" json:"password"` // 一不小心就序列化吐给了前端！
	QuotaLimit int64  `gorm:"default:0" json:"quota_limit"`
}
```

**这种“大一统模型”在项目长大到第 3 个月后会引发 4 重灾难**：
1. **安全泄密**：加了一个内部数据库字段（如 `key_hash`、`deleted_at`、`internal_risk_score`），忘了写 `json:"-"` 就直接暴露给了外部 API；
2. **领域层被 GORM 绑架**：Service 层被迫 `import "gorm.io/gorm"` 判断 `gorm.ErrRecordNotFound` 或 `gorm.DeletedAt`，单元测试完全无法脱离数据库跑；
3. **表结构重构牵一发而动全身**：只是为了优化索引拆了一张分表或改了列名，结果连 HTTP API 响应和业务 Service 全要跟着改；
4. **零值/软删除语义污染**：数据库为了软删除加的 `DeletedAt` 字段污染了纯业务实体。

**资深 Go 架构师的隔离标准架构（见下图）**：

```mermaid
flowchart LR
    subgraph Transport["transport/http (Gin Handler)"]
        DTO["HTTP Request / Response DTO<br/>(只含 json / binding Tag)"]
    end

    subgraph Domain["internal/domain (零外部依赖纯净核)"]
        Entity["domain.Tenant / domain.APIKey<br/>(无任何 gorm/json Tag)"]
        Iface["domain.TenantRepository 接口<br/>+ 领域哨兵错误 ErrTenantNotFound"]
    end

    subgraph Repo["internal/repository/gormrepo (持久层隔离区)"]
        PO["未导出 tenantModel / apiKeyModel<br/>(独占 gorm Tag + DeletedAt)"]
        Mapper["纯函数显式转换<br/>toDomainTenant() / fromDomainTenant()"]
        ErrTrans["TranslateError()<br/>gorm.ErrRecordNotFound / PG 23505 → domain.Err*"]
    end

    DTO -- "转换为领域对象" --> Entity
    Transport -- "依赖接口" --> Iface
    Repo -- "编译期实现 var _ domain.TenantRepository = (*Repo)(nil)" --> Iface
    PO <--> Mapper <--> Entity
    Repo --> ErrTrans

    style Domain fill:#e6f4ea,stroke:#1e8e3e
    style Repo fill:#e8f0fe,stroke:#1967d2
```

**看懂两个工程精妙之处**（完整代码见 [internal/domain/tenant.go](./labs/lab01-gorm-and-task-queue/internal/domain/tenant.go) 与 [internal/gormrepo/models.go](./labs/lab01-gorm-and-task-queue/internal/gormrepo/models.go)）：
1. **编译期硬隔离**：在 `gormrepo` 包中把持久化结构体命名为**小写开头未导出**的 `tenantModel`、`apiKeyModel`。这样就算团队新人或 AI 偷懒，也根本无法在 `service` 或 `handler` 包里引用到它，编译器直接替你把守架构边界！
2. **纯函数显式转换，拒绝反射拷贝库**：写一个 10 行的 `toDomainTenant(m tenantModel) domain.Tenant` 函数耗时不到 30 秒，**零反射开销、字段漏拷肉眼秒见、重构改名 IDE 编译期自动报错**——千万不要为了省 10 行代码引入基于反射的 `copier` 库把编译期安全全扔掉！

---

### 3.4 完整可运行代码剖析：PO 隔离、错误翻译与动态多条件筛选

把上面的设计落到真实代码里，其实极其干净利落（完整源码见 [models.go](./labs/lab01-gorm-and-task-queue/internal/gormrepo/models.go) 与 [repo.go](./labs/lab01-gorm-and-task-queue/internal/gormrepo/repo.go#L103-L251)）：

```go
// 1. 持久层私有 PO（小写未导出，外部 Service/Handler 根本无法 import 使用！）
type tenantModel struct {
	ID         int64          `gorm:"column:id;primaryKey;autoIncrement"`
	Name       string         `gorm:"column:name;type:varchar(120);not null"`
	Email      string         `gorm:"column:email;type:varchar(180);not null"`
	QuotaLimit int64          `gorm:"column:quota_limit;not null"`
	IsActive   bool           `gorm:"column:is_active;not null"`
	CreatedAt  time.Time      `gorm:"column:created_at;autoCreateTime"`
	UpdatedAt  time.Time      `gorm:"column:updated_at;autoUpdateTime"`
	DeletedAt  gorm.DeletedAt `gorm:"column:deleted_at;index"`
	APIKeys    []apiKeyModel  `gorm:"foreignKey:TenantID;references:ID"`
}

func (tenantModel) TableName() string { return "lab_gorm_tenants" }

// 2. 统一底层错误翻译器：将 GORM/PG 细节挡在仓储层内，上层只认 domain.Err*
func TranslateError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.ErrTenantNotFound
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" { // 唯一键冲突 SQLSTATE
		if strings.Contains(pgErr.ConstraintName, "email") {
			return domain.ErrDuplicateEmail
		}
	}
	return err
}

// 3. GORM 最拿手的“多条件动态筛选 + 显式 Preload 批量查子表（仅 2 条 SQL）”
func (r *Repo) ListTenantsWithKeys(ctx context.Context, filter domain.TenantFilter) ([]domain.Tenant, error) {
	// 永远从根 r.db.WithContext(ctx) 派生全新会话，杜绝并发条件污染
	q := r.db.WithContext(ctx).Model(&tenantModel{})
	if filter.Keyword != "" {
		q = q.Where("name ILIKE ? OR email ILIKE ?", "%"+filter.Keyword+"%", "%"+filter.Keyword+"%")
	}
	if filter.IsActive != nil { // 用指针区分“未传该筛选条件”与“明确筛选 false”
		q = q.Where("is_active = ?", *filter.IsActive)
	}
	if filter.MaxQuota != nil {
		q = q.Where("quota_limit <= ?", *filter.MaxQuota)
	}

	var models []tenantModel
	err := q.
		Preload("APIKeys", func(db *gorm.DB) *gorm.DB {
			return db.Select("id", "tenant_id", "name", "key_prefix", "key_hash", "rpm", "is_enabled", "created_at").
				Order("id ASC")
		}).
		Order("id ASC").Limit(20).Find(&models).Error
	if err != nil {
		return nil, TranslateError(err)
	}
	// 显式转换为纯 domain.Tenant 返回，零框架泄漏
	out := make([]domain.Tenant, 0, len(models))
	for _, m := range models {
		out = append(out, toDomainTenant(m))
	}
	return out, nil
}
```

**Windows PowerShell 一键跑通零依赖 SQL DryRun 验证**（无需 Docker 也能验证 GORM 生成的真实 SQL）：
```powershell
Set-Location E:\workspace\golangExpert\docs\04-ai-era-architecture\labs\lab01-gorm-and-task-queue
go test -v -race -run TestUnit ./internal/gormrepo
```

---

## 4. 高发踩坑与反模式（GORM 生产 6 大血坑 + 软删除进阶坑）

> 下方前 4 个核心坑 + 软删除坑，全部已在配套实验 `lab01` 中提供了**真实 PostgreSQL 一键复现与对照修复程序**！建议边读边运行 `go run ./cmd/gorm-pitfalls` 亲眼见证现场。

### 坑 1：零值更新丢失（`Updates(struct)` 静默忽略 `0` / `false` / `""`）

这是 Go + GORM 线上事故排行榜**稳居第一**的经典血坑！假设运维要封禁一个违规租户：把它的 `QuotaLimit` 清零（`0`）、把 `IsActive` 置为禁用（`false`）。

- **❌ 错误写法**（见 [repo.go — Pitfall1](./labs/lab01-gorm-and-task-queue/internal/gormrepo/repo.go#L257-L266)）：
  ```go
  // 灾难：Go 结构体无法区分“未赋值”和“明确赋值为 0/false”！
  // GORM 执行 Updates(struct) 时会直接跳过所有零值字段，
  // 最终生成的 SQL 里根本没有 quota_limit 和 is_active，且返回 err == nil！
  err := r.db.WithContext(ctx).
      Model(&tenantModel{}).
      Where("id = ?", id).
      Updates(tenantModel{
          QuotaLimit: 0,     // ❌ 被 GORM 静默忽略！
          IsActive:   false, // ❌ 被 GORM 静默忽略！
      }).Error
  ```
- **✅ 正确写法**（3 种安全方案，推荐按场景选用）：
  ```go
  // 方案 A（最推荐，清晰零歧义）：使用 map[string]any 显式列出要更新的列
  res := r.db.WithContext(ctx).
      Model(&tenantModel{}).
      Where("id = ?", id).
      Updates(map[string]any{
          "quota_limit": quotaLimit, // 即使是 0 也会生成 SET quota_limit = 0
          "is_active":   isActive,   // 即使是 false 也会生成 SET is_active = false
          "updated_at":  time.Now(),
      })
  if res.Error != nil {
      return TranslateError(res.Error)
  }
  if res.RowsAffected == 0 {
      return domain.ErrTenantNotFound
  }

  // 方案 B（结构体白名单）：用 Select 显式强制包含零值列
  // r.db.WithContext(ctx).Model(&tenantModel{}).Where("id = ?", id).
  //     Select("quota_limit", "is_active").
  //     Updates(tenantModel{QuotaLimit: 0, IsActive: false})
  ```
  > **避坑补充**：为什么不推荐用 `db.Save(&m)` 替代 `Updates`？因为 `Save` 会覆盖整行**所有字段**，如果 `m` 里漏加载了某个字段（如 `CreatedAt` 或别人刚刚并发修改过的余额），`Save` 会直接把数据库里的老值覆盖成零值或旧值（经典的“全量覆盖丢更新”事故）！

---

### 坑 2：N+1 查询雪崩与盲目 `Preload` 爆炸

**什么是 N+1 查询？** 列表页查询 20 个租户（1 条 SQL），然后在 `for` 循环里为每个租户逐个查询它的 API Keys（20 条 SQL），总计发出 **1 + 20 = 21 条 SQL**！列表一旦翻到 200 条，单次 HTTP 请求就会打过去 201 次数据库网络往返，直接拖垮连接池。

- **❌ 错误写法**（实测发出 **21 条 SQL**，见 [repo.go — Pitfall2](./labs/lab01-gorm-and-task-queue/internal/gormrepo/repo.go#L270-L286)）：
  ```go
  var models []tenantModel
  r.db.WithContext(ctx).Limit(20).Find(&models) // SQL #1
  for i := range models {
      // ❌ 在循环里查库：SQL #2 ~ #21！
      r.db.WithContext(ctx).Where("tenant_id = ?", models[i].ID).Find(&models[i].APIKeys)
  }
  ```
- **✅ 正确写法**（实测仅发 **2 条 SQL**，且显式裁剪列与排序，见 [repo.go — ListTenantsWithKeys](./labs/lab01-gorm-and-task-queue/internal/gormrepo/repo.go#L214-L251)）：
  ```go
  err := q.
      Preload("APIKeys", func(db *gorm.DB) *gorm.DB {
          // 显式只选需要的列，避免 SELECT * 拉出大字段
          return db.Select("id", "tenant_id", "name", "key_prefix", "key_hash", "rpm", "is_enabled", "created_at").
              Order("id ASC")
      }).
      Order("id ASC").
      Limit(limit).
      Find(&models).Error
  ```
  **底层 SQL 原理拆解（`Preload` vs `Joins`）**：
  - **`Preload("APIKeys")`** 会自动提取 20 个租户的 ID 列表，只发 **1 条批量 SQL**：`SELECT ... FROM lab_gorm_api_keys WHERE tenant_id IN (1,2,...,20) AND deleted_at IS NULL`，然后在 Go 内存中按 `tenant_id` 哈希拼装。**适用于“一对多（has-many）”关联分页**（父表 `LIMIT 20` 精准生效）！
  - **`Joins("Tenant")`** 只发 **1 条 `LEFT JOIN` SQL**。**适用于“多对一 / 一对一（belongs-to / has-one）”关联**（如查 API Key 顺带查它所属的唯一 Tenant）。**切记**：千万不要对“一对多”关联用 `Joins` + `LIMIT 20`，因为 1 个租户有 10 个 Key 会膨胀出 10 行，导致 `LIMIT 20` 只返回了 2 个租户！
  - **警惕另一个极端**：绝对禁止使用 `Preload(clause.Associations)`（“懒人全量预加载”），它会一口气把所有关联表全拉进内存，瞬间把服务打 OOM！

---

### 坑 3：漏传 `WithContext(ctx)`、事务句柄逃逸与链式实例复用污染

这三者都与 `*gorm.DB` 的上下文/会话生命周期有关，任何一条中招都是高危线上事故：

1. **漏传 `WithContext(ctx)`**：
   - **❌ 错误**：`r.db.Find(&models)` —— 用户浏览器早已关闭连接、上游超时已取消，但 PostgreSQL 后台依然傻傻把这条 15 秒的慢 SQL 跑完，同时 OpenTelemetry 的 `trace_id` 也彻底断链！
   - **✅ 正确**：所有仓储方法第一行必须是 **`r.db.WithContext(ctx)`**！
2. **事务回调里误用外层 `r.db` 而非 `tx`（事务句柄逃逸！）**：
   - **❌ 错误**（见 [repo.go — Pitfall3](./labs/lab01-gorm-and-task-queue/internal/gormrepo/repo.go#L290-L301)）：
     ```go
     return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
         // ❌ 写成了 r.db 而不是 tx！这条写入跑在事务外面的另一条连接上，立刻自动提交了！
         if err := r.db.WithContext(ctx).Create(&tm).Error; err != nil {
             return err
         }
         return errors.New("step 2 failed") // 即使这里报错回滚，tm 依然永久残留在数据库里！
     })
     ```
   - **✅ 正确**：事务回调内部 **100% 只允许调用回调参数 `tx`**（如 `tx.Create(&tm)`），并且注意：`r.db.WithContext(ctx).Transaction(...)` 已经把 `ctx` 绑定进 `tx` 了，回调内的 `tx` 自带该 `ctx`。
3. **跨协程或跨分支复用同一个带条件的 `*gorm.DB` 变量**：
   - **❌ 错误**：`base := r.db.Where("is_active = ?", true)`，接着并发跑 `base.Count(&total)` 和 `base.Limit(20).Find(&rows)` —— 两个调用共享同一个 `Statement`，产生条件污染或 Data Race！
   - **✅ 正确**：若需基于公共条件拆成“查总数 + 查列表”，必须用 **`base.Session(&gorm.Session{})`** 显式克隆隔离会话后再分别加 `Count` 和 `Limit/Find`！

---

### 坑 4：静默错误与查询方法误用（`Find` vs `First` vs `Take` + `RowsAffected`）

| 方法 | 生成的 SQL 特征 | 查不到记录时的返回值 | 生产适用场景 |
| :--- | :--- | :--- | :--- |
| **`Find(&slice)`** | `SELECT ...` | **`err == nil`，空切片 `len==0`** | 查列表（查不到返回空数组是正常的） |
| **`Find(&singleStruct)`** | `SELECT ...`（无 `LIMIT 1`！） | **`err == nil`，零值结构体 `ID==0`！** | **❌ 严禁用于查单条记录！** 极易引发静默空对象越权 Bug |
| **`First(&singleStruct)`** | **自动追加 `ORDER BY id LIMIT 1`** | **`gorm.ErrRecordNotFound`** | 仅当业务真的要“按主键升序取第一条”时使用 |
| **`Take(&singleStruct)`** | **`LIMIT 1`（不强加 `ORDER BY`）** | **`gorm.ErrRecordNotFound`** | **✅ 生产查单条记录首选！** 按唯一索引（如 `email` / `key_hash`）查单条时避免多余排序开销 |

- **还要盯紧 `RowsAffected == 0`**：在执行 `Updates` 或 `Delete` 时，如果 `WHERE id = 999999` 一条记录都没命中，PostgreSQL 不会报错（`res.Error == nil`），但 `res.RowsAffected == 0`！对于更新/删除特定资源的接口，**必须检查 `if res.RowsAffected == 0 { return domain.ErrTenantNotFound }`**，否则调用方以为删成功了其实什么都没发生！

---

### 坑 5：生产环境滥用 `db.AutoMigrate(...)`

几乎所有 GORM 入门教程都在 `main()` 里写一行 `db.AutoMigrate(&User{}, &Order{})`。**请记住：这只适合写 10 分钟一次性脚本，绝不能进入生产服务启动逻辑！**

**五大致命风险**：
1. **只增不删、改列危险**：你把结构体字段改名，`AutoMigrate` 不会 `RENAME COLUMN`，而是新建一列、旧列数据变成僵尸；你把 `varchar(200)` 改成 `varchar(50)` 可能直接因超长截断报错或重写全表！
2. **无版本号、无法回滚**：上线发版失败想回滚数据库变更？`AutoMigrate` 根本没有 `down.sql`！
3. **多副本启动竞争 DDL 锁**：Kubernetes 同时启动 10 个 Go Pod，10 个进程同时在启动瞬间跑 `AutoMigrate`，并发争抢 PostgreSQL 表的 `AccessExclusiveLock`（表级排他锁），直接把线上正在服务的流量全部堵死！
4. **无法表达 PostgreSQL 高级索引与约束**：例如部分唯一索引 `WHERE deleted_at IS NULL`、`pgvector` HNSW 向量索引、`tsvector` GIN 全文索引、`CHECK (quota_limit >= 0)` 约束，`AutoMigrate` 要么不支持，要么表达得晦涩难控。
5. **代码与表结构耦合失控**：违反了第 3.3 节的 Clean Architecture 原则。

**✅ 生产级唯一正确姿势**：
- **Schema（DDL）归 `golang-migrate` 纯 SQL 文件管**（如 `migrations/000001_init.up.sql`，由 CI/CD 发布流水线在应用启动前**单点执行一次**）；
- **运行时增删改查（DML）归 GORM 管**！两者各司其职，稳如磐石。

---

### 坑 6：Hook（`BeforeCreate` / `AfterSave`）隐藏副作用与控制流黑盒化

GORM 允许你在模型上挂钩子方法，比如 `func (u *TenantModel) AfterCreate(tx *gorm.DB) error`。前端/Rails/Django 背景的同学很喜欢在 `AfterCreate` 里偷偷发欢迎邮件、写审计日志、甚至调 HTTP 接口给新租户初始化 Redis 配额。

**为什么这在 Go 生产架构里是大忌？**
1. **隐蔽副作用打破代码可读性**：读 Service 代码时只看到一行 `repo.CreateTenant(ctx, t)`，完全看不出它背地里竟然发了 HTTP 请求和 Redis 写入！
2. **拖长数据库事务锁**：`AfterCreate` 默认在数据库事务提交**之前**执行！在 Hook 里调外部 HTTP/RPC，一旦外部超时 3 秒，你的 PostgreSQL 行锁和数据库连接就会白白占着 3 秒不放！
3. **递归死循环与测试噩梦**：在 `AfterUpdate` 里又调用了 `tx.Updates(...)` 直接无限递归栈溢出；写单测造测试数据时 Hook 莫名触发外部副作用。

**✅ 生产红线**：
- Hook 里**严禁做任何 I/O（网络请求、发 MQ、写 Redis、跨表写）**！
- 跨步骤编排（创建租户 → 发事件/写审计 → 初始化配额）必须**明明白白写在 Service 层**，让每一次副作用都摊在阳光下！

---

### 进阶坑 7（高频必踩）：`gorm.DeletedAt` 软删除与唯一索引冲突

很多业务要求“删除不真删，只打 `deleted_at` 软删除标记以便审计”。如果你给 `email` 建了普通唯一索引 `UNIQUE(email)`：
1. 用户 `alice@acme.com` 注册 → 正常；
2. 用户注销账号（软删除：`deleted_at = '2026-12-10 ...'`，数据行**还在表里**！）；
3. 隔天 `alice@acme.com` 想重新注册 → PostgreSQL 直接抛出 `SQLSTATE 23505 (duplicate key value violates unique constraint)` 报错！

**✅ PostgreSQL 优雅终极解法：部分唯一索引（Partial Unique Index）**（已在 [repo.go — InitLabSchema](./labs/lab01-gorm-and-task-queue/internal/gormrepo/repo.go#L58-L100) 实机验证）：

```sql
-- 仅对“未软删除（deleted_at IS NULL）”的活跃记录强制邮箱唯一！
CREATE UNIQUE INDEX uq_lab_gorm_tenants_email_active
    ON lab_gorm_tenants (email)
    WHERE deleted_at IS NULL;
```
既保留了完整的历史软删除审计记录，又让注销用户能丝滑重新注册，同时数据库层依然 100% 并发安全防重！

---

## 5. 架构权衡复盘 ADR：`pgx/v5 + sqlc` vs `GORM` 与 AI 代码审计哨兵

学完 Stage 2 的 `pgx/v5 + sqlc`（项目二 `FlashFlow`）和本篇的 `GORM`（即将用于项目三 `AetherGate`），现在我们站在**资深架构师视角**，用**真实压测数据 + 工程权衡矩阵**完成最终选型复盘！

### 5.1 拒绝嘴炮：同表同查询本机真实 Benchmark 对照（`lab01` 实测）

在 `lab01` 中，我们对同一张 `lab_gorm_tenants` 表、同一条主键点查 SQL、同样 25 连接池配置，分别运行了 **GORM `Take`** 与 **原生 `pgx/v5`（等价 `sqlc` 生成的零反射强类型代码）** 的 3 轮基准测试（`go test -bench=BenchmarkCompare -benchmem -count=3 ./internal/gormrepo`，本机 Windows + Docker PostgreSQL 16）：

| 实现方案 | 单次延迟 (`ns/op`) | 单次堆内存分配 (`B/op`) | 单次内存分配次数 (`allocs/op`) | 架构师量化解读 |
| :--- | :---: | :---: | :---: | :--- |
| **`GORM` (`Take`)** | ~256,127 ns (~256 µs) | **6,193 B/op** | **101 allocs/op** | 每次查询需克隆 `Statement`、经反射绑定字段与回调管线，堆分配显著偏高 |
| **`pgx/v5` (`sqlc` 风格)** | ~239,553 ns (~240 µs) | **950 B/op** | **16 allocs/op** | 零反射二进制直连扫描：**堆内存省 6.5 倍，GC 对象数少 6.3 倍！** |

> **极易被误读的关键架构真相（务必吃透！）**：
> 1. **为什么单次延迟只差 ~16 µs（~7%）？** 因为本机网络往返 + PostgreSQL 执行本身占了约 220 µs，在低中并发（100 ~ 1,000 QPS）的控制面 CRUD 接口里，这 16 微秒人眼根本感知不到！
> 2. **那什么时候 `6.5 倍内存分配` 会变成致命差距？** 当你的系统进入 **10,000+ QPS 核心写热点（如秒杀/支付账务）**，或者单接口要扫描 **50,000 行大结果集**时：GORM 每秒会额外制造 **100 万个堆对象**，直接拉高 Go GC（三色标记垃圾回收）CPU 占用与 P99 尾延迟抖动；而在 `pgx+sqlc` 下内存曲线平如止水！

---

### 5.2 架构师决策矩阵：`pgx/v5 + sqlc` vs `GORM`（10 维度全景对比）

| 评估维度 | `pgx/v5 + sqlc`（SQL-First，项目二 `FlashFlow`） | `GORM`（ORM-First，项目三 `AetherGate`） |
| :--- | :--- | :--- |
| **1. SQL 与执行计划可控性** | **满分**：手写 SQL 写什么执行什么，可一键复制跑 `EXPLAIN (ANALYZE, BUFFERS)` | 中等：简单查询清晰，复杂多表/锁/**CTE（Common Table Expression，公共表表达式，即 `WITH ... AS (...)` 临时子查询语法）**易藏隐藏 SQL，必须配慢查询日志监控 |
| **2. 类型安全暴露时机** | **编译期暴露**：列名拼错、类型不匹配在 `sqlc generate` 时直接拦截 | 运行期暴露：字符串 `"quota_limt"` 拼错、零值漏更需靠集成测试发现 |
| **3. 并发锁与高级 PG 特性** | **极佳**：`SELECT ... FOR UPDATE SKIP LOCKED`、`CopyFrom`、`pgx.Batch`、`pgvector` 原生顺滑 | 一般：遇到 `FOR UPDATE`、复杂窗口函数、`pgvector` 混合检索时需写 `clause.Locking` 或退回 `db.Raw()` |
| **4. 运行时性能与 GC 压力** | **天花板级**（950 B/op, 16 allocs/op） | 中高（6,193 B/op, 101 allocs/op，中低 QPS 完全够用） |
| **5. 动态多条件组合筛选** | **痛点**：后台管理 10 个可选搜索条件时，SQL 写一堆 `($1 = '' OR ...)` 又臭又容易破坏索引选择 | **杀手锏**：链式 `if filter.Keyword != "" { q = q.Where(...) }` 极其优雅且只拼接必要条件 |
| **6. 大量常规 CRUD 开发速度** | 偏慢：每加一个字段或查询要改 `.sql` → 重新 `sqlc generate` → 改映射 | **极快**：面对 30+ 张业务管理表（SaaS/AI 控制台）开发效率提升显著 |
| **7. 关联表批量查询（防 N+1）** | 需手写 `JOIN` 或拆两条 SQL 手动在 Go `map` 里拼装 | 一行 `Preload("APIKeys", ...)` 自动生成 `IN (...)` 批量查询并组装树结构 |
| **8. 领域模型隔离成本** | 天然隔离（`sqlc` 生成结构体在持久层） | 需严格纪律守卫（必须手建未导出 PO 结构体 + 映射函数） |
| **9. 团队上手门槛** | 要求全员具备扎实 SQL 功底 | 门槛低，国内 Go 团队普及度最高，但**不懂坑点极易写出线上隐患** |
| **10. 典型最佳业务契合** | 秒杀交易、资金账务、订单核心链路、高频数据采集/网关数据面 | 多租户 SaaS 管理后台、配置中心、AI 平台控制面（租户/Key/路由/知识库元数据） |

---

### 5.3 选型决策树与“80% GORM + 20% 原生 SQL”生产混合范式

```mermaid
flowchart TD
    Start["新 Go 后端服务：如何选择 PostgreSQL 数据访问层？"] --> Q1{"是否属于超高并发核心交易/账务<br/>(万级 QPS、精细行锁、极度敏感 GC 尾延迟)?"}
    Q1 -- "是 (如 FlashFlow 秒杀/支付)" --> ChoiceSQLC["✅ 首选 pgx/v5 + sqlc<br/>(局部动态筛选可辅以 squirrel Query Builder)"]
    Q1 -- "否" --> Q2{"是否表多(15+张)、以 CRUD 和<br/>多条件动态筛选为主(如 SaaS/AI 控制面)?"}
    Q2 -- "是 (如 AetherGate AI 平台)" --> ChoiceHybrid["✅ 首选 GORM (底层 pgx 驱动 + 严格 PO 隔离)<br/>+ 核心热点/pgvector 检索退回 db.Raw() 原生 SQL!"]
    Q2 -- "否 (表极少且复杂分析 SQL 为主)" --> ChoiceSQLC

    style ChoiceSQLC fill:#e6f4ea,stroke:#1e8e3e
    style ChoiceHybrid fill:#e8f0fe,stroke:#1967d2
```

> **微型架构决策记录（ADR-Stage4A-01：`GORM` 与 `pgx+sqlc` 的工程共生决策）**
> - **决策背景**：我们已在项目二 `FlashFlow`（高并发秒杀）验证了 `pgx/v5 + sqlc` 的锁可控性与零反射低 GC 优势；进入项目三 `AetherGate`（多租户 AI 网关 + RAG + Agent），控制面表数量激增至十余张，且伴随大量动态筛选 CRUD 与 `pgvector` 混合向量召回。
> - **最终决策**：采用 **“80% GORM + 20% 原生 SQL”混合范式**——
>   - **80% 控制面业务**（租户管理、API Key 签发与动态筛选、模型路由策略、账单记录、Agent 运行状态）→ 使用 **GORM（严格隔离在 `internal/repository/gormrepo`、开启 `SkipDefaultTransaction: true`、`golang-migrate` 管 DDL）**，换取极高的多表迭代速度；
>   - **20% 核心引擎查询**（`pgvector` 余弦距离向量召回 + PostgreSQL `tsvector` 全文检索的 **RRF 混合融合 SQL**）→ 直接使用 **`db.WithContext(ctx).Raw(hybridSQL, ...).Scan(&rows)`** 退回可控原生 SQL。
> - **接受代价与演进红线**：接受 GORM 带来的约 6x 堆分配开销与额外 PO 映射样板代码；若未来某条单表热点接口压测超过 5,000 QPS 且 `pprof` 显示 GORM 反射成为主要 GC 分配热点，**仅针对该热点仓储方法局部下沉为 `db.Raw()` 或独立 `pgxpool` 查询，绝不做全项目一刀切重写！**

---

### 5.4 AI 生成 GORM 代码审查哨兵（Code Review 必盯 6 行！）

如果你让 AI 助手帮你生成 GORM 仓储代码，**AI 有超过 70% 的概率写出下面 6 个上线必炸的隐蔽缺陷**，审代码时请逐行拿清单卡死：

1. **盯 `Updates(...)` 的入参类型**：看到 AI 传了结构体变量 `Updates(model)` 且字段包含 `int`/`bool`/`string` 开关或配额？**立刻打回**，要求改用 `map[string]any` 或 `Select(...)` 白名单！
2. **盯 `r.db` 后面有没有紧跟 `.WithContext(ctx)`**：AI 极爱顺手写 `r.db.First(&u, id)` 丢掉请求 Context，必须全部强制补上 `.WithContext(ctx)`！
3. **盯 `Transaction(func(tx *gorm.DB) error)` 回调内部**：全文搜索回调体内是否混入了外层的 `r.db`！一旦出现，事务回滚直接失效！
4. **盯 `Find(&singleObj)` 和漏检 `RowsAffected`**：AI 经常用 `Find(&user)` 查单条却不判 `RowsAffected == 0`，导致查无此人时静默返回零值空对象！
5. **盯 `main.go` 里有没有偷塞 `db.AutoMigrate(...)` 与裸 `gorm.Open(...)`**：是否关了 `SkipDefaultTransaction: true`？是否解包 `sqlDB.SetMaxOpenConns(...)` 设了连接池上限？
6. **盯 `internal/domain` 的 `import` 列表**：只要 `domain` 或 `service` 包里出现了 `import "gorm.io/gorm"` 或结构体出现了 `gorm:"..."` Tag，说明架构边界已被击穿，必须重构隔离！

---

## 6. 动手实验（Hands-on）：亲手复现 GORM 血坑与真实 Benchmark

本篇完整代码已落地在 [Mini-Lab 1](./labs/lab01-gorm-and-task-queue/README.md)。请打开 Windows PowerShell，按以下 3 步亲手验证每一个结论：

```powershell
# 1. 确保本机 Docker PostgreSQL 16 (aethergate 库) 已启动
Set-Location E:\workspace\golangExpert\infra
docker compose --profile core up -d

# 2. 进入实验目录，先跑离线单元测试（验证 DryRun 生成 SQL 与错误翻译）
Set-Location E:\workspace\golangExpert\docs\04-ai-era-architecture\labs\lab01-gorm-and-task-queue
go vet ./...
go test -v -race -run TestUnit ./internal/gormrepo

# 3. 运行 GORM 6 大血坑现形记 + 同表 GORM vs pgx 耗时实测
go run ./cmd/gorm-pitfalls

# 4. 运行带内存分配统计的 GORM vs pgx Benchmark
go test -bench=BenchmarkCompare -benchmem -count=3 ./internal/gormrepo
```

**验收标准**：
- 在 `gorm-pitfalls` 输出中亲眼看到：`Updates(struct)` 后 `QuotaLimit` 依然是 `50000` 而 `Updates(map)` 变为 `0`；循环查 20 个租户发出 `21 条 SQL` 而 `Preload` 骤降为 `2 条 SQL`；事务误用 `r.db` 导致回滚后脏租户依然存在；软删除后同邮箱重新注册成功。
- 在 Benchmark 输出中看到 `pgx/v5` 的 `B/op` 与 `allocs/op` 比 GORM 低约 6 倍。

---

## 7. 思考题与自测（Check Your Understanding）

1. **原理与排障题**：线上某 GORM 接口压测时，你发现数据库慢查询并不慢（每条 1ms），但 Go 服务在高并发下数据库 QPS 竟然是 HTTP QPS 的 **3 倍**，且有很多莫名其妙的 `BEGIN` 和 `COMMIT` 空转日志。最可能漏配了哪两个 GORM 选项或写法？
2. **架构边界题**：在 Clean Architecture 中，如果一个业务用例需要**跨两个不同的 Repository**（比如 `TenantRepo.Create` 和 `BillingRepo.InitLedger`）在**同一个数据库事务**里原子成功或回滚，同时又**不希望 `Service` 层 `import "gorm.io/gorm"`**，你会怎么设计这个跨仓储事务抽象？
3. **选型权衡题**：假设你的团队正在做一个“企业级 AI 知识库与账单管理平台”——包含 25 张配置/租户/权限/审批流管理表（大量后台多条件分页搜索），同时又有一个每秒 8,000 QPS 的网关热点路径（根据 `key_hash` 校验 API Key 并写入异步计费流水）以及 `pgvector` 混合召回。请结合本篇决策矩阵，给出你的数据层选型方案与理由。

<details>
<summary>点击展开：架构师参考分析思路（建议先独立思考 3 分钟再看）</summary>

1. **参考思路 1**：
   - 罪魁祸首几乎 100% 是没有在 `gorm.Config` 中设置 **`SkipDefaultTransaction: true`**！默认情况下 GORM 会把每一条单条 `Create`/`Update`/`Delete` 包裹在 `BEGIN; <SQL>; COMMIT;` 中，让每次写操作白白多出 2 次额外数据库语句与网络往返（1 条写变 3 条语句）。
   - 另一个辅助排查点是检查是否存在 N+1 循环查库（可用类似 `lab01` 的 `SQLCounterLogger` 在集成测试中做 SQL 条数断言卡死上限）。

2. **参考思路 2（跨仓储纯净事务模式——`TxManager` + `Context` 透传）**：
   - 在 `domain` 层定义极简接口：`type TxManager interface { WithinTx(ctx context.Context, fn func(txCtx context.Context) error) error }`（完全不依赖 `gorm`！）。
   - 在 `gormrepo` 内部用私有 `type txCtxKey struct{}`：当 `WithinTx` 开启 `db.WithContext(ctx).Transaction(func(tx *gorm.DB) error { ... })` 时，把 `tx` 塞进 `context.WithValue(ctx, txCtxKey{}, tx)` 传给回调函数 `fn(txCtx)`。
   - 每个具体 Repo（`TenantRepo`、`BillingRepo`）内部写一个私有辅助方法 `r.dbFromCtx(ctx)`：先检查 `ctx` 里有没有 `tx`，有就用 `tx`，没有就用 `r.db.WithContext(ctx)`！
   - 这样 Service 层只需写 `s.txMgr.WithinTx(ctx, func(txCtx context.Context) error { ... })`，既实现了跨多个 Repo 的强 ACID 事务，又保持领域层与服务层对 GORM **零导入、零耦合**！

3. **参考思路 3（分层务实混合架构）**：
   - **25 张后台管理与配置表**：坚定选用 **GORM（底层 `pgx` 驱动 + `golang-migrate` 管 DDL + PO 严格隔离）**，充分发挥动态筛选与 `Preload` 开发效率，避免手写上百条重复的 `sqlc` 组合查询。
   - **每秒 8,000 QPS 的 API Key 鉴权热点**：第一层用 **Redis 缓存 + `singleflight`** 拦截 99% 请求；缓存未命中回源数据库时，直接使用轻量 **`pgx` 原生查询或 `db.Raw()`** 避免 GORM 反射开销，计费流水走异步批量写入（Batch Insert）而非逐条 `Create`。
   - **`pgvector` 混合检索（Vector + `tsvector` + RRF）**：直接退回原生 SQL（`db.WithContext(ctx).Raw(...)` 或独立 `pgxpool`），确保能完全掌控 `SET LOCAL hnsw.ef_search`（用于动态调节 `pgvector` 向量索引召回精度与耗时平衡的会话级参数，详见 Stage 4B `04a` 篇）与执行计划。

</details>
