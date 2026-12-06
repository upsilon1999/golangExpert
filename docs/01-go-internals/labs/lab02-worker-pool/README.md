# Mini-Lab 2：GMP 调度、Channel/select 死锁与带背压的 Worker Pool 实验

> **类型**：Mini-Lab（原理验证 + 工程并发实战）  
> **配套阅读**：
> - [05 — 并发起步与 GMP 调度模型：打破单线程 Event Loop 心智](../../05-goroutine-and-gmp-scheduler.md)
> - [06a — Channel 基础、阻塞死锁与 `select` 多路复用](../../06a-channel-basics-and-select.md)
> - [06b — 四大工程并发模式、背压思维与手写 Worker Pool](../../06b-concurrency-patterns-and-worker-pool.md)  
> **核心训练能力**：验证万级 Goroutine 轻量调度、复现 Channel 死锁、实现 Pipeline / Fan-out / Fan-in / Or-Done 与带背压/防泄漏的 Worker Pool

---

## 1. 实验文件导览

| 文件 | 验证核心内容 |
| :--- | :--- |
| `gmp_demo.go` | 10,000 个 Goroutine 轻量启动与内存实测、模拟 IO 并发 vs 串行对比、纯 CPU 素数统计多核并行实测、子协程 `SafeGo` panic 兜底 |
| `channel_demo.go` | 无缓冲同步握手、有缓冲关闭排空、`select` + `time.NewTimer` 超时、`select + default` 限流、`nil` 通道禁用分支、经典死锁复现开关 |
| `patterns.go` | 泛型流式并发模式：`Generator`、`OrDone`、`FilterStage`、`MapStage`、`FanIn` |
| `worker_pool.go` | 生产级 `RunWorkerPool` 与 `ExecuteBatch`（固定并发上限、有界队列背压、Panic 隔离、错误聚合、提前取消防泄漏） |
| `lab02_test.go` | 自动化并发验证套件（并发度上限实测、背压减速证明、取消后 `runtime.NumGoroutine()` 零泄漏校验） |

---

## 2. 运行与验证步骤（Windows PowerShell）

```powershell
Set-Location E:\workspace\golangExpert\docs\01-go-internals\labs\lab02-worker-pool

# 1. 运行交互式控制台演示，完整观察 Demo 1 ~ Demo 4 现象
go run .

# 2. 静态分析检查
go vet ./...

# 3. 全量自动化单元测试（强制开启 -race 数据竞态检测）
go test -v -race ./...
```

---

## 3. 可选体验：亲眼复现经典的无缓冲 Channel 死锁

> 注意：以下操作会**故意触发 Go 运行时致命死锁错误**（`fatal error: all goroutines are asleep - deadlock!`），帮助你建立对无缓冲通道同步阻塞的直觉记忆，观察完毕请清理临时环境变量。

```powershell
$env:DEMO_DEADLOCK="1"; go run .

# 预期观察到：
# fatal error: all goroutines are asleep - deadlock!
# goroutine 1 [chan send]:
# main.TriggerClassicDeadlock() ...

# 观察完毕后清理当前终端环境变量：
Remove-Item Env:DEMO_DEADLOCK
```

---

## 4. 验收标准与进阶挑战

- **基础验收**：`go vet ./...` 与 `go test -v -race ./...` 100% 通过，你能口述出 `TestWorkerPool_ConcurrencyLimitAndBackpressure` 是如何用实测数据证明“背压确实让生产者减速了”的。
- **进阶动手挑战（选做）**：
  1. 试着把 `worker_pool.go` 中 `ExecuteBatch` 里的 `go func() { defer close(jobs) ... }()` 改成直接在主协程同步 `for` 循环塞入 20 个任务（保持 `queueSize=2, workerCount=2`），运行 `go test`，亲眼复现你在 `06b` 学过的**环路死锁**！
  2. 试着把 `RunWorkerPool` 中发送结果的 `select { case results <- res: case <-done: return }` 改成裸发送 `results <- res`，再跑一次 `go test -v -run TestWorkerPool_EarlyCancelNoGoroutineLeak`，亲眼见证 **Goroutine 泄漏测试立刻红灯报警**！
