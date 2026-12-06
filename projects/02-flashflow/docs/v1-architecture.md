# FlashFlow V1 模块化单体架构与核心源码导读

> **所属项目**：`projects/02-flashflow/v1-monolith`（Stage 2 里程碑实战项目，监听 `:8081`）  
> **建议阅读时长**：1.5 ~ 2.5 小时（建议边阅读边在 IDE 中对照源码跳转）  
> **前置阅读**：
> - [02 — 从 `net/http` 到 Gin 生产架构、Clean Architecture 与手动依赖注入](../../../docs/02-backend-engineering/02-gin-production-architecture.md)
> - [03a — PostgreSQL 零基础工程化与 `pgx/v5 + sqlc`](../../../docs/02-backend-engineering/03a-postgresql-basics-and-pgx-sqlc.md)
> - [03b — PostgreSQL 事务、MVCC、行锁与死锁实战](../../../docs/02-backend-engineering/03b-postgresql-transactions-mvcc-and-locks.md)
> - [03c — PostgreSQL 百万级大表索引与慢查询调优](../../../docs/02-backend-engineering/03c-postgresql-indexing-and-slow-query-tuning.md)
> - [04a — Redis 底层架构与高并发缓存三大灾难防御](../../../docs/02-backend-engineering/04a-redis-internals-and-caching-patterns.md)
> - [04b — 密码慢哈希、JWT 双 Token 轮转吊销、RBAC 与 Web 安全防线](../../../docs/02-backend-engineering/04b-jwt-rbac-and-web-security.md)  
> **配套阅读**：
> - [V1 压测打爆与瓶颈诊断报告](./v1-loadtest-postmortem.md)
> - [ADR-001：为什么先做模块化单体再拆微服务](./adr/001-modular-monolith-first.md)
> - [ADR-002：为什么选 `pgx/v5 + sqlc` 而不是直接上 ORM](./adr/002-pgx-sqlc-over-orm.md)

---

## 1. 学习目标（学完本篇并读透源码，你能做到什么？）

- [ ] 能够讲清 `FlashFlow V1` **多业务域模块化单体（Modular Monolith）** 的分层依赖方向，并独立用手动依赖注入（Composition Root）把认证、商品、订单三大领域串联起来而不产生循环依赖。
- [ ] 能够讲透 `pg.Store.InTx` + `sqlc.Queries.WithTx(tx)` 如何把“查库存 → 锁行 → 扣库存 → 建订单 → 幂等冲突兜底”收口在严格无泄漏的数据库事务边界内。
- [ ] 能够从代码级对比秒杀下单的三种并发控制实现（`unsafe` 丢失更新 vs `pessimistic` 行锁 vs `optimistic` 乐观锁 CAS），并提前预判 V1 在高并发单热点 SKU 下的物理瓶颈。
- [ ] 能够把 Stage 2 所学的 **游标分页（Keyset Pagination）**、**Redis Cache-Aside + Null Cache 防穿透**、**JWT 双 Token 轮转与黑名单**、**防水平越权（IDOR）** 与 **Prometheus RED + 连接池监控** 融会贯通到一个可上线的完整后端工程中。
- [ ] 能够用 5 条“AI 代码审查哨兵”快速识破 AI 生成的 Go 秒杀单体中最容易在线上引发超卖、连接泄漏和指标爆炸的隐蔽缺陷。

---

## 2. TS / Python 心智对照（从 NestJS / FastAPI 切换到 Go 模块化单体）

> **一句话建立直觉**：在 NestJS 或 FastAPI 中，框架通过装饰器（`@Injectable()`、`Depends()`）和 ORM（Prisma/SQLAlchemy）替你隐藏了大量装配与 SQL 细节；而在 Go 的模块化单体中，**没有任何黑盒魔法**——你在 `cmd/server/main.go` 一眼就能看清每一个依赖对象（连接池、Redis、JWT 管理器、Service、Router）是如何构造并注入的，在 `queries/*.sql` 一眼就能看清每一条发送到 PostgreSQL 的真实 SQL。

| 后端工程维度 | TypeScript (NestJS + Prisma) / Python (FastAPI + SQLAlchemy) | Go (`FlashFlow V1` 实战范式) |
| :--- | :--- | :--- |
| **依赖组装方式** | 装饰器反射容器（`@Module` / `Depends`），依赖出错往往到运行期才发现 | **显式 Composition Root**（[`cmd/server/main.go`](../v1-monolith/cmd/server/main.go)），编译期检查全部参数，零反射开销 |
| **数据库访问** | ORM 链式调用，事务常依赖 `AsyncLocalStorage` 或隐式 Session 传递 | **`pgx/v5 + sqlc`**：显式 `store.InTx(ctx, func(q sqlc.Querier) error)`，事务边界肉眼可见、绝不隐式泄漏 |
| **分页查询** | 习惯写 `skip: (page-1)*size, take: size`（深分页 `OFFSET` 拖垮大表） | 全线采用 **游标分页（Keyset Pagination）** + `limit + 1` 判定 `has_more`，配合 `(user_id, id DESC)` 索引恒定毫秒级 |
| **鉴权与越权防护** | 前端路由守卫 + 后端中间件校验 JWT | 后端强校 **`HS256` 算法白名单 + `typ == "access"` + Redis 黑名单**；接口层区分 **401 认证 / 403 RBAC**；订单详情强校验 `order.UserID == requesterID` 防 **IDOR** |
| **接口监控** | 经常依赖第三方 APM 探针无感注入 | 原生暴露 **`/metrics`**：标准 RED 指标 + 自定义 `pgxpool.Stat()` 采集器，直接对接本机 Prometheus & Grafana |

---

## 3. 核心架构与原理深度剖析

### 3.1 全局分层架构与严格单向依赖图

> **零基础术语扫盲——什么是模块化单体（Modular Monolith）？**  
> 想象一栋办公楼：**传统“大泥球单体”**是把财务、仓储、客服全塞在一张大通铺里，谁都能伸手改别人的账本；**“微服务”**是给每个部门单独租一栋相隔 10 公里的写字楼，沟通全靠寄快递（网络 RPC）；而**“模块化单体”**是在同一栋楼里用实体墙隔出独立办公室，只留明确的小门（Go 接口）通信——既享受零网络延迟和本地事务强一致，又随时可以把最忙的部门整间搬去独立大楼（演进到 V2）！

```mermaid
flowchart TD
    Client["客户端 / GoPulse 压测引擎"] --> MW["Gin 中间件洋葱链<br/>RequestID → Recovery → Prometheus RED → slog → CORS → JWT/RBAC"]

    subgraph Transport["transport/httpapi（HTTP 适配层）"]
        MW --> AuthH["AuthHandler"]
        MW --> ProdH["ProductHandler"]
        MW --> OrderH["OrderHandler"]
    end

    subgraph Service["service（业务用例层，依赖小接口）"]
        AuthH --> AuthS["AuthService<br/>注册/登录/双Token轮转/登出"]
        ProdH --> ProdS["ProductService<br/>Cache-Aside/游标分页/库存重置"]
        OrderH --> OrderS["OrderService<br/>同步事务秒杀/幂等/防IDOR"]
    end

    subgraph Core["domain（纯核心领域层）"]
        AuthS --> Domain["纯领域实体 & 哨兵错误<br/>零 Gin / 零 pgx / 零 Redis 依赖"]
        ProdS --> Domain
        OrderS --> Domain
    end

    subgraph Infra["基础设施适配层"]
        AuthS --> JWT["auth.Manager (HS256 + bcrypt)<br/>Redis Refresh 白名单 / Access 黑名单"]
        ProdS --> Cache["cache.ProductCache<br/>Cache-Aside + Null Cache + 随机 TTL"]
        OrderS --> Cache
        AuthS --> PGStore["repository/pg.Store<br/>pgxpool + InTx + sqlc.Queries"]
        ProdS --> PGStore
        OrderS --> PGStore
    end

    JWT --> Redis[("Redis 7 (:6379)")]
    Cache --> Redis
    PGStore --> PG[("PostgreSQL 16 (:5432)<br/>flashflow 数据库")]
    PGStore -. "实时采集 Stat()" .-> Prom["Prometheus /metrics (:8081)"]
```

### 3.2 目录职责与关键源码导航

| 文件路径 | 核心职责 | 你应该重点读懂的设计点 |
| :--- | :--- | :--- |
| [`cmd/server/main.go`](../v1-monolith/cmd/server/main.go) | Composition Root 与生命周期总控 | 手动 DI、启动前 Fail-Fast Ping、OS Signal 10s 优雅停机与资源逆序释放 |
| [`internal/config/config.go`](../v1-monolith/internal/config/config.go) | 12-Factor 环境变量强类型配置 | 生产环境强制拒绝默认开发 `JWT_SECRET` 与 `ALLOW_LAB_MODES=true` |
| [`migrations/000001_init_schema.up.sql`](../v1-monolith/migrations/000001_init_schema.up.sql) | Schema 唯一真相源 | `products` 与 `inventory` 分表（为 V2 `inventory-rpc` 预留）、金额用 `BIGINT` 分、游标联合索引 |
| [`internal/repository/pg/store.go`](../v1-monolith/internal/repository/pg/store.go) | 事务边界与 PG 错误码翻译 | `InTx` 自动兜底 `defer tx.Rollback`、识别 `23505` 唯一键冲突与超时/池满错误 |
| [`internal/auth/jwt.go`](../v1-monolith/internal/auth/jwt.go) | 生产级 JWT 双 Token 引擎 | `WithValidMethods(["HS256"])` 防 `alg:none`、Redis `GETDEL` 原子轮转、剩余寿命黑名单 |
| [`internal/cache/product_cache.go`](../v1-monolith/internal/cache/product_cache.go) | 商品详情 Redis 缓存 | 三态查询（Hit / NullHit / Miss）、随机 TTL 抖动防雪崩、写后主动删除失效 |
| [`internal/service/order_service.go`](../v1-monolith/internal/service/order_service.go) | V1 秒杀核心用例与三模式对照 | 幂等快速路径 + 并发 `23505` 兜底、`pessimistic`/`optimistic`/`unsafe` 三模式、IDOR 归属权校验 |
| [`internal/metrics/prometheus.go`](../v1-monolith/internal/metrics/prometheus.go) | Prometheus 指标与连接池监控 | 路由模板防高基数爆炸、自定义 `pgxPoolCollector` 实时暴露连接等待与池满次数 |

---

### 3.3 秒杀下单全链路时序剖析（含连接池瓶颈伏笔）

下面这张时序图完整展示了 `POST /api/v1/orders/seckill` 在 V1 默认模式（`pessimistic`）下的真实执行轨迹，请特别关注红色高亮的**串行排队瓶颈点**：

```mermaid
sequenceDiagram
    autonumber
    participant C as 客户端 / GoPulse (80 并发)
    participant Gin as Gin Router + AuthMW
    participant Svc as OrderService
    participant Pool as pgxpool (MaxConns=15)
    participant PG as PostgreSQL (inventory 行 id=1)
    participant RD as Redis 7

    C->>Gin: POST /api/v1/orders/seckill (Bearer JWT)
    Gin->>RD: 验签 HS256 + 查 Access 黑名单
    Gin->>Svc: 透传 claims.UserID + X-Idempotency-Key
    opt 客户端传了 X-Idempotency-Key
        Svc->>PG: 快速路径查 orders.idempotency_key（命中则直接返回旧单）
    end
    Svc->>Pool: BeginTx(txCtx) 申请数据库连接
    Note over Pool: 瓶颈点 1：仅 15 条物理连接！<br/>第 16~80 个协程被迫在 Go 内存队列里干等！
    Pool-->>Svc: 拿到连接 conn #1..#15
    Svc->>PG: SELECT ... FROM inventory WHERE product_id=1 FOR UPDATE
    Note over PG: 瓶颈点 2：热点单行排他行锁！<br/>15 条连接里只有 1 条拿到行锁，其余 14 条全部堵死占坑！
    PG-->>Svc: 仅 1 号事务获得行锁
    Svc->>PG: UPDATE inventory SET available_stock = available_stock - qty
    Svc->>PG: INSERT INTO orders (...) VALUES (...)
    Svc->>PG: COMMIT（释放行锁 + 归还连接给 pgxpool）
    Svc->>RD: DEL flashflow:v1:product:1（写后失效缓存）
    Svc-->>C: 201 Created（返回订单）
```

> **看透本质（为什么 V1 必撞墙？）**：  
> 表面上你的 Go 进程能轻松开启 10 万个 Goroutine，但一旦所有秒杀请求都要同步落库并争抢 `inventory` 表里的**同一行记录（`product_id = 1`）**，数据库的行锁会把所有并发强行压成**单线程串行执行**！  
> 更致命的是：正在等行锁的那 14 个事务依然牢牢占着 `pgxpool` 的宝贵连接不放手；只要单笔事务耗时稍长（哪怕 25ms），吞吐天花板立刻被锁死在 $1000 / 25 \approx 40\text{ QPS}$，其余排队的 HTTP 请求在 `DB_QUERY_TIMEOUT` 到期后成片爆发 **`503 DB_OVERLOADED`**！  
> 这就是为什么我们在 [`v1-loadtest-postmortem.md`](./v1-loadtest-postmortem.md) 里要用 `GoPulse` 亲手把它打爆，为 Stage 3 引入 Redis Lua + Redpanda 异步削峰奠定最真实的工程动机！

---

### 3.4 三种秒杀并发模式代码级对照

在 [`internal/service/order_service.go`](../v1-monolith/internal/service/order_service.go) 中，我们内置了三种模式（仅 `ALLOW_LAB_MODES=true` 时允许切换实验模式，生产环境强制锁定 `pessimistic`）：

| 模式 | 核心 SQL 机制 | 是否超卖 | 高并发热点表现 | 适用场景结论 |
| :--- | :--- | :---: | :--- | :--- |
| **`unsafe`**（反面教材） | `GetInventorySnapshot` 读快照 → Go 内存减法 → `SetInventoryStockUnsafe` 覆盖写 | **严重超卖！**（即使表上有 `CHECK (available_stock >= 0)` 也拦不住丢失更新！） | 表面吞吐快，实际账实严重不符，公司直接资损 | **严禁上生产**，仅用于直观复现并发竞态灾难 |
| **`pessimistic`**（V1 默认） | `GetInventoryForUpdate` 悲观行锁 → `DeductInventoryPessimistic` | **严格 0 超卖** | 强一致，但并发高时连接池瞬间打满、RT 飙升至秒级 | 中低并发强一致交易（如普通电商下单、后台调账） |
| **`optimistic`**（乐观锁对比） | `GetInventorySnapshot` 读 `version` → `WHERE version = $3` CAS 更新 | **严格 0 超卖** | 极热点单 SKU 下 80%+ 请求撞车返回 `409 CONCURRENCY_CONFLICT`，甚至卖不完库存 | **读多写少、冲突率低**的场景（如用户编辑个人资料、低频余额修改） |

---

## 4. 高发踩坑与反模式（红黑榜）

### 坑 1：以为给库存列加了 `CHECK (available_stock >= 0)` 就不会超卖
- **❌ 错误认知与写法**：在应用层先 `SELECT available_stock`，再算出 `newStock = old - qty`，最后 `UPDATE inventory SET available_stock = $2`。
- **血案真相**：假设库存是 50，并发 100 个请求同时读到 50，全部算成 `49` 并覆盖写入数据库。此时数据库里的 `available_stock` 是 `49`（**完全满足 `>= 0` 约束！**），但 `orders` 表已经插进去了 100 笔订单！
- **✅ 正确写法**：要么配合事务行锁 `FOR UPDATE` + 原子相对扣减 `SET available_stock = available_stock - $2 WHERE available_stock >= $2`（如 [`queries/orders.sql`](../v1-monolith/queries/orders.sql) 中的 `DeductInventoryPessimistic`），要么在高并发秒杀前移至 Redis Lua 原子脚本（V2 方案）。

### 坑 2：用 `c.Request.URL.Path` 当作 Prometheus 指标的 `path` 标签
- **❌ 错误写法**：
  ```go
  m.HTTPRequests.WithLabelValues(c.Request.Method, c.Request.URL.Path, status).Inc()
  // 当有 100 万个不同商品被访问：/api/v1/products/1, /products/2 ... /products/1000000
  // Prometheus 会创建 100 万条独立时间序列，直接把监控内存打爆（高基数灾难 High Cardinality）！
  ```
- **✅ 正确写法**（见 [`internal/transport/httpapi/middleware.go`](../v1-monolith/internal/transport/httpapi/middleware.go)）：
  始终传 Gin 路由模板 **`c.FullPath()`**（例如 `/api/v1/products/:id`），未匹配路由统一收敛为 `"unmatched"`，彻底锁死标签基数。

### 坑 3：校验了登录（JWT），却忘了校验“数据归属权”（IDOR 水平越权）
- **❌ 错误写法**：`GET /api/v1/orders/:id` 只挂了 `AuthMiddleware`，Handler 拿到 `:id` 直接查库返回。用户 B 只要把 URL 里的 `/orders/101` 改成 `/orders/100`，就能偷看用户 A 的订单！
- **✅ 正确写法**（见 [`internal/service/order_service.go`](../v1-monolith/internal/service/order_service.go) `GetOrderByID`）：
  在 Service 层强制核对 `if requesterRole != domain.RoleAdmin && row.UserID != requesterID { return domain.ErrForbidden }`，并用单元测试锁定该安全不变量。

### 坑 4：在 `Refresh` 接口用“先 `GET` 再 `DEL`”两步操作轮转 Refresh Token
- **❌ 错误写法**：先 `redis.Get(jti)` 查存在，业务校验完再 `redis.Del(jti)`。黑客或弱网并发同时发两个 `POST /auth/refresh` 请求，两个请求都通过了 `GET`，换出两套全新的长命双 Token！
- **✅ 正确写法**（见 [`internal/auth/store.go`](../v1-monolith/internal/auth/store.go)）：
  使用 Redis 6.2+ 原生原子命令 **`GETDEL`**，一步完成“读取并删除”，确保任意一条 Refresh Token 最多只可能被消费成功一次。

---

## 5. 架构权衡与 AI 代码审查哨兵（让 AI 写 Go 单体必查 5 行）

当你未来使用 AI 辅助生成 Gin + PostgreSQL + Redis 后端服务时，请按以下 **5 条红线**逐行审计：

1. **查事务里有没有泄露连接或夹带慢 I/O**：AI 经常手写 `tx, _ := pool.Begin(ctx)` 却在某个提前 `return` 分支忘了 `defer tx.Rollback(context.Background())`；或者把发邮件、调第三方支付 HTTP 请求直接塞进数据库事务里，瞬间拖死连接池！
2. **查 JWT 验签有没有锁死算法白名单**：AI 经常只写 `jwt.ParseWithClaims(raw, &Claims{}, keyFunc)` 而不加 `jwt.WithValidMethods([]string{"HS256"})` 和 `jwt.WithExpirationRequired()`，留下 `alg:none` 或永不过期 Token 漏洞。
3. **查注册接口有没有把客户端 JSON 里的 `role` 字段直接写进数据库**：AI 图省事经常直接把请求体绑定成用户表结构体入库，黑客注册时多传一个 `"role":"admin"` 就能直接拿到管理员权限（Mass Assignment 批量赋值漏洞）！
4. **查缓存异常时是否把主业务一起拖挂**：Redis 只是缓存加速层（除强依赖状态外），商品查询里 `cache.Get` 报错必须像 [`product_service.go`](../v1-monolith/internal/service/product_service.go) 那样记录 `Warn` 并优雅降级回源查库，绝不能直接返回 500。
5. **查 `http.Server` 有没有配置超时与优雅停机**：AI 习惯直接调用 `router.Run(":8081")`，这既没有 `ReadHeaderTimeout`（易受 Slowloris 慢连接攻击），也没有 `SIGINT/SIGTERM` 优雅排空（发版滚动重启时直接掐断正在写入订单的事务！）。

---

## 6. 动手实验与思考题（Check Your Understanding）

### 实操任务
请打开 [`../v1-monolith/README.md`](../v1-monolith/README.md) 与 [`./v1-loadtest-postmortem.md`](./v1-loadtest-postmortem.md)，在本地完成：
1. 运行 `go vet ./...` 与 `go test -v -race ./...`；
2. 启动 Docker `core` Profile，运行真实并发集成测试 `FLASHFLOW_INTEGRATION=1`；
3. 启动 `FlashFlow V1`（`:8081`），执行 `scripts/loadtest-v1.ps1` 亲眼观察 4 组 `GoPulse` 压测数据差异与 `/metrics` 指标变化。

### 深度思考题
1. **事务边界题**：在 [`order_service.go`](../v1-monolith/internal/service/order_service.go) 中，`productCache.Delete(ctx, in.ProductID)` 被刻意放在 `store.InTx(...)` **提交成功之后**，而不是放在事务回调函数内部。为什么？如果放进事务内部，会引发哪两个问题？
2. **幂等并发题**：假设客户端因为弱网抖动，在 **同一毫秒内同时发出 2 个携带完全相同 `X-Idempotency-Key` 的下单请求**，它们都同时通过了第 1 步的快速路径查询（因为此时订单还没落库）。请问 `FlashFlow V1` 是如何做到**绝不多扣 1 件库存、且两个请求都能拿到同一笔订单**的？
3. **故障域隔离题**：在当前 V1 模块化单体中，商品详情查询（偶尔回源 DB）、用户登录和秒杀下单全部共享同一个 `pgxpool.Pool`（默认 `MaxConns=15`）。当秒杀活动把 15 条连接全部占满时，一个完全不想买秒杀商品的普通用户只是想登录或查看历史订单，会发生什么？在还没拆微服务之前，单体内部有没有一种临时的“舱壁隔离（Bulkhead）”缓解手段？

<details>
<summary>点击展开：架构师参考分析思路（建议先独立思考 3 分钟再看）</summary>

1. **为什么删缓存必须在事务 `Commit` 之后？**
   - **问题一（放大持锁时间）**：Redis 网络 I/O 如果放进数据库事务里，一旦 Redis 出现 200ms 抖动，PostgreSQL 的行锁就会多持 200ms，直接放大连接池雪崩风险。
   - **问题二（脏回滚与旧数据回填）**：如果删缓存后事务因为唯一键冲突或其他原因 `Rollback` 了，缓存白白被击穿；而且在事务未提交前删掉缓存，另一并发读请求立刻回源查到的依然是**未提交前的旧库存**，并把旧数据重新写回 Redis，造成更持久的缓存不一致！
2. **同一毫秒并发相同幂等键的双重保险机制**：
   - 请求 A 与请求 B 同时开启事务。在 `pessimistic` 模式下，请求 A 先拿到库存行锁、扣库存、插入 `orders` 并 `COMMIT`；请求 B 随后拿到行锁、扣库存、尝试 `INSERT INTO orders` 时，立刻撞上 `orders.idempotency_key` 的数据库 `UNIQUE` 约束，PostgreSQL 抛出 **`SQLSTATE 23505`**！
   - 此时 `InTx` 的 `defer tx.Rollback()` **自动回滚请求 B 的库存扣减**（库存丝毫未多扣！），外层 `PlaceSeckillOrder` 捕获 `pg.IsUniqueViolation(err)` 后安全回查请求 A 已经提交的订单，返回 `IdempotentHit: true` + 同一笔订单！
3. **共享连接池的“连坐效应”与单体舱壁隔离**：
   - **现象**：15 条连接全被秒杀长队堵死，普通用户登录和查订单也在 `pool.Acquire()` 排队超时，整个站点一起“假死”。
   - **单体临时缓解（舱壁模式 Bulkhead）**：在拆微服务前，可以为“普通读/登录业务”与“秒杀写入业务”在进程内分别初始化两个独立的 `pgxpool.Pool`（例如普通池 10 条连接、秒杀专用池 8 条连接），并给秒杀入口套上并发信号量限流，保证秒杀打爆时绝不连累全站登录与浏览。但要从根本上突破单行写锁吞吐天花板，仍需在 Stage 3 演进到 **V2（Redis Lua + Redpanda + 独立服务）**！

</details>
