# Mini-Lab 3：并发 LRU Cache 竞态抓虫（`-race`）、`sync` 全家桶与 `Context` 无泄漏实验

> **类型**：Mini-Lab（原理验证 + 竞态抓虫修复）  
> **前置阅读**：
> - [07 — 共享内存竞态、`sync` 原语全家桶与 Go 内存模型](../../07-sync-primitives-and-memory-model.md)
> - [08 — `context.Context` 全链路取消与防 Goroutine 泄漏铁律](../../08-context-propagation-and-lifecycle.md)  
> **核心训练能力**：使用 `go test -race` 定位并发 LRU 中隐蔽的 `RLock` 数据竞态、运用 `sync` 全家桶与 `errgroup`、通过 `context.Context` 实现零 Goroutine 泄漏的生命周期控制

---

## 1. 场景与故障现象

在 `lru_buggy.go` 中，我们故意编写了一个“**乍一看已经加了 `sync.RWMutex` 锁、单线程测试 100% 绿灯，但一上并发就必然爆出 Data Race**”的 `BuggyLRU`：
- `Put()` 加了写锁 `Lock()`；
- `Get()` 看似只是“读缓存”，于是被错误地加上了共享读锁 **`RLock()`**；
- 但别忘了：LRU Cache 的 `Get(key)` 会执行 `c.order.MoveToFront(elem)`（修改双向链表节点前后指针）和 `c.hits++`！当 8 个 Goroutine 同时进入 `RLock()` 读热点 Key 时，多核并发同时修改同一组链表指针，瞬间引发致命数据竞态！

---

## 2. 复现步骤（先亲眼看到 `-race` 抓虫报警）

在 Windows PowerShell 下进入本目录执行：

```powershell
Set-Location E:\workspace\golangExpert\docs\01-go-internals\labs\lab03-concurrent-lru

# 1. 开启故障复现开关，用 -race 亲眼抓出 BuggyLRU 的隐蔽竞态！
$env:RUN_BUGGY_RACE="1"; go test -v -race -run TestBuggyLRU_ReproduceDataRace ./...

# 观察完毕后清理临时环境变量：
Remove-Item Env:RUN_BUGGY_RACE
```

**你会观察到的典型报警现象**：
```text
==================
WARNING: DATA RACE
Write at 0x... by goroutine ...:
  container/list.(*List).move() ...
  example.com/lab03-concurrent-lru.(*BuggyLRU[...]).Get()
      .../lru_buggy.go:70

Previous read at 0x... by goroutine ...:
  example.com/lab03-concurrent-lru.(*BuggyLRU[...]).Get()
      .../lru_buggy.go:70
==================
FAIL
```

> **Windows 环境小贴士**：在部分开启高熵地址随机化（ASLR）的 Windows 终端下，Go 的 ThreadSanitizer 抓到本次指针撕裂竞态时可能直接输出 `ThreadSanitizer: failed to restore address 0x...` 并立即 `FAIL`——这同样代表 `-race` 已经精准捕获并发竞态并阻断测试！此外，运行 `go run .` 还能不借助 `-race` 直接肉眼看到“100 协程裸 `count++` 凭空丢失数万次计数”的惊人现象。

---

## 3. 排查与定位指南（一步步抓真凶）

1. **第一步（看报警堆栈）**：盯紧 `WARNING: DATA RACE` 中的 `Write at ...` 和 `Previous read/write at ...`，发现两次冲突全部精准指向 `lru_buggy.go` 中 `Get()` 里的 `c.order.MoveToFront(elem)` 与 `c.hits++`。
2. **第二步（查锁类型）**：向上看 `Get()` 顶部虽然加了锁，但加的是允许多个协程**同时进入**的共享读锁 `c.mu.RLock()`。
3. **第三步（定根因）**：LRU 的 `Get()` 会改写双向链表指针与命中计数，本质是**状态写操作**，绝不能用 `RLock()` 共享并发访问。

---

## 4. 修复方案与量化验证

- **修复要点（详见 `lru_safe.go`）**：
  1. 将 `SafeLRU` 的锁替换为排他锁 **`sync.Mutex`**，统一保护 `items`、`order` 与 `hits`/`misses`；
  2. 将内部辅助操作拆成不加锁的 `evictOldestLocked` / `removeElementLocked`（防止 Go `Mutex` 不可重入死锁）；
  3. 后台过期清理器 `StartJanitor(ctx, interval)` 监听 `<-ctx.Done()`，并在 `defer` 中释放 `time.Ticker` 和关闭 `stopped` 通道，确保取消后零 Goroutine 泄漏。
- **全量验证命令（Windows PowerShell）**：
  ```powershell
  Set-Location E:\workspace\golangExpert\docs\01-go-internals\labs\lab03-concurrent-lru

  # 1. 运行完整交互式演示（sync 原语 + SafeLRU + Context 树与 WithoutCancel）
  go run .

  # 2. 静态分析检查（含 copylocks / lostcancel 缺陷扫描）
  go vet ./...

  # 3. 全量并发安全与零泄漏单元测试
  go test -v -race ./...
  ```
- **修复前后对比**：
  | 指标 | 修复前（`BuggyLRU`） | 修复后（`SafeLRU` + `Context`） |
  | :--- | :--- | :--- |
  | 并发 `go test -race` | 100% 触发 `WARNING: DATA RACE` 失败 | 32 协程高并发压测 100% PASS |
  | 后台清理协程取消 | 无退出机制（永久泄漏） | `cancel()` 后 `<-stopped` 确认退场，残余 Goroutine = 0 |

---

## 5. 架构师复盘（如何避免下次再犯？）

- **CI 硬门禁**：在团队 CI 流水线中强制加入 `go vet ./...`（抓值拷贝锁与漏写 `cancel`）与 `go test -race ./...`（抓并发数据竞态），任何报警直接阻断合入。
- **默认用 `sync.Mutex`，审慎升级 `RWMutex`**：切勿看到函数名叫 `Get`/`Read` 就条件反射套 `RLock()`；只要临界区内改写了哪怕 1 个计数器、指针或标记位，它就是写操作！
- **取消路径必进单测**：任何接受 `ctx context.Context` 并启动后台协程的组件，都必须配一条用 `runtime.NumGoroutine()` 验证“取消后无残余泄漏”的单元测试。
