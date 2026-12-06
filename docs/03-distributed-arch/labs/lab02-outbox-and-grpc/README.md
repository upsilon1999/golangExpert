# Mini-Lab 2 — 分布式一致性（Redis+Lua / 分布式锁 / Outbox）与 gRPC 级联取消实战

> **所属章节**：
> - [02 — 分布式一致性与分布式锁：Redis+Lua、Outbox 与 Saga](../../02-distributed-consistency-and-locks.md)
> - [03 — 微服务拆分边界、Protobuf 演化与 gRPC 生产实战](../../03-grpc-and-service-boundaries.md)  
> **预计实操时间**：45 ~ 60 分钟  
> **实验环境**：Go 1.23+、Windows PowerShell；实验 A/B/C/E 零外部依赖开箱即跑，实验 D 需启动本机 Docker Redis（`--profile core`）

---

## 1. 实验目标与目录结构

本实验将 `Stage 3A（下）` 最抽象的 4 大分布式机制浓缩为可直接编译、可跑 `-race` 竞态检查、可肉眼观察故障现场的工程化实验：

```text
lab02-outbox-and-grpc/
├── proto/inventory/v1/inventory.proto   # 标准 proto3 契约（含 reserved、enum UNSPECIFIED、Unary + Server Streaming）
├── gen/inventoryv1/                     # 与 inventory.proto 1:1 对应的真实二进制 Protobuf + gRPC 绑定代码
├── internal/
│   ├── seckill/                         # Redis + Lua 四合一原子预扣 + 分布式锁（SET NX PX + Token Lua解锁 + Watchdog）
│   ├── outbox/                          # Transactional Outbox 本地消息表 + 多实例 SKIP LOCKED 轮询中继器
│   └── grpcinv/                         # gRPC 库存服务 + 拦截器（Metadata 透传 + Panic Recovery）+ Deadline 级联取消
└── cmd/
    ├── redis-demo/main.go               # 连真实 Docker Redis 复现“非原子超卖 vs Lua 零超卖 + 分布式锁防误删”
    ├── outbox-demo/main.go              # 模拟 DB 回滚与 Redpanda 断网宕机，观察 Outbox 零丢单自动补发
    ├── grpc-server/main.go              # 独立库存 gRPC 服务端（默认 :50051；FlashFlow V2 项目规划为 :9091）
    └── grpc-client/main.go              # gRPC 客户端（Unary 扣减 / 级联超时取消 / Server Streaming 实时订阅）
```

---

## 2. 实验 A：全链路离线单元测试 + `-race` 竞态验证（零 Docker 依赖）

在 Windows PowerShell 中进入实验目录，先跑静态检查与并发竞态测试：

```powershell
Set-Location E:\workspace\golangExpert\docs\03-distributed-arch\labs\lab02-outbox-and-grpc
go vet ./...
go test -race -v ./...
```

**你会亲眼看到以下 12 个核心断言全部 `PASS`**：
1. **`TestNaiveDeductCausesOverselling`**：60 并发抢 10 个库存，非原子 `GET → 判断 → DECR` 必然把库存扣成负数（亲眼复现 TOCTOU 超卖）；
2. **`TestAtomicLuaSeckillZeroOversellAndOnePerUser`**：100 个用户每人连点 3 次（300 并发）抢 20 个库存，原子 Lua 精准放出 20 单、剩余库存严格为 `0`、补偿回补二次调用幂等；
3. **`TestDistributedLockTokenPreventsDeletingOthersLock`**：模拟 Worker A 业务超时锁过期、Worker B 抢到锁后，Worker A 用 Lua+Token 解锁被精准拒绝（保住 B 的锁），而无校验 `DEL` 直接把 B 的锁误删；
4. **`TestOutboxAtomicityNoGhostEventOnDBRollback`**：DB 事务报错回滚时，`orders` 与 `outbox_events` 均为 `0`，绝不产生幽灵事件；
5. **`TestOutboxSurvivesMQOutageAndCatchesUp`**：MQ 断网期间 5 笔下单全部成功入库；MQ 恢复后 Relay 自动把 5 条 `PENDING` 全部补发为 `SENT`；
6. **`TestMultipleRelaysSkipLockedNoDuplicateClaim`**：4 个并发 Relay 实例同时抢 40 条待发事件，`FOR UPDATE SKIP LOCKED` 语义保证零重复抢占且 `-race` 零竞态；
7. **`TestPoisonEventTransitionsToDeadWithoutBlockingOthers`**：永久失败的毒丸事件超过 `MaxRetries` 自动转 `DEAD`，同批正常订单立刻送达不阻塞；
8. **`TestProtobufBinaryEncodingIsCompactAndLossless`**：对比真实二进制 Protobuf 与 JSON 字节大小（缩小约 50%+）；
9. **`TestUnaryReserveStockIdempotencyAndMetadataPropagation`**：验证 Unary 扣库存、幂等键防重扣，以及客户端拦截器注入的 `x-request-id` 通过 HTTP/2 Metadata 完整送达服务端；
10. **`TestContextDeadlinePropagationAndCascadingCancellation`**：模拟 `Gateway (140ms) → OrderService (耗时 40ms) → InventoryService (慢 SQL 600ms)`，验证 gRPC 自动把剩余 ~100ms 传播给下游，超时瞬间下游立刻中止慢操作（`AbortedOnCancelCount == 1`）且绝不误扣库存；
11. **`TestServerStreamingWatchStock`**：验证服务端流式推送实时库存变化与客户端取消自动清理通道；
12. **`TestServerInterceptorRecoversPanic`**：验证服务端 Handler 意外 `panic` 被拦截器捕获转为 `codes.Internal`，进程屹立不倒。

---

## 3. 实验 B：肉眼观察 Transactional Outbox 扛住 MQ 断网宕机

无需启动任何中间件，直接运行：

```powershell
Set-Location E:\workspace\golangExpert\docs\03-distributed-arch\labs\lab02-outbox-and-grpc
go run ./cmd/outbox-demo
```

**观察重点**：
- 场景 1 注入数据库故障后，`orders=0, outbox_events=0`，证明“业务表 + 本地消息表”同生共死；
- 场景 2 切断 MQ 连接后，4 笔订单依然毫秒级提交成功（状态 `PENDING`），Relay 打印退避重试日志但不崩不丢；
- 场景 3 恢复 MQ 连接后，Relay 自动在下一轮轮询中把 4 条积压事件按 `OrderID` 分区键全部投递并流转为 `SENT`！

---

## 4. 实验 C：双终端实跑 gRPC 服务端 + 级联超时取消 + 服务端流式订阅

> 本教学实验默认使用 gRPC 惯例端口 `:50051`（避免与项目二 `FlashFlow V2` 规划的 `:9091` 冲突）。

### 步骤 1：打开 PowerShell 终端 1，启动库存 gRPC 服务端
```powershell
Set-Location E:\workspace\golangExpert\docs\03-distributed-arch\labs\lab02-outbox-and-grpc
go run ./cmd/grpc-server -addr 127.0.0.1:50051 -stock 20
```

### 步骤 2：打开 PowerShell 终端 2，发起正常 Unary 扣减与幂等重试
```powershell
Set-Location E:\workspace\golangExpert\docs\03-distributed-arch\labs\lab02-outbox-and-grpc
# 首次扣减：SKU-1001 剩余库存 20 -> 18，并携带 x-request-id 透传
go run ./cmd/grpc-client -mode reserve -order ORD-001 -qty 2 -req-id trace-vip-001

# 用相同订单号（相同幂等键）重试：观察返回 DEDUCT_STATUS_DUPLICATE_REQUEST，库存依然是 18！
go run ./cmd/grpc-client -mode reserve -order ORD-001 -qty 2 -req-id trace-vip-002
```

### 步骤 3：亲眼触发 gRPC Context Deadline 级联取消！
```powershell
# 总预算 150ms，中间层先消耗 40ms，服务端模拟慢 SQL 800ms
go run ./cmd/grpc-client -mode timeout -order ORD-SLOW-1 -timeout 150ms -slow 800 -req-id trace-timeout-99
```

**盯紧两个终端**：
- **终端 2（客户端）**：实际只等了约 `~110ms` 就立刻收到 `code=DeadlineExceeded`，没有傻等 800ms；
- **终端 1（服务端）**：结构化日志中清晰打印 `request_id=trace-timeout-99 remaining_deadline_ms=~110 code=DeadlineExceeded duration_ms=~110`——说明服务端收到了上游折算后的**剩余超时**，并在超时瞬间被 `ctx.Done()` 唤醒主动中止了 800ms 的慢操作！

### 步骤 4（可选体验）：服务端流式推送（Server Streaming）
1. 在**终端 2** 启动实时库存订阅（持续 30 秒）：
   ```powershell
   go run ./cmd/grpc-client -mode watch -sku SKU-1001
   ```
2. 新开**终端 3** 执行两次扣库存命令，同时盯紧终端 2 实时跳出的 `[StockEvent]` 推送！
   ```powershell
   Set-Location E:\workspace\golangExpert\docs\03-distributed-arch\labs\lab02-outbox-and-grpc
   go run ./cmd/grpc-client -mode reserve -order ORD-STREAM-1 -qty 3
   go run ./cmd/grpc-client -mode reserve -order ORD-STREAM-2 -qty 2
   ```

最后在终端 1 按 `Ctrl+C`，观察 `grpcServer.GracefulStop()` 打印的优雅退出日志与 `aborted_on_cancel_total` 统计。

---

## 5. 实验 D：连接本机 Docker Redis 7 实机验证 Lua 秒杀与分布式锁

### 步骤 1：确认本机 Docker `core` Profile 已启动
```powershell
Set-Location E:\workspace\golangExpert\infra
docker compose --profile core up -d
docker compose --profile core ps
```
确认 `gx-redis` 状态为 `(healthy)`（监听 `localhost:6379`）。

### 步骤 2：运行真实 Redis 实验程序
```powershell
Set-Location E:\workspace\golangExpert\docs\03-distributed-arch\labs\lab02-outbox-and-grpc
go run ./cmd/redis-demo -redis localhost:6379
```

**你会亲眼看到 3 组实机结果**：
1. **实验 1（非原子 `GET + DECRBY`）**：初始库存 10，80 并发瞬间把真实 Redis 里的库存扣成负数（例如 `-35`）！
2. **实验 2（真实 Redis `EVALSHA` Lua 四合一脚本）**：初始库存 10，50 个用户每人连点 3 次（150 并发），精准放出 10 单、同用户重复点击被拦截、Redis 剩余库存严格为 `0`！
3. **实验 3（真实 Redis 分布式锁）**：
   - 不开 Watchdog 时，Worker A 过期后迟到解锁被 Lua 精准返回 `ErrLockNotOwned`，保住 Worker B 的锁；
   - 开启 Watchdog 后，锁 TTL 仅 `180ms` 但业务耗时 `450ms`，看门狗后台自动续期，Worker D 抢锁失败，业务结束安全释放且零协程泄漏！

---

## 6. 附录：真实生产中如何用 `protoc` 从 `.proto` 生成 Go 代码？

为了让你在 Windows 上无需先折腾 C++ 编译器即可一键跑通上述全部真实 Protobuf + gRPC 实验，本目录的 `gen/inventoryv1/` 已预先生成了与 `proto/inventory/v1/inventory.proto` 100% 字节兼容的代码。

在真实团队协作或未来进入项目二 `FlashFlow V2` 时，修改 `.proto` 后重新生成 Go 代码的标准工具链如下（PowerShell）：

```powershell
# 1. 安装两个 Go 代码生成插件（确保 $env:GOPATH\bin 在系统 PATH 中）
go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.34.2
go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.5.1

# 2. 安装 protoc 编译器（推荐 Windows 使用 winget 或 scoop）
# winget install Google.Protobuf
# 或使用现代工业界替代工具 Buf（单二进制，无需装 protoc）：winget install bufbuild.buf

# 3. 在 lab02-outbox-and-grpc 根目录执行生成命令
protoc `
  --proto_path=proto `
  --go_out=gen/inventoryv1 --go_opt=paths=source_relative `
  --go-grpc_out=gen/inventoryv1 --go-grpc_opt=paths=source_relative `
  proto/inventory/v1/inventory.proto
```
