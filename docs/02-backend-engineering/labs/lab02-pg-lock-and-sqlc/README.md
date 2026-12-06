# Mini-Lab 2：PostgreSQL + `pgx/v5 + sqlc` 并发超卖、MVCC 与死锁实战

> **类型**：Mini-Lab（数据访问层工程化 + 并发锁与死锁复现修复）  
> **前置阅读**：
> - [03a — PostgreSQL 零基础工程化：`pgxpool`、`golang-migrate` 与 `pgx/v5 + sqlc`](../../03a-postgresql-basics-and-pgx-sqlc.md)
> - [03b — PostgreSQL 事务 ACID、MVCC 多版本快照、行锁与死锁实战](../../03b-postgresql-transactions-mvcc-and-locks.md)  
> **核心训练能力**：掌握 `pgxpool` 连接池配置、`sqlc` 编译期强类型 SQL 代码生成、Clean Architecture 下的 `TxRunner` 事务边界抽象，并亲手在真实 PostgreSQL 16 中复现 **MVCC 快照差异、并发超卖（更新丢失）、`40P01` 死锁** 并用 3 种锁策略彻底修复。

---

## 1. 目录结构一览

```text
lab02-pg-lock-and-sqlc/
├── sqlc.yaml                          # sqlc v2 配置（pgx/v5 + emit_interface + timestamptz 覆盖）
├── migrations/                        # golang-migrate 标准格式迁移脚本（+ go:embed 一键辅助）
│   ├── 000001_init_accounts.up.sql    # accounts + ledger_entries 表结构
│   ├── 000001_init_accounts.down.sql  # 回滚建表
│   └── embed.go
├── queries/
│   └── accounts.sql                   # 手写原生 SQL + sqlc 注解（CRUD / FOR UPDATE / 乐观锁 / 原子扣款）
├── internal/
│   ├── db/
│   │   ├── pool.go                    # 生产级 pgxpool 初始化 + Fail-Fast Ping + TxRunner 事务封装
│   │   ├── migrate.go                 # 嵌入式迁移辅助函数
│   │   └── sqlc/                      # sqlc generate 产出的编译期强类型 Go 代码与 Querier 接口
│   └── wallet/
│       ├── errors.go                  # 领域哨兵错误 + PG SQLSTATE (40P01/40001/23505/23514) 翻译器
│       ├── service.go                 # Naive / 悲观锁 / 乐观锁 / 原子扣款 / 死锁复现与修复 / MVCC 探测
│       └── service_test.go            # 零 DB 纯单元测试 + 本地 Docker PG 全量并发集成测试
└── cmd/labdemo/main.go                # 一键命令行可视化对比实验程序
```

---

## 2. 第一步：不启动数据库，先跑零依赖纯单元测试（Windows PowerShell）

验证 `sqlc.Querier` 接口解耦后的毫秒级测试与竞态检测：

```powershell
Set-Location E:\workspace\golangExpert\docs\02-backend-engineering\labs\lab02-pg-lock-and-sqlc

# 1. 静态代码检查
go vet ./...

# 2. 仅运行纯单元测试（即使没开 Docker 也会全绿通过）
go test -v -race -run TestUnit ./...
```

---

## 3. 第二步：启动本地 Docker PostgreSQL 16，一键运行全部并发对比实验

先确保 `infra/` 的 `core` 底座已启动（监听 `localhost:5432`，默认库 `postgres`，账号密码 `postgres/postgres`）：

```powershell
Set-Location E:\workspace\golangExpert\infra
docker compose --profile core up -d
```

然后回到实验目录运行全量实验演示（也可以单独传 `-mode=mvcc|naive|pessimistic|optimistic|atomic|deadlock`）：

```powershell
Set-Location E:\workspace\golangExpert\docs\02-backend-engineering\labs\lab02-pg-lock-and-sqlc

# 一键依次运行：MVCC 快照对比 -> Naive 超卖复现 -> 悲观锁 -> 乐观锁 -> 原子扣款 -> 死锁复现与修复
go run ./cmd/labdemo -mode=all

# 同时运行全部单元测试 + 真实 PostgreSQL 集成测试（带 -race 竞态检测；-count=1 避免命中未开 Docker 时的测试缓存）
go test -v -race -count=1 ./...
```

### 你将亲眼看到的震撼对比现象
1. **`mvcc` 模式**：`UPDATE` 后该行的物理位置 `ctid` 从 `(0,1)` 变成 `(0,2)`、`xmin` 事务号递增；同时 `READ COMMITTED` 二次读看到了新余额，而 `REPEATABLE READ` 二次读牢牢停在事务开始时的旧快照。
2. **`naive` 模式**：初始余额 `¥100.00`，30 个并发协程各扣 `¥10.00`——尽管包在 `BEGIN...COMMIT` 事务里且表上有 `CHECK (balance_cents >= 0)`，依然会成功扣出远超 10 笔（常见 15~30 笔），**严重超卖且账面余额与流水总额彻底对不上！**
3. **`pessimistic` / `optimistic` / `atomic` 模式**：全部稳定实现 **精确 10 次成功、20 次余额不足拒绝、最终余额 `0`、流水 `10` 笔账实 100% 一致**；并且你可以直观对比三种方案的耗时与乐观锁高冲突下的重试放大次数。
4. **`deadlock` 模式**：阶段 A 在约 1 秒后稳定触发 PostgreSQL 主动报错 `SQLSTATE 40P01 (deadlock detected)`；阶段 B 使用固定主键升序加锁后，40 次并发双向转账 **0 死锁且总额 100% 守恒**。

---

## 4. 可选进阶：亲手体验 `sqlc generate` 与 `golang-migrate` CLI

本目录已经预生成了 `internal/db/sqlc/*.go`，所以你无需先装工具就能跑完上述实验。当你希望亲手修改 `queries/accounts.sql` 并体验编译期 SQL 报错与自动代码生成时，可在 PowerShell 中任选以下方式：

### 方式 A：通过 Go 安装本地 CLI（推荐）
```powershell
# 安装 sqlc CLI
go install github.com/sqlc-dev/sqlc/cmd/sqlc@latest

# 安装带 postgres 驱动的 golang-migrate CLI
go install -tags "postgres" github.com/golang-migrate/migrate/v4/cmd/migrate@latest

# 在本实验目录重新生成 Go 代码（试着把 queries/accounts.sql 里的某列名故意写错，感受编译期秒抓！）
Set-Location E:\workspace\golangExpert\docs\02-backend-engineering\labs\lab02-pg-lock-and-sqlc
sqlc generate
```

### 方式 B：用 Docker 容器零安装运行 `sqlc`（适合不想污染本机 PATH）
```powershell
Set-Location E:\workspace\golangExpert\docs\02-backend-engineering\labs\lab02-pg-lock-and-sqlc
docker run --rm -v "${PWD}:/src" -w /src sqlc/sqlc:1.27.0 generate
```

### 用 `psql` 进入容器直观查表（可选）
```powershell
docker exec -it gx-postgres psql -U postgres -d postgres -c "SELECT id, owner, balance_cents, version, xmin, ctid FROM accounts;"
```
