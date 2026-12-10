# Mini-Lab 1 — GORM 生产 6 大坑现形记、`pgx` 性能基准与 Redis 异步作业队列实战

> **所属章节**：
> - [01 — GORM 生产级架构实践与 `GORM` vs `pgx+sqlc` 深度决策 ADR](../../01-gorm-in-production-and-orm-vs-sqlc.md)
> - [02 — 轻量级异步作业队列（`asynq` / Redis Streams）与 Kafka/Redpanda 架构选型](../../02-task-queue-vs-event-stream.md)  
> **预计实操时间**：45 ~ 60 分钟  
> **运行环境**：Go 1.23+、Docker Desktop（仅需 `infra/` 的 `--profile core`：PostgreSQL 16 + Redis 7）、Windows PowerShell

---

## 1. 目录结构一览

```text
lab01-gorm-and-task-queue/
├── internal/
│   ├── domain/
│   │   ├── tenant.go             # 纯领域实体（零 gorm/json Tag！）与领域哨兵错误
│   │   └── rag_job.go            # RAG 文档异步切片任务载荷、校验与 UTF-8 安全切片算法
│   ├── gormrepo/
│   │   ├── models.go             # 严格隔离的未导出 GORM PO 模型与双向显式映射
│   │   ├── sql_counter.go        # 自定义 GORM Logger：实时统计 SQL 条数，铁证抓 N+1
│   │   ├── repo.go               # 生产级 GORM 仓储 + 4 个高发生产血坑对比复现方法
│   │   ├── pgx_compare.go        # 同表同查询原生 pgx/v5 写法（等价 sqlc 风格）
│   │   └── repo_test.go          # 离线单元测试 + PostgreSQL 全量集成测试 + GORM vs pgx Benchmark
│   └── taskqueue/
│       ├── asynq_worker.go       # asynq 三级权重队列、防重、瞬时重试与毒丸 SkipRetry 处理器
│       ├── streams_queue.go      # 原生 go-redis Redis Streams（XADD/XREADGROUP/PEL/XAUTOCLAIM/XACK）
│       └── queue_test.go         # 离线单元测试 + Redis Streams / asynq 集成测试
└── cmd/
    ├── gorm-pitfalls/main.go     # 一键复现 GORM 生产血坑 + 同表 GORM vs pgx 耗时对比
    ├── asynq-demo/main.go        # 一键演示 asynq 优先级队列、防重、退避重试与死信归档
    └── streams-demo/main.go      # 一键演示 Redis Streams Worker 崩溃后 PEL 孤儿任务被 XAUTOCLAIM 抢救
```

---

## 2. 第一步：不启动 Docker，先运行离线单元测试与 `-race` 检查（Windows PowerShell）

即使本机尚未启动 PostgreSQL 和 Redis，也可以先秒级跑通纯逻辑与映射隔离测试：

```powershell
Set-Location E:\workspace\golangExpert\docs\04-ai-era-architecture\labs\lab01-gorm-and-task-queue

# 1. 静态语法与并发隐患检查
go vet ./...

# 2. 运行全部零外部依赖单元测试（带 -race 数据竞态检测）
go test -v -race -run TestUnit ./...
```

---

## 3. 第二步：启动本机 `infra/` 核心底座（PostgreSQL 16 + Redis 7）

```powershell
Set-Location E:\workspace\golangExpert\infra
docker compose --profile core up -d
docker compose --profile core ps
```

确认 `gx-postgres`（`:5432`，已预建 `aethergate` 库）和 `gx-redis`（`:6379`）均为 `(healthy)`。

---

## 4. 第三步：运行全量集成测试、性能基准与三大实景 Demo

回到实验目录：

```powershell
Set-Location E:\workspace\golangExpert\docs\04-ai-era-architecture\labs\lab01-gorm-and-task-queue
```

### 4.1 运行全部单元测试 + 真实 PG/Redis 集成测试（强制连接 Docker）

```powershell
$env:REQUIRE_DOCKER="1"
go test -v -race -count=1 ./...
Remove-Item Env:REQUIRE_DOCKER
```

### 4.2 实测同表点查 Benchmark：`GORM` vs 原生 `pgx/v5`（含堆内存分配 `B/op` 与 `allocs/op`）

```powershell
go test -bench=BenchmarkCompare -benchmem -count=3 ./internal/gormrepo
```

### 4.3 实验 1A：亲眼见证 GORM 6 大血坑与修复效果

```powershell
go run ./cmd/gorm-pitfalls
```

**观察重点**：
1. `Updates(struct{QuotaLimit: 0, IsActive: false})` 执行后 `err == nil`，但库里的值纹丝不动；换成 `Updates(map[string]any{...})` 后零值成功落库。
2. 循环查 20 个租户的 API Keys 发出 **21 条 SQL（N+1）**，改用 `Preload` 后骤降为 **2 条 SQL**。
3. `Transaction(func(tx *gorm.DB))` 中误用外层 `r.db` 导致回滚后依然留下脏租户。
4. `Find(&m)` 查不到记录返回 `err == nil` 与零值空壳，而 `Take(&m)` 明确返回领域错误 `domain.ErrTenantNotFound`。
5. 软删除租户后，依托 PostgreSQL 部分唯一索引（`WHERE deleted_at IS NULL`），同邮箱可正常重新注册，无 `23505` 冲突。

### 4.4 实验 1B：体验 `asynq` 作业队列（优先级、防重、退避重试、毒丸归档）

```powershell
go run ./cmd/asynq-demo
```

**观察重点**：
- 重复入队 `doc-vip-001` 触发 `asynq.ErrDuplicateTask`；
- `doc-flaky-002` 前 2 次模拟上游 429 失败自动重排，第 3 次成功并输出切片数；
- `doc-poison-003` 触发 `asynq.SkipRetry`，跳过 5 次重试直接进入 `low` 队列的 `Archived` 死信归档！

### 4.5 实验 1C：看透 Redis Streams 底层防丢机制（PEL + `XAUTOCLAIM`）

```powershell
go run ./cmd/streams-demo
```

**观察重点**：
- `worker-1` 拉取消息后不调用 `XACK` 模拟进程 OOM 崩溃；
- `XPENDING` 显示 PEL 中仍有 1 条未确认消息；
- `worker-2` 通过 `XAUTOCLAIM` 成功接管孤儿消息、完成切片并 `XACK`，最终 `XPENDING` 归零！
