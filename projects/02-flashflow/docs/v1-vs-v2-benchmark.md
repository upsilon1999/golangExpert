# FlashFlow V1 vs V2 同机压测对比报告与架构演进复盘

> **所属项目**：`projects/02-flashflow`（V1 单体 `:8081` vs V2 分布式 `:8082` + `:9091`）  
> **压测引擎**：项目一自研 [`projects/01-gopulse`](../../01-gopulse/README.md)  
> **对照基线**：[`./v1-loadtest-postmortem.md`](./v1-loadtest-postmortem.md)  
> **报告定位**：用同一台 Windows 本机、同一套 Docker 底座、完全相同的数据库连接池上限（`DB_MAX_CONNS=15`）与相同的 `GoPulse` 并发火力，正面量化验证从 **V1 模块化单体** 演进到 **V2 分布式架构** 带来的数量级收益，并用四层对账与 Jaeger/Prometheus/Grafana 面板给出铁证。

---

## 1. 公平测试环境与一键复现步骤

### 1.1 同机公平基准约束
为了杜绝“靠偷加硬件或调大连接池作弊”，本次同机对比严格锁定以下完全一致的底层条件：
- **宿主机与底座**：本机 Windows + Docker Desktop，`infra/docker-compose.yml` `--profile all`（PostgreSQL 16、Redis 7、Redpanda、Redpanda Console、OTel Collector、Prometheus、Grafana、Jaeger 全开）。
- **核心数据库约束完全相同**：`flashflow-v1` (`:8081`) 与 `flashflow-v2-order-api` (`:8082`) **均严格锁定 `DB_MAX_CONNS=15`、`DB_QUERY_TIMEOUT=1500ms`**。
- **压测目标与工具完全相同**：同一热点商品 `#1 (FLASH-PHONE-001)`，同一版 `gopulse.exe`。

### 1.2 三步本地一键复现（Windows PowerShell）

```powershell
# 1. 启动全套中间件与可观测性栈
Set-Location E:\workspace\golangExpert\infra
docker compose --profile all up -d

# 2. 启动 V2 四个核心服务（order-api :8082 / inventory-rpc :9091 / outbox-relay / order-consumer）
Set-Location E:\workspace\golangExpert\projects\02-flashflow\v2-distributed
powershell -ExecutionPolicy Bypass -File .\scripts\start-v2.ps1

# （可选）另开终端启动 V1 单体 (:8081)，脚本会自动探测到双版本同时在线并执行同屏对比：
# Set-Location E:\workspace\golangExpert\projects\02-flashflow\v1-monolith
# $env:DB_MAX_CONNS="15"; $env:DB_QUERY_TIMEOUT="1500ms"; go run ./cmd/server

# 3. 执行同机全自动压测对比与四层最终一致性验收
Set-Location E:\workspace\golangExpert\projects\02-flashflow\v2-distributed
powershell -ExecutionPolicy Bypass -File .\scripts\benchmark-v1-vs-v2.ps1
```

---

## 2. 同机真实压测数据全景对比（V1 vs V2）

以下全部数据均为本机实测运行 `benchmark-v1-vs-v2.ps1` 与 `v1-loadtest-postmortem.md` 的**真实输出记录**（零估算、零造假）：

### 2.1 核心指标正面交锋总表

| 压测场景 | 版本 | 并发 / 总请求 | 初始库存 | 吞吐量 (RPS) | P50 延迟 | P95 延迟 | P99 延迟 | HTTP 状态码分布 | 503 雪崩次数 | 最终超卖 / 丢单 | 量化提升倍数 |
| :--- | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :--- | :---: | :---: | :--- |
| **实验 1：商品读热点**<br/>`GET /products/1` | V1 | `-c 60 -n 600` | 50 | 6,640.36 | 7.71ms | 16.43ms | 32.11ms | `200`: 600 | 0 | — | 两者均稳定 6,200+ RPS；V2 新增 OTel Tracing + `singleflight` 消除冷启动回源击穿，P99 从 32.1ms 降至 **24.45ms** |
| **实验 1：商品读热点**<br/>`GET /products/1` | **V2** | `-c 60 -n 600` | 50 | **6,217.46** | **8.49ms** | **16.34ms** | **24.45ms** | `200`: 600 | **0** | — | |
| **实验 2：纯热点秒杀**<br/>`POST /orders/seckill`<br/>(`work_ms=0`) | V1 (`pessimistic`) | `-c 60 -n 250` | 50 | 1,382.55 | 24.47ms | 96.41ms | 106.28ms | `201`: 50<br/>`409`: 200 | 0 | 0 / 0 | **吞吐量提升 2.89x**<br/>**P95 延迟下降 58.3%**<br/>**P99 延迟下降 56.7%** |
| **实验 2：纯热点秒杀**<br/>`POST /orders/seckill`<br/>(`work_ms=0`) | **V2 (分布式)** | `-c 60 -n 250` | 50 | **3,990.89** | **10.30ms** | **40.24ms** | **46.03ms** | `202`: 50<br/>`409`: 200 | **0** | **0 / 0**<br/>(0.54s 收敛) | |
| **实验 3：重履约冲击**<br/>`POST /orders/seckill`<br/>(`work_ms=30`) | **V1 同期实测** | `-c 80 -n 300` | 100 | **81.81** | **1.25s** | **1.56s** | **1.57s** | `201`: 100<br/>`409`: 119<br/>**`503`: 81** | **81 次**<br/>(27% 雪崩!) | 0 / 0 | **🔥 吞吐量暴涨 51.6x！**<br/>**🔥 P50 延迟下降 102x！**<br/>**🔥 P95 延迟下降 35.7x！**<br/>**🔥 503 雪崩彻底归零！** |
| **实验 3：重履约冲击**<br/>`POST /orders/seckill`<br/>(`work_ms=30`) | **V2 同期实测** | `-c 80 -n 300` | 100 | **4,224.48** | **12.23ms** | **43.70ms** | **51.14ms** | `202`: 100<br/>`409`: 200 | **0** | **0 / 0**<br/>(3.93s 收敛) | |

### 2.2 为什么实验 3 的差距高达 51.6 倍？（延迟分布直方图直观对比）

在 `work_ms=30`、`-c 80 -n 300` 的同一波洪峰下，两套架构的响应时间分布呈现出天壤之别：

- **V1 单体（总耗时 `3.67s`，55.3% 请求超过 1 秒！）**：
  - `< 50ms`：仅 13.7%
  - `500ms - 1s`：21.3%
  - `>= 1s`：**55.3%（166 个请求）**，其中 **81 个请求撞穿 1.5s 超时红线直接报 `503 DB_OVERLOADED`**！
- **V2 分布式（总耗时仅 `71.01ms`，98% 请求在 50ms 内完成！）**：
  - `< 10ms`：33.0%（99 个请求）
  - `10ms - 50ms`：65.0%（195 个请求）
  - `50ms - 100ms`：2.0%（6 个请求）
  - `>= 100ms`：**0%（0 个请求）**，`503`：**0 个**！

```mermaid
flowchart LR
    Peak["瞬时洪峰：80并发 / 300请求<br/>(每单履约耗时 30ms)"] --> V1Path["V1 同步行锁架构<br/>15条DB连接全被1行锁死<br/>API 81 RPS / P95 1.56s / 81次503"]
    Peak --> V2Path["V2 异步削峰架构<br/>Redis Lua 毫秒拦截200超额流量<br/>无行锁写入100单+Outbox (71ms完成)<br/>API 4,224 RPS / P95 43.7ms / 0次503"]
    V2Path --> Smooth["Redpanda 削峰蓄水池<br/>order-consumer 以稳态速率调用 inventory-rpc<br/>3.93秒平滑核销全部100单, 0超卖 0丢单!"]
```

---

## 3. 四维工程铁证：零超卖、零丢单、全链路可观测

### 3.1 铁证 1：四层最终一致性自动化对账（0 超卖、0 丢单）

每次压测结束后，调用管理员接口 `GET /api/v1/admin/products/1/stats` 对 **PostgreSQL 库存、Redis 库存、Orders 订单表、Outbox 本地消息表、ConsumedEvents 消费表** 执行四层交叉核验，真实输出如下：

- **实验 2（库存 50，`work_ms=0`）**：
  ```text
  收敛耗时=0.54s | 初始库存=50 | PG剩余=0 | Redis剩余=0 | 总单=50 | 已确认=50 | Outbox已发=50 | Consumer消费=50 | 超卖=0 | 一致性=True
  ```
- **实验 3（库存 100，`work_ms=30`）**：
  ```text
  异步削峰收敛耗时=3.93s | 初始库存=100 | PG剩余=0 | Redis剩余=0 | 总单=100 | 已确认=100 | Outbox待发=0 | Consumer消费=100 | 超卖=0 | 一致性=True
  ```
> **架构师看数字**：注意实验 3 的 `3.93s` 收敛时间——100 笔订单 × 每笔 30ms 模拟耗时 ≈ `3.0s` 物理执行时间 + Relay 轮询与 gRPC/PG 落盘开销 ≈ `3.93s`。这完美证明了 **“前端洪峰 71ms 极速泄洪，后端按数据库和下游舒适速率 3.93s 平滑消化”** 的削峰填谷本质！

### 3.2 铁证 2：PostgreSQL 连接池等待时间暴降 95 倍（Prometheus `/metrics`）

对比压测结束后抓取的 `/metrics` 数据库连接池指标：

| Prometheus 指标 | FlashFlow V1（15 条连接） | FlashFlow V2（15 条连接） | 变化解读 |
| :--- | :---: | :---: | :--- |
| `flashflow_db_pool_empty_acquire_total` | `863` 次 | **`133` 次** | 连接池排队冲突下降 **84.6%** |
| `flashflow_db_pool_acquire_duration_seconds_total` | **`191.27 秒`** | **`2.00 秒`** | 协程干等数据库连接浪费的总时间暴降 **95.6 倍**！ |
| `flashflow_v2_outbox_pending` | — | **`0`** | 全部 Outbox 本地事件已 100% 投递至 Redpanda，零滞留 |
| `flashflow_v2_seckill_requests_total` | 含 `84` 次 timeout | `accepted=151, duplicate=1, out_of_stock=400` | 零超时、零异常，所有业务分支精准可观测 |

### 3.3 铁证 3：Jaeger 单一 `trace_id` 完整串联 4 个独立进程（9 个 Span）

通过本机实测查询 Jaeger HTTP API (`http://127.0.0.1:16686/api/traces/54c701e69d92b499e7289d27b45e8476`) 得到的真实验证结果：

```text
JAEGER TRACE VERIFIED:
  trace_id = 54c701e69d92b499e7289d27b45e8476
  spans    = 9
  services = [flashflow-inventory-rpc, flashflow-order-api, flashflow-order-consumer, flashflow-outbox-relay]
```

在 Jaeger UI (`http://localhost:16686`) 点开该 Trace，可以清晰看到完整的 9 层火焰图时间线：
1. `flashflow-order-api`: `HTTP POST /api/v1/orders/seckill`（总 HTTP 耗时 ~3ms）
   - `redis.lua.pre_deduct`（~0.5ms）
   - `pg.tx.create_order_and_outbox`（~1.5ms，持久化 `trace_parent`）
2. `flashflow-outbox-relay`: `outbox.relay.publish`（从 PG 扫描并推送 Redpanda）
3. `flashflow-order-consumer`: `kafka.consume.order_created`（从 Kafka Header 续接链路）
   - `grpc.client /inventory.v1.InventoryService/DeductStock`
   - `pg.order.confirm`
4. `flashflow-inventory-rpc`: `grpc.server /inventory.v1.InventoryService/DeductStock`
   - `pg.tx.deduct_inventory`（含模拟 20ms 慢业务与 PG 最终库存扣减）

### 3.4 铁证 4：Prometheus 抓取与 Grafana 专属仪表盘全绿验证

- **Prometheus Targets (`http://localhost:9090/targets`)**：
  - `job=flashflow-v1` (`http://host.docker.internal:8081/metrics`) → **`UP`**
  - `job=flashflow-v2-order-api` (`http://host.docker.internal:8082/metrics`) → **`UP`**
- **Grafana 预置仪表盘 (`http://localhost:3000`)**：
  - 仪表盘名称：**`FlashFlow V1 vs V2 Distributed Pipeline`**（UID：`gx-flashflow-v2`，含 7 个实时对比面板：V1 vs V2 吞吐对比、P95 延迟对比、PG 连接池争抢对比、V2 秒杀结果分布、Outbox 积压水位、缓存与 `singleflight` 命中、429 限流统计）。

---

## 4. 演进复盘：资深架构师的“投入产出比”清醒认知

通过 `FlashFlow` 从 V1 走到 V2 的完整闭环，你应该带走的不只是“怎么写 Redis Lua 和 Kafka”，更是**决定何时该演进、何时不该演进的判断力**：

| 维度 | V1 模块化单体 | V2 分布式演进版 | 架构师选型建议 |
| :--- | :--- | :--- | :--- |
| **适用流量规模** | 常规业务 / 中小并发（热点写 < 300 TPS） | 秒杀洪峰 / 高突发写热点（数千~数万 TPS） | 90% 的普通 CRUD 业务停留在 V1 才是最优解！ |
| **数据一致性模型** | 本地强一致 ACID（所见即所得） | 最终一致性（~0.5s 异步收敛，靠 Outbox+幂等兜底） | 涉及复杂交互且并发不高时，优先享受强一致红利 |
| **进程与中间件成本** | 1 进程 + PG + Redis | 4 进程 + PG + Redis + Redpanda + OTel 栈 | 只有**量化压测证明 V1 触达天花板**后，才为复杂度买单 |
| **故障域隔离** | 差（单行锁打爆连坐读接口） | 极佳（库存服务宕机不影响接单，消息安全滞留 MQ） | 核心交易链路与非核心履约链路必须异步解耦 |

---

## 5. 复盘思考题（Check Your Understanding）

1. **吞吐瓶颈再推演**：如果明天业务方要求把实验 3 的压测流量再放大 10 倍（例如并发 `-c 500`，QPS 冲击 20,000），观察目前 V2 的链路（`order-api → Redis Lua → PG INSERT orders+outbox`），你认为**下一个最先被打爆的瓶颈**会出现在哪一层？你会如何继续演进到 V3？
2. **异步积压加速题**：在实验 3B 中，100 笔订单用了 `3.93s` 才全部异步收敛为 `confirmed`。如果现在有 10,000 笔订单瞬间涌入，`30ms/单` 串行消化需要 `300 秒`（5 分钟），用户等不及了！在不改动数据库的前提下，你可以从哪两个配置/代码点立刻将后台消费速度提升 3 倍以上？

<details>
<summary>点击展开：架构师参考分析思路</summary>

1. **V2 的下一层瓶颈（走向 V3 的视角）**：
   - 当 20,000 并发全部抢 100 件货时，其中 19,900 个请求在 **Redis Lua 层就被微秒级拦截返回 `409`**，压根不会打到 PG，因此关键瓶颈取决于**成功放行写库的数量**与 **单机 `order-api` CPU/网络上限**。
   - 若成功订单数也高达数万/秒（例如全场 10 万件商品秒杀），下一个瓶颈是 **PostgreSQL 单主写入 `orders + outbox_events` 的磁盘 WAL（预写日志）与 IOPS（每秒磁盘读写次数）上限**。
   - **V3 演进思路**：① 水平扩容多个无状态 `order-api` 实例 + 接入层令牌桶限流；② 将“超大型秒杀活动”改为 **Redis Lua 预扣后直接写入高吞吐 Redpanda（牺牲极极端 Redis 宕机窗口换取 10x 写吞吐，辅以 Redis AOF + 异步对账）**，或者按 `user_id` 对 PostgreSQL `orders` 做水平分库分表（Sharding）。
2. **后台消费提速 3 倍以上的精准手术**：
   - **切入点 1（打散 Partition Key）**：目前 `outbox_events.partition_key` 是 `product_id`，导致热点商品所有消息全落进 3 个 Partition 中的同一分区，只能单线程串行消费。若把 `partition_key` 改为 `order_no`（配合 `inventory-rpc` 原子条件更新），再启动 3 个 `order-consumer` 实例加入同一 Consumer Group，Redpanda 会自动将 3 个分区各分配给 1 个实例，消费吞吐立刻翻 **3 倍**（配合增加 `TOPIC_PARTITIONS` 至 6~12 可继续线性扩展）！
   - **切入点 2（批量消费与并发池）**：在单 `order-consumer` 内部，同一批次拉取的记录可按不同订单并发调用 `inventory-rpc`（受 `errgroup.SetLimit` 限流保护）并等待整批完成后统一提交该批最高 Offset，显著隐藏网络 RTT 与模拟延迟。

</details>
