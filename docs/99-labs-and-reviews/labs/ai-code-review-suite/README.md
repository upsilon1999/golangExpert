# AI 生成 Go 代码 12 题可运行审计与对比验证套件（`ai-code-review-suite`）

> **配套教材**：
> - 上篇（Case 01 ~ Case 06）：[02 — 12 道高仿真 AI 生成 Go 代码审计题（上）](../../02-ai-generated-go-code-reviews.md)
> - 下篇（Case 07 ~ Case 12）：[02b — 12 道高仿真 AI 生成 Go 代码审计题（下）](../../02b-ai-code-reviews-security-distributed-ai.md)
> - 速查红线手册：[00 — 全阶段架构术语与 18 条 AI 红线约束手册](../../00-glossary-and-ai-guardrails.md)

本套件采用 **纯 Go 1.23+ 标准库（零外部依赖、无需先开 Docker）**，把 12 道真实线上高发“看似干净实则必炸”的 AI 生成 Go 代码与生产级修复版全部封装为可直接运行的包与单测。

---

## 1. Windows PowerShell 一键验收命令

```powershell
# 进入套件目录
Set-Location E:\workspace\golangExpert\docs\99-labs-and-reviews\labs\ai-code-review-suite

# 1) 静态缺陷扫描（0 警告）
go vet ./...

# 2) 全量 12 题并发竞态与逻辑断言验收（0 竞态、100% PASS）
go test -race -count=1 -v ./...

# 3) 一键运行全部 12 题的 “AI Buggy 翻车现场 vs 生产 Fixed 修复” 对比看板
go run ./cmd/audit --case=all

# 4) 只跑某一道题（例如 Case 10 LLM Gateway SSE 代理）
go run ./cmd/audit --case=10
```

### 彩蛋实战：亲眼触发 Go `-race` 抓获 Case 03 的隐蔽 Data Race！

为了保证默认 `go test -race ./...` 在 CI 中 100% 通过，我们把会主动触发 `WARNING: DATA RACE` 的 AI 缺陷代码放进了 `//go:build showrace` 条件编译单测中。运行下方命令，**亲眼看竞态检测器当场报错抓现行**：

```powershell
Set-Location E:\workspace\golangExpert\docs\99-labs-and-reviews\labs\ai-code-review-suite
go test -race -tags=showrace -v ./internal/case03race/...
```

> 预期现象：你会立刻看到清晰的 `WARNING: DATA RACE` 精准指向 `BuggyStatsCache.Get` 里在 `RLock()` 内部写入 `c.hits++` 和 `c.lastKey = key` 的代码行（若业务代码里顺手并发写了原生 `map`，更会直接触发不可恢复的 `fatal error: concurrent map writes`）！

---

## 2. 12 题套件目录索引

| 题号 | 包路径 | 覆盖领域与核心缺陷 | 对应教材章节 |
| :--- | :--- | :--- | :--- |
| **Case 01** | `internal/case01memory` | Slice 共享底层数组污染 + 带类型 `nil` 接口陷阱 | [02 上篇 — Case 01](../../02-ai-generated-go-code-reviews.md#case-01内存与接口slice-底层数组污染--带类型-nil-接口陷阱) |
| **Case 02** | `internal/case02leak` | 无缓冲 Channel 超时 Goroutine 泄漏 + 循环 `time.After` 定时泄漏 | [02 上篇 — Case 02](../../02-ai-generated-go-code-reviews.md#case-02资源泄漏无缓冲-channel-超时协程泄漏--循环-timeafter-陷阱) |
| **Case 03** | `internal/case03race` | `RLock` 内部隐蔽写状态 Data Race + 无上限 `go func()` 扇出 | [02 上篇 — Case 03](../../02-ai-generated-go-code-reviews.md#case-03并发与背压rlock-隐蔽写状态-data-race--无上限-go-func-扇出) |
| **Case 04** | `internal/case04http` | Gin `Abort` 漏 `return` + 异步复用 `*gin.Context` 串号 + HTTP 连接不复用 | [02 上篇 — Case 04](../../02-ai-generated-go-code-reviews.md#case-04http-与-ginabort-漏-return--异步复用-gincontext-串号--连接不复用) |
| **Case 05** | `internal/case05txgorm` | 先查后改并发超卖 + GORM 零值更新丢失 + 事务回调误用外层 `db` | [02 上篇 — Case 05](../../02-ai-generated-go-code-reviews.md#case-05事务与-gorm先查后改并发超卖--gorm-零值更新丢失--事务逃逸) |
| **Case 06** | `internal/case06bigtable` | 百万大表深分页 `OFFSET` + 盲目 `COUNT(*)` + N+1 + 全量导出 OOM | [02 上篇 — Case 06](../../02-ai-generated-go-code-reviews.md#case-06百万级大表深分页-offset--盲目-count--n1--全量导出-oom) |
| **Case 07** | `internal/case07security` | 密码哈希 JSON 泄露 + `ORDER BY` SQL 注入 + IDOR 越权 + JWT `alg=none` | [02b 下篇 — Case 07](../../02b-ai-code-reviews-security-distributed-ai.md#case-07安全红线密码泄露--order-by-sql-注入--idor-越权--jwt-弱验签) |
| **Case 08** | `internal/case08cache` | 分布式锁裸 `DEL` 误删他人锁 + 裸 `Singleflight` 连坐取消 | [02b 下篇 — Case 08](../../02b-ai-code-reviews-security-distributed-ai.md#case-08缓存与分布式锁裸-del-误删他人锁--裸-singleflight-连坐取消) |
| **Case 09** | `internal/case09mq` | DB+MQ 直接双写丢事件 + 无 DLQ 毒丸队头阻塞 + 无幂等双倍扣款 | [02b 下篇 — Case 09](../../02b-ai-code-reviews-security-distributed-ai.md#case-09mq-与一致性dbmq-直接双写丢单--无-dlq-毒丸阻塞--重复扣款) |
| **Case 10** | `internal/case10llmgateway` | 64KB `Scanner` 崩帧 + 全局短超时腰斩 SSE + 断连 `r.Context()` 丢账 + 浮点漂移 | [02b 下篇 — Case 10](../../02b-ai-code-reviews-security-distributed-ai.md#case-10llm-gateway-流式代理短全局超时--64kb-scanner-崩帧--断连丢账) |
| **Case 11** | `internal/case11rag` | 按字节切片中文 UTF-8 乱码 + HNSW 操作符类错配 + RRF 跨租户泄露 | [02b 下篇 — Case 11](../../02b-ai-code-reviews-security-distributed-ai.md#case-11企业级-rag-与-pgvector中文字节切乱码--hnsw-失效--rrf-跨租户泄露) |
| **Case 12** | `internal/case12agent` | 无界 ReAct 死循环 + Tool Schema 越权注入 + 随机幂等键 + 僵尸 `RUNNING` | [02b 下篇 — Case 12](../../02b-ai-code-reviews-security-distributed-ai.md#case-12agent-状态机无界死循环--提示词注入越权--随机幂等键--僵尸任务) |
