# 01 — `net/http` 底层原理、连接池复用与优雅停机

> **所属阶段**：Stage 2A（现代 Go 后端工程化起步）  
> **建议学习时长**：3 ~ 4 小时  
> **前置阅读**：
> - [05 — Goroutine 与 GMP 调度器](../01-go-internals/05-goroutine-and-gmp-scheduler.md)
> - [08 — `context.Context` 全链路取消与防 Goroutine 泄漏铁律](../01-go-internals/08-context-propagation-and-lifecycle.md)
> - [本机 Docker 基础设施操作指南](../../infra/README.md)  
> **下一篇**：[02 — 从 `net/http` 到 Gin 生产架构、Clean Architecture 与手动依赖注入](./02-gin-production-architecture.md)  
> **配套实验**：[Mini-Lab 1 — 纯标准库 `net/http` 服务、连接池复用与优雅停机](./labs/lab01-stdlib-http-server/README.md)

---

## 1. 学习目标（学完本篇你能做到什么？）

- [ ] 能够从 TCP 三次握手与 HTTP/1.1 Keep-Alive 讲起，说清 Go `net/http` 的**“一连接一 Goroutine + 底层 netpoller 非阻塞多路复用”**模型，彻底告别“同步写法等于低并发”的前端思维定式。
- [ ] 能够使用 Go 1.22+ 纯标准库 `http.ServeMux`、`http.Handler` 与自定义 `statusRecorder`（保留 `http.Flusher` / `Unwrap()`），手写一套具备 RequestID、结构化日志、Panic 恢复和 Context 超时控制的洋葱中间件服务。
- [ ] 能够画出 `http.Server` 四大超时（`ReadHeaderTimeout` / `ReadTimeout` / `WriteTimeout` / `IdleTimeout`）的时间轴边界，并能用标准库 **`net/http/httptrace`**（Go 内置的 HTTP 连接生命周期观测钩子，可监听底层究竟是新建了 TCP 连接还是复用了旧连接）量化复现并修复 **`http.Client` 忘记关闭或未排空 `resp.Body` 导致的连接复用失效与泄漏**。
- [ ] 能够独立实现监听 `SIGINT` / `SIGTERM` 的**优雅停机（Graceful Shutdown）**，确保线上滚动发布或按下 `Ctrl+C` 时不腰斩在途请求，并能一眼审出 AI 生成 HTTP 代码中的 5 大隐蔽生产隐患。

---

## 2. TS / Python 心智对照（从你已知的世界切入）

> **一句话建立直觉**：在 Node.js（Express/Koa）里，整个 HTTP 服务像一位**手速极快的单人前台接待员（Event Loop）**，靠不停切回调同时照顾成千上万客人，但绝不能被任何同步计算卡住；而在 Go 的 `net/http` 里，每来一条 TCP 连接，Go 都会立刻派一名**极轻量的专属服务员（Goroutine，初始栈仅 2KB）**全程一对一招待——你用最直白的同步顺序代码写业务，而 Go 运行时在底层偷偷通过操作系统网络事件轮询器帮你把“等待网络读写”的空档全切换去服务其他连接，从而做到**“同步代码的阅读体验 + 异步非阻塞的高并发吞吐”**！

| 后端 HTTP 核心维度 | TypeScript / Node.js（Express / Koa） | Python（FastAPI / Uvicorn） | Go 标准库（`net/http` 核心心智） |
| :--- | :--- | :--- | :--- |
| **并发连接模型** | 单线程 Event Loop + `libuv` 异步 I/O | `asyncio` 单线程事件循环（多核需靠多进程 Worker） | **一连接一 Goroutine** + 运行时 `netpoller`（Linux `epoll` / Windows `IOCP`）+ 多核 GMP 调度 |
| **Web 框架定位** | 必须依赖 Express/Koa/NestJS 才好写路由 | 必须依赖 FastAPI/Django + ASGI/WSGI 服务器 | **标准库 `net/http` 本身就是工业级高性能服务器**（Go 1.22+ 连路径参数都原生内置了） |
| **中间件模型** | `async (ctx, next) => { ... await next(); ... }` | ASGI Middleware / FastAPI Depends | **高阶函数包装 `func(http.Handler) http.Handler`**，天然形成标准洋葱模型 |
| **HTTP 客户端** | `fetch()` / `axios`（底层连接池隐藏在运行环境里） | `requests.Session()` / `httpx.AsyncClient` | **`*http.Client` + `*http.Transport` 必须全局复用**，且响应体 `resp.Body` 必须显式排空并 `Close()` |
| **服务平滑重启** | PM2 / `server.close()` 配合信号监听 | Uvicorn 接收 `SIGTERM` 排空请求 | `signal.NotifyContext` + `srv.Shutdown(shutdownCtx)` 显式掌控停机超时预算 |

---

## 3. 核心原理深度剖析

### 3.1 先补一课零基础网络底盘：TCP 连接与 HTTP/1.1 Keep-Alive

在写后端服务前，必须先把**“一次 HTTP 请求”**和**“一条 TCP 连接”**这两个概念彻底分清楚：

- **TCP 连接（Transmission Control Protocol，传输控制协议）**：你可以把它想象成浏览器和服务器之间**打通的一通电话**。打通这通电话并不免费——双方必须先完成**三次握手（3-Way Handshake）**（“喂听得到吗？” → “听得到，你听得到我吗？” → “听得到，开聊！”），如果开启了 HTTPS（TLS），还要再多 1~2 轮加密密钥协商，动辄耗时几十毫秒。
- **短连接（HTTP/1.0 时代）**：聊完一句话（发完 1 个 HTTP 请求、收完响应）立刻挂电话；1 秒钟请求 5000 次，就要拨号挂断 5000 次！不仅 CPU 全浪费在握手加密上，操作系统里还会堆积大量处于 **`TIME_WAIT` 状态**（挂电话后系统为了防迟到数据包而保留 1~2 分钟的冷却占位）的临时端口，瞬间把服务器的**文件描述符（File Descriptor，简称 FD，操作系统给每个打开的网络连接/文件分配的编号）**耗尽，新请求全部报 `Cannot assign requested address`！
- **持久连接（HTTP/1.1 Keep-Alive，默认开启）**：拨通一次电话后不挂断，沿着**同一条 TCP 连接**连续发第 1、第 2、第 100 个 HTTP 请求，等闲置超过设定时间（如 60 秒）再挂断！

```mermaid
sequenceDiagram
    participant C as 客户端 (http.Client)
    participant S as Go 服务端 (net/http)

    Note over C,S: 阶段一：建立 1 条 TCP 长连接（仅握手一次）
    C->>S: TCP 三次握手 (SYN / SYN-ACK / ACK)

    Note over C,S: 阶段二：同一条 TCP 连接连续复用（Keep-Alive）
    C->>S: HTTP 请求 #1 (GET /api/v1/items)
    S-->>C: HTTP 响应 #1 (200 OK, Content-Length: 128)
    C->>S: HTTP 请求 #2 (GET /api/v1/items/item-1)
    S-->>C: HTTP 响应 #2 (200 OK, Content-Length: 64)

    Note over C,S: 阶段三：空闲超过 IdleTimeout（如 60s）
    S--xC: 服务端关闭空闲 TCP 连接，回收 Goroutine 与 FD
```

> **架构直觉**：理解了 Keep-Alive，你就瞬间明白后面 3.6 节的终极真理——**为什么 `http.Client` 不排空 `resp.Body` 会毁掉连接复用？** 因为同一条 TCP 连接是连续的字节流管道，如果第 1 个响应还剩一半字节留在管道里没读走，客户端就没法在这条管道上直接读第 2 个响应（两个响应的字节会混成一团乱码！），`net/http` 别无选择，只能把这条宝贵的 TCP 长连接直接销毁重拨！

---

### 3.2 破除前端最大误解：Go `net/http` 为什么“一连接一 Goroutine”反而极快？

很多熟悉 Node.js 的前端工程师第一次听说 Go `net/http` 是 **“每来一条 TCP 连接就 `go c.serve(connCtx)` 启一个 Goroutine”**，第一反应往往是：*“啊？那如果同时有 5 万个长连接在线，开 5 万个协程不就把电脑卡死了吗？”*

让我们顺着 Go 标准库 `net/http/server.go` 的真实主循环看一眼真相：

```go
// Go 标准库 net/http/server.go 核心脉络（精简示意）
func (srv *Server) Serve(l net.Listener) error {
    for {
        rw, err := l.Accept() // 1. 主循环阻塞等待新 TCP 连接进来
        if err != nil {
            // ... 处理临时错误或服务关闭 ...
        }
        c := srv.newConn(rw)
        go c.serve(connCtx)   // 2. 为这条连接启动一个专属 Goroutine！
    }
}
```

它之所以能轻松扛住 10 万级并发连接而不卡死，背后靠的是你在 Stage 1 `05` 篇学过的 **GMP 调度器** 与操作系统 **网络轮询器（Netpoller）** 的无缝配合：

```mermaid
flowchart TD
    Acc["主 Goroutine: listener.Accept()"] -- "每接入 1 条 TCP 连接" --> G1["连接 Goroutine G1"]
    Acc --> G2["连接 Goroutine G2"]
    Acc --> Gn["连接 Goroutine Gn (第 50,000 条)"]

    G1 -- "读取请求：网络数据还没到" --> NP["Go Runtime Netpoller<br/>(Linux epoll / Windows IOCP / macOS kqueue)"]
    NP -- "挂起 G1（不占 OS 线程！仅占 ~2KB 栈内存）" --> P["P + OS 线程 M 立即切换执行就绪的 G2！"]
    NP -- "网卡收到 G1 的数据，内核触发就绪事件" --> Ready["把 G1 放回 P 的本地就绪队列"]
    Ready --> Handler["G1 恢复执行你的 Handler 业务代码"]
```

核心原理只有三句话：
1. **内存极省**：一个操作系统线程默认占 1MB~8MB 栈内存，开 5 万个线程内存当场爆炸；而一个 Goroutine 初始栈只有 **2KB**，5 万个空闲 Keep-Alive 连接只占 ~100MB 内存！
2. **绝不浪费 OS 线程**：当你的代码写 `io.ReadAll(r.Body)` 等客户端发数据时，Go 运行时会自动把这个 Goroutine 从 CPU 线程（M）上**摘下来交给 Netpoller 托管**，CPU 线程立刻毫秒不差地去跑其他有活干的 Goroutine。
3. **写起来无比清爽**：你完全不需要写嵌套回调，也没有 JS/Python 里“传染性 `async/await`（函数染色问题）”，所有并发切换由 Go 运行时在底层全自动透明完成！

---

### 3.3 `http.Handler` 接口的极简美学与 Go 1.22+ `http.ServeMux`

整个 Go Web 生态（包括下一篇要学的 Gin、标准库中间件、OpenTelemetry 埋点库）全部建立在一个**只有一个方法的微型接口**之上：

```go
package http

type Handler interface {
    ServeHTTP(ResponseWriter, *Request)
}
```

- **`w http.ResponseWriter`**：代表“往客户端写回 HTTP 响应的接口”（注意它是接口，本身已经自带指针语义，所以签名里**绝不加 `*`**）。
- **`r *http.Request`**：代表“客户端发来的完整请求结构体”（包含 Method、URL、Header、Body 以及最关键的请求级 Context：`r.Context()`，因为结构体很大所以传指针 `*http.Request`）。

#### 为什么一个普通函数能当 `http.Handler` 用？—— `http.HandlerFunc` 适配器

很多新手刚看 Go 代码会迷惑：`func(w http.ResponseWriter, r *http.Request)` 只是一个函数，怎么就实现了 `http.Handler` 接口？秘诀就在标准库这 **3 行教科书级的函数类型定义**：

```go
// HandlerFunc 是一个函数类型
type HandlerFunc func(ResponseWriter, *Request)

// 给这个函数类型本身挂上一个 ServeHTTP 方法！
// 只要你把普通函数强转成 http.HandlerFunc(myFn)，它瞬间就实现了 http.Handler 接口！
func (f HandlerFunc) ServeHTTP(w ResponseWriter, r *Request) {
    f(w, r)
}
```

#### Go 1.22+ 现代 `http.ServeMux`：终于告别“连路径参数都要装框架”的时代

在 Go 1.22 之前，标准库路由器 `ServeMux` 不支持区分 `GET`/`POST`，也不支持 `/items/{id}` 路径参数。从 **Go 1.22+** 起，标准库路由器发生了质的飞跃：

```go
mux := http.NewServeMux()

// 1. 直接在模式前写 HTTP 方法（若客户端用错方法，自动返回 405 Method Not Allowed + Allow 头！）
mux.HandleFunc("GET /api/v1/items", listItemsHandler)
mux.HandleFunc("POST /api/v1/items", createItemHandler)

// 2. 原生路径通配符 {id}，通过 r.PathValue("id") 零开销取出！
mux.HandleFunc("GET /api/v1/items/{id}", func(w http.ResponseWriter, r *http.Request) {
    id := r.PathValue("id")
    // ...
})

// 3. 精确匹配末尾 {$}（防止 "/" 像前缀一样兜底匹配所有未知路径）
mux.HandleFunc("GET /{$}", homeHandler)
```

> **优先级铁律**：更具体的路径永远优先于通配符（例如 `GET /api/v1/items/hot` 优先级高于 `GET /api/v1/items/{id}`）；如果两个路由存在歧义冲突（如 `/{a}/foo` 和 `/bar/{b}`），`mux.HandleFunc` 会在启动注册阶段直接 **panic 快速暴露错误**，绝不让隐患潜伏到线上！

---

### 3.4 洋葱中间件模型与 `statusRecorder` 隐形大坑

对比 Koa 的 `await next()`，Go 标准库的中间件是纯函数式装饰器：`type Middleware func(http.Handler) http.Handler`。只需要 8 行极简代码，就能写出按阅读顺序（从外到内）串联任意数量中间件的组合器 `Chain`：

```go
type Middleware func(http.Handler) http.Handler

// Chain(mux, M1, M2, M3) 会把 M1 包在最外层、M3 包在最内层：
// 请求流向：M1(前) -> M2(前) -> M3(前) -> mux -> M3(后) -> M2(后) -> M1(后)
func Chain(final http.Handler, middlewares ...Middleware) http.Handler {
    h := final
    for i := len(middlewares) - 1; i >= 0; i-- { // 倒序套娃，保证第一个传入的在最外层！
        h = middlewares[i](h)
    }
    return h
}
```

当你通过 `Chain(mux, RequestID, AccessLog, Recovery, Timeout)` 组合中间件时，一个 HTTP 请求的真实生命轨迹是一颗完美的**同心洋葱**：

```mermaid
flowchart LR
    Req["HTTP 请求进入"] --> M1In["① RequestID<br/>生成/透传 X-Request-ID"]
    M1In --> M2In["② AccessLog<br/>记录 start := time.Now()<br/>包装 statusRecorder"]
    M2In --> M3In["③ Recovery<br/>注册 defer recover()"]
    M3In --> M4In["④ Timeout<br/>派生 context.WithTimeout"]
    M4In --> Biz["⑤ ServeMux & Handler<br/>执行业务逻辑并写回响应"]
    Biz --> M4Out["④ Timeout<br/>defer cancel() 释放计时器"]
    M4Out --> M3Out["③ Recovery<br/>若发生 panic 则拦截吐 500"]
    M3Out --> M2Out["② AccessLog<br/>读取 status/bytes/耗时<br/>打印 slog 结构化日志"]
    M2Out --> M1Out["① RequestID 退出"]
    M1Out --> Resp["HTTP 响应发回客户端"]
```

> **为什么顺序必须是 `RequestID → AccessLog → Recovery → Timeout`？**
> - `RequestID` 必须在最外层，这样后面的 AccessLog 和 Recovery 报错日志都能带上同一个 `request_id`！
> - `AccessLog` 必须在 `Recovery` 外层：一旦业务 Handler 发生 panic，`Recovery` 兜住并写回 `500` 后，控制权回到外层的 `AccessLog`，这样这条 `500` 请求依然会被精准记录到访问日志里，绝不会“静默消失”！

#### 隐藏的架构师级大坑：包装 `http.ResponseWriter` 会意外“阉割” `http.Flusher`！

标准库的 `http.ResponseWriter` 接口只定义了 `Header()`、`Write()`、`WriteHeader()`，**并没有提供 `Status()` 方法**来查看 Handler 写了什么状态码。因此，AccessLog 中间件通常要自己定义一个结构体 `statusRecorder` 嵌套包装它（完整代码见 [middleware.go](./labs/lab01-stdlib-http-server/middleware.go#L67-L105)）：

```go
type statusRecorder struct {
    http.ResponseWriter
    status      int
    bytes       int
    wroteHeader bool
}

// 1. 转发 http.Flusher（用于 Stage 4 的 AI SSE 流式吐字！）
func (sr *statusRecorder) Flush() {
    if flusher, ok := sr.ResponseWriter.(http.Flusher); ok {
        flusher.Flush()
    }
}

// 2. 实现 Go 1.20+ 标准约定 Unwrap()，让 http.NewResponseController(w) 自动穿透多层中间件！
func (sr *statusRecorder) Unwrap() http.ResponseWriter {
    return sr.ResponseWriter
}
```

**为什么这 8 行代码如此关键？**
标准库底层的真实 `*http.response` 除了实现 `http.ResponseWriter`，还悄悄实现了 `http.Flusher`（强制把缓冲区立刻推给客户端，这是 **SSE（Server-Sent Events，服务端单向流式推送，类似 ChatGPT 逐字打字机输出）** 在 Stage 4 得以丝滑吐字的命根子！）和 `http.Hijacker`（升级 WebSocket 用）。如果你只简单写了个 `type statusRecorder struct { http.ResponseWriter }` 但没实现 `Unwrap()` / `Flush()`，下游 Handler 执行 `http.NewResponseController(w).Flush()` 或类型断言 `w.(http.Flusher)` 时就会直接失败，导致 AI 流式接口变成“全部生成完才一次性吐出来”！

---

### 3.5 `http.Server` 四大超时时间轴：为什么生产严禁裸用 `http.ListenAndServe`？

很多 Go 教程第一课都教你写一行 `http.ListenAndServe(":8080", mux)`。但在生产环境中，**这是一颗随时会被打穿的定时炸弹**——因为默认 `http.Server` 的所有超时字段全是 **`0`（永不超时！）**。

设想一下**慢速请求头攻击（Slowloris Attack）**：攻击者连上你的服务器后，每 30 秒才发 1 个字母的 HTTP Header，永远不发完。由于超时为 0，你的服务只能老老实实为每个恶意连接一直挂着 Goroutine 和 TCP Socket，用不了几千个假连接就能把你的内存和文件描述符彻底耗干！

正确做法是显式构造 `*http.Server`，精准卡死通信链路上的**四个超时时间边界**：

```mermaid
flowchart LR
    T0["TCP 连接建立"] -- "ReadHeaderTimeout (如 3s)<br/>防 Slowloris 慢速攻击" --> T1["请求头读完"]
    T1 -- "ReadTimeout (如 10s)<br/>含读完整请求头 + Body" --> T2["请求体读完"]
    T2 -- "业务处理 + 响应写出<br/>WriteTimeout (如 15s)<br/>(业务层再配 Context 超时如 5s)" --> T3["响应写完"]
    T3 -- "Keep-Alive 空闲等待<br/>IdleTimeout (如 60s)" --> T4["复用处理下个请求<br/>或超时关闭连接"]
```

| 配置字段 | 含义与保护目标 | 常见生产建议值 | 架构师特别提醒 |
| :--- | :--- | :--- | :--- |
| `ReadHeaderTimeout` | 读取完整 HTTP 请求头的最长时间 | `3s ~ 5s` | **必配底线！** 专杀 Slowloris 慢速请求头攻击 |
| `ReadTimeout` | 从连接接入到读完整个请求（Header + Body）的总时间 | `10s ~ 30s` | 若有大文件上传接口，需单独放宽或使用 `ResponseController.SetReadDeadline` |
| `WriteTimeout` | 从读完请求头到写完整个响应的总时间 | `15s ~ 30s` | **重要伏笔**：Stage 4 做大模型长流式 SSE（回答可能吐 60 秒）时，若全局 `WriteTimeout=15s` 会把流活活掐断！届时需在 SSE Handler 内用 `http.NewResponseController(w).SetWriteDeadline(time.Time{})` 单独放开 |
| `IdleTimeout` | Keep-Alive 长连接在两次请求之间的最大空闲存活时间 | `60s ~ 120s` | 若不设，会退化复用 `ReadTimeout`，导致长连接频繁被过早断开 |
| `MaxHeaderBytes` | 单个请求允许的最大请求头字节数 | `1 << 20` (1MB) | 防止恶意超大 Cookie / Header 撑爆内存 |

> **顺带避坑：为什么推荐使用 `RequestTimeoutMiddleware`（`context.WithTimeout`）而不是标准库 `http.TimeoutHandler`？**
> `http.TimeoutHandler` 会在内部把 Handler 写出的响应先全部缓存在内存 Buffer 里，且不支持 `http.Flusher` 流式输出；而通过中间件派生 `context.WithTimeout(r.Context(), 5*time.Second)` 注入 `r.WithContext(ctx)`，不仅天然向下游数据库（`pgx`）、Redis、gRPC 透传剩余时间预算，还能完美兼容流式响应！

---

### 3.6 `http.Client` 与 `http.Transport` 连接池复用真相（实测对比）

做后端开发时，你的 Go 服务不仅要当 Server（接请求），还经常要当 Client（调第三方支付、微信登录、上游大模型 API、或者像项目一 `GoPulse` 那样压测目标站点）。

Go 的 `http.Client` 内部把所有 TCP 连接池管理都委托给了 **`http.Transport`**（实现了 `http.RoundTripper` 接口）：

```mermaid
flowchart LR
    G1["Goroutine 1"] --> Cli["全局复用的 *http.Client<br/>(并发安全，带硬 Timeout)"]
    G2["Goroutine 2"] --> Cli
    G3["Goroutine 3"] --> Cli
    Cli --> Tr["*http.Transport 连接池"]
    Tr --> P1["Host A 空闲连接池<br/>(MaxIdleConnsPerHost)"]
    Tr --> P2["Host B 空闲连接池<br/>(MaxIdleConnsPerHost)"]
    P1 -- "响应 Body 排空且 Close()" --> Reuse["✅ TCP 连接归还池中，下次 0ms 复用！"]
    P1 -- "忘记 Close 或大 Body 未排空" --> Leak["❌ 丢弃 TCP 连接 / 泄漏 Goroutine + FD！"]
```

前端转 Go 写 `http.Client` 时，有**三大足以把线上打崩的隐蔽深坑**：

#### 坑 A：`http.Get(url)` / `http.DefaultClient` 永远没有超时！
`http.Get(url)` 底层用的是全局 `http.DefaultClient`，其 `Timeout` 字段默认是 **`0`（无限等待）**！只要上游第三方接口网络黑洞不回包，你的 Goroutine 就会永远卡死到天荒地老，最终耗尽整个服务内存。**铁律：生产代码严禁直接调用 `http.Get` / `http.Post` / `http.DefaultClient`！**

#### 坑 B：忘记 `resp.Body.Close()` 或面对较大响应体未排空（`io.Copy(io.Discard, resp.Body)`）
即使你只关心响应状态码（如 `resp.StatusCode == 200`）而根本不想解析 Body，也**绝对必须**排空并关闭 `resp.Body`！
- **情况 1：完全忘记调用 `resp.Body.Close()`**（例如检查状态码失败提前 `return`）：底层 `persistConn` 永远收不到释放信号，连接既无法归还连接池，还会直接泄漏读写后台 Goroutine 与操作系统 FD！
- **情况 2：只读了一小段 Body 就 `Close()`，没有排空剩余字节**：在现代 Go 源码（`net/http/transport.go`）中，标准库在 `Close()` 时最多只会兜底帮你丢弃 **`maxPostCloseReadBytes = 256 << 10`（256KB）** 且最多等 `50ms`；一旦上游返回体大于 256KB（如商品列表 JSON、文件、报错详情页），未读完就 `Close()` 会导致 `net/http` **直接销毁这条 TCP 连接**，Keep-Alive 瞬间退化为每次三次握手的短连接！

我们在配套实验 [client_pool_demo.go](./labs/lab01-stdlib-http-server/client_pool_demo.go) 中用 `net/http/httptrace` 做了精确的 10 次连续请求实测（512KB 响应体），真实输出如下：

```text
[❌ 忘记 Close Body] 请求=10, 新建 TCP 连接=10, 复用连接=0
[❌ 未排空大 Body]  请求=10, 新建 TCP 连接=10, 复用连接=0
[✅ 排空并 Close]   请求=10, 新建 TCP 连接=1, 复用连接=9
```

**生产级标准收尾模板（直接背下来）**：
```go
resp, err := client.Do(req)
if err != nil {
    return err
}
defer func() {
    // 1. 先把可能剩余的字节排空到黑洞（即使业务已经读完，io.Copy 读到 EOF 也几乎零开销）
    _, _ = io.Copy(io.Discard, resp.Body)
    // 2. 再关闭 Body，把干净的 TCP 长连接安全归还给 http.Transport 连接池！
    _ = resp.Body.Close()
}()
```

#### 坑 C：默认 `MaxIdleConnsPerHost` 只有 `2`！
翻开 Go 标准库 `http.DefaultTransport` 源码，你会大吃一惊：
- `MaxIdleConns: 100`（所有域名合计最多保留 100 条空闲连接）
- **`DefaultMaxIdleConnsPerHost = 2`（单个目标域名默认只保留 2 条空闲连接！！）**

这意味着：如果你的订单服务高并发调用同一个内部域名（例如每秒 100 并发调库存服务或上游大模型 API），用完后只有 **2 条** 连接能放回空闲池，其余 **98 条** 全部当场关闭销毁！下个毫秒又重新三次握手建 98 条——连接池形同虚设！在微服务和网关场景中，**必须显式调大 `MaxIdleConnsPerHost`（例如与预期单机并发度匹配，设为 50~200）**，同时注意复用全局单例 `*http.Client`（千万别在每次请求里 `new` 一个新的 `http.Transport`！）。

---

### 3.7 操作系统信号与优雅停机（Graceful Shutdown）

先补一个零基础运维概念：**什么是操作系统信号（OS Signal）？**
当你上线新版本（Docker `docker stop`、Kubernetes 滚动更新 Pod）或在 Windows PowerShell 按下 `Ctrl+C` 时，操作系统并不会瞬间把你的程序拉闸断电，而是先礼貌地给进程发一个“请准备下班”的信号：
- **`SIGINT`（Go 中写作 `os.Interrupt`）**：你在终端按 `Ctrl+C` 触发的中断信号（Windows / Linux / macOS 全平台通用）。
- **`SIGTERM`（`syscall.SIGTERM`）**：Docker / Kubernetes 停容器时发送的标准“优雅终止”信号（如果进程在宽限期如 30 秒内还没退，K8s 才会发无法拦截的强杀信号 `SIGKILL`）。

如果你的程序没做优雅停机，收到信号瞬间进程直接退出，此时正在扣款、正在写数据库的 50 个在途 HTTP 请求会被直接腰斩，客户端全部报错 `Connection reset by peer`，甚至留下“钱扣了、订单没落库”的脏数据！

**生产级优雅停机的完整时序**：

```mermaid
sequenceDiagram
    participant OS as 操作系统 / K8s / Ctrl+C
    participant Main as Go 主流程 (signal.NotifyContext)
    participant Srv as *http.Server
    participant InFlight as 在途慢请求 (耗时 2s)
    participant NewReq as 新到达请求

    Note over Srv,InFlight: 正常服务中：InFlight 正在执行业务...
    OS->>Main: 发送 SIGINT / SIGTERM
    Main->>Main: sigCtx.Done() 瞬间解除阻塞！
    Main->>Srv: 调用 srv.Shutdown(shutdownCtx [全新 10s 超时])
    Srv->>Srv: 1. 立即关闭 TCP Listener（拒接新连接）
    NewReq--xSrv: 连接被拒绝（由负载均衡器自动路由到其他健康实例）
    Srv->>Srv: 2. 立即关闭所有空闲 Keep-Alive 连接
    Srv->>InFlight: 3. 耐心等待在途请求执行完毕...
    InFlight-->>Srv: 2 秒后写回 200 OK，处理完成！
    Srv-->>Main: srv.Shutdown 返回 nil
    Main->>Main: 4. 依次释放 DB 连接池 / 刷盘日志，进程 0 退出码干净退出
```

生产级优雅停机的核心骨架代码仅需 20 余行（完整可测试版本见 [server.go](./labs/lab01-stdlib-http-server/server.go#L263-L309) 与 [main.go](./labs/lab01-stdlib-http-server/main.go)）：

```go
// 1. 订阅操作系统中断信号（Ctrl+C 与容器停止信号）
sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
defer stop()

// 2. 在后台 Goroutine 启动服务，过滤掉正常停机触发的 http.ErrServerClosed
go func() {
    if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
        logger.Error("server crashed", slog.String("error", err.Error()))
        stop()
    }
}()

// 3. 主协程静静阻塞，直到收到 SIGINT / SIGTERM
<-sigCtx.Done()

// 4. 基于全新的 context.Background() 创建 10 秒停机宽限期（绝不能复用已取消的 sigCtx！）
shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
defer cancel()

if err := srv.Shutdown(shutdownCtx); err != nil {
    _ = srv.Close() // 超时兜底强关
}
```

请牢记上面代码里**最容易写错的两行**：
1. 正常停机时，`srv.Serve(ln)` / `srv.ListenAndServe()` 会返回 `http.ErrServerClosed`——**这不是故障，而是正常停机信号**，必须用 `!errors.Is(err, http.ErrServerClosed)` 过滤掉；
2. 调用 `srv.Shutdown(shutdownCtx)` 时，**绝不能传已经取消的 `sigCtx`**，必须基于 `context.Background()` 新建一个 `shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)`！

---

## 4. 高发踩坑与反模式（红黑榜）

### 坑 1：写响应头顺序颠倒，或忘记 `return` 导致 `superfluous response.WriteHeader call`
- **❌ 错误写法**：
  ```go
  func badHandler(w http.ResponseWriter, r *http.Request) {
      w.WriteHeader(http.StatusBadRequest)
      // 坑 A：WriteHeader 之后再设 Header 完全无效！响应头早就发（锁）出去了！
      w.Header().Set("Content-Type", "application/json")
      _, _ = w.Write([]byte(`{"error":"bad"}`))
      // 坑 B：漏写 return！代码继续往下执行又调用一次 WriteHeader(200) -> 控制台狂报 warning 且响应体拼接成非法 JSON！
      w.WriteHeader(http.StatusOK)
      _, _ = w.Write([]byte(`{"ok":true}`))
  }
  ```
- **✅ 正确写法**：
  ```go
  func goodHandler(w http.ResponseWriter, r *http.Request) {
      // 铁律：永远按「1. Set Header -> 2. WriteHeader -> 3. Write Body -> 4. return」顺序！
      w.Header().Set("Content-Type", "application/json; charset=utf-8")
      w.WriteHeader(http.StatusBadRequest)
      _, _ = w.Write([]byte(`{"error":"bad"}`))
      return
  }
  ```

### 坑 2：在每次 HTTP 请求处理函数里临时 `new` 一个 `&http.Client{Transport: &http.Transport{}}`
- **❌ 错误写法**：
  ```go
  func proxyHandler(w http.ResponseWriter, r *http.Request) {
      // 每次请求都新建一个全新的 Transport -> 完全失去连接池复用，
      // 而且函数返回后 Transport 内部的空闲连接 Goroutine 还会持续滞留造成内存与 FD 泄漏！
      client := &http.Client{Transport: &http.Transport{}, Timeout: 3 * time.Second}
      resp, _ := client.Get("https://api.example.com/data")
      // ...
  }
  ```
- **✅ 正确写法**：
  ```go
  // 在程序启动时（依赖注入阶段）创建 1 个配置好超时的共享 *http.Client，并发安全地注入所有 Handler/Service 复用！
  sharedClient := &http.Client{
      Timeout: 5 * time.Second,
      Transport: &http.Transport{
          MaxIdleConns:        100,
          MaxIdleConnsPerHost: 50,
          IdleConnTimeout:     90 * time.Second,
      },
  }
  ```

### 坑 3：优雅停机时把已取消的 `sigCtx` 直接传给 `srv.Shutdown`
- **❌ 错误写法**：
  ```go
  sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
  defer stop()
  <-sigCtx.Done()
  // ❌ 致命错误！此时 sigCtx 已经是 Canceled 状态，Shutdown 会立刻返回 context.Canceled，
  // 根本不会等待任何在途请求，优雅停机彻底白写！
  _ = srv.Shutdown(sigCtx)
  ```
- **✅ 正确写法**：
  ```go
  <-sigCtx.Done()
  // ✅ 基于全新的 context.Background() 开启 10 秒停机宽限期！
  shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
  defer cancel()
  if err := srv.Shutdown(shutdownCtx); err != nil {
      _ = srv.Close() // 超出 10 秒仍有顽固连接不退，最后再强制兜底关闭
  }
  ```

### 坑 4：不限制请求体大小（忘记 `http.MaxBytesReader`）
- **❌ 错误写法**：直接 `json.NewDecoder(r.Body).Decode(&req)` 或 `io.ReadAll(r.Body)`——恶意用户直接发一个 2GB 的 JSON 流，瞬间把你的 Go 服务 OOM（内存溢出）杀掉。
- **✅ 正确写法**：在解码前先套一层 `r.Body = http.MaxBytesReader(w, r.Body, 1<<20)`（限制最大 1MB，详见 [server.go](./labs/lab01-stdlib-http-server/server.go#L124-L128)）。

---

## 5. 架构权衡与 AI 代码审计提示

### 5.1 没有银弹：Go 1.22+ 纯标准库 `net/http` vs Web 框架（Gin）怎么选？

| 评估维度 | 纯标准库 `net/http`（Go 1.22+） | 工业级框架 `Gin`（下一篇精讲） |
| :--- | :--- | :--- |
| **适用场景** | 轻量级微服务、CLI 内置服务、反向代理/网关底层（如 SSE/WebSocket 控制）、追求零第三方依赖的基础设施组件 | 中大型业务 API（几十~几百个接口）、团队协作需要统一的路由分组、参数绑定校验（`validator`）与成熟生态中间件 |
| **优势** | 零外部依赖、向后兼容保证拉满、完全掌控底层 `ResponseWriter`/`Flusher` | 路由分组清晰、声明式结构体参数绑定校验极省样板代码、Radix Tree 高性能、国内招聘与开源项目绝对主流 |
| **代价与痛点** | 缺少开箱即用的结构体校验与统一错误绑定封装；需要团队自己封装辅助层 | 引入第三方依赖；必须警惕框架特有陷阱（如 `c.Abort()` 不 return、异步协程误用 `*gin.Context`） |

> **一句话架构决策**：先彻底吃透 `net/http`（因为所有 Go 框架底层都是它），再在真实业务项目（项目二 `FlashFlow`、项目三 `AetherGate`）中无缝切换到 `Gin`——你会发现自己看 Gin 源码时有如降维打击！

### 5.2 AI 生成 `net/http` 代码审查哨兵

> 如果你让 AI 帮你写 Go HTTP 服务端或客户端代码，它最常犯的 **5 个隐蔽生产级 Bug** 是：
> 1. **直接生成 `http.ListenAndServe(":8080", mux)`**：零超时保护、无优雅停机。**审查关键词**：`ListenAndServe`、`ReadHeaderTimeout`、`Shutdown`。
> 2. **直接调用 `http.Get()` / `http.Post()` / `&http.Client{}`**：忘记设 `Timeout` 且使用默认 `MaxIdleConnsPerHost=2`。**审查关键词**：`http.Get`、`http.DefaultClient`、`MaxIdleConnsPerHost`。
> 3. **提前 `return` 路径漏关或未排空 `resp.Body`**：例如在 `if resp.StatusCode != 200 { return fmt.Errorf(...) }` 之前没写 `defer` 排空并 `Close()`。**审查关键词**：`resp.Body.Close`、`io.Discard`。
> 4. **自定义日志中间件包装了 `http.ResponseWriter`，却忘记实现 `Unwrap()` / `Flush()`**：普通 JSON 接口看不出毛病，一旦后续加上 SSE 流式接口就会突然失效！**审查关键词**：`ResponseWriter`、`Unwrap`、`Flusher`。
> 5. **优雅停机时把 `sigCtx` 原样传给了 `srv.Shutdown(sigCtx)`**：代码能编译通过，但停机瞬间直接强杀在途请求！**审查关键词**：`Shutdown(`。

---

## 6. 动手实验（Hands-on）

请立即进入配套实验目录 [labs/lab01-stdlib-http-server/](./labs/lab01-stdlib-http-server/README.md)，按以下步骤亲手验证本篇全部核心原理：

1. **运行静态检查与全量并发测试（Windows PowerShell）**：
   ```powershell
   Set-Location E:\workspace\golangExpert\docs\02-backend-engineering\labs\lab01-stdlib-http-server
   go vet ./...
   go test -v -race ./...
   ```
2. **重点观察 3 条核心测试结果**：
   - `TestHTTPClientConnectionReuseVsBodyDrainLeak`：亲眼看到 `[❌ 忘记 Close Body]` 与 `[❌ 未排空大 Body]` 下 `新建 TCP 连接=10, 复用连接=0`，而 `[✅ 排空并 Close]` 下 `新建 TCP 连接=1, 复用连接=9`！
   - `TestGracefulShutdownWaitsForInFlightRequest`：验证在途 250ms 慢请求在触发停机后依然完整收到 `200 OK`！
   - `TestStatusRecorderPreservesFlusherForStreaming`：验证日志中间件包装后依然完好支持流式刷新！
3. **双终端手测 Ctrl+C 优雅停机**：按 [lab01 README](./labs/lab01-stdlib-http-server/README.md#3-手动体验真实服务器与-ctrlc-优雅停机windows-powershell) 启动服务监听 `:8080`，用 `curl.exe` 发一个 `delay_ms=3000` 慢请求的同时按 `Ctrl+C`，亲眼见证服务端稳稳送完最后一个响应再干净退场！

---

## 7. 思考题与自测（Check Your Understanding）

1. **原理排障题**：你的服务 A 通过 Go `http.Client` 以 200 并发压测同机房的服务 B，已经复用了全局单例 `*http.Client`，也按规范排空并关闭了 `resp.Body`，但监控显示两台机器之间每秒依然在疯狂产生大量新 TCP 连接与 `TIME_WAIT` 端口。最可能漏配了哪个参数？为什么？
2. **源码细节题**：在 Go `net/http` 服务器中，如果一个 Handler 里起了一个后台异步 Goroutine（`go sendAuditLog(r.Context())`）去记录审计日志，并且不等待它结束就立刻给前端返回了 `200 OK`，这个后台 Goroutine 里的 `r.Context()` 会发生什么？应该怎么改？（联动 Stage 1 `08` 篇！）
3. **架构权衡题**：假设你的 Go 服务既提供普通的 REST CRUD 接口（要求 10 秒写超时 `WriteTimeout: 10*time.Second` 防止慢客户端拖垮连接），又新增了一个大模型对话的 SSE 流式接口（一次流式输出可能长达 90 秒）。如果你把 `http.Server.WriteTimeout` 全局改成 120 秒或者 0，会有什么安全隐患？现代 Go（1.20+）有没有更精细的做法？

<details>
<summary>点击展开：架构师参考分析思路（建议先独立思考 3 分钟再看）</summary>

1. **参考思路 1**：
   - 罪魁祸首几乎 100% 是忘记调大 `http.Transport.MaxIdleConnsPerHost`！
   - 因为 Go 默认 `DefaultMaxIdleConnsPerHost = 2`。200 并发请求同一主机完成归还时，连接池只肯留 2 条，其余 198 条直接关闭进入 `TIME_WAIT`，下一波 200 并发到来又被迫重新三次握手建 198 条新连接！将其调大至 `>= 200`（且 `MaxIdleConns >= MaxIdleConnsPerHost`）即可瞬间消除连接风暴。
2. **参考思路 2**：
   - `net/http` 底层会在 `ServeHTTP` 返回的那一刻**立刻取消 `r.Context()`**！因此你后台启动的 `sendAuditLog(r.Context())` 在下一微秒就会收到 `context.Canceled`，导致审计日志写库频繁神秘失败！
   - 正确做法：使用 Stage 1 `08` 篇学过的 Go 1.21+ **`context.WithoutCancel(r.Context())`** 保留 `request_id` / `trace_id` 等请求元数据同时切断取消传播，再套一层独立超时 `context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Second)`，并配合 `sync.WaitGroup` 在优雅停机阶段等待后台任务落盘完成！
3. **参考思路 3**：
   - 如果把全局 `WriteTimeout` 改成 `0` 或 `120s`，所有普通接口都会暴露在慢客户端读取攻击的风险下（客户端故意不收响应字节，把连接和内存拖满 2 分钟）。
   - 现代 Go（1.20+）的优雅解法是：**全局继续保持严格的 `WriteTimeout`（如 `15s`）保护所有普通 REST 接口**；仅在 SSE 流式 Handler 内部，通过 `rc := http.NewResponseController(w)` 调用 `rc.SetWriteDeadline(time.Time{})`（或在每次 Flush 前滑动续期 `time.Now().Add(30*time.Second)`），精准放开单条流式连接的写截止时间！（这也是我们在 Stage 4 项目三 `AetherGate` 中会亲手落地的生产级写法。）

</details>
