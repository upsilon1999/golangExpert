# ADR-002：为什么在 `FlashFlow` 中选择 `pgx/v5 + sqlc`，而不是直接上 ORM（GORM）？

- **状态**：已采纳（Accepted）
- **所属项目**：`02-flashflow`
- **关联阶段**：`Stage 2`（与项目三 `03-aethergate` 采用 GORM 形成双方案对照）

---

## 1. 背景与约束（Context）

在 `FlashFlow`（高并发秒杀与订单系统）中，数据访问层的核心诉求不是“写几十张复杂关联后台管理表”，而是：
1. **高并发锁语义必须 100% 精准透明**：我们需要精确控制 `SELECT ... FOR UPDATE`（悲观行锁）、`WHERE version = $3 AND available_stock >= $2`（乐观锁 CAS）、游标分页 `WHERE user_id = $1 AND ($2 = 0 OR id < $2) ORDER BY id DESC LIMIT $3` 以及并发幂等键冲突处理。
2. **零隐藏 SQL 与极低运行期开销**：秒杀链路在压测下每秒执行数千次查询，必须杜绝 ORM 隐式生成的低效 SQL（如 `SELECT *`、N+1 查询、意外的零值字段被忽略更新）与反射开销。
3. **面向前端/Python 转型学员的教学目标**：很多从 TypeScript（Prisma/TypeORM）或 Python（SQLAlchemy/Django ORM）转来的开发者，习惯了把数据库当黑盒，既不看生成了什么 SQL，也不懂 `EXPLAIN (ANALYZE, BUFFERS)` 与事务锁边界。**在项目二刻意选择 SQL-First 的 `pgx/v5 + sqlc`，能倒逼学员直面真实 SQL 与索引；随后在项目三 `AetherGate` 再切到 `GORM` 做多表复杂业务，形成完整的架构师选型判断力！**

---

## 2. 备选方案对比（Options Considered）

| 维度 | 方案 A：`pgx/v5 + sqlc`（SQL-First 代码生成，推荐） | 方案 B：`GORM`（Go 最主流全功能 ORM） | 方案 C：手写裸 `database/sql` / `pgx` Scan |
| :--- | :--- | :--- | :--- |
| **核心思路** | 开发者在 `queries/*.sql` 写标准 PostgreSQL SQL，`sqlc` 在编译前读取 `migrations/` 校验表结构与字段类型，自动生成零反射强类型 Go 代码与 `Querier` 接口 | 用 Go 结构体 Tag 映射表结构，通过链式方法 `db.Where(...).First(&obj)` 在运行时通过反射拼接 SQL 并映射结果 | 在 Go 代码里手写 SQL 字符串 + 手动 `rows.Scan(&a, &b, ...)` |
| **类型与 SQL 安全** | **编译期双保险**：SQL 写错列名、类型不匹配、参数少传，在 `sqlc generate` + `go build` 阶段直接报错，**绝不留到线上才崩** | 运行期才能暴露列名拼错、零值覆盖（`Updates(Struct)` 忽略 `0/false/""`）等暗坑 | 运行期才能发现 SQL 拼写错或 `Scan` 字段顺序错位，极其容易翻车 |
| **锁与复杂查询可控性** | **极高**：`FOR UPDATE`、游标分页、`RETURNING`、`COALESCE` 一目了然，写什么执行什么 | 中：常规 CRUD 极快，但遇到精细锁控制、复杂聚合/CTE 或特定索引提示时常需退回 `db.Raw()` | 极高，但样板代码极度繁琐（每写 1 条 SQL 要手敲 30 行 `Scan` + `rows.Err()`） |
| **运行时性能** | **天花板级**：原生 `pgx/v5` 二进制协议 + 零反射 Scan + 内置连接池 `pgxpool` | 中高（底层也可配 `pgx` 驱动，但结构体反射与链式构造有额外堆分配） | 天花板级，但开发效率过低 |
| **动态条件筛选体验** | **偏弱**：遇到“10 个可选后台筛选条件”动态拼 `WHERE` 时不如 ORM 或 Query Builder 顺手 | **极强**：链式按条件 `if cond { tx = tx.Where(...) }` 极其优雅 | 需手动拼参数 `$1/$2` 计数器，容易出错 |
| **领域模型污染风险** | **零污染**：`internal/db/sqlc` 严格隔离在持久层，领域层 `internal/domain` 保持纯净 | 较高：初学者极易把带 `gorm:"primaryKey"` Tag 的表结构直接暴露到 Service 和 API JSON 中 | 低 |

---

## 3. 最终决策（Decision）

我们决定在 `FlashFlow`（V1 与 V2）全线采用 **`pgx/v5 + sqlc`**，具体工程落地约定如下：

1. **单一表结构真相源**：在 `sqlc.yaml` 中将 `schema: "migrations"` 直接指向 `migrations/000001_init_schema.up.sql`，杜绝“建表 SQL 改了但 Go 模型忘改”的漂移 Bug。
2. **原生 `pgx/v5` 驱动与 `pgxpool` 显式调优**：禁用已进入维护模式的老旧 `lib/pq`，使用 `pgxpool.Pool` 显式配置 `MaxConns`、`MinConns`、`MaxConnLifetime`，并通过自定义 `prometheus.Collector` 把 `pool.Stat()` 实时暴露到 `/metrics`。
3. **开启 `emit_interface: true` 保障可测试性**：`sqlc` 生成的 `sqlc.Querier` 接口 + `pg.Store.InTx(ctx, func(q sqlc.Querier) error)` 让我们在 `order_service_test.go` 中只需极简内存 `fakeStore` 即可在几毫秒内测完所有幂等、库存不足、乐观锁冲突与防越权分支，同时在 `integration_test.go` 对接真实 PostgreSQL 验证并发锁行为。
4. **事务生命周期收口**：所有事务必须通过 `pg.Store.InTx` 开启和收口，内置 `defer tx.Rollback(context.Background())`，彻底杜绝 AI 或新手漏写回滚导致连接池泄漏的线上事故。

---

## 4. 后果与演进触发条件（Consequences & Revisit Triggers）

- **正向收益**：
  - `FlashFlow` 的每一条关键 SQL（`GetInventoryForUpdate`、`DeductInventoryOptimistic`、`ListUserOrdersCursor`）都清晰可见、可一键复制进 `psql` 执行 `EXPLAIN (ANALYZE, BUFFERS)` 验证执行计划。
  - 编译期强类型保障让整个 V1 代码在重构成 V2 时具备极高重构信心。
  - 配合 `pgxpool.Stat()`，压测时能精准量化连接获取等待时间与池满次数。
- **接受的代价与缓解措施**：
  - **代价 1（DTO/领域对象映射代码稍多）**：需要将 `sqlc.Order` 映射为 `domain.Order`。**缓解**：写极简纯函数 `mapSQLCOrder()`（10 行代码，零反射、零性能损耗），换取清晰的架构边界。
  - **代价 2（复杂多条件动态查询不够灵活）**：在 `FlashFlow` 中用 PostgreSQL 参数短路惯用法 `($1::bigint = 0 OR id < $1)` 即可优雅解决固定筛选；若遇到 10+ 可选条件的动态报表查询，`sqlc` 会显得啰嗦。
- **何时推翻或混合使用本决策（架构演进红线）**：
  1. **后台运营/SaaS 管理端出现大量动态多条件组合筛选**：可局部引入 Query Builder（如 `Masterminds/squirrel`）生成动态 SQL 后交给 `pgxpool` 执行，保留原生高性能与可控性。
  2. **业务表数量膨胀到 30+ 张、存在大量常规 CRUD 与多租户审计字段**：可评估切换至 **GORM（底层仍坚持用 `pgx` 驱动）** 以换取更高业务迭代速度——这也正是我们在 **Stage 4 与项目三 `AetherGate`** 中刻意切换 `GORM`（并在 `pgvector` 混合检索等核心热点退回原生 SQL）进行实战对比的原因！
