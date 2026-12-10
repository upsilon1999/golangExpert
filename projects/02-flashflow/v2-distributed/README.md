# FlashFlow V2 — 高并发分布式演进版（运行与实操手册）

> **所属项目**：项目二 `02-flashflow`（Stage 3 分布式架构结业实战）  
> **端口规划**（严格对齐 [`docs/design/03-infra-and-docker-design.md`](../../../docs/design/03-infra-and-docker-design.md)，与 V1 `:8081` 零冲突）：
> - `order-api`（HTTP API + Prometheus `/metrics`）：`http://127.0.0.1:8082`
> - `inventory-rpc`（独立库存 gRPC 服务）：`127.0.0.1:9091`
> - `outbox-relay`（PG Outbox → Redpanda 中继进程）：后台守护进程
> - `order-consumer`（Redpanda 消费者组 → gRPC 核销 → PG 确认）：后台守护进程

---

## 1. 全链路数据流一览

```mermaid
flowchart LR
    Client["GoPulse / 客户端"] --> API["order-api (:8082)<br/>限流 + OTel + JWT + singleflight"]
    API --> Redis[("Redis 7<br/>Lua 原子预扣防超卖")]
    API --> PG[("PostgreSQL 16<br/>无行锁同事务写<br/>orders + outbox_events")]
    PG --> Relay["outbox-relay<br/>FOR UPDATE SKIP LOCKED"]
    Relay --> MQ[("Redpanda (:19092)<br/>flashflow.order.created")]
    MQ --> Consumer["order-consumer<br/>手动 Commit + consumed_events 幂等<br/>+ 熔断/退避重试 + DLQ"]
    Consumer -- "gRPC + Deadline + traceparent" --> Inv["inventory-rpc (:9091)<br/>inventory_deductions 幂等核销"]
    Inv --> PG
    API -. "OTLP gRPC :4317" .-> Jaeger["Jaeger (:16686)<br/>单一 trace_id 跨 4 进程火焰图"]
    API -. "/metrics" .-> Graf["Prometheus (:9090) & Grafana (:3000)"]
```

---

## 2. 环境准备与 30 秒一键启动（Windows PowerShell）

### 第一步：启动全套本机 Docker 底座（PostgreSQL + Redis + Redpanda + OTel/Prometheus/Grafana/Jaeger）

```powershell
Set-Location E:\workspace\golangExpert\infra
docker compose --profile all up -d
docker ps --format "table {{.Names}}\t{{.Status}}"
```

确认 `gx-postgres`、`gx-redis`、`gx-redpanda`、`gx-redpanda-console`、`gx-otel-collector`、`gx-prometheus`、`gx-grafana`、`gx-jaeger` 全部健康运行。

### 第二步：一键编译并启动 V2 四个核心服务

```powershell
Set-Location E:\workspace\golangExpert\projects\02-flashflow\v2-distributed
powershell -ExecutionPolicy Bypass -File .\scripts\start-v2.ps1
```

> **你也可以手动开 4 个终端逐一启动（适合断点调试与观察每个进程的 JSON 结构化日志）**：
> ```powershell
> # 终端 1：独立库存 gRPC 服务 (:9091)
> go run ./cmd/inventory-rpc
>
> # 终端 2：订单高并发 HTTP API (:8082)
> go run ./cmd/order-api
>
> # 终端 3：Transactional Outbox 中继进程
> go run ./cmd/outbox-relay
>
> # 终端 4：Redpanda 异步履约消费者进程
> go run ./cmd/order-consumer
> ```

### 第三步：实验结束后一键优雅停止全部 V2 进程

```powershell
Set-Location E:\workspace\golangExpert\projects\02-flashflow\v2-distributed
powershell -ExecutionPolicy Bypass -File .\scripts\stop-v2.ps1
```

---

## 3. 预设测试账号与核心 API 清单

`order-api` 启动时会自动执行幂等数据库迁移（兼容 V1 表结构并新增 `outbox_events`、`consumed_events`、`inventory_deductions`）及演示数据初始化：

| 角色 | Email | 密码 | 权限 |
| :--- | :--- | :--- | :--- |
| 管理员 | `admin@flashflow.dev` | `Admin#2026` | 重置库存（同步预热 Redis）、查看四层一致性对账、创建商品 |
| 普通买家 | `demo@flashflow.dev` | `User#2026` | 浏览商品、发起高并发秒杀、查询个人订单 |

| 方法与路径 | 说明 | 状态码 |
| :--- | :--- | :--- |
| `GET /healthz` / `GET /readyz` | 存活与依赖（PG + Redis）就绪探针 | `200` / `503` |
| `GET /metrics` | Prometheus 指标（含 RED、`pgxpool`、`singleflight`、`ratelimit`、`outbox_pending`） | `200` |
| `POST /api/v1/auth/login` | 登录签发 Access + Refresh JWT | `200` |
| `GET /api/v1/products/:id` | 商品详情（Redis Cache-Aside + Null Cache + **`singleflight` 防击穿**） | `200` / `404` |
| `POST /api/v1/orders/seckill` | **V2 异步秒杀下单**（限流 → Redis Lua 预扣 → 无行锁写 Order+Outbox，响应头含 `X-Trace-ID`） | `202 Accepted` / `409` / `429` |
| `GET /api/v1/orders` | 个人订单游标分页（观察状态从 `pending_confirm` 收敛为 `confirmed`） | `200` |
| `POST /api/v1/admin/products/:id/reset-stock` | 管理员重置库存并同步预热 Redis 与清空历史流水 | `200` |
| `GET /api/v1/admin/products/:id/stats` | **四层全链路最终一致性对账快照**（PG/Redis/Order/Outbox/Consumer） | `200` |

---

## 4. 手工全链路单笔追踪验证（PowerShell → Jaeger 火焰图）

跑完下面 4 行命令，你可以拿着输出的 `TraceID` 直接去 Jaeger 查看跨越 4 个服务的完整火焰图：

```powershell
# 1. 登录普通买家
$login = Invoke-RestMethod -Method Post -Uri "http://127.0.0.1:8082/api/v1/auth/login" `
  -ContentType "application/json" -Body '{"email":"demo@flashflow.dev","password":"User#2026"}'
$token = $login.data.tokens.access_token

# 2. 发起一笔带幂等键的秒杀请求（返回 202 Accepted）
$res = Invoke-RestMethod -Method Post -Uri "http://127.0.0.1:8082/api/v1/orders/seckill" `
  -Headers @{ Authorization = "Bearer $token"; "X-Idempotency-Key" = "demo-trace-$(Get-Random)" } `
  -ContentType "application/json" -Body '{"product_id":1,"quantity":1,"work_ms":20}'

Write-Host "OrderNo=$($res.data.order.order_no) Status=$($res.data.order.status) TraceID=$($res.data.trace_id)"

# 3. 1 秒后查询该订单：状态已异步推进为 confirmed！
Start-Sleep -Seconds 1
$ord = Invoke-RestMethod -Method Get -Uri "http://127.0.0.1:8082/api/v1/orders/$($res.data.order.id)" `
  -Headers @{ Authorization = "Bearer $token" }
Write-Host "Final Order Status=$($ord.data.status)"
```

现在打开三个本机可观测性面板亲眼验证：
1. **Jaeger UI** (`http://localhost:16686`)：左上角搜索刚才打印的 `TraceID`，亲眼看到 **`flashflow-order-api` → `flashflow-outbox-relay` → `flashflow-order-consumer` → `flashflow-inventory-rpc`** 四进程 7 层 Span 完美串联！
2. **Redpanda Console** (`http://localhost:8085`)：进入 `Topics → flashflow.order.created`，点开最新消息查看 JSON Payload 与 Kafka Header 中的 `traceparent`；进入 `Consumer Groups → flashflow-order-fulfillment` 确认 `Lag = 0`。
3. **Grafana** (`http://localhost:3000`，`admin/admin`)：打开预置仪表盘 **`FlashFlow V1 vs V2 Distributed Pipeline`**，实时对比 V1 与 V2 的 QPS、P95 延迟与连接池水位！

---

## 5. 一键同机对比压测（V1 vs V2）与单元测试

```powershell
# 运行零 Docker 依赖的单元测试与竞态检测（全部必须 PASS）
Set-Location E:\workspace\golangExpert\projects\02-flashflow\v2-distributed
go vet ./...
go test -race -v ./...

# 运行 V1 vs V2 同机 GoPulse 压测与零超卖/零丢单最终一致性验收
powershell -ExecutionPolicy Bypass -File .\scripts\benchmark-v1-vs-v2.ps1
```

---

## 6. 配套深度文档导航

- **V2 分布式架构深度剖析**：[`../docs/v2-architecture.md`](../docs/v2-architecture.md)
- **V1 vs V2 同机实测对比报告**：[`../docs/v1-vs-v2-benchmark.md`](../docs/v1-vs-v2-benchmark.md)
- **ADR-003（为什么选 Transactional Outbox）**：[`../docs/adr/003-transactional-outbox.md`](../docs/adr/003-transactional-outbox.md)
- **ADR-004（为什么拆分 gRPC 库存服务）**：[`../docs/adr/004-grpc-inventory-split.md`](../docs/adr/004-grpc-inventory-split.md)
