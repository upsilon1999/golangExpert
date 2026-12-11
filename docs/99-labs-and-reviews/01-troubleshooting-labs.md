# 01 — 7 大高仿真线上故障排查实验室（证据化排障手册 & 可运行复现套件）

> **所属模块**：`docs/99-labs-and-reviews/` — 全阶段综合故障排查实战  
> **建议学习时长**：6 ~ 8 小时（建议每个实验都亲手跑一遍复现与修复）  
> **前置阅读**：
> - [00 — 全阶段架构术语速查表 & 可直接喂给 AI 的红线约束手册（V1.0）](./00-glossary-and-ai-guardrails.md)
> - [10b — `pprof` 与 `go tool trace` 全流程排障实战](../01-go-internals/10b-pprof-and-trace-troubleshooting.md)
> - [03c — PostgreSQL 百万级大表索引与慢查询调优专项](../02-backend-engineering/03c-postgresql-indexing-and-slow-query-tuning.md)
> - [04b — 可观测性三位一体与接口变慢 10 分钟排障 SOP](../03-distributed-arch/04b-observability-and-troubleshooting-sop.md)
> - [03 — LLM Gateway 流式背压与计费架构](../04-ai-era-architecture/03-llm-gateway-and-streaming-architecture.md)  
> **配套深度子文档**：[01a — Lab 3 深度解剖：百万级大表慢接口系统诊断专项](./01a-million-row-slow-api-deep-dive.md)  
> **配套可运行 Go 实验套件**：[labs/troubleshooting-suite/README.md](./labs/troubleshooting-suite/README.md)（零外部依赖 3 秒跑通全部 7 大复现与修复验证，附真 PG SQL 脚本与实时 `pprof` 抓包模式）

---

## 1. 学习目标（学完本手册你能做到什么？）

- [ ] 面对真实线上报警（内存持续上涨、接口超时、`504`、死锁、DB 打爆、MQ 堆积、LLM 账单暴涨），能严格按 **《10 分钟证据化排障 SOP》** 用数据拿铁证，彻底告别“靠猜代码、靠加日志发版、靠重启大法”。
- [ ] 能够熟练运用 **`pprof`（`goroutine` / `heap` / `profile`）**、**`pg_stat_statements`**、**`EXPLAIN (ANALYZE, BUFFERS)`**、**`pg_stat_activity` + `pg_locks`**、**`redis-cli SLOWLOG/--bigkeys`** 与 **Redpanda Console (`:8085`)** 在 10 分钟内定层破案。
- [ ] 能够独立完成 **7 大最高发线上故障** 的完整闭环：**故障现象 → 识破常见误判 → 采集决定性证据 → 剖析底层根因 → 量化验证修复 → 沉淀架构防线与 AI 审计规则**。
- [ ] 能够亲手打通 **Lab 3 百万级大表慢接口系统诊断专项**，一次性根除“缺失覆盖索引 + 深分页 `OFFSET` + 精确 `COUNT(*)` + N+1 查询”四大叠加病灶。

---

## 2. TS / Python 心智对照：为什么前端调试直觉在线上后端会“失灵”？

做 3 年前端开发时，你已经练就了一身用浏览器 **F12 DevTools** 秒杀 Bug 的本领；但进入 Go 后端与分布式系统后，现场环境有三个本质变化：

| 排障维度 | 前端（Browser / Node）直觉 | 真实 Go 后端线上排障真相 | 本手册为你配备的“后端超级 F12” |
| :--- | :--- | :--- | :--- |
| **内存/协程泄漏** | 刷新页面内存就释放了；Chrome Memory Snapshot 点一下就看 | Go 服务一跑就是 30 天，每个请求漏 1 个 2KB Goroutine 或 1 条未关连接，3 天后静默 **OOMKill（退出码 137）** | Grafana `go_goroutines` 斜率 + `127.0.0.1:6060/debug/pprof/goroutine?debug=1`（**Lab 1 / Lab 2**） |
| **接口越用越慢** | 看 F12 Network 瀑布图，一般只有 1~2 个慢接口 | 后端慢可能是 **N+1 循环打库**、**深分页空扫 40 万行**、**连接池排队**或**行锁互等死锁**，只看代码肉眼根本看不出 | Jaeger 瀑布图 + `pg_stat_statements` + `EXPLAIN (ANALYZE, BUFFERS)` + `pg_stat_activity`（**Lab 3 / Lab 4**） |
| **高并发瞬时崩溃** | 单用户浏览器不会同时发 200 个一模一样的请求 | 热点缓存过期 1 毫秒内涌入 200 并发直接击穿数据库；MQ 1 条坏消息把整条消费队列堵死；用户关页面后网关还在烧钱 | Redis `SLOWLOG` + `SafeSingleflight` + Redpanda Lag/DLQ + SSE `r.Context()` 透传（**Lab 5 / Lab 6 / Lab 7**） |

---

## 3. 总纲：7 大故障全景雷达与 10 分钟排障路由图

线上出事时，**最忌讳像无头苍蝇一样到处翻代码**。先用 30 秒看懂下面这张总控路由图，按“**宏观指标报警 → 精准定层工具 → 对应 Lab 排障剧本**”直奔真凶：

```mermaid
flowchart TD
    Alert["🚨 线上值班告警触发"] --> Check{"首先看 Grafana 宏观体征<br/>与 Jaeger 慢 Trace"}

    Check -- "go_goroutines 45° 持续上涨<br/>内存慢涨最终 OOMKill (137)" --> L1["Lab 1：Goroutine 泄漏<br/>工具：pprof /goroutine?debug=1"]
    Check -- "Jaeger 出现诡异大段空白 Gap<br/>大量 Acquire Timeout / TIME_WAIT" --> L2["Lab 2：连接池枯竭<br/>工具：pgxpool Stat / netstat / pprof"]
    Check -- "PG CPU > 85% + 列表越翻越慢<br/>Jaeger 现长条 + N+1 锯齿" --> L3["Lab 3（专项）：百万级大表慢接口<br/>工具：pg_stat_statements + EXPLAIN (ANALYZE, BUFFERS)"]
    Check -- "交易/转账偶发 500 报错<br/>日志出现 SQLSTATE 40P01" --> L4["Lab 4：慢 SQL 与交叉行锁死锁<br/>工具：pg_stat_activity + pg_blocking_pids"]
    Check -- "整点/爆款瞬间 DB QPS 暴涨 100 倍<br/>Redis 命中率断崖下跌" --> L5["Lab 5：缓存雪崩与热点击穿<br/>工具：redis-cli INFO stats / SLOWLOG"]
    Check -- "Redpanda Console Lag 直线飙升<br/>或客户投诉积分/扣款双倍到账" --> L6["Lab 6：MQ 堆积与重复消费<br/>工具：Redpanda Console (:8085) / rpk"]
    Check -- "前端早停生成但 LLM 账单暴涨<br/>或中途断连订单全丢账" --> L7["Lab 7：SSE 断连泄漏与丢账<br/>工具：网关上游并发监控 + Token 账本对账"]

    style Alert fill:#fce8e6,stroke:#d93025
    style L3 fill:#fef7e0,stroke:#f9ab00,stroke-width:2px
```

### 一键热身：先跑通 7 大实验室的 Go 自动化复现套件

在进入逐个排障剧本前，先在 Windows PowerShell 跑一遍全套套件，亲眼看看 7 种线上灾难的量化对比（纯 Go 1.23 标准库，**无需先开 Docker，3 秒出结果**）：

```powershell
Set-Location E:\workspace\golangExpert\docs\99-labs-and-reviews\labs\troubleshooting-suite
go vet ./...
go test -race -count=1 -v ./...
go run ./cmd/troubleshoot --lab=all
```

---

## Lab 1：Goroutine 泄漏（无缓冲 Channel 超时引发的慢性 OOMKill）

> **对应代码**：[internal/lab01goroutine/lab01.go](./labs/troubleshooting-suite/internal/lab01goroutine/lab01.go) ｜ **核心工具**：Grafana `go_goroutines` + `pprof /debug/pprof/goroutine?debug=1`

### 1.1 故障现象
- 某聚合查询服务上线前两天一切正常，但每隔 36 小时左右，容器就会毫无征兆地被 Kubernetes/Docker 强杀重启，退出码 **`137`（OOMKill，即内存超容器上限被 Linux 内核直接杀掉）**。
- 打开 Grafana 看板，发现 **`go_goroutines` 曲线像一条 45° 斜向上的楼梯，哪怕凌晨 3 点 QPS 降到 0 也绝不回落**；同时下游接口偶尔抖动变慢时，协程数上升斜率明显变陡。

### 1.2 常见误判（为什么新手总修不对？）
- ❌ **误判 A：“是不是 Go GC 没来得及回收？加个 `runtime.GC()` 或把容器内存从 2GB 升到 8GB 吧！”**  
  **错在哪**：处于阻塞状态的 Goroutine 及其调用栈上引用的对象都属于 **GC Root（活跃根节点）**，垃圾回收器永远不敢回收它们！加内存只是把 36 小时重启推迟到 5 天重启，治标不治本。
- ❌ **误判 B：“我明明在调用方写了 `context.WithTimeout` 啊，超时后子协程应该自动被杀掉了吧？”**  
  **错在哪**：Go **绝对没有**“从外部强杀另一个 Goroutine”的机制！`ctx.Done()` 只是一个协作通知通道；如果子协程自己没监听 `ctx.Done()`，或者卡死在无人读取的 Channel 上，它就会活到进程毁灭！

### 1.3 证据化工具命令（30 秒抓出案发代码行）

1. **启动交互式泄漏现场并挂载独立隔离 `pprof`（仅绑定 `127.0.0.1:6060`）**：
   ```powershell
   # 窗口 A：故意制造 60 个超时泄漏协程并保持 30 秒
   Set-Location E:\workspace\golangExpert\docs\99-labs-and-reviews\labs\troubleshooting-suite
   go run ./cmd/troubleshoot --pprof-hold=30s
   ```
2. **在第二个 PowerShell 窗口采集实时 Goroutine 聚类堆栈（最锋利的抓漏武器）**：
   ```powershell
   # debug=1 会按完全相同的调用栈自动合并计数，一眼揪出泄露大户！
   curl.exe "http://127.0.0.1:6060/debug/pprof/goroutine?debug=1"
   ```
   **你会立刻看到铁证（重点盯死数量异常巨大的调用栈聚类）**：
   ```text
   goroutine profile: total 66
   60 @ 0x... 0x...
   #  0x...  github.com/golangExpert/troubleshooting-suite/internal/lab01goroutine.FetchBuggy.func1+0x...
   #         .../internal/lab01goroutine/lab01.go:37
   ```
   不用猜任何一行代码——**60 个协程全都死卡在 `lab01.go` 发送结果的无缓冲通道上！**

### 1.4 根因剖析

```mermaid
sequenceDiagram
    participant Caller as 调用方 (HTTP Handler)
    participant Chan as 无缓冲 ch := make(chan string)
    participant Worker as 子协程 (慢下游 RPC)

    Caller->>Worker: go func() 启动慢查询 (耗时 15ms)
    Note over Caller: select 等待 ch 或 ctx.Done(2ms)
    Caller--xCaller: 2ms 超时触发！立刻 return ErrTimeout
    Note over Caller: 无人再读取 ch！
    Worker->>Chan: 15ms 后完成，执行 ch <- "ok"
    Note over Worker,Chan: 💀 无缓冲通道必须收发同时在场<br/>接收方已离开，子协程永久阻塞卡死！
```

查看罪魁代码（[lab01.go#L30-L49](./labs/troubleshooting-suite/internal/lab01goroutine/lab01.go#L30-L49)）：
- **祸根 1**：`ch := make(chan string)` 是无缓冲通道。调用方因 `ctx.Done()` 返回后，没有任何人会再执行 `<-ch`，子协程走到 `ch <- "ok"` 便永久挂死；
- **祸根 2**：子协程里用裸 `time.Sleep`（真实线上是传了 `context.Background()` 的下游请求），完全无视上游 `ctx` 早已取消。

### 1.5 修复验证

生产级双保险修复（[lab01.go#L55-L79](./labs/troubleshooting-suite/internal/lab01goroutine/lab01.go#L55-L79)）：
1. **容量 1 的缓冲通道 `make(chan string, 1)`**：即便调用方已走，子协程也能无阻塞投递结果并立刻结束，通道随协程一起被 GC 回收；
2. **透传 `ctx` 并监听 `<-ctx.Done()`**：上游超时后立刻止损撤退，连无用下游工作都省了（用 `time.NewTimer` + `defer timer.Stop()` 替代 `time.Sleep` / `time.After`）。

运行量化验证：
```powershell
go test -race -count=1 -v ./internal/lab01goroutine/...
go run ./cmd/troubleshoot --lab=1
```

| 指标（40 次超时请求实测） | Buggy（无缓冲 `chan` + 无视 `ctx`） | Fixed（缓冲 `chan(1)` + `select ctx`） |
| :--- | :--- | :--- |
| 运行前 Goroutine 数 | `1` | `1` |
| 运行后 Goroutine 数 | **`41`（净泄漏 `+40` 个僵尸协程）** | **`1`（净变化 `+0`，100% 回收）** |

### 1.6 架构防御原则 & AI 审计红线
- **写下 `go func()` 前必答铁律**：“这个协程在正常、报错、上游超时三种路径下，**靠什么信号一定会退出**？”
- **测试门禁**：关键异步模块在单元测试中断言 `runtime.NumGoroutine()` 回落（或引入 `go.uber.org/goleak`）纳入 CI 门禁。
- **AI 审计警觉**：凡见 AI 写出 `ch := make(chan T)` 配合 `select { case <-ctx.Done(): }`，立刻要求改成 `make(chan T, 1)` 并在发送侧监听 `ctx.Done()`（对应红线 #3）。

---

## Lab 2：连接池枯竭（HTTP `resp.Body` 未排空 + `pgxpool` 忘记 `rows.Close()`）

> **对应代码**：[internal/lab02connpool/lab02.go](./labs/troubleshooting-suite/internal/lab02connpool/lab02.go) ｜ **核心工具**：Jaeger 空白 Gap + `pgxpool.Stat()` + `pprof /goroutine?debug=1` + `Get-NetTCPConnection` / `netstat`

### 2.1 故障现象
- **场景 A（HTTP 出站连接枯竭）**：压测聚合网关时，下游服务 CPU 很闲，但网关自己很快开始报错 **`dial tcp: bind: address already in use`**（或 Windows 报 `connectex: Only one usage of each socket address is normally permitted`），服务器 **`TIME_WAIT`**（TCP 连接主动关闭方为防止旧数据包串流而将本地临时端口冻结约 60 秒的内核状态，详见[术语表](./00-glossary-and-ai-guardrails.md#03-stage-0-与线上排障高频补充术语)）连接飙到几万条。
- **场景 B（DB 连接池饥饿）**：服务刚启动前 10 分钟正常，随后所有接口突然集体卡死 5 秒后报 **`context deadline exceeded`（在 `pgxpool.Acquire` 排队超时）**。更诡异的是：**打开 Jaeger 火焰图，看到 SQL 本身只要 2ms，但进入 SQL 之前凭空空等了整整 4,990ms（空白 Gap）！**

### 2.2 常见误判
- ❌ **误判 A：“数据库连接池不够大，把 `pgxpool.MaxConns` 从 20 调成 500 吧！”**  
  **错在哪**：如果是代码漏了 `rows.Close()` 导致连接只借不还，调成 500 只不过把“5 分钟枯竭”延缓成“25 分钟枯竭”，而且 PostgreSQL 是 **Process-per-Connection**（每条连接一个 5~10MB OS 进程），500 条活跃连接瞬间把 DB 内存与上下文切换打爆！
- ❌ **误判 B：“我明明写了 `defer resp.Body.Close()` 啊，为什么 HTTP 长连接还是没复用？”**  
  **错在哪**：Go `net/http` 的 HTTP/1.1 Keep-Alive 复用有两条铁律：**① 响应体必须完整读到 `EOF` 再 `Close()`**（否则通道里还残留未读字节，Go 只能废弃重建新 TCP 连接）；**② `http.Transport.MaxIdleConnsPerHost` 默认竟然只有 `2`！** 12 并发请求回来时，多余的 10 条连接会被瞬间关掉变成 `TIME_WAIT`！

### 2.3 证据化工具命令

1. **排查本机 HTTP `TIME_WAIT` 暴涨（Windows PowerShell）**：
   ```powershell
   # 统计处于 TIME_WAIT 状态的 TCP 连接数（若飙升至数千上万，必是 HTTP 短连接或 Body 未排空）
   (Get-NetTCPConnection -State TimeWait -ErrorAction SilentlyContinue).Count
   ```
2. **排查 Go 协程是否集体卡死在 `pgxpool.(*Pool).Acquire`**：
   ```powershell
   curl.exe "http://127.0.0.1:6060/debug/pprof/goroutine?debug=1" | Select-String -Pattern "Acquire|puddle" -Context 2,4
   ```
3. **排查 PostgreSQL 当前被占满的空闲/活跃连接**：
   ```powershell
   docker exec -it gx-postgres psql -U postgres -d flashflow -c "
   SELECT state, count(*) FROM pg_stat_activity WHERE datname = current_database() GROUP BY state;"
   ```

### 2.4 根因剖析

```mermaid
flowchart LR
    subgraph HTTPBad["❌ HTTP 连接池反模式"]
        R1["默认 MaxIdleConnsPerHost = 2<br/>+ 只读前 16B 就 Close(512KB 未排空)"] --> D1["Go Transport 无法安全复用<br/>强制关闭旧连接 -> 80/80 全新建 TCP<br/>堆积海量 TIME_WAIT 耗光端口"]
    end

    subgraph DBBad["❌ DB 连接池泄漏反模式"]
        Q1["rows, err := pool.Query(ctx)<br/>借出 1 条连接"] --> E1["提前 return 分支忘记 rows.Close()"]
        E1 --> L1["连接永远滞留在应用侧不归还<br/>MaxConns=5 被偷光 -> 后续请求全卡死 Acquire！"]
    end

    style HTTPBad fill:#fce8e6,stroke:#d93025
    style DBBad fill:#fce8e6,stroke:#d93025
```

- **HTTP 侧**（[lab02.go#L121-L153](./labs/troubleshooting-suite/internal/lab02connpool/lab02.go#L121-L153)）：面对 512KB 响应体，只读 16 字节就直接 `Close()`，Go 的 `http.Transport` 无法把带有残留脏数据的 TCP 连接放回空闲池，被迫每次重建新连接（80 次请求新建 **80 条连接，复用率 0.0%**）！
- **DB 侧**（[lab02.go#L274-L296](./labs/troubleshooting-suite/internal/lab02connpool/lab02.go#L274-L296)）：在 `if i%2 == 0` 这样的早退分支里忘记关闭 `rows`，5 条连接很快全部只借不还，后续 21 个请求全部 `Acquire Timeout`！

### 2.5 修复验证

1. **HTTP 侧**：全局单例复用 `*http.Client`，显式配置 `MaxIdleConnsPerHost: concurrency * 2`，每次请求无论是否解析完整体，必先 `io.Copy(io.Discard, resp.Body)` 再 `resp.Body.Close()`；
2. **DB 侧**：`rows, err := pool.Query(ctx)` 检查 `err` 后的**第一行立刻写 `defer rows.Close()`**（且绝不在 `for` 大循环内直接 `defer`，应抽出子函数确保每轮结束立即归还）。

```powershell
go test -race -count=1 -v ./internal/lab02connpool/...
go run ./cmd/troubleshoot --lab=2
```

| 维度（80 次并发 HTTP + 30 次 DB 查询实测） | Buggy（未排空 Body / 早退忘 `Close`） | Fixed（`io.Discard` + 调优池 / `defer rows.Close()`） |
| :--- | :--- | :--- |
| HTTP 新建 TCP 连接数 / 复用率 | **80 条 / 0.0% 复用** | **12 条 / 85.0% 复用** |
| DB 连接池成功数 / 超时数 / 永久泄漏数 | 成功 `9` / **超时 `21` / 泄漏 `5/5`** | **成功 `30` / 超时 `0` / 泄漏 `0/5`** |

### 2.6 架构防御原则 & AI 审计红线
- **监控 `pgxpool.Stat()`**：将 `AcquiredConns`、`IdleConns`、`EmptyAcquireCount` 暴露到 Prometheus；只要 `AcquiredConns` 居高不下且 `EmptyAcquireCount` 上涨，立刻触发告警。
- **静态检查与 AI 审计**：启用 `golangci-lint` 的 `bodyclose` 与 `sqlclosecheck` 检查器；凡见代码里出现 `http.DefaultClient` 或局部新建 `&http.Client{}`，一律打回（对应红线 #4、#6）。

---

## Lab 3：百万级大表慢接口专项诊断（深分页 + 覆盖索引 + N+1 + `pg_stat_statements`）

> **对应代码**：[internal/lab03slowapi/lab03.go](./labs/troubleshooting-suite/internal/lab03slowapi/lab03.go) ｜ **真 PG 百万行脚本**：[scripts/lab03_million_rows.sql](./labs/troubleshooting-suite/scripts/lab03_million_rows.sql)  
> **深度解剖专题**：👉 **[01a — 百万级大表慢接口系统诊断深度解剖（含 10 分钟秒表时间线与 `EXPLAIN` 逐行精读）](./01a-million-row-slow-api-deep-dive.md)**

### 3.1 故障现象
- “我的已支付订单”分页接口在上线初期只有几万条数据时响应仅 `15ms`；半年后订单表涨到 **100 万行**，大促当晚用户往后翻页时，P99 延迟从 `35ms` 飙升到 **`1,900ms`**，PostgreSQL CPU 长期打满 90%+，甚至拖垮同一实例上的下单写接口！

### 3.2 常见误判
- ❌ **误判 A：“随便给 `user_id` 建个单列索引不就好了？”**  
  **错在哪**：单列索引既挡不住 `ORDER BY created_at DESC` 的内存重排序，又挡不住回表（`Heap Fetches`）的随机 I/O，更挡不住 **`OFFSET 40000` 空扫 4 万行**和 **Go 代码里的 N+1 循环查明细**！
- ❌ **误判 B：“线上直接执行 `CREATE INDEX idx_xxx ON orders(...)` 救急！”**  
  **错在哪**：对百万/千万大表裸跑 `CREATE INDEX` 会全程锁住整张表写入，**把“慢接口”直接升级成“全站无法下单”的 P0 事故！** 必须加 **`CONCURRENTLY`**！
- ❌ **误判 C：“去 `pg_stat_statements` 按 `mean_exec_time DESC` 找最慢的一条 SQL。”**  
  **错在哪**：只看单次平均耗时，会抓错成一天跑 1 次的后台报表，彻底漏掉每秒跑 500 次、累计吃光 DB CPU 的 **N+1 明细查询**！

### 3.3 证据化工具命令（严格按 10 分钟排障 SOP 四步取证）

1. **第 1 斧（`pg_stat_statements` 按累计耗时 `total_exec_time DESC` 抓真凶）**：
   ```powershell
   docker exec -it gx-postgres psql -U postgres -d flashflow -c "
   SELECT calls, round(total_exec_time::numeric, 2) AS total_ms,
          round(mean_exec_time::numeric, 2) AS mean_ms, left(query, 85) AS sql
   FROM pg_stat_statements ORDER BY total_exec_time DESC LIMIT 5;"
   ```
2. **第 2 斧（`EXPLAIN (ANALYZE, BUFFERS)` 盯死 Scan 类型、8KB 页数与 `Heap Fetches`）**：
   ```powershell
   # 一键在真实 gx-postgres 灌入 1,000,000 行并输出优化前/半优化/终极优化三份完整执行计划
   Set-Location E:\workspace\golangExpert\docs\99-labs-and-reviews\labs\troubleshooting-suite
   Get-Content .\scripts\lab03_million_rows.sql -Raw | docker exec -i gx-postgres psql -U postgres -d flashflow
   ```
3. **第 3 斧（离线 3 秒量化复现 N+1 + 深分页 + `pg_stat_statements` Top 3）**：
   ```powershell
   go test -race -count=1 -v ./internal/lab03slowapi/...
   go run ./cmd/troubleshoot --lab=3
   ```

### 3.4 根因剖析

```mermaid
flowchart LR
    API["GET /api/orders?page=2000"] --> C1["罪魁 1：无覆盖索引 + SELECT *<br/>触发全表 Seq Scan + 内存 Sort<br/>读取数千~数万 8KB 数据页"]
    API --> C2["罪魁 2：深分页 OFFSET 40000<br/>即使有索引也要顺序空扫并丢弃前 4 万行"]
    API --> C3["罪魁 3：盲目附带全表 COUNT(*)<br/>每翻一页再全量重扫一次"]
    API --> C4["罪魁 4：Go 循环查 order_items<br/>引发 N+1 爆炸（22 次数据库网络往返 RTT！）"]

    style C1 fill:#fce8e6,stroke:#d93025
    style C2 fill:#fce8e6,stroke:#d93025
    style C3 fill:#fce8e6,stroke:#d93025
    style C4 fill:#fce8e6,stroke:#d93025
```

本专项的四重叠加机理、Visibility Map 与 `Heap Fetches: 0` 原理、以及复合游标 `(created_at, id)` 防同一毫秒平局漏行的完整证明，请详见深度解剖子文档：**[01a — 百万级大表慢接口系统诊断深度解剖](./01a-million-row-slow-api-deep-dive.md)**。

### 3.5 修复验证（四斧齐下）

1. **线上零锁表建联合覆盖索引 + 刷新 Visibility Map**：
   `CREATE INDEX CONCURRENTLY idx_orders_cov ON orders (user_id, status, created_at DESC, id DESC) INCLUDE (amount_cents);` + `VACUUM ANALYZE orders;`
2. **用 Keyset 游标分页消灭深 `OFFSET`**：`WHERE user_id=$1 AND status=$2 AND (created_at, id) < ($3, $4) ORDER BY created_at DESC, id DESC LIMIT $5`（多查 `limit+1` 行判 `has_more`）；
3. **移除全表精确 `COUNT(*)`**；
4. **用批量查询 `WHERE order_id = ANY($1)` 彻底消灭 N+1**。

| 量化对比（`lab03slowapi` 实测） | Buggy（四罪叠加） | Fixed（四斧齐下） | 提升幅度 |
| :--- | :--- | :--- | :--- |
| 单次接口 SQL 次数 | **22 次** | **2 次** | **↓ 11 倍 RTT** |
| 扫描行数 | **240,040 行** | **61 行** | **↓ 3,935 倍** |
| 读取 8KB 数据页数（`Buffers`） | **6,062 页** | **8 页** | **↓ 758 倍 I/O** |
| 主表回表数（`Heap Fetches`） | **30,000 次** | **0 次** | **彻底清零** |

### 3.6 架构防御原则 & AI 审计红线
- **数据库变更规范**：所有上线新 SQL 必须附带 `EXPLAIN (ANALYZE, BUFFERS)` 截图（数据量须接近生产量级）；大表加索引迁移脚本强制审查 `CONCURRENTLY`。
- **AI 审计红线**：绝不放过 AI 默认写的 `LIMIT $1 OFFSET $2` + `SELECT COUNT(*)` + `SELECT *` + `for` 循环查关联表（对应红线 #6、#16、#17、#18）。

---

## Lab 4：慢 SQL 与交叉行锁死锁（`SQLSTATE 40P01`）

> **对应代码**：[internal/lab04deadlock/lab04.go](./labs/troubleshooting-suite/internal/lab04deadlock/lab04.go) ｜ **真 PG 双会话脚本**：[scripts/lab04_deadlock.sql](./labs/troubleshooting-suite/scripts/lab04_deadlock.sql)

### 4.1 故障现象
- 钱包互转或批量订单状态更新接口在高并发下偶发 HTTP 500，应用错误日志里赫然出现 PostgreSQL 经典死锁错误码：
  ```text
  ERROR: deadlock detected (SQLSTATE 40P01)
  DETAIL: Process 1421 waits for ShareLock on transaction 88921; blocked by process 1435.
          Process 1435 waits for ShareLock on transaction 88920; blocked by process 1421.
  ```
- 同时在 Grafana 上看到数据库事务延迟出现精准的 **1 秒尖刺**（因为 PostgreSQL 默认 `deadlock_timeout = 1s`，检测到环路等待满 1 秒才会强行挑一个“倒霉蛋事务”回滚解套）。

### 4.2 常见误判
- ❌ **误判 A：“加 `BEGIN ... COMMIT` 事务不就能自动解决并发冲突吗？为什么还会死锁？”**  
  **错在哪**：事务隔离保证的是 ACID，但**行锁（`FOR UPDATE` / `UPDATE`）需要按语句执行顺序逐行获取**。两个事务分别以相反顺序锁住同一对行，就会形成经典的**环路等待（Circular Wait）**死锁！
- ❌ **误判 B：“遇到 `40P01` 死锁，我在外层加个 `for i := 0; i < 3` 重试就行了，不用改 SQL！”**  
  **错在哪**：应用层重试只能作为极低概率冲突的**最后兜底**；如果不解决根因（乱序加锁），高并发下重试会让死锁冲突呈雪球般放大，每次白等 1 秒 `deadlock_timeout` 直接拖垮整个连接池！

### 4.3 证据化工具命令

1. **实时抓出是谁锁住了谁（连入 `gx-postgres` 必背排障 SQL）**：
   ```powershell
   docker exec -it gx-postgres psql -U postgres -d flashflow -c "
   SELECT pid, state, wait_event_type, wait_event,
          now() - xact_start AS xact_duration,
          pg_blocking_pids(pid) AS blocked_by_pids,
          left(query, 80) AS query_preview
   FROM pg_stat_activity
   WHERE datname = current_database() AND state <> 'idle'
   ORDER BY xact_start ASC;"
   ```
   > **读懂关键列**：`wait_event_type = 'Lock'` 且 `blocked_by_pids = '{1435}'` 直接告诉你当前进程卡在哪条锁上、凶手进程号是 `1435`！如果发现某个进程 `state = 'idle in transaction'` 且 `xact_duration` 超过几分钟，它就是没提交/没回滚的**僵尸长事务**，必须立刻查代码修事务泄漏并按需 `pg_terminate_backend(pid)` 止损！
2. **离线秒级复现 `40P01` 死锁与固定锁序根治**：
   ```powershell
   go test -race -count=1 -v ./internal/lab04deadlock/...
   go run ./cmd/troubleshoot --lab=4
   ```
3. **真实双会话 PG 演练**：参照 [scripts/lab04_deadlock.sql](./labs/troubleshooting-suite/scripts/lab04_deadlock.sql) 开两个 `psql` 窗口亲眼触发 `SQLSTATE 40P01`。

### 4.4 根因剖析

```mermaid
sequenceDiagram
    participant TX1 as 事务 A (账户 1 -> 2 转账)
    participant R1 as 行锁：Account #1
    participant R2 as 行锁：Account #2
    participant TX2 as 事务 B (账户 2 -> 1 转账)

    TX1->>R1: SELECT ... WHERE id=1 FOR UPDATE ✅ 拿到锁 1
    TX2->>R2: SELECT ... WHERE id=2 FOR UPDATE ✅ 拿到锁 2
    TX1-->>R2: 申请锁 2... ⏳ 阻塞等待 TX2 释放！
    TX2-->>R1: 申请锁 1... ⏳ 阻塞等待 TX1 释放！
    Note over TX1,TX2: 💀 Wait-For Graph 成环（TX1 -> TX2 -> TX1）<br/>1 秒后 PG 强杀一方抛出 SQLSTATE 40P01！
```

死锁成立必须同时满足四大条件，其中**工程上最容易、最彻底打破的就是“环路等待”**：只要所有事务在锁多行资源时，**严格按照同一全局顺序（例如主键 `id ASC`）加锁**，等待图就是一个有向无环图（DAG），**数学上不可能出现死锁环路**！

### 4.5 修复验证

```go
// ✅ 无论转账方向是 1->2 还是 2->1，永远先锁 min(fromID, toID)，再锁 max(fromID, toID)
// 对应 SQL：SELECT id, balance_cents FROM accounts WHERE id IN ($1, $2) ORDER BY id ASC FOR UPDATE;
firstID, secondID := fromID, toID
if firstID > secondID {
    firstID, secondID = secondID, firstID
}
```

| 指标（40 笔高并发双向互转实测） | Buggy（按入参顺序乱序加锁） | Fixed（全局 `id ASC` 固定锁序） |
| :--- | :--- | :--- |
| 成功完成转账数 | `19 / 40` | **`40 / 40`（100%）** |
| 触发 `SQLSTATE 40P01` 死锁次数 | **`21 次`（超过一半失败！）** | **`0 次`（彻底清零）** |
| 全行资金守恒（初始 200,000） | `true`（失败已回滚） | **`true`（精确无误）** |

### 4.6 架构防御原则 & AI 审计红线
- **四大防死锁铁律**：① 多行加锁必按全局主键升序 `ORDER BY id ASC FOR UPDATE`；② 事务必须短小精悍，**严禁在数据库事务内发起外部 HTTP/RPC/LLM 调用**；③ 连接池必配 `idle_in_transaction_session_timeout`（如 `10s`）自动清杀僵尸长事务；④ 批量更新多条记录前先在 Go 里把 ID 切片 `slices.Sort(ids)` 再执行。
- **AI 审计红线**：审阅任何涉及双账户转账、批量扣库存、主子表多行更新的代码，必查是否按固定全局顺序加锁（对应红线 #6）。

---

## Lab 5：缓存雪崩与热点击穿惊群（200 并发砸穿 DB & 整点集体失效）

> **对应代码**：[internal/lab05avalanche/lab05.go](./labs/troubleshooting-suite/internal/lab05avalanche/lab05.go) ｜ **核心工具**：`redis-cli INFO stats` + `redis-cli SLOWLOG GET 10` + `redis-cli --bigkeys`

### 5.1 故障现象
- **现象 A（整点雪崩）**：每天整点（如 20:00:00）大促预热缓存到期瞬间，PostgreSQL QPS 突然从 `200` 垂直拉升到 `20,000`，数据库连接池被打满，全站接口 502/504，过 2 分钟后又神奇恢复。
- **现象 B（单点热点击穿）**：某头部网红直播间刚推荐的一款爆款商品（Key: `hot:sku:1001`）缓存刚好过期，10 毫秒内涌入 200 个并发请求，数据库瞬间收到 **200 条一模一样的 `SELECT * FROM products WHERE id=1001`**，直接引发连锁超时。

### 5.2 常见误判
- ❌ **误判 A：“我在代码里加了 `singleflight.Group` 就高枕无忧了吧！”**  
  **错在哪**：如果直接把第 1 个 HTTP 请求的 `r.Context()` 透传进 `sfGroup.Do` 回调，当第 1 个用户手抖关掉网页触发 `ctx` 取消时，正在回源的 DB 查询会被当场掐断，**瞬间连坐后面排队的 199 个无辜用户集体报错 500！** 更隐蔽的是，如果返回 `*Product` 指针且调用方修改字段，还会引发多核 **Data Race**！
- ❌ **误判 B：“Redis 慢了？连上去敲个 `KEYS hot:*` 看看缓存是不是过期了！”**  
  **错在哪**：线上敲 **`KEYS *`** 会直接锁死 Redis 单线程主循环数百毫秒到数秒，**本来只是局部缓存抖动，一敲 `KEYS *` 直接变成全站雪崩！**

### 5.3 证据化工具命令

1. **安全诊断 Redis 命中率、慢命令与 BigKey（严禁 `KEYS *`！）**：
   ```powershell
   # 1. 查看缓存命中率（关注 keyspace_hits 与 keyspace_misses）与驱逐数（evicted_keys）
   docker exec -it gx-redis redis-cli INFO stats | Select-String -Pattern "keyspace_hits|keyspace_misses|evicted_keys"

   # 2. 查看最慢的 10 条 Redis 命令（抓 KEYS * / 超大 HGETALL / 复杂 Lua）
   docker exec -it gx-redis redis-cli SLOWLOG GET 10

   # 3. 安全扫描潜在 BigKey（底层用 SCAN 渐进采样，不锁死主线程）
   docker exec -it gx-redis redis-cli --bigkeys
   ```
2. **离线复现 200 并发击穿 + 500 Key 整点雪崩与 `SafeSingleflight` 修复**：
   ```powershell
   go test -race -count=1 -v ./internal/lab05avalanche/...
   go run ./cmd/troubleshoot --lab=5
   ```

### 5.4 根因剖析

```mermaid
sequenceDiagram
    participant U0 as 请求 #1 (2ms 后断连取消)
    participant U199 as 其余 199 个并发请求
    participant SF as SafeSingleflight
    participant DB as PostgreSQL

    U0->>SF: Do("hot:sku:1001") 触发唯一回源
    U199->>SF: 同 Key 并发到达 -> 挂起等待 c.done
    Note over SF,DB: 后台协程用 context.WithoutCancel(ctx)<br/>+ 独立 200ms 超时查询 DB（仅 1 次！）
    U0--xSF: 2ms 后请求 #1 主动取消离开（仅自己返回 err）
    DB-->>SF: 15ms 后查回 Product（值拷贝 + 带随机 Jitter TTL 写缓存）
    SF-->>U199: 其余 199 个请求全部拿到安全值拷贝 ✅
```

- **整点雪崩根因**：批量预热时给 500 个商品全部设置了死板的固定 `60 * time.Second` TTL，导致 60 秒整时 500 个 Key 在**同一秒钟集体死亡**；
- **热点击穿根因**：裸 Cache-Aside 在 Cache Miss 到 DB 写回缓存的 15ms 窗口期没有任何并发合并保护，200 个协程一拥而上把数据库砸穿。

### 5.5 修复验证

1. **防雪崩**：所有缓存写入强制叠加随机抖动 `ttl = baseTTL + rand.Int64N(maxJitter)`（[lab05.go#L219-L225](./labs/troubleshooting-suite/internal/lab05avalanche/lab05.go#L219-L225)）；
2. **防击穿（`SafeSingleflight`）**：合并同一 Key 并发回源为 1 次，回调内使用 **`context.WithoutCancel(ctx)` + 独立短超时**，并以**结构体值拷贝**返回结果（[lab05.go#L78-L115](./labs/troubleshooting-suite/internal/lab05avalanche/lab05.go#L78-L115)）。

| 场景实测（`lab05avalanche`） | Buggy（固定 TTL + 裸 Cache-Aside） | Fixed（TTL Jitter + `SafeSingleflight`） |
| :--- | :--- | :--- |
| 200 并发击穿热点 Key 的 DB 回源次数 | **200 次（100% 穿透）** | **1 次（降低 200 倍，且首请求取消不连坐其余 199 人！）** |
| 500 个预热 Key 的失效分布 | **全部 500 个在同 1 秒死亡** | **平滑分散到 30 个不同秒桶** |

### 5.6 架构防御原则 & AI 审计红线
- **缓存三防黄金组合**：防穿透（参数校验 + 短 TTL `__NULL__` 占位）+ 防击穿（`SafeSingleflight`）+ 防雪崩（TTL 随机抖动 + 多级本地缓存/熔断降级）。
- **AI 审计红线**：审阅缓存代码时盯死四处：① 有无 `KEYS *`；② 有无无抖动固定 TTL 或 `TTL=0` 永不过期；③ `singleflight` 有无裸传请求 `ctx` 与返回可变指针；④ 写操作顺序是否为“先更新 DB，再删缓存”（对应红线 #7、#19、#20、#21）。

---

## Lab 6：MQ 消费堆积（毒丸队头阻塞）与重复消费双倍扣款

> **对应代码**：[internal/lab06mqlag/lab06.go](./labs/troubleshooting-suite/internal/lab06mqlag/lab06.go) ｜ **核心工具**：Redpanda Console (`http://localhost:8085`) + `rpk group describe`

### 6.1 故障现象
- **现象 A（Consumer Lag 直线飙升）**：大促期间 Redpanda Console (`:8085`) 上 `order.paid` Topic 的 **Consumer Lag（消费堆积，即最新 Offset 减去已提交 Offset）** 突然像电梯一样垂直上涨，消费者 CPU 却很低，日志里每秒疯狂刷屏同一条报错：`invalid character 'B' looking for beginning of value`！
- **现象 B（客户投诉双倍扣款/发双倍积分）**：排查期间运维重启了一次消费者容器（触发 Consumer Group **Rebalance**），结果几笔订单的积分/扣款竟然被重复执行了两次！

### 6.2 常见误判
- ❌ **误判 A：“消费太慢了，把消费者实例从 2 台紧急扩容到 20 台吧！”**  
  **错在哪**：① Kafka/Redpanda 单 Consumer Group 的**最大并行度 = Partition 数量**，如果 Topic 只有 4 个 Partition，扩到 20 台会有 16 台彻底闲置；② 更致命的是，如果是 **1 条格式损坏的“毒丸消息（Poison Pill）”**卡在 Partition 0 无限重试，你扩到 100 台也照样卡死！
- ❌ **误判 B：“我开了 Kafka 自动提交 Offset（AutoCommit）还不行吗？为什么还会丢单或重复？”**  
  **错在哪**：默认 AutoCommit 每 5 秒不管你业务成没成功就自动把 Offset 往前推——进程崩了直接**永久丢单**；而关了 AutoCommit 改为“先处理再手动 Commit”后，如果处理完刚要 Commit 时进程崩溃/Rebalance，消息一定会再次投递（**At-least-once**）——**消费端如果不做幂等，就必然双倍扣款！**

### 6.3 证据化工具命令

1. **查看真实 Redpanda 消费组 Lag 与卡死的分区（需启动 `infra` 的 `mq` Profile）**：
   ```powershell
   # 方法 1：打开浏览器零基础可视化面板
   # http://localhost:8085 -> Topics / Consumer Groups -> 查看各 Partition 的 Current Offset 与 Lag

   # 方法 2：PowerShell 命令行直查消费组精确 Lag
   docker exec -it gx-redpanda rpk group list
   docker exec -it gx-redpanda rpk group describe <group-name>
   ```
2. **离线复现“毒丸队头阻塞 + Rebalance 重投双扣”与“DLQ + 幂等去重表”修复**：
   ```powershell
   go test -race -count=1 -v ./internal/lab06mqlag/...
   go run ./cmd/troubleshoot --lab=6
   ```

### 6.4 根因剖析

```mermaid
flowchart LR
    subgraph Buggy["❌ Buggy 消费者：队头阻塞 + 无幂等"]
        M0["Offset 0..4<br/>正常消费"] --> P5["Offset 5 💀 毒丸 JSON<br/>无限 while 重试死磕！"]
        P5 -. "永远不 Commit Offset" .-> M6["Offset 6..19（14 条正常订单）<br/>全部被堵死，Lag=15 持续堆积！"]
        R1["Rebalance 重投 Offset 0..2"] --> D1["无去重表 -> 3 笔订单被双倍扣款！"]
    end

    subgraph Fixed["✅ Fixed 消费者：DLQ 移出主车道 + 幂等去重"]
        F0["收到消息 -> 查幂等去重表<br/>(INSERT ON CONFLICT DO NOTHING)"] --> F1{"解析/业务校验"}
        F1 -- "不可恢复毒丸错" --> DLQ["附带 Topic/Partition/Offset/Reason<br/>投递至 DLQ Topic -> 提交原 Offset"]
        F1 -- "正常消息（非重复）" --> OK["业务落库成功 -> 手动 Commit Offset<br/>Lag 清零，零重复扣款 ✅"]
    end

    style Buggy fill:#fce8e6,stroke:#d93025
    style Fixed fill:#e6f4ea,stroke:#1e8e3e
```

- **队头阻塞（Head-of-Line Blocking）**：就像单车道高速收费站头车抛锚死不拖走，1 条无法反序列化的坏消息堵住了后面 14 笔完全正常的订单！
- **无幂等重投灾难**：分布式消息队列的工业界唯一真理是 **`业务级精确一次 = At-least-once + 消费者幂等`**，绝不能幻想 MQ “永远只投递一次”。

### 6.5 修复验证

| 维度（20 条分区流 + 1 条毒丸 + 3 条重投实测） | Buggy（无限重试 + 无幂等） | Fixed（DLQ 隔离 + 幂等去重表） |
| :--- | :--- | :--- |
| 已提交 Offset / 剩余堆积 Lag | Offset `5` / **Lag `15`（彻底卡死）** | **Offset `20` / Lag `0`（全部排空）** |
| 死信队列（DLQ）隔离记录 | `0`（毒丸堵死主车道） | **`1` 条（精准留存原 Offset `5` 与报错原因）** |
| 重复扣款笔数 / 最终实扣金额 | **双扣 `3` 笔**（仅处理前 5 笔却扣 `8,000` 分） | **`0` 笔双扣（19 笔合法订单精确扣 `19,000` 分）** |

### 6.6 架构防御原则 & AI 审计红线
- **`franz-go` 生产三件套**：强制 `kgo.DisableAutoCommit()`、`kgo.BlockRebalanceOnPoll()`、`OnPartitionsRevoked` 钩子；严格区分**临时故障（有限次指数退避重试）**与**永久毒丸（立刻转带原错元数据的 DLQ 并提交 Offset）**。
- **消费者幂等落盘**：在同一个本地数据库事务内完成“插入 `consumed_events(event_id PRIMARY KEY) ON CONFLICT DO NOTHING` + 业务变更”，天然防御任何重复投递（对应红线 #9、#25、#26）。

---

## Lab 7：SSE 流式代理断连泄漏与丢账止损（AI 网关专属高发灾难）

> **对应代码**：[internal/lab07sseleak/lab07.go](./labs/troubleshooting-suite/internal/lab07sseleak/lab07.go) ｜ **项目实战对照**：[projects/03-aethergate/docs/architecture.md](../../projects/03-aethergate/docs/architecture.md)

### 7.1 故障现象
- 上线自研 LLM Gateway 后，运维在月底对账时大吃一惊：
  1. **信用卡账单比内部计费账本贵了 35%！** 大量前端用户在 AI 刚吐出前 3 个字时就点了“停止生成”或直接关掉浏览器标签页，但上游 OpenAI/Claude 却依然慢悠悠把剩下 2,000 个 Token 全生成完并按全量扣钱；
  2. 更惨的是，那些用户中途点“停止”的请求，在网关内部账本里的记账金额竟然是 **`0`**（白白替用户垫付了上游费用）！
  3. 部分用户还反馈“AI 回复卡住 15 秒不动，最后啪一下整段甩出来，或者聊到第 30 秒突然断流报错”。

### 7.2 常见误判
- ❌ **误判 A：“前端都关网页了，Go 网关的 Handler 应该自动就停了吧？”**  
  **错在哪**：如果网关调上游 LLM 时写了 `http.NewRequestWithContext(context.Background(), ...)`（或者没检查 `w.Write` 返回错误就继续读 `upResp.Body`），客户端断连的取消信号就彻底断在网关门口，上游 LLM 毫不知情继续狂烧 Token！
- ❌ **误判 B：“给代理 `*http.Client` 配个 `Timeout: 30 * time.Second` 保安全，总没错吧？”**  
  **错在哪**：`http.Client.Timeout` 涵盖**从发请求到读完最后一个流式字节的总时长**！LLM 深度思考输出一篇长文常常需要 45~90 秒，30 秒硬超时会直接把正常对话生生腰斩！流式代理只能配 **`Transport.ResponseHeaderTimeout`** 管控首字响应等待（TTFT），把整条流的取消权交给 `r.Context()`！
- ❌ **误判 C：“流结束后顺手用 `r.Context()` 往 PostgreSQL 写一条计费账单不就行了？”**  
  **错在哪**：当用户中途断连离开时，`r.Context()` **已经处于 `Canceled` 状态**！你拿着一个已死亡的 Context 去调数据库或 Redis 回补 TPM 配额，驱动会立刻返回 `context canceled` 拒绝执行，导致**100% 丢账 + 限流配额永久漏扣**！

### 7.3 证据化工具命令

1. **模拟客户端提前断连并观察网关日志与账单（针对项目三 `AetherGate` `:8083`）**：
   ```powershell
   # 启动 AetherGate 后，用 --max-time 0.4 模拟前端收到前几个字后立刻断连
   curl.exe -N --max-time 0.4 -X POST "http://localhost:8083/v1/chat/completions" `
     -H "Authorization: Bearer sk-aethergate-demo" `
     -H "Content-Type: application/json" `
     -d '{"model":"gpt-4o-mini","stream":true,"messages":[{"role":"user","content":"写一篇长文"}]}'
   ```
   随后核对网关计费账本与上游 `mockllm` (`:8084`) 日志，验证上游是否在 50ms 内收到 `context canceled` 止损且部分 Token 已入账。
2. **离线秒级复现“前端收 3 字离开 → 上游白烧 30/30 且记账失败”vs“毫秒止损 + `WithoutCancel` 精准记账”**：
   ```powershell
   go test -race -count=1 -v ./internal/lab07sseleak/...
   go run ./cmd/troubleshoot --lab=7
   ```

### 7.4 根因剖析

```mermaid
sequenceDiagram
    participant Browser as 前端浏览器 (EventSource)
    participant GW as Go LLM Gateway
    participant LLM as 上游计费 LLM (30 Tokens)
    participant Ledger as PG 账本 & Redis TPM

    Browser->>GW: POST /v1/chat/completions (stream=true)
    GW->>LLM: NewRequestWithContext(r.Context(), ...) ✅ 绑定取消链
    loop 逐帧透传 (bufio.Reader + SetWriteDeadline + Flush)
        LLM-->>GW: data: token-1..3
        GW-->>Browser: 立刻 Flush 透传（X-Accel-Buffering: no）
    end
    Browser--xGW: 收到第 3 个 Token 后关闭页面！r.Context() 瞬间取消
    GW--xLLM: 上游连接立刻掐断！停止生成剩余 27 个 Token（止损 90%！）
    GW->>Ledger: context.WithTimeout(context.WithoutCancel(r.Context()), 2s)<br/>精准落盘 3 Tokens = 150 MicroUSD ✅
```

同时记住流式代理另外 3 个必防暗坑：
1. **禁用默认 `bufio.NewScanner`**：默认 64KB 缓冲上限遇到大段 Markdown/工具返回 JSON 帧会直接报 `token too long` 断流，必须使用 **`bufio.Reader`**；
2. **响应头必加 `X-Accel-Buffering: no`** + 每帧调用 **`http.ResponseController.Flush()`** 与 **`SetWriteDeadline`**，防止 Nginx 攒成一整坨返回或慢客户端撑爆网关内存；
3. **费用一律用 `int64 MicroUSD`（微美元整数）**，彻底消灭 `float64` 账单漂移。

### 7.5 修复验证

| 维度（前端收 3/30 Token 后断连实测） | Buggy（`Background` 调上游 + `r.Context()` 记账） | Fixed（透传 `r.Context()` + `WithoutCancel` 记账） |
| :--- | :--- | :--- |
| 前端实际收到 Token 数 | `3` | `3` |
| 上游 LLM 实际燃烧 Token 数 | **`30 / 30`（白烧 27 个，浪费 90%！）** | **`3 / 30`（毫秒级掐断止损！）** |
| 账本写入失败次数 / 落盘微美元 | **失败 `1` 次 / `0 MicroUSD`（全丢账！）** | **失败 `0` 次 / `150 MicroUSD`（精准入账）** |

### 7.6 架构防御原则 & AI 审计红线
- **两阶段 Context 哲学**：① **主链路（向上游拉流）严格绑定 `r.Context()`**，客户端一走立刻止损；② **收尾副作用（计费落盘、TPM 配额回补、Agent 终态保存）必须切到 `context.WithoutCancel(r.Context())` + 独立短超时（如 `2~3s`）**！
- **AI 审计红线**：审阅任何 SSE / LLM 代理代码，必查：① 有无短全局 `http.Client.Timeout`；② 有无 `bufio.NewScanner`；③ 有无 `X-Accel-Buffering: no` 与 `Flush()`；④ 断连收尾是否误用已取消的 `r.Context()`（对应红线 #16、#40、#41）。

---

## 4. 排障架构权衡与总验收

### 4.1 排障策略权衡：先止血，再根治

| 紧急程度 | 第一时间止血动作（T+0 ~ T+5 分钟） | 后续彻底根治动作（复盘后落地） |
| :--- | :--- | :--- |
| **P0 全站雪崩 / DB CPU 100%** | 入口限流降级、切读从库/临时静态兜底、对僵尸锁进程温和取消当前慢 SQL（`pg_cancel_backend(pid)`）或强行断开僵尸事务连接释放锁（`pg_terminate_backend(pid)`） | 补齐覆盖索引 + Keyset 分页 + `SafeSingleflight` + 固定锁序，并用压测量化复测 |
| **慢性泄漏（协程/连接/内存缓涨）** | **严禁立刻无脑重启毁尸灭迹！** 先花 30 秒把 `pprof` 的 `goroutine` 和 `heap` 快照抓下来存档，再滚动重启止血 | 对照抓到的调用栈定位泄漏代码行，补齐零泄漏单测并纳入 CI `-race` 门禁 |
| **MQ 毒丸阻塞 Lag 持续攀升** | 通过 Console/工具识别卡死 Offset 与毒丸内容，按应急开关跳过或手动转存隔离 | 落地分级重试 + 自动 DLQ + 消费端幂等去重表，补齐 Lag 斜率告警 |

### 4.2 动手实验总验收清单

请在本地终端逐项跑通并勾选：
- [ ] 在 `labs/troubleshooting-suite` 下执行 `go vet ./...` 与 `go test -race -count=1 -v ./...` 全部 7 个实验室 **0 警告、0 竞态、100% PASS**；
- [ ] 执行 `go run ./cmd/troubleshoot --lab=all` 亲眼核对 7 组 Buggy vs Fixed 量化指标；
- [ ] 执行 `go run ./cmd/troubleshoot --pprof-hold=30s`，并在另一个 PowerShell 窗口用 `curl.exe "http://127.0.0.1:6060/debug/pprof/goroutine?debug=1"` 亲手抓出 60 个卡死协程；
- [ ] （已启动 Docker `core` Profile 时）运行 `scripts/lab03_million_rows.sql` 对 100 万行真实 PostgreSQL 表验证 `Parallel Seq Scan` → `Index Only Scan (Heap Fetches: 0)` 的千倍跃迁。

---

## 5. 架构师综合排障思考题（Check Your Understanding）

1. **复合案情推演（一鱼两吃）**：线上某个“用户积分流水导出”接口，每隔几天就会引发服务 OOMKill（退出码 137），且期间数据库 CPU 也会短时冲到 90%。你抓了 `pprof -inuse_space` 发现 `pgx.CollectRows` 吃掉了 1.4GB 内存，同时在 `pg_stat_statements` 里看到一条 `SELECT * FROM point_logs WHERE user_id=$1 ORDER BY created_at DESC`（无 `LIMIT`）排在 `total_exec_time` 第一名。请给出完整的“应用层 + 数据库层”联合根治方案。
2. **线上死锁救火红线**：值班时发现大量订单更新报错超时，`pg_stat_activity` 显示 `pid=9021` 处于 **`idle in transaction`** 状态已持续 14 分钟，且 `pg_blocking_pids` 显示有 60 个业务进程全被 `9021` 堵住！除了立刻清理该会话止血外，你应该去 Go 代码里重点排查哪 3 种高频编码失误？如何在数据库层建立“永不复发”的自动护栏？
3. **LLM Gateway 故障权衡**：假设用户发起一次流式对话，上游 Provider A 已经成功返回 `HTTP 200` 并向前端吐出了前 5 个字 `"根据公司财"`，此时 Provider A 突然网络中断！有人提议：“网关赶紧自动 Fallback 到备用 Provider B 重新生成并接着吐字，让用户无感知！”作为资深架构师，你同意这个方案吗？为什么？

<details>
<summary>点击展开：架构师参考分析思路（建议先独立思考 3 分钟再对照）</summary>

1. **积分流水导出 OOM + DB 过载联合根治**：
   - **应用层根因与修复**：一次性 `CollectRows` 把大用户几十万行流水全加载进 Go 内存直接撑爆 `mem_limit`！必须改为 **Keyset 游标分批流式导出**（每批 `LIMIT 1000`，边读边通过 `http.ResponseWriter` 流式写 CSV/JSONL 并 `Flush`，内存恒定保持 `O(batchSize)` 仅几 MB），同时配齐 `GOMEMLIMIT`（容器内存上限的 85%）；
   - **数据库层根因与修复**：去掉 `SELECT *`，只查导出必需列；通过 `CREATE INDEX CONCURRENTLY` 建联合覆盖索引 `(user_id, created_at DESC, id DESC) INCLUDE (...)`，每批使用 `(created_at, id) < ($2, $3)` 精准翻页，把数据库扫描页数和回表降到最低，并考虑将超大导出转为**异步作业队列任务（Lab/Stage 4 模式）**离线生成文件后通知下载。
2. **`idle in transaction` 僵尸长事务排查与护栏**：
   - **Go 代码 3 大高频失误**：① `tx, err := pool.Begin(ctx)` 后忘记紧跟 `defer tx.Rollback(ctx)`，中间遇到 `if err != nil { return err }` 早退导致事务既没 Commit 也没 Rollback，连接带着打开的锁回池或挂着；② 在 `tx` 事务内部发起了未设超时的外部 HTTP/gRPC/LLM 调用，把数据库锁拖成了慢网络等待；③ GORM 事务闭包内误用外层全局 `db` 或漏处理 `panic`。
   - **数据库自动护栏**：在 PostgreSQL 或连接池连接参数强制配置 **`idle_in_transaction_session_timeout = '10s'`** 与 **`statement_timeout = '5s'`**，一旦事务空闲超过 10 秒由 PG 内核强制断开回收锁，彻底杜绝单点僵尸事务拖垮整库和阻塞 `Autovacuum`。
3. **首字节后严禁自动 Fallback 拼接残句**：
   - **绝对不同意！** 一旦网关已经向前端吐出了 `HTTP 200` 与 `"根据公司财"`，若中途静默切换 Provider B 从头重新生成，前端页面上就会拼出一句前后割裂、语义错乱的缝合怪回复（`"根据公司财您好，根据公司2025年财务..."`），并且重复消耗双倍输入 Token 费！
   - **正确架构边界**：**自动 Fallback 仅允许发生在首字节（TTFT / `HTTP 200` 响应头）发出之前**（例如上游返回 429/502/503 或建连/首字超时）。一旦首字节已经发出后中途断流，网关必须立刻向前端发送明确的 SSE 错误事件帧并安全结束流、对已吐出的部分 Token 用 `context.WithoutCancel` 精准记账，由前端展示“生成中断，点击重试”按钮把重试决策权交还用户。

</details>

---

## 下一站导航

- 回到术语字典与 18 条一键复制 AI 红线：[00 — 全阶段架构术语速查表 & AI 红线约束手册](./00-glossary-and-ai-guardrails.md)
- 深入百万级大表慢接口每一步细节：[01a — Lab 3 深度解剖：百万级大表慢接口系统诊断专项](./01a-million-row-slow-api-deep-dive.md)
- 12 道 AI 生成 Go 代码抓虫审计实战：[02 — 上篇（Case 01–06）](./02-ai-generated-go-code-reviews.md) · [02b — 下篇（Case 07–12）](./02b-ai-code-reviews-security-distributed-ai.md)
- 毕业总评大考：[03 — 资深架构师系统设计综合自测题库与 L1–L4 能力评估表](./03-senior-architect-self-assessment.md)
