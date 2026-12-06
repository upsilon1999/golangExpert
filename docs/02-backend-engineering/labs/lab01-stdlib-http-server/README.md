# Mini-Lab 1：纯标准库 `net/http` 洋葱中间件、连接池复用与优雅停机实验

> **类型**：Mini-Lab（原理验证 + 生产级实践）  
> **前置阅读**：[01 — `net/http` 底层原理、连接池复用与优雅停机](../../01-net-http-internals-and-graceful-shutdown.md)  
> **核心训练能力**：使用 Go 1.22+ 纯标准库构建带洋葱中间件、超时保护和优雅停机的 HTTP 服务；用 `httptrace` 量化验证 `http.Client` 忘记排空 `resp.Body` 导致的 Keep-Alive 连接复用失效

---

## 1. 实验包含哪些核心验证场景？

本实验**零第三方依赖**，全部使用 Go 标准库编写，覆盖四大生产级关键场景：

1. **洋葱中间件链（`middleware.go`）**：`RequestID` → `AccessLog`（含保留 `http.Flusher` / `Unwrap()` 的 `statusRecorder`）→ `Recovery`（拦截 panic 吐 500 而不崩进程）→ `RequestTimeout`（Context 截止时间传递）。
2. **Go 1.22+ 增强版 `http.ServeMux`（`server.go`）**：方法 + 路径参数匹配（`GET /api/v1/items/{id}`）、`http.MaxBytesReader` 防超大请求体、`GET /api/v1/stream` 校验流式刷新能力。
3. **`http.Client` 未排空 Body 导致 Keep-Alive 失效复现（`client_pool_demo.go`）**：通过 `httptrace.ClientTrace` 亲眼对比“只读 16 字节就 Close” vs “`io.Copy(io.Discard, resp.Body)` + `Close`”下的真实 TCP 新建连接数与复用次数！
4. **OS 信号优雅停机（`main.go` + `server_test.go`）**：收到 `Ctrl+C` (`SIGINT`) 或 `SIGTERM` 后，立刻停止接收新连接，同时耐心等待正在处理中的慢请求（`/api/v1/slow`）安全返回 200 后才干净退出。

---

## 2. 一键运行全量自动化验证（含 `-race` 与连接复用对比）

在 Windows PowerShell 中执行：

```powershell
Set-Location E:\workspace\golangExpert\docs\02-backend-engineering\labs\lab01-stdlib-http-server

# 1. 静态检查
go vet ./...

# 2. 运行全部单元测试（开启数据竞态检测并打印连接复用对比日志）
go test -v -race ./...
```

**你会观察到的关键输出**（留意最后一条 `TestHTTPClientConnectionReuseVsBodyDrainLeak`）：

```text
=== RUN   TestHTTPClientConnectionReuseVsBodyDrainLeak
    server_test.go:255: [❌ 忘记 Close Body] 请求=10, 新建 TCP 连接=10, 复用连接=0
    server_test.go:257: [❌ 未排空大 Body]  请求=10, 新建 TCP 连接=10, 复用连接=0
    server_test.go:259: [✅ 排空并 Close]   请求=10, 新建 TCP 连接=1, 复用连接=9
--- PASS: TestHTTPClientConnectionReuseVsBodyDrainLeak (0.04s)
PASS
```

---

## 3. 手动体验真实服务器与 Ctrl+C 优雅停机（Windows PowerShell）

打开 **终端 A** 启动服务（监听 Stage 2 规划端口 `:8080`）：

```powershell
Set-Location E:\workspace\golangExpert\docs\02-backend-engineering\labs\lab01-stdlib-http-server
go run .
```

打开 **终端 B** 用 `curl.exe`（**注意：PowerShell 中必须写 `curl.exe`，不要写 `curl`**）逐一验证接口：

```powershell
# 1. 健康检查
curl.exe -i http://localhost:8080/healthz

# 2. 创建商品（POST JSON）
curl.exe -i -X POST http://localhost:8080/api/v1/items `
  -H "Content-Type: application/json" `
  -H "X-Request-ID: my-first-trace" `
  -d '{"name":"Go 架构实战课","price_cent":19900}'

# 3. 路径参数查询
curl.exe -i http://localhost:8080/api/v1/items/item-3

# 4. 触发 panic，观察终端 A 打印堆栈但服务依然存活！
curl.exe -i http://localhost:8080/api/v1/panic
curl.exe -i http://localhost:8080/healthz

# 5. 模拟优雅停机：发一个耗时 3 秒的慢请求，立刻切到终端 A 按 Ctrl+C！
curl.exe -i "http://localhost:8080/api/v1/slow?delay_ms=3000"
```

**预期观察现象**：
- 第 5 步你在终端 A 按下 `Ctrl+C` 后，服务**不会**立刻强杀连接让终端 B 报 `Connection reset`；
- 终端 A 先打印 `graceful_shutdown_triggered`，耐心等满 3 秒把在途慢请求的 `200 OK` 完整送达终端 B，随后打印 `http_server_stopped_cleanly` 优雅退出！

---

## 4. 架构师复盘

- **为什么测试要传 `net.Listen("tcp", "127.0.0.1:0")`？** 写死 `:8080` 会让测试在 CI 或你本地已经开着服务时直接端口冲突失败；使用 `:0` 由操作系统分配临时随机端口是 Go 服务端测试的标配惯用法。
- **为什么 `Shutdown` 要重新开一个 `context.WithTimeout(context.Background(), ...)`？** 因为收到信号的那一刻，`sigCtx` 已经处于 `Canceled` 状态；如果把 `sigCtx` 直接塞给 `srv.Shutdown(sigCtx)`，停机等待会瞬间被当作“已超时”而退化为暴力强杀！
