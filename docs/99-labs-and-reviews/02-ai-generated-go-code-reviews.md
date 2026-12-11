# 02 — 12 道高仿真 AI 生成 Go 代码审计题（上篇：Go 内核、并发、HTTP、事务与百万大表）

> **所属模块**：`docs/99-labs-and-reviews/` — AI 时代资深架构师 Code Review 实战训练集  
> **建议学习时长**：4 ~ 5 小时（请务必**先遮住解析自己抓虫 3 分钟**，再运行配套实验亲眼验证！）  
> **本系列上下篇导航**：
> - **当前阅读（上篇 · Case 01 ~ Case 06）**：内存/接口、资源泄漏、并发竞态、HTTP/Gin、事务与 GORM、百万级大表慢查询
> - **接续阅读（下篇 · Case 07 ~ Case 12）**：[02b — 12 道高仿真 AI 生成 Go 代码审计题（下篇：安全红线、缓存/MQ、LLM Gateway、RAG 与 Agent）](./02b-ai-code-reviews-security-distributed-ai.md)
> - **前置依赖**：
>   - [00 — 全阶段架构术语速查表 & 18 条 AI 红线约束手册（V1.0）](./00-glossary-and-ai-guardrails.md)
>   - [01 — 7 大高仿真线上故障排查实验室](./01-troubleshooting-labs.md)（含 [01a — 百万级大表慢接口深度解剖](./01a-million-row-slow-api-deep-dive.md)）
> - **配套可运行 Go 审计套件**：[labs/ai-code-review-suite/README.md](./labs/ai-code-review-suite/README.md)（零外部依赖，Windows PowerShell 2 秒一键对比全部 12 题的“AI 翻车现场 vs 生产级修复”）

---

## 1. 学习目标（学完本系列你能做到什么？）

- [ ] 面对 AI（Claude / GPT / Cursor / Antigravity）生成的“注释工整、能过编译、甚至能过基础单元测试”的 Go 后端代码，能在 **5 分钟内** 凭直觉和清单精准揪出隐藏的**内存污染、协程泄漏、Data Race、事务逃逸、百万大表雪崩与安全越权**。
- [ ] 彻底理解“**为什么 AI 特别容易在 Go 后端写出这 12 类高危代码**”（多来自 JS/Python 单线程语义惯性与训练语料里的 Demo 写法），从而在前端转全栈架构师后守住团队代码质量底线。
- [ ] 能够针对每一类缺陷，写出**可验证的修复版 Go 代码**，并给 AI 下达一针见血的**返工提示词（Rework Prompt）**与对应的红线约束条款。
- [ ] 熟练运行配套的 `ai-code-review-suite` 自动化审计套件，亲手复现每道题的翻车数据，并用 `go test -race -tags=showrace` 亲眼触发 Go 竞态检测器抓现行。

---

## 2. TS / Python 心智对照：为什么前端老手审 AI 写的 Go 代码特别容易“放水”？

写惯 TypeScript 和 Python 的工程师去 Review AI 生成的 Go 代码时，大脑会不自觉地开启“**语法看着很顺眼就点 Approve**”的惯性盲区。下面这张对照表，专治最致命的 6 个审码错觉：

| 你在 PR 里看到 AI 写的 Go 代码 | 前端（TS / Python）直觉以为 | Go 多核后端的残酷真相 | 对应本篇案例 |
| :--- | :--- | :--- | :--- |
| `prefix := tags[:limit]` | 像 JS `arr.slice(0, limit)`，返回一份安全的新数组 | **零拷贝共享同一块底层数组**！调用方 `append` 直接篡改原数组后续机密元素 | **Case 01** |
| `var err *MyErr; return err` | 像 JS `let err = null; return err`，调用方判空肯定为 `false` | Go 接口是 `(type, data)` 二元组，装进 `error` 后 **`err != nil` 恒为 `true`！** | **Case 01** |
| `ch := make(chan T)` 配合超时 `select` | 像 JS `Promise.race`，超时后那个旧 Promise 垃圾回收掉就行了 | Go **无法强杀协程**！无缓冲通道无人接盘，子协程永久阻塞卡死直至 **OOMKill (137)** | **Case 02** |
| `mu.RLock()` 里顺手写 `hits++` | 方法名叫 `Get`，不就是个只读查询吗？加读锁性能更好呀 | 只要临界区改了任意字节，多线程并发执行就是 **Data Race**，改 `map` 直接 **Fatal 崩进程** | **Case 03** |
| `c.AbortWithStatus(401)` 没写 `return` | 像 Express `res.status(401).end()`，响应发完后面自然停了 | Gin `Abort()` **只把索引标成终止，绝不自动跳出当前函数**！下方敏感代码照常执行 | **Case 04** |
| `db.Updates(User{Active: false})` | 像 Prisma/TypeORM `update({ active: false })`，显式传了 `false` 肯定会更新 | GORM 传结构体**默认跳过所有零值**（`false`/`0`/`""`），冻结账号静默失败！ | **Case 05** |

---

## 3. 架构师 5 分钟审码雷达：四步抓虫法与 12 题全景图

拿到 AI 生成的任何一段 Go PR，**不要从第 1 行机械往下读**，请严格按照下面 4 道雷达扫描线，从最致命的生产红线切入：

```mermaid
flowchart LR
    PR["🤖 AI 提交 Go 代码 PR"] --> S1["① 生命线雷达（30秒）<br/>有没有无上限 go func / 无缓冲 chan /<br/>漏 defer cancel / 未关 resp.Body？"]
    S1 --> S2["② 并发与内存雷达（60秒）<br/>有没有 RLock 写状态 / 并发写 map /<br/>子切片 append / 异步复用 *gin.Context？"]
    S2 --> S3["③ 数据与性能雷达（90秒）<br/>有没有先查后改超卖 / 事务误用外层 db /<br/>深 OFFSET / N+1 / 无界 CollectRows？"]
    S3 --> S4["④ 安全与 AI 边界雷达（120秒）<br/>有没有拼 SQL / IDOR / 漏 tenant_id /<br/>无界 ReAct / 断连用 r.Context 写账单？"]
    S4 --> Gate["✅ 跑 go vet + go test -race<br/>全部过关才允许合并"]

    style PR fill:#e8f0fe,stroke:#1a73e8
    style Gate fill:#e6f4ea,stroke:#1e8e3e,stroke-width:2px
```

### 12 道高仿真审计题全景索引

| 题号 | 所属阶段 | 主题与核心埋雷点 | 所在文档 |
| :--- | :--- | :--- | :--- |
| **Case 01** | Stage 1 | Slice 底层数组污染 + 带类型 `nil` 接口陷阱 | **本篇（上篇）** |
| **Case 02** | Stage 1 | 无缓冲 Channel 超时 Goroutine 泄漏 + 循环 `time.After` 定时泄漏 | **本篇（上篇）** |
| **Case 03** | Stage 1 | `RWMutex.RLock` 隐蔽写状态 Data Race + 无上限 `go func()` 扇出 | **本篇（上篇）** |
| **Case 04** | Stage 2 | Gin `Abort` 漏 `return` + 异步复用 `*gin.Context` 串号 + HTTP 连接不复用 | **本篇（上篇）** |
| **Case 05** | Stage 2 | 先查后改并发超卖 + GORM 零值更新丢失 + 事务回调误用外层 `db` | **本篇（上篇）** |
| **Case 06** | Stage 2 | 百万级大表深分页 `OFFSET` + 盲目 `COUNT(*)` + N+1 + 全量导出 OOM | **本篇（上篇）** |
| **Case 07** | Stage 2 | 密码哈希 JSON 泄露 + `ORDER BY` SQL 注入 + IDOR 越权 + JWT `alg=none` | [02b 下篇](./02b-ai-code-reviews-security-distributed-ai.md#case-07安全红线密码泄露--order-by-sql-注入--idor-越权--jwt-弱验签) |
| **Case 08** | Stage 2–3 | Cache-Aside 顺序错 + 分布式锁裸 `DEL` 误删他人锁 + 裸 `Singleflight` 连坐取消 | [02b 下篇](./02b-ai-code-reviews-security-distributed-ai.md#case-08缓存与分布式锁裸-del-误删他人锁--裸-singleflight-连坐取消) |
| **Case 09** | Stage 3 | DB+MQ 直接双写丢事件 + 无 DLQ 毒丸队头阻塞 + 无幂等双倍扣款 | [02b 下篇](./02b-ai-code-reviews-security-distributed-ai.md#case-09mq-与一致性dbmq-直接双写丢单--无-dlq-毒丸阻塞--重复扣款) |
| **Case 10** | Stage 4 | 短全局超时腰斩 SSE + 64KB `Scanner` 崩帧 + 断连 `r.Context()` 丢账 + 浮点漂移 | [02b 下篇](./02b-ai-code-reviews-security-distributed-ai.md#case-10llm-gateway-流式代理短全局超时--64kb-scanner-崩帧--断连丢账) |
| **Case 11** | Stage 4 | 按字节切中文 UTF-8 乱码 + HNSW 操作符类错配 + RRF 跨租户泄露 | [02b 下篇](./02b-ai-code-reviews-security-distributed-ai.md#case-11企业级-rag-与-pgvector中文字节切乱码--hnsw-失效--rrf-跨租户泄露) |
| **Case 12** | Stage 4 | 无界 ReAct 死循环 + Tool Schema 注入越权 + 随机幂等键 + 僵尸 `RUNNING` | [02b 下篇](./02b-ai-code-reviews-security-distributed-ai.md#case-12agent-状态机无界死循环--提示词注入越权--随机幂等键--僵尸任务) |

### 动手热身：先在 PowerShell 跑通全套 12 题验证套件

```powershell
Set-Location E:\workspace\golangExpert\docs\99-labs-and-reviews\labs\ai-code-review-suite
go vet ./...
go test -race -count=1 -v ./...
go run ./cmd/audit --case=all
```

---

## Case 01（内存与接口）：Slice 底层数组污染 + 带类型 `nil` 接口陷阱

> **业务场景**：你让 AI 写一个工具函数——校验参数 `limit`，从请求标签列表 `tags` 中截取前 `limit` 个公开标签返回，调用方随后往结果里追加 `"audit"` 打审计标。  
> **对应可运行代码**：[internal/case01memory/case01.go](./labs/ai-code-review-suite/internal/case01memory/case01.go)

### 🤖 AI 提交的“看似干净”代码（请先花 2 分钟找出 2 个隐蔽 Bug！）

```go
type ValidationError struct {
	Field string
	Msg   string
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("validation failed on %s: %s", e.Field, e.Msg)
}

func ExtractPrefixAndValidate(tags []string, limit int) ([]string, error) {
	var verr *ValidationError
	if limit <= 0 || limit > len(tags) {
		verr = &ValidationError{Field: "limit", Msg: "out of range"}
		return nil, verr
	}
	prefix := tags[:limit]
	return prefix, verr
}
```

> **暂停自测**：当调用方传入 `orig := []string{"vip", "prod", "secret-token"}` 与 `limit = 2`，然后执行 `out, err := ExtractPrefixAndValidate(orig, 2); _ = append(out, "audit")` 时：
> 1. `err == nil` 是 `true` 还是 `false`？
> 2. `orig[2]` 现在还是 `"secret-token"` 吗？

<details>
<summary>点击展开：逐行抓虫解析 + 原理图示 + 生产级修复</summary>

### 1. 内存与接口底层翻车原理

```mermaid
flowchart TD
    subgraph Bug1["坑 1：Slice 三元组共享底层数组"]
        A["原数组 Backing Array<br/>[0:'vip' | 1:'prod' | 2:'secret-token']"]
        O["orig: ptr->0, len=3, cap=3"] --> A
        P["prefix := tags[:2]<br/>ptr->0, len=2, cap=3 (cap 没收缩!)"] --> A
        P -- "调用方 append(prefix, 'audit')<br/>因为 len(2) < cap(3)，直接原地覆盖索引 2!" --> A2["原数组惨遭静默篡改!<br/>[0:'vip' | 1:'prod' | 2:'audit']"]
    end

    subgraph Bug2["坑 2：带类型 nil 装入 error 接口"]
        V["var verr *ValidationError = nil"] --> IF["转成 error 接口 (iface 二元组)<br/>type = *ValidationError (非 nil!)<br/>data = nil"]
        IF --> CMP["调用方判断 if err != nil<br/>因为 type != nil，结果恒为 TRUE!"]
    end

    style A2 fill:#fce8e6,stroke:#d93025
    style CMP fill:#fce8e6,stroke:#d93025
```

### 2. 逐行抓虫清单
- **Bug #1（第 16 行 `prefix := tags[:limit]`）**：
  - **为什么前端老手容易漏看**：在 JS 中 `arr.slice(0, 2)` 会分配一个全新数组；但在 Go 中 `tags[:2]` 只创建一个 24 字节的切片头（Slice Header），其 `cap` 依然是原切片的 `3`。一旦调用方执行 `append(prefix, "audit")`，由于 `len(2) < cap(3)` 不会触发扩容，新元素直接把原切片 `orig[2]` 的 `"secret-token"` 覆盖成了 `"audit"`！
- **Bug #2（第 11 & 17 行 `var verr *ValidationError` + `return prefix, verr`）**：
  - **致命后果**：Go 的接口值由 `(动态类型 type, 动态值 data)` 组成，**只有当两者同时为 `nil` 时接口才等于 `nil`**。虽然 `verr` 指针本身是 `nil`，但把它装进 `error` 返回值后，接口变成了 `(*ValidationError, nil)`。调用方无论输入多合法，判断 `if err != nil` 永远走进报错分支！

### 3. 生产级修复版代码

```go
func FixedExtractPrefixAndValidate(tags []string, limit int) ([]string, error) {
	if limit <= 0 || limit > len(tags) {
		return nil, &ValidationError{Field: "limit", Msg: "out of range"}
	}
	// ✅ 修复 1：slices.Clone 彻底复制独立底层数组（若仅防 append 越界也可用三索引切片 tags[:limit:limit]）
	prefix := slices.Clone(tags[:limit])
	// ✅ 修复 2：无错误路径永远显式 return nil，确保接口二元组为 (nil, nil)
	return prefix, nil
}
```

### 4. 一键运行验证 & AI 返工提示词
```powershell
Set-Location E:\workspace\golangExpert\docs\99-labs-and-reviews\labs\ai-code-review-suite
go run ./cmd/audit --case=1
```
- **给 AI 的返工指令（对应红线 #1、#2）**：“子切片对外返回时必须用 `slices.Clone` 或三索引切片 `s[:n:n]` 阻断底层数组污染；函数签名返回 `error` 时，删除提前声明的具体类型错误指针变量，无错路径一律显式 `return nil`。”

</details>

---

## Case 02（资源泄漏）：无缓冲 Channel 超时协程泄漏 + 循环 `time.After` 陷阱

> **业务场景**：你让 AI 给一个慢下游调用加上超时控制，并顺手写一个心跳消息消费循环（空闲超 1 分钟自动退出）。上线两天后，容器反复报 **退出码 137（OOMKill，内存超限被内核强杀）**。  
> **对应可运行代码**：[internal/case02leak/case02.go](./labs/ai-code-review-suite/internal/case02leak/case02.go)

### 🤖 AI 提交的“看似干净”代码（请先花 2 分钟找出 3 个泄漏隐患！）

```go
func FetchWithTimeout(ctx context.Context, upstreamDelay time.Duration) (string, error) {
	ch := make(chan string)
	go func() {
		time.Sleep(upstreamDelay)
		ch <- "payload"
	}()

	select {
	case res := <-ch:
		return res, nil
	case <-ctx.Done():
		return "", ErrTimeout
	}
}

func ConsumeLoop(in <-chan int, idleTimeout time.Duration) int {
	count := 0
	for {
		select {
		case _, ok := <-in:
			if !ok {
				return count
			}
			count++
		case <-time.After(idleTimeout):
			return count
		}
	}
}
```

> **暂停自测**：单元测试只跑 1 次成功路径全绿！如果线上每秒有 50 个超时请求、消费循环每秒收 1 万条消息，会发生什么？

<details>
<summary>点击展开：逐行抓虫解析 + 原理图示 + 生产级修复</summary>

### 1. 泄漏爆发时序图

```mermaid
sequenceDiagram
    participant Caller as 调用方 (HTTP Handler)
    participant Chan as 无缓冲 ch := make(chan string)
    participant Worker as 子协程 (go func)

    Caller->>Worker: 启动协程模拟下游耗时 15ms
    Note over Caller: select 等待 ch 或 ctx.Done(2ms)
    Caller--xCaller: 2ms 超时！立刻 return ErrTimeout
    Note over Caller: ch 失去唯一接收者
    Worker->>Chan: 15ms 后醒来执行 ch <- "payload"
    Note over Worker,Chan: 💀 无缓冲通道必须收发同时在场！<br/>Worker 永久阻塞卡死，永不被 GC 回收！
```

### 2. 逐行抓虫清单
- **Bug #1（第 2 行 `ch := make(chan string)`）**：
  - 无缓冲 Channel 是同步握手：没有接收方在场，发送方就永远挂起。当 `ctx.Done()` 先触发、调用方返回后，子协程永远卡死在 `ch <- "payload"`，每次超时永久泄漏 1 个 Goroutine（至少 2KB 栈 + 闭包引用的所有堆对象）。
- **Bug #2（第 4 行子协程未响应 `ctx.Done()`）**：
  - 子协程用 `time.Sleep`（或在真实场景里用 `context.Background()` 发下游请求），哪怕调用方早就取消，子协程依然白白消耗下游连接与 CPU。
- **Bug #3（第 25 行循环内 `case <-time.After(idleTimeout)`）**：
  - **为什么连很多中级 Go 程序员都会踩**：在 `for { select { ... } }` 里，如果 `in` 通道每秒流入 1 万条消息，`time.After(1 * time.Minute)` **每轮循环都会在运行时堆上新创建一个未到期的 `time.Timer`**。在 Go 旧版本中这些定时器直到 1 分钟到期前都无法被 GC 回收（瞬间堆积 60 万个 Timer 吃光内存）；哪怕在 Go 1.23+ 修复了未引用 Timer 的 GC 回收，每轮热循环反复分配新 `Timer` 与 `chan` 依然制造海量堆分配压力（`allocs/op` 飙升）拖垮 GC！

### 3. 生产级修复版代码

```go
func FixedFetchWithTimeout(ctx context.Context, upstreamDelay time.Duration) (string, error) {
	ch := make(chan string, 1) // ✅ 修复 1：容量 1 兜底，即使调用方刚离开也能无阻塞写完并退出
	go func() {
		timer := time.NewTimer(upstreamDelay)
		defer timer.Stop() // ✅ 修复 2：监听 ctx.Done() 提前撤退，绝不空转

		select {
		case <-timer.C:
			select {
			case ch <- "payload":
			case <-ctx.Done():
			}
		case <-ctx.Done():
			return
		}
	}()

	select {
	case res := <-ch:
		return res, nil
	case <-ctx.Done():
		return "", ErrTimeout
	}
}

func FixedLoopWithReusableTimer(in <-chan int, idleTimeout time.Duration) int {
	// ✅ 修复 3：循环外只创建 1 个 Timer 并复用 Reset，零堆分配风暴
	timer := time.NewTimer(idleTimeout)
	defer timer.Stop()

	count := 0
	for {
		select {
		case _, ok := <-in:
			if !ok {
				return count
			}
			count++
			timer.Reset(idleTimeout)
		case <-timer.C:
			return count
		}
	}
}
```

### 4. 一键运行验证 & AI 返工提示词
```powershell
Set-Location E:\workspace\golangExpert\docs\99-labs-and-reviews\labs\ai-code-review-suite
go run ./cmd/audit --case=2
```
> 预期观测：AI Buggy 版 20 次超时直接净泄漏 `20` 个 Goroutine；Fixed 版净泄漏 `0` 个！
- **给 AI 的返工指令（对应红线 #3、闪电清单 #1/#5）**：“超时结果通道必须设为 `make(chan T, 1)` 且子协程通过 `select` 监听 `ctx.Done()` 确保 100% 退出；禁止在 `for-select` 循环里调用 `time.After`，改用循环外 `time.NewTimer` + `Reset` + `defer timer.Stop()`。”

</details>

---

## Case 03（并发与背压）：`RLock` 隐蔽写状态 Data Race + 无上限 `go func()` 扇出

> **业务场景**：你让 AI 写一个高性能内存缓存（读多写少，顺便统计命中数和最近访问时间）和一个批量并发刷新缓存的函数。单人本地测试完美运行，一上压测进程直接 **panic/fatal 崩溃** 且下游数据库连接池瞬间打爆！  
> **对应可运行代码**：[internal/case03race/case03.go](./labs/ai-code-review-suite/internal/case03race/case03.go)

### 🤖 AI 提交的“看似干净”代码（请先花 2 分钟找出 2 个致命并发坑！）

```go
type StatsCache struct {
	mu      sync.RWMutex
	data    map[string]string
	hits    int64
	lastKey string
}

func (c *StatsCache) Get(key string) (string, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	v, ok := c.data[key]
	if ok {
		c.hits++
		c.lastKey = key
	}
	return v, ok
}

func RefreshAll(tasks []int, work func(int)) {
	var wg sync.WaitGroup
	for _, t := range tasks {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			work(id)
		}(t)
	}
	wg.Wait()
}
```

> **暂停自测**：明明已经加了 `c.mu.RLock()`，也用了 `sync.WaitGroup`，为什么一并发就会触发 **Data Race** 和 **`fatal error: concurrent map writes`**？

<details>
<summary>点击展开：逐行抓虫解析 + 原理图示 + 生产级修复</summary>

### 1. 为什么 `RLock` 拦不住并发写？

```mermaid
flowchart LR
    G1["Goroutine 1<br/>调用 Get('sku:1')"] --> RL["c.mu.RLock() 共享读锁<br/>允许 N 个协程同时放行!"]
    G2["Goroutine 2<br/>调用 Get('sku:1')"] --> RL
    RL --> W1["同时执行 c.hits++<br/>→ 非原子读改写 Data Race!"]
    RL --> W2["同时写入 c.lastKey = key<br/>→ 并发写 16B 字符串头撕裂!<br/>（若并发写原生 map 更会直接 Fatal 崩进程，连 recover 都救不回!）"]

    style W1 fill:#fef7e0,stroke:#f9ab00
    style W2 fill:#fce8e6,stroke:#d93025
```

### 2. 逐行抓虫清单
- **Bug #1（第 9~16 行 `RLock()` 内部出现写入）**：
  - `RWMutex.RLock()` 是**共享读锁**，它只互斥 `Lock()`，**完全不互斥其他 `RLock()`**！100 个请求同时调 `Get` 会同时进入临界区。
  - 在临界区里：`c.hits++` 拆成“读-加一-写”三步，在多核 CPU 上发生数据竞态导致计数丢数；`c.lastKey = key` 并发改写 16 字节 `string` 头（指针 + 长度）会触发 **Data Race** 甚至内存撕裂；如果写成 `c.lastAccess[key] = time.Now()` 对 Go 原生 `map` 发起并发写，Go 运行时更会直接抛出 **`fatal error: concurrent map writes`** 强杀整个进程（**注意：这是 runtime fatal，而不是 `panic`，`recover()` 彻底无效**）！
  - 同理，写 LRU 缓存时，`Get()` 需要把节点移到双链表头部（写指针！），也绝对不能用 `RLock()`！
- **Bug #2（第 24 行无上限 `for _, t := range tasks { go func... }`）**：
  - 类似前端无节制写 `Promise.all(50000)`：测试环境 `tasks` 只有 5 条看不出问题，线上某天批量导入 5 万条商品，瞬间起 5 万个 Goroutine 同时打爆数据库/Redis 连接池和本机内存。

### 3. 生产级修复版代码

```go
type FixedStatsCache struct {
	mu         sync.Mutex // ✅ 修复 1：临界区有 map 写操作，必须使用排他锁 sync.Mutex
	data       map[string]string
	lastAccess map[string]time.Time
	hits       atomic.Int64 // 纯计数用原子变量，清晰无竞态
}

func (c *FixedStatsCache) Get(key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	v, ok := c.data[key]
	if ok {
		c.hits.Add(1)
		c.lastAccess[key] = time.Now()
	}
	return v, ok
}

// ✅ 修复 2：用有界信号量（或 errgroup.SetLimit(limit)）强制施加背压，锁死最大并发上限
func FixedBoundedFanOut(ctx context.Context, tasks []int, limit int, work func(int)) {
	sem := make(chan struct{}, limit)
	var wg sync.WaitGroup
	for _, t := range tasks {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return
		}
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			defer func() { <-sem }()
			work(id)
		}(t)
	}
	wg.Wait()
}
```

### 4. 一键运行验证（含亲眼触发 `-race` 报错彩蛋！）
```powershell
Set-Location E:\workspace\golangExpert\docs\99-labs-and-reviews\labs\ai-code-review-suite

# 查看有界背压 vs 无上限并发峰值对比
go run ./cmd/audit --case=3

# 亲眼看 Go 竞态检测器当场抓获 AI 的 RLock Bug（故意失败展示 WARNING: DATA RACE！）
go test -race -tags=showrace -v ./internal/case03race/...
```
- **给 AI 的返工指令（对应红线 #3、闪电清单 #4/#9）**：“凡临界区存在任何字段、计数器或 map 修改，严禁使用 `RWMutex.RLock()`，请改为 `sync.Mutex`（计数可用 `atomic.Int64`）；批量并发任务禁止无上限 `go func()`，必须改为固定并发度的信号量或 `errgroup.SetLimit(N)`，并通过 `go test -race ./...` 验证。”

</details>

---

## Case 04（HTTP 与 Gin）：`Abort` 漏 `return` + 异步复用 `*gin.Context` 串号 + 连接不复用

> **业务场景**：你让 AI 用 Gin 写一个 API 鉴权中间件 + 异步写审计日志的下单接口 + 调用下游风控服务的 HTTP Client。上线后出现三大离奇事故：① 传错 Token 竟然还能下单；② 审计日志里用户 A 的操作记录在了用户 B 名下；③ 压测 20 秒机器报 `bind: address already in use`（`TIME_WAIT` 端口耗尽）。  
> **对应可运行代码**：[internal/case04http/case04.go](./labs/ai-code-review-suite/internal/case04http/case04.go)

### 🤖 AI 提交的“看似干净”代码（请先花 2 分钟找出 3 个生产级大坑！）

```go
func AuthMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.GetHeader("Authorization") != "Bearer valid-token" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		}
		c.Next()
	}
}

func CreateOrderHandler(c *gin.Context) {
	// 异步上报审计日志，避免阻塞主接口响应
	go func() {
		userID := c.GetString("user_id")
		sendAuditToRiskService(userID)
	}()
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

func sendAuditToRiskService(userID string) {
	client := &http.Client{}
	resp, err := client.Get("http://risk-svc:8080/audit?uid=" + userID)
	if err != nil {
		return
	}
	var head [1]byte
	_, _ = resp.Body.Read(head[:])
	resp.Body.Close()
}
```

<details>
<summary>点击展开：逐行抓虫解析 + 原理图示 + 生产级修复</summary>

### 1. Gin Context 对象池复用引发“跨用户串号”机制图

```mermaid
sequenceDiagram
    participant Pool as Gin sync.Pool (复用 *gin.Context)
    participant ReqA as 请求 A (user-A)
    participant AsyncG as 异步审计 Goroutine
    participant ReqB as 请求 B (user-B)

    Pool->>ReqA: 借出 Context 指针 0xc001 (user_id="user-A")
    ReqA->>AsyncG: go func() 拿着指针 0xc001 准备上报
    ReqA->>Pool: 请求 A 1ms 返回 200，归还 0xc001！
    Pool->>ReqB: 立刻 Reset(0xc001) 借给请求 B (user_id="user-B")
    AsyncG->>AsyncG: 此时才执行 c.GetString("user_id")<br/>💀 读到了 0xc001 里被覆盖后的 "user-B"！
```

### 2. 逐行抓虫清单
- **Bug #1（第 4~6 行 `c.AbortWithStatusJSON(...)` 后漏 `return`）**：
  - Gin 的 `Abort()` 只是把内部中间件执行下标设成 `abortIndex`，阻止后续未执行的中间件，**但不会终止当前函数里紧跟在后面的语句**！如果在 `Abort` 后面显式写了 `c.Next()`（或还有其他数据库写入代码），照样会被执行，直接造成**严重鉴权绕过**！
- **Bug #2（第 12~15 行把 `*gin.Context` 指针传进异步协程）**：
  - 为了追求零 GC 分配，Gin 用 `sync.Pool` 激进复用 `*gin.Context`。主 Handler 一返回，框架立刻 `Reset()` 这个结构体并塞给下一个完全不同用户的请求！子协程再去读 `c.GetString("user_id")` 轻则**数据串号（A 的账记到 B 头上）**，重则并发读写内部 map 触发 **Fatal Crash**！
- **Bug #3（第 20~27 行裸 `&http.Client{}` 无超时 + 每次新建 + 未排空 `resp.Body`）**：
  - ① 每次调用新建 `&http.Client{}` 无法复用连接池，且 `Timeout: 0`（默认永不超时）遇慢下游直接永久挂死协程；
  - ② 只读了 1 字节就 `Close()`，Go 的 `http.Transport` 发现响应体没读到 `EOF`，**拒绝把 TCP 连接放回 Keep-Alive 连接池**，只能直接关闭重建！高并发下本机几万个临时端口迅速被 `TIME_WAIT` 占满导致全站建连失败！

### 3. 生产级修复版代码

```go
// ✅ 修复 1：Abort 后必须立刻 return
func FixedAuthMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.GetHeader("Authorization") != "Bearer valid-token" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
			return
		}
		c.Next()
	}
}

// ✅ 修复 2：全局复用调优后的 *http.Client（配置连接池与超时）
var riskHTTPClient = &http.Client{
	Timeout: 5 * time.Second,
	Transport: &http.Transport{
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   32, // 默认仅 2，必须调大防频繁建连！
		IdleConnTimeout:       60 * time.Second,
		ResponseHeaderTimeout: 3 * time.Second,
	},
}

// ✅ 修复 3：同步阶段拷贝纯值字段 + 排空关闭 resp.Body（真实生产建议进有界 Worker 队列）
func FixedCreateOrderHandler(c *gin.Context) {
	userIDSnapshot := c.GetString("user_id") // 绝不传 *gin.Context 给子协程！
	auditSem <- struct{}{}                   // 有界信号量防协程爆炸
	go func(uid string) {
		defer func() { <-auditSem }()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://risk-svc:8080/audit?uid="+uid, nil)
		resp, err := riskHTTPClient.Do(req)
		if err != nil {
			return
		}
		defer func() {
			_, _ = io.Copy(io.Discard, resp.Body) // 必须读到 EOF 才能复用 TCP 连接！
			_ = resp.Body.Close()
		}()
	}(userIDSnapshot)

	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}
```

### 4. 一键运行验证 & AI 返工提示词
```powershell
Set-Location E:\workspace\golangExpert\docs\99-labs-and-reviews\labs\ai-code-review-suite
go run ./cmd/audit --case=4
```
> 预期观测：AI Buggy 版越权执行 `true`、审计日志串号成 `user-B`、10 次请求新建 `10` 条 TCP 连接；Fixed 版越权 `false`、用户精准 `user-A`、10 次请求复用了仅 `1` 条 TCP 长连接！
- **给 AI 的返工指令（对应红线 #4、#5）**：“Gin 中间件调用 `c.Abort*` 后下一行必须立刻 `return`；严禁将 `*gin.Context` 传入任何 `go func()`，必须先在同步阶段拷贝纯值结构体；下游 HTTP 请求必须全局复用调优过 `MaxIdleConnsPerHost` 与超时的 `*http.Client`，且关闭前必须 `io.Copy(io.Discard, resp.Body)` 排空。”

</details>

---

## Case 05（事务与 GORM）：先查后改并发超卖 + GORM 零值更新丢失 + 事务逃逸

> **业务场景**：你让 AI 用 GORM 实现两个核心功能：① 钱包余额扣款；② 冻结违规账号（将 `active` 设为 `false`、`quota` 清零 `0`），并在一个事务里扣罚金 + 调下游记账（下游失败则回滚罚金）。结果上线全线翻车：**余额 100 竟被并发扣走 300、冻结账号后用户还能正常登录、下游报错回滚后罚金依然被扣掉了！**  
> **对应可运行代码**：[internal/case05txgorm/case05.go](./labs/ai-code-review-suite/internal/case05txgorm/case05.go)

### 🤖 AI 提交的“看似干净”代码（请先花 2 分钟找出 4 个数据库级致命坑！）

```go
func DebitWallet(db *gorm.DB, userID int64, amount int64) error {
	var acc AccountPO
	if err := db.First(&acc, userID).Error; err != nil {
		return err
	}
	if acc.Balance < amount {
		return ErrInsufficientBalance
	}
	return db.Model(&acc).Update("balance", acc.Balance-amount).Error
}

func FreezeAndFineAccount(ctx context.Context, db *gorm.DB, userID int64) error {
	// 1. 冻结账号并清零配额
	if err := db.Model(&AccountPO{}).Where("id = ?", userID).
		Updates(AccountPO{Active: false, Quota: 0}).Error; err != nil {
		return err
	}

	// 2. 事务扣罚金，下游失败自动回滚
	return db.Transaction(func(tx *gorm.DB) error {
		if err := db.Model(&AccountPO{}).Where("id = ?", userID).
			Update("balance", gorm.Expr("balance - ?", 30)).Error; err != nil {
			return err
		}
		return callDownstreamAudit(ctx, userID)
	})
}
```

<details>
<summary>点击展开：逐行抓虫解析 + 原理图示 + 生产级修复</summary>

### 1. 先查后改并发超卖 & 事务逃逸原理图

```mermaid
sequenceDiagram
    participant R1 as 并发请求 1 (扣 60)
    participant R2 as 并发请求 2 (扣 60)
    participant PG as PostgreSQL (初始余额 100)

    R1->>PG: SELECT balance FROM accounts WHERE id=1 → 读到 100
    R2->>PG: SELECT balance FROM accounts WHERE id=1 → 也读到 100!
    R1->>PG: UPDATE SET balance = 100 - 60 = 40 (成功!)
    R2->>PG: UPDATE SET balance = 100 - 60 = 40 (也成功! 100块扣了120块!)
    Note over R1,PG: 💀 经典 Check-then-Act 竞态丢失更新！
```

### 2. 逐行抓虫清单
- **Bug #1（第 2~9 行“先查余额、再应用层减、再写回”）**：
  - 经典 **Check-then-Act** 非原子更新：5 个并发请求同时读到余额 100，全都通过 `if acc.Balance < 60` 检查，全部扣款成功，发生严重**资损/超卖**！
- **Bug #2（第 15 行 `Updates(AccountPO{Active: false, Quota: 0})`）**：
  - **GORM 头号生产坑**：传结构体给 `Updates()` 时，GORM 会认为字段值为零值（`false`、`0`、`""`）代表“调用方没传这个字段”，从而**静默忽略它们**！生成的 SQL 甚至压根不会更新 `active` 和 `quota`，也不报错！
- **Bug #3（第 21 行 `db.Transaction(func(tx *gorm.DB) ... { db.Model(...) })`）**：
  - **极其隐蔽的笔误**：事务回调注入了绑定了事务连接的 `tx`，但 AI 顺手写了外层全局的 `db`！这意味着那条扣 30 元的 SQL 根本**不在事务里**，它已经自动提交（Auto-Commit）了！即便下游失败返回 `err` 让 `tx` 回滚，那 30 元也永远回滚不了！
- **Bug #4（全局漏传 `WithContext(ctx)` + 事务里调外部网络 RPC）**：
  - `DebitWallet` 没接收并透传 `ctx`（无法触发超时和 Trace）；更糟糕的是把 `callDownstreamAudit` 外部 HTTP 放在 DB 事务内部，一旦下游慢 10 秒，整行锁就被占死 10 秒直接拖垮连接池！

### 3. 生产级修复版代码

```go
// ✅ 修复 1：单条原子条件更新（利用 PG 行锁 + WHERE 守卫，彻底杜绝超卖）
func FixedDebitWallet(ctx context.Context, db *gorm.DB, userID, amount int64) error {
	res := db.WithContext(ctx).
		Model(&AccountPO{}).
		Where("id = ? AND balance >= ?", userID, amount).
		Update("balance", gorm.Expr("balance - ?", amount))
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrInsufficientBalance
	}
	return nil
}

// ✅ 修复 2 & 3：显式 map/Select 更新零值；事务闭包内 100% 使用 tx，且绝不在事务内发慢外部 RPC（改 Outbox）
func FixedFreezeAndFineAccount(ctx context.Context, db *gorm.DB, userID int64) error {
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 显式更新零值字段，同时绑定 tx
		if err := tx.Model(&AccountPO{}).Where("id = ?", userID).
			Updates(map[string]any{
				"active": false,
				"quota":  int64(0),
			}).Error; err != nil {
			return err
		}

		res := tx.Model(&AccountPO{}).
			Where("id = ? AND balance >= ?", userID, 30).
			Update("balance", gorm.Expr("balance - ?", 30))
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return ErrInsufficientBalance
		}

		// 若需通知下游审计，同事务写本地 Outbox 表（绝不在 DB 事务内同步调外部网络！）
		return insertAuditOutboxTx(tx, userID)
	})
}
```

### 4. 一键运行验证 & AI 返工提示词
```powershell
Set-Location E:\workspace\golangExpert\docs\99-labs-and-reviews\labs\ai-code-review-suite
go run ./cmd/audit --case=5
```
> 预期观测：余额 100 每次扣 60，AI Buggy 版 5 并发成功多次（超卖）、冻结后 `Active=true/Quota=500`、回滚后余额竟变成 `70`；Fixed 版严格只成功 `1` 次、冻结后 `Active=false/Quota=0`、回滚后余额完好保持 `100`！
- **给 AI 的返工指令（对应红线 #6、#14、闪电清单 #37/#38）**：“扣款/扣库存禁止先查后改，改为 `WHERE id = ? AND balance >= ?` 原子条件更新并校验 `RowsAffected`；更新含 `false/0/""` 零值字段必须使用 `Select(...).Updates(...)` 或 `map[string]any`；所有查询必须带 `WithContext(ctx)`，事务回调内严禁误用外层 `db`，且禁止在数据库事务内发起同步外部网络调用。”

</details>

---

## Case 06（百万级大表）：深分页 `OFFSET` + 盲目 `COUNT(*)` + N+1 + 全量导出 OOM

> **业务场景**：你让 AI 给运营后台写“订单列表分页接口”和“全量订单 CSV 导出接口”。测试库只有 100 条订单，接口 5ms 秒开；上线后数据库涨到 100 万行，运营一翻到后面几页或点一下导出，**PostgreSQL CPU 瞬间飙到 100%，Go 服务直接 OOMKill (137)**！  
> **对应可运行代码**：[internal/case06bigtable/case06.go](./labs/ai-code-review-suite/internal/case06bigtable/case06.go)

### 🤖 AI 提交的“看似干净”代码（请先花 2 分钟找出 4 颗百万大表炸弹！）

```go
func ListOrdersPage(ctx context.Context, pool *pgxpool.Pool, userID int64, page, pageSize int) (*PageResp, error) {
	offset := (page - 1) * pageSize

	// 1. 查总条数给前端渲染分页组件
	var total int64
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM orders WHERE user_id = $1`, userID).Scan(&total)

	// 2. 分页查订单（SELECT * + OFFSET）
	rows, err := pool.Query(ctx, `
		SELECT * FROM orders
		WHERE user_id = $1
		ORDER BY created_at DESC, id DESC
		LIMIT $2 OFFSET $3`, userID, pageSize, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []OrderDTO
	for rows.Next() {
		var o OrderDTO
		_ = rows.Scan(&o.ID, &o.UserID, &o.Amount, &o.CreatedAt, &o.ExtraBlob)
		// 3. 逐条查每个订单的商品明细
		itemRows, _ := pool.Query(ctx, `SELECT sku, qty FROM order_items WHERE order_id = $1`, o.ID)
		o.Items = scanItems(itemRows)
		itemRows.Close()
		list = append(list, o)
	}
	return &PageResp{Total: total, Items: list}, nil
}

func ExportAllOrdersCSV(ctx context.Context, pool *pgxpool.Pool, w http.ResponseWriter) error {
	rows, err := pool.Query(ctx, `SELECT * FROM orders ORDER BY created_at DESC`)
	if err != nil {
		return err
	}
	defer rows.Close()
	all, err := pgx.CollectRows(rows, pgx.RowToStructByName[OrderDTO])
	if err != nil {
		return err
	}
	return writeCSV(w, all)
}
```

<details>
<summary>点击展开：逐行抓虫解析 + 原理图示 + 生产级修复</summary>

### 1. 百万大表四大病灶叠加放大示意图

```mermaid
flowchart TD
    Req["翻到第 4501 页 (OFFSET 90000)<br/>每页 20 条"] --> B1["病灶 1：精确 COUNT(*)<br/>全扫 100,000 行索引/表"]
    B1 --> B2["病灶 2：深分页 OFFSET 90000 + SELECT *<br/>先读 90,020 行 + 9万次回表，再把前 9万行全扔掉!"]
    B2 --> B3["病灶 3：for 循环内查 order_items (N+1)<br/>1 + 1 + 20 = 22 次数据库往返 RTT!"]
    Req2["点击导出 100 万订单"] --> B4["病灶 4：pgx.CollectRows 一次性全加载<br/>1.5GB 切片直接撞穿容器内存 OOMKill (137)!"]

    style B1 fill:#fef7e0,stroke:#f9ab00
    style B2 fill:#fce8e6,stroke:#d93025
    style B3 fill:#fce8e6,stroke:#d93025
    style B4 fill:#fce8e6,stroke:#d93025
```

### 2. 逐行抓虫清单
- **Bug #1（第 6 行每次翻页都跑 `SELECT COUNT(*)`）**：
  - PostgreSQL 受 **MVCC（多版本并发控制）**限制，不像某些玩具引擎缓存行数，`COUNT(*)` 必须逐行检查可见性！每翻一页都要白扫几十万行。
- **Bug #2（第 10~13 行 `SELECT *` + 深分页 `OFFSET`）**：
  - `OFFSET 90000 LIMIT 20` 不是“直接跳到第 90000 行”，而是老老实实扫描前 90020 行再扔掉前 90000 行！叠加 `SELECT *` 强行把每行的大字段（如 `extra_blob`）全部回表拉出，I/O 爆炸！
- **Bug #3（第 24~26 行循环内 `pool.Query` 查明细：N+1 查询 + 没检查 `rows.Err()`）**：
  - 一页 20 条订单发出 20 次独立 SQL，更可怕的是外层 `rows` 还在占用 1 条连接，内层又从连接池借第 2 条连接，**并发高时池里全在嵌套等连接直接死锁枯竭**！同时代码完全忽略了 `rows.Scan` 错误和循环结束后的 `rows.Err()`！
- **Bug #4（第 38 行全量 `pgx.CollectRows` 导出）**：
  - 测试库 100 行几 KB，生产库 100 万行瞬间申请 1~2GB 堆内存直接 OOMKill！

### 3. 生产级修复版代码（配套覆盖索引 + Keyset 游标 + 批量 `ANY($1)` + 流式导出）

```sql
-- 先用 CONCURRENTLY 在线创建零锁表覆盖索引（避免回表！）
CREATE INDEX CONCURRENTLY idx_orders_user_created_id_cover
    ON orders (user_id, created_at DESC, id DESC)
    INCLUDE (amount);
```

```go
// ✅ 修复 1~3：Keyset 游标分页（LIMIT+1 判 hasMore 替代 COUNT）+ 明确列清单 + 1 次 ANY($1) 批量取子项
func FixedListOrdersKeyset(ctx context.Context, pool *pgxpool.Pool, userID int64, cursorTime time.Time, cursorID int64, limit int) (*CursorPageResp, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	// 首次查询省略游标条件，翻页时走索引精确二分定位，永远只扫 limit+1 行！
	rows, err := pool.Query(ctx, `
		SELECT id, user_id, amount, created_at
		FROM orders
		WHERE user_id = $1
		  AND ($2::bigint = 0 OR (created_at, id) < ($3, $2))
		ORDER BY created_at DESC, id DESC
		LIMIT $4`, userID, cursorID, cursorTime, limit+1)
	if err != nil {
		return nil, err
	}
	orders, err := pgx.CollectRows(rows, pgx.RowToStructByName[OrderLite])
	if err != nil {
		return nil, err
	}

	hasMore := len(orders) > limit
	if hasMore {
		orders = orders[:limit]
	}

	// 收集本页 ID，仅发 1 条批量 SQL 取回全部明细，恒定总共 2 次 DB RTT！
	orderIDs := make([]int64, len(orders))
	for i, o := range orders {
		orderIDs[i] = o.ID
	}
	itemsMap, err := batchLoadOrderItems(ctx, pool, orderIDs) // WHERE order_id = ANY($1)
	if err != nil {
		return nil, err
	}
	for i := range orders {
		orders[i].Items = itemsMap[orders[i].ID]
	}
	return &CursorPageResp{Items: orders, HasMore: hasMore}, nil
}

// ✅ 修复 4：Keyset 分批流式导出（每次只缓存 1000 行，边读边 Flush，内存恒定 ~2MB！）
func FixedExportOrdersStreaming(ctx context.Context, pool *pgxpool.Pool, w http.ResponseWriter) error {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	cw := csv.NewWriter(w)
	rc := http.NewResponseController(w)

	var lastTime time.Time
	var lastID int64
	for {
		batch, err := fetchExportBatch(ctx, pool, lastTime, lastID, 1000)
		if err != nil {
			return err
		}
		if len(batch) == 0 {
			break
		}
		for _, o := range batch {
			_ = cw.Write([]string{strconv.FormatInt(o.ID, 10), strconv.FormatInt(o.Amount, 10)})
		}
		cw.Flush()
		if err := cw.Error(); err != nil {
			return err
		}
		_ = rc.Flush() // 每 1000 行立刻推给客户端，防止内存积压

		last := batch[len(batch)-1]
		lastTime, lastID = last.CreatedAt, last.ID
	}
	return nil
}
```

### 4. 一键运行验证 & AI 返工提示词
```powershell
Set-Location E:\workspace\golangExpert\docs\99-labs-and-reviews\labs\ai-code-review-suite
go run ./cmd/audit --case=6
```
> 预期观测：10 万行订单翻到第 4501 页，AI Buggy 版扫描 **`190,040` 行、发 `22` 次 SQL**，全量导出常驻内存 **`100,000` 行**；Fixed 版仅扫描 **`41` 行、发 `2` 次 SQL（扫描量暴降 4600 倍！）**，流式导出峰值常驻内存恒定 **`1,000` 行**！
- **给 AI 的返工指令（对应红线 #6、排障专项 [01a](./01a-million-row-slow-api-deep-dive.md)）**：“大表列表严禁使用深分页 `OFFSET`、`SELECT *` 和每页精确 `COUNT(*)`，改为 `(created_at, id) < ($1, $2)` Keyset 游标分页 + `LIMIT+1` 探测 `hasMore`；子表明细严禁循环 N+1，必须改为 `WHERE order_id = ANY($1)` 一次批量加载；全量导出必须走游标分批流式写出，严禁一次性 `CollectRows` 加载全表。”

</details>

---

## 4. 上篇动手验收清单与下一站导航

完成上篇 6 道审计题后，请在终端跑通对应验证并打勾：
- [ ] 运行 `go run ./cmd/audit --case=1` ~ `--case=6`，逐一核对 AI Buggy 与 Fixed 的量化指标差异；
- [ ] 运行 `go test -race -tags=showrace -v ./internal/case03race/...`，亲眼看见 Go `-race` 抓获 `RLock` 内部写入的真实报错堆栈；
- [ ] 尝试不看答案，口头复述“为什么 `var err *MyErr; return err` 会让 `if err != nil` 为真”以及“为什么 Gin 异步协程不能直接拿 `*gin.Context`”。

### 下一站：继续攻克后 6 道高危审计题（安全、缓存、MQ、LLM Gateway、RAG、Agent）
- 👉 **[02b — 12 道高仿真 AI 生成 Go 代码审计题（下篇：Case 07 ~ Case 12）](./02b-ai-code-reviews-security-distributed-ai.md)**
- 👉 完成全部 12 题后，进入最终毕业大考：[03 — 资深架构师系统设计综合自测与 L1–L4 能力评估表](./03-senior-architect-self-assessment.md)
