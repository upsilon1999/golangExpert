# 7 大高仿真线上故障排查实验室（可运行验证套件）

> **配套理论与排障手册**：
> - [01 — 7 大高仿真线上故障排查实验室（主手册）](../../01-troubleshooting-labs.md)
> - [01a — 百万级大表慢接口系统诊断深度解剖](../../01a-million-row-slow-api-deep-dive.md)
> - [00 — 全阶段架构术语速查表 & AI 红线约束手册](../../00-glossary-and-ai-guardrails.md)

本套件采用**纯 Go 1.23+ 标准库（零外部依赖）**实现全部 7 大线上经典故障的“**错误版本复现 → 量化取证 → 生产级修复验证**”闭环，无论是否启动 Docker 都能在 3 秒内跑通；同时配套 `scripts/` 下的真实 PostgreSQL 16 脚本，用于在 `gx-postgres` 中亲手验证 1,000,000 行大表与 `SQLSTATE 40P01` 真实死锁。

---

## 目录结构

```text
troubleshooting-suite/
├── cmd/troubleshoot/main.go             # 命令行入口（支持 --lab=1..7|all 与 --pprof-hold=30s）
├── internal/
│   ├── lab01goroutine/                  # Lab 1：无缓冲 channel 超时引发 Goroutine 泄漏
│   ├── lab02connpool/                   # Lab 2：HTTP resp.Body 未排空 + DB Pool 忘 rows.Close() 枯竭
│   ├── lab03slowapi/                    # Lab 3：大表 SeqScan + 深 OFFSET + COUNT(*) + N+1 + pg_stat_statements
│   ├── lab04deadlock/                   # Lab 4：交叉行锁死锁（SQLSTATE 40P01）vs 固定主键锁序
│   ├── lab05avalanche/                  # Lab 5：整点 TTL 缓存雪崩 + 200 并发击穿 vs SafeSingleflight
│   ├── lab06mqlag/                      # Lab 6：MQ 毒丸队头阻塞（Lag 堆积）+ 无幂等双倍扣款 vs DLQ + 去重表
│   └── lab07sseleak/                    # Lab 7：SSE 断连上游继续烧 Token + 丢账 vs r.Context 止损 + WithoutCancel 记账
├── scripts/
│   ├── lab03_million_rows.sql           # 真实 gx-postgres 100 万行大表 EXPLAIN (ANALYZE, BUFFERS) + pg_stat_statements 脚本
│   └── lab04_deadlock.sql               # 真实 gx-postgres 双会话 SQLSTATE 40P01 死锁复现与 pg_stat_activity 抓凶脚本
├── go.mod
└── README.md
```

---

## 快速开始（Windows PowerShell）

### 1. 运行全套静态检查与 `-race` 竞态验证

```powershell
Set-Location E:\workspace\golangExpert\docs\99-labs-and-reviews\labs\troubleshooting-suite
go vet ./...
go test -race -count=1 -v ./...
```

### 2. 一键运行 7 大故障复现与修复量化报告

```powershell
# 运行全部 7 个实验
go run ./cmd/troubleshoot --lab=all

# 或单独运行某一个实验（例如 Lab 3 百万级大表慢接口诊断）
go run ./cmd/troubleshoot --lab=3
```

### 3. 实战模式：亲手用 `pprof` 抓 60 个泄漏 Goroutine

```powershell
# 窗口 A：故意制造 60 个泄漏协程并在 127.0.0.1:6060 暴露独立隔离 pprof（持续 30 秒）
go run ./cmd/troubleshoot --pprof-hold=30s

# 窗口 B：采集实时协程堆栈，亲眼定位卡死在 lab01goroutine.FetchBuggy 的调用栈
curl.exe "http://127.0.0.1:6060/debug/pprof/goroutine?debug=1"
```

### 4. 联动真实 Docker PostgreSQL 16（100 万行大表 & 真实 40P01 死锁）

```powershell
# 确认 gx-postgres 已启动
Set-Location E:\workspace\golangExpert\infra
docker compose --profile core up -d

# 一键灌入 1,000,000 行订单并对比优化前后的 EXPLAIN (ANALYZE, BUFFERS) 与 pg_stat_statements
Set-Location E:\workspace\golangExpert\docs\99-labs-and-reviews\labs\troubleshooting-suite
Get-Content .\scripts\lab03_million_rows.sql -Raw | docker exec -i gx-postgres psql -U postgres -d flashflow
```
