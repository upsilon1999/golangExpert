# Mini-Lab 1 — Redpanda 从零到一：分区路由、Rebalance、幂等去重与死信队列实战

> **所属章节**：[01a — MQ 概念与 Redpanda 架构](../../01a-mq-concepts-and-redpanda-architecture.md) & [01b — MQ 可靠性、幂等性与 `franz-go` 实战](../../01b-mq-reliability-idempotency-and-franz-go.md)  
> **预计实操时间**：45 ~ 60 分钟  
> **实验环境**：Go 1.23+、Docker Desktop（仅需启动 `--profile mq`，无需额外数据库）、Windows PowerShell

---

## 1. 实验目标与项目结构

本实验将带你从零手操 **5 个高仿真生产场景**，彻底把抽象的消息队列概念转化为肉眼可见的工程肌肉记忆：

```text
lab01-redpanda-zero-to-one/
├── cmd/
│   ├── producer/main.go             # 生产者 CLI：自动创建 3 分区主 Topic 与 DLQ，支持 5 种实验剧本
│   └── consumer/main.go             # 消费者 CLI：franz-go 手动提交 + Rebalance 日志 + 崩溃注入 + 跨进程幂等 + DLQ
└── internal/
    ├── event/order_event.go         # 订单事件模型与毒丸载荷校验（ErrPoisonPayload）
    ├── idempotency/                 # 幂等去重存储接口（MemoryStore 单测 + FileStore 跨进程模拟唯一索引）
    └── processor/                   # 核心消费状态机（解耦于网络，可高速运行全场景单测与 -race 检测）
```

---

## 2. 实验前准备（Windows PowerShell）

### 2.1 启动本机 Redpanda 与可视化 Console

```powershell
Set-Location E:\workspace\golangExpert\infra
docker compose --profile mq up -d
docker compose --profile mq ps
```

确认 `gx-redpanda` 状态为 `(healthy)`，并打开浏览器确认 Redpanda Console 可访问：**[http://localhost:8085](http://localhost:8085)**。

### 2.2 进入实验目录并跑通离线单元测试（含 `-race` 竞态检查）

```powershell
Set-Location E:\workspace\golangExpert\docs\03-distributed-arch\labs\lab01-redpanda-zero-to-one
go vet ./...
go test -race -v ./...
```

**预期验收结果**：所有测试（并发幂等抢占、毒丸直进 DLQ、瞬时故障退避重试、DLQ 重放释放锁、DLQ 失败禁 Commit）全部 `PASS`，零竞态警告！

---

## 3. 五大沉浸式端到端实验（全部在 Redpanda 实机验证）

> **提示**：实验过程中建议在屏幕一侧保持浏览器打开 **[http://localhost:8085](http://localhost:8085)**，每跑完一步就去刷新 **Topics** 和 **Consumer Groups** 面板，把日志和可视化界面一一对应！

---

### 实验 A：分区路由与局部顺序性对比（有 Key vs 无 Key）

**目标**：验证 `Key = order_id` 如何让同一笔订单的 5 个状态事件 100% 落入同一个 Partition 且严格有序；以及去掉 Key 后会发生什么。

```powershell
# 1. 重置干净 Topic（自动建 3 个分区），按 Key=order_id 发送同一订单的 5 个状态流转
go run ./cmd/producer -reset-topic -scenario ordering
```

**观察重点**：输出中 5 条消息（`CREATED → PAID → PACKED → SHIPPED → DELIVERED`）的 `Partition` 编号**完全一致**，`Offset` 严格递增 `0 → 1 → 2 → 3 → 4`！

```powershell
# 2. 对照反例：加上 -no-key 再发一次！
go run ./cmd/producer -scenario ordering -no-key
```

**观察重点**：没有 `Key` 时（实验中 `-no-key` 显式切换为 `RoundRobinPartitioner` 模拟生产多实例无 Key 轮询），5 个状态会被打散到 `Partition 0 / 1 / 2` 不同分区！一旦有多个消费者并发拉取不同分区，`SHIPPED` 随时可能比 `CREATED` 先到达数据库！

---

### 实验 B：多消费者组扩容 + 亲手杀节点观察 Rebalance 与 Lag 清零

**目标**：体验 3 分区下 2 个消费者并行瓜分分区，并在高速灌入洪峰时亲手 `Ctrl+C` 杀掉一个消费者，亲眼观察秒级 Rebalance 接管！

1. **先重置 Topic 并清理上次本地去重目录**：
   ```powershell
   Remove-Item -Recurse -Force .dedup-state -ErrorAction SilentlyContinue
   go run ./cmd/producer -reset-topic -scenario basic
   ```
2. **打开 PowerShell 终端 1，启动 `worker-A`（故意加 400ms 耗时方便肉眼观察）**：
   ```powershell
   Set-Location E:\workspace\golangExpert\docs\03-distributed-arch\labs\lab01-redpanda-zero-to-one
   go run ./cmd/consumer -name worker-A -group lab01-group-b -delay 400ms
   ```
   你会立刻看到日志：
   ```text
   [worker-A] >>> REBALANCE ASSIGNED partitions: map[lab01.orders:[0 1 2]]
   ```
   此时 `worker-A` 一个人扛下了全部 3 个分区 `[0, 1, 2]`。

3. **打开 PowerShell 终端 2，用完全相同的 `-group` 启动 `worker-B`**：
   ```powershell
   Set-Location E:\workspace\golangExpert\docs\03-distributed-arch\labs\lab01-redpanda-zero-to-one
   go run ./cmd/consumer -name worker-B -group lab01-group-b -delay 400ms
   ```
   **立刻盯紧两个终端**：
   - `worker-A` 打印 `REBALANCE REVOKED` 交出 1 个或 2 个分区；
   - `worker-B` 打印 `REBALANCE ASSIGNED` 接手分到的分区！

4. **打开 PowerShell 终端 3，一次性灌入 60 条洪峰订单**：
   ```powershell
   Set-Location E:\workspace\golangExpert\docs\03-distributed-arch\labs\lab01-redpanda-zero-to-one
   go run ./cmd/producer -scenario burst -count 60
   ```
   - 此时立刻刷新浏览器 **[http://localhost:8085/groups/lab01-group-b](http://localhost:8085/groups/lab01-group-b)**，亲眼看 **Total Lag** 瞬间跳到 `~60` 然后双管齐下飞速下降！
   - **趁着还在消费的半路上，切到终端 2 按 `Ctrl+C` 优雅杀掉 `worker-B`！**
   - 观察终端 1 的 `worker-A`：毫秒级打印 `REBALANCE ASSIGNED` 重新接管 `worker-B` 留下的分区，**零丢单**把剩下所有消息全部消费完毕，Console 的 Lag 最终归 `0`！

> **额外加餐验证（过度扩容空转）**：如果你此时同时打开 **4 个终端**（`worker-A/B/C/D`，全部用 `-group lab01-group-b`），你会亲眼看到其中有 **1 个 Worker 分配到的分区列表为空 `map[]`**——完美印证了 `01a` 的并发上限铁律！

---

### 实验 C：复现 At-least-once 崩溃重投 & 对比“有/无幂等保护”的生死差距

**目标**：模拟生产中最可怕的 1 毫秒时间窗——**消费者刚把订单写进数据库、还没来得及 Commit Offset 就直接崩溃退出**！

```powershell
# 1. 重置干净环境并发送 3 条基础消息
Remove-Item -Recurse -Force .dedup-state -ErrorAction SilentlyContinue
go run ./cmd/producer -reset-topic -scenario duplicate
```

注意：`duplicate` 剧本发了 3 条具有**完全相同 `EventID`** 的订单消息（既测试重复投递，也方便演示崩溃重投）。

#### 对比组 1（反面教材 ❌：关闭幂等 `-idempotent=false`）
```powershell
# 让 worker-no-idemp 在处理完第 1 条后故意不 Commit 直接崩溃（模拟 kill -9）
go run ./cmd/consumer -name worker-crash -group lab01-group-noidemp -idempotent=false -mode crash-before-commit -crash-after 1 -delay 50ms
```
你会看到 `worker-crash` 打印 `[PROCESSED]` 后立刻打印 `💥 SIMULATED CRASH!` 退出。现在启动另一个实例接管：
```powershell
go run ./cmd/consumer -name worker-takeover -group lab01-group-noidemp -idempotent=false -delay 50ms -max-messages 3
```
**灾难现象**：总共只有 1 笔业务事件（发了 3 条重复），加上 `worker-crash` 已经执行了 1 次、崩溃后又被 `worker-takeover` 从 Offset `0` 重新消费 3 次——**同一笔 199 元订单竟然被扣款/履约了整整 4 次！**

#### 对比组 2（生产标准 ✅：开启跨进程共享幂等 `-idempotent=true`）
```powershell
Remove-Item -Recurse -Force .dedup-state -ErrorAction SilentlyContinue

# 1. worker-A 处理完第 1 条（已写入跨进程共享去重目录 .dedup-state）后，故意在 Commit 前崩溃！
go run ./cmd/consumer -name worker-A -group lab01-group-idemp -idempotent=true -mode crash-before-commit -crash-after 1 -delay 50ms

# 2. worker-B 接管该消费组，重新从 Offset 0 拉取全部 3 条消息：
#    注意：因为 worker-A 是模拟 kill -9 硬崩溃（没机会调 Close 发 LeaveGroup），
#    worker-B 会正常等待几秒钟（SessionTimeout 默认 10s，生产默认 45s）让 Broker 检测到心跳超时后再接管分区！
go run ./cmd/consumer -name worker-B -group lab01-group-idemp -idempotent=true -delay 50ms -max-messages 3
```
**预期结果（震撼时刻！）**：
- `worker-A` 执行了 1 次业务（`biz_exec_total=1`）后崩溃；
- `worker-B` 从 Offset `0` 拉取了全部 3 条，但日志全部打印 **`[SKIP_DUP ] ... -> blocked by idempotency store!`**，`processed=0 | dup_skipped=3`！
- **跨两个独立进程，真正的业务副作用严格恰好执行了 `1` 次（Effectively-once）！**

---

### 实验 D：毒丸消息注入 & 在 Redpanda Console 查看死信队列（DLQ）

**目标**：验证单条坏消息绝不阻塞后续正常订单，且完整诊断元数据被自动送入 `lab01.orders.dlq`。

```powershell
# 1. 重置干净环境，发送 4 条混合消息（好消息 → 损坏 JSON → 负数金额 → 好消息）
Remove-Item -Recurse -Force .dedup-state -ErrorAction SilentlyContinue
go run ./cmd/producer -reset-topic -scenario poison

# 2. 启动消费者处理完这 4 条消息后自动退出
go run ./cmd/consumer -name worker-dlq -group lab01-group-dlq -delay 50ms -max-messages 4
```

**预期终端输出摘要**：
```text
=== Consumer [worker-dlq] Summary: handled=4 | processed=2 | dup_skipped=0 | sent_to_dlq=2 ===
```

**立刻打开浏览器核查现场**：
访问 **[http://localhost:8085/topics/lab01.orders.dlq](http://localhost:8085/topics/lab01.orders.dlq)** → 点击 **Messages** → 展开任意一条死信消息的 **Headers**，你将亲眼看到自动附加的完整排障证据链：
- `x-dlq-original-topic`: `lab01.orders`
- `x-dlq-original-partition`: `<原分区号>`
- `x-dlq-original-offset`: `<原偏移量>`
- `x-dlq-reason`: `poison payload: invalid json...` / `amount_cents must be > 0, got -999`
- `x-dlq-attempts`: `1`

---

### 实验 E（进阶）：模拟下游数据库闪断，观察指数退避重试 + 超限进 DLQ

```powershell
Remove-Item -Recurse -Force .dedup-state -ErrorAction SilentlyContinue
go run ./cmd/producer -reset-topic -scenario duplicate

# 打开 -fail-transient，模拟每条消息下游均超时（首次 + 2 次退避重试 = 3 次全部失败后送入 DLQ）
go run ./cmd/consumer -name worker-retry -group lab01-group-retry -fail-transient=true -max-retries 2 -delay 50ms -max-messages 3
```

观察日志中的 `Attempts=3` 和时间间隔（200ms → 400ms 指数退避），并验证由于业务彻底失败释放了去重锁，后续关闭 `-fail-transient` 重放同一 `event_id` 依然能够成功消费！

---

## 4. 实验收尾清理（可选）

```powershell
Set-Location E:\workspace\golangExpert\docs\03-distributed-arch\labs\lab01-redpanda-zero-to-one
Remove-Item -Recurse -Force .dedup-state -ErrorAction SilentlyContinue
```
