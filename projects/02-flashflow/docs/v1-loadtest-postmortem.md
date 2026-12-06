# FlashFlow V1 压测打爆与瓶颈诊断报告（Postmortem）

> **所属项目**：`projects/02-flashflow/v1-monolith`（监听 `:8081`）  
> **压测武器**：项目一自研高并发压测引擎 [`projects/01-gopulse`](../../01-gopulse/README.md)  
> **实验目标**：拒绝纸上谈兵！亲手用 `GoPulse` 对 `FlashFlow V1` 发起 5 组渐进式高并发打击，在本地 100% 复现 **① 缓存击穿初现、② 无锁严重超卖、③ 悲观行锁打满数据库连接池与 `503` 雪崩、④ 乐观锁热点冲突风暴**，并用 Prometheus `/metrics` 与 PostgreSQL 锁视图精准定因，为 Stage 3 演进到 **V2 分布式架构** 奠定不可辩驳的量化依据。

---

## 1. 复现环境与一键压测步骤（Windows PowerShell）

### 1.1 测试基准环境
- **数据库底座**：Docker `gx-postgres`（PostgreSQL 16 + `pgvector` + `pg_stat_statements`）
- **缓存底座**：Docker `gx-redis`（Redis 7）
- **被测服务**：`FlashFlow V1` 模块化单体（`DB_MAX_CONNS=15`，`DB_QUERY_TIMEOUT=1500ms`，`ALLOW_LAB_MODES=true`）
- **压测工具**：项目一 `gopulse.exe`（Keep-Alive 连接池调优开启，确保压测机本身绝不成为瓶颈）

### 1.2 三步在本地完整复现

**第一步：确认 Docker 核心底座运行健康**
```powershell
Set-Location E:\workspace\golangExpert\infra
docker compose --profile core up -d
docker ps --format "table {{.Names}}\t{{.Status}}"
```
确认 `gx-postgres` 与 `gx-redis` 均为 `(healthy)`。

**第二步：打开终端 A，启动 `FlashFlow V1`（固定 15 条连接池 + 1.5s 查询硬超时）**
```powershell
Set-Location E:\workspace\golangExpert\projects\02-flashflow\v1-monolith
$env:DB_MAX_CONNS="15"
$env:DB_QUERY_TIMEOUT="1500ms"
$env:ALLOW_LAB_MODES="true"
go run ./cmd/server
```

**第三步：打开终端 B，一键运行 5 组对比压测脚本**
```powershell
Set-Location E:\workspace\golangExpert\projects\02-flashflow\v1-monolith
powershell -ExecutionPolicy Bypass -File .\scripts\loadtest-v1.ps1
```

> **你也可以手动用 `GoPulse` 单独发起任意一组打击**（例如手动重现实验 C2 连接池打爆）：
> ```powershell
> # 1. 获取买家 JWT Token
> $login = Invoke-RestMethod -Method Post -Uri "http://127.0.0.1:8081/api/v1/auth/login" `
>   -ContentType "application/json" -Body '{"email":"demo@flashflow.dev","password":"User#2026"}'
> $token = $login.data.tokens.access_token
>
> # 2. 用 GoPulse 80 并发冲击秒杀下单（注意 PowerShell 向 .exe 传 JSON 需转义双引号）
> ..\..\01-gopulse\gopulse.exe -m POST -c 80 -n 300 --timeout 5s `
>   -H "Content-Type: application/json" `
>   -H "Authorization: Bearer $token" `
>   -b '{\"product_id\":1,\"quantity\":1,\"mode\":\"pessimistic\",\"work_ms\":30}' `
>   http://127.0.0.1:8081/api/v1/orders/seckill
> ```

---

## 2. 本机真实压测数据总表（5 组实验全景对照）

以下数据全部来自本机 Windows 11 + Docker Desktop（PostgreSQL 16 + Redis 7）执行 `scripts/loadtest-v1.ps1` 的**真实实测记录**（热点商品 `#1: FLASH-PHONE-001`）：

| 实验编号与场景 | 并发 / 总请求 | 初始库存 | 吞吐量 (RPS) | P50 延迟 | P95 延迟 | P99 延迟 | HTTP 状态码分布 | 实卖件数 / 剩余库存 | 超卖件数 | 核心诊断结论 |
| :--- | :---: | :---: | :---: | :---: | :---: | :---: | :--- | :---: | :---: | :--- |
| **实验 A：读基线**<br/>`GET /products/1` (Redis Cache-Aside) | `-c 60 -n 600` | 50 | **6,640.36** | **7.71ms** | **16.43ms** | **32.11ms** | `200`: 600 | — | — | Redis 读缓存轻松破 6,600 RPS；首波并发有少量回源（需 `singleflight`） |
| **实验 B：反面教材**<br/>`unsafe` 无锁 (`work_ms=10`) | `-c 60 -n 150` | 50 | 595.55 | 83.39ms | 113.24ms | 132.96ms | `201`: 150 | **150 / 37** | **+100（严重事故！）** | **即使有 `CHECK >= 0` 仍狂超卖 200%！** 典型 Read-Modify-Write 丢失更新 |
| **实验 C1：V1 默认**<br/>`pessimistic` 纯行锁 (`work_ms=0`) | `-c 60 -n 250` | 50 | **1,382.55**<br/>（跌 4.8x） | 24.47ms | **96.41ms** | **106.28ms** | `201`: 50<br/>`409`: 200 | **50 / 0** | **0** | 强一致 0 超卖，但单行锁把并发压成串行，P95 延迟涨近 6 倍 |
| **实验 C2：打爆连接池**<br/>`pessimistic` + 30ms 事务内耗时 | `-c 80 -n 300` | 100 | **84.03**<br/>（暴跌 **79x**！） | **1.18s** | **1.52s** | **1.52s** | `201`: 97<br/>`409`: 119<br/>**`503`: 84** | **100 / 0** | **0** | **连接池彻底打爆！** 54% 请求 >= 1s，84 个请求报 `503 DB_OVERLOADED` |
| **实验 D：乐观锁对比**<br/>`optimistic` version CAS (`work_ms=0`) | `-c 60 -n 250` | 50 | 1,772.34 | 31.26ms | 36.20ms | 40.27ms | `201`: 24<br/>`409`: 226 | **24 / 26**（没卖完！） | **0** | 0 超卖，但 **90.4% 请求撞车失败**，50 件货只卖出 24 件！ |

---

## 3. 逐层解剖：V1 究竟是怎么被打爆的？（证据链分析）

### 3.1 铁证 1：Prometheus `/metrics` 暴露连接池全面饥饿

压测结束后，抓取 `http://127.0.0.1:8081/metrics` 得到的真实指标铁证如下：

```prometheus
# 1. 商品读缓存：600 次请求中 594 次直出 Redis，但首波瞬间仍有约 6~10 次击穿回源 DB
flashflow_cache_requests_total{outcome="hit"} 594
flashflow_cache_requests_total{outcome="miss"} 10

# 2. 数据库连接池饥饿铁证（最致命！）
flashflow_db_pool_max_conns 15
flashflow_db_pool_empty_acquire_total 863
flashflow_db_pool_acquire_duration_seconds_total 191.2653612

# 3. 各模式秒杀业务结果分布
flashflow_seckill_requests_total{mode="unsafe",outcome="success"} 150
flashflow_seckill_requests_total{mode="pessimistic",outcome="success"} 147
flashflow_seckill_requests_total{mode="pessimistic",outcome="out_of_stock"} 319
flashflow_seckill_requests_total{mode="pessimistic",outcome="timeout_or_pool_full"} 84
flashflow_seckill_requests_total{mode="optimistic",outcome="success"} 24
flashflow_seckill_requests_total{mode="optimistic",outcome="conflict"} 226
```

**架构师读指标方法论（看懂这三个数字，就超过 90% 只会看日志的工程师）：**
1. **`flashflow_db_pool_empty_acquire_total = 863`**：代表有 **863 次**数据库请求到达 `pgxpool` 时，15 条物理连接**全在忙**，协程被迫挂起在等待队列里！
2. **`flashflow_db_pool_acquire_duration_seconds_total = 191.27 秒`**：单单“排队等一条空闲数据库连接”所白白浪费的总等待时间就高达 **191 秒**！
3. **为什么 15 条连接会被轻易堵死？** 用小学生算术就能算清：
   - 热点商品 `inventory (product_id = 1)` 只有**唯一 1 行**。
   - 悲观锁 `SELECT ... FOR UPDATE` 保证同一时刻全数据库**最多只有 1 个事务**能持有该行锁。
   - 在实验 C2 中，每个持锁事务耗时约 `30ms`（模拟真实业务里误把风控/营销/远程调用放进 DB 事务），于是单行理论最大吞吐量被物理锁死在：
     $$\text{Max TPS} \approx \frac{1000\text{ ms}}{30\text{ ms}} \approx 33\text{ 单/秒}$$
   - 而其余 **14 条数据库连接**都卡在 `GetInventoryForUpdate` 上干等行锁、死占连接不释放；剩下的 **65 个 HTTP Goroutine** 又卡在 `pgxpool.Acquire` 外面干等连接；等到 `DB_QUERY_TIMEOUT = 1.5s` 一到，成片爆出 **`503 DB_OVERLOADED`**！

```mermaid
flowchart TD
    Traffic["GoPulse 80 并发秒杀请求<br/>全部冲击 product_id = 1"] --> Pool["pgxpool (MaxConns = 15)"]
    Pool -- "前 15 个协程拿到连接" --> Lock["PostgreSQL 行锁<br/>inventory.product_id = 1 FOR UPDATE"]
    Pool -- "其余 65 个协程无连接可用" --> Queue["在 Go 内存队列死等连接<br/>empty_acquire_total 暴涨至 863!"]
    Lock -- "仅 1 个事务持锁执行 30ms" --> Commit["COMMIT 释放行锁"]
    Lock -- "其余 14 条连接被行锁堵死<br/>(占着连接却干不了活)" --> WaitLock["PG wait_event = Lock:transactionid"]
    Queue -- "排队超过 DB_QUERY_TIMEOUT (1.5s)" --> Fail503["成片返回 503 DB_OVERLOADED<br/>P95 延迟飙升至 1.52s!"]
```

---

### 3.2 铁证 2：用 PostgreSQL 实时锁视图亲眼抓取“谁堵死了谁”

如果你在实验 C2 压测进行中的那 3 秒内，另开一个终端连接 `gx-postgres` 执行下面这条生产级排障 SQL，就能亲眼看到大量连接卡在 `Lock / transactionid` 上：

```powershell
docker exec -it gx-postgres psql -U postgres -d flashflow -c "
SELECT pid, state, wait_event_type, wait_event,
       ROUND(EXTRACT(EPOCH FROM (now() - query_start))::numeric, 3) AS running_sec,
       LEFT(query, 70) AS query_preview
FROM pg_stat_activity
WHERE datname = 'flashflow' AND state <> 'idle'
ORDER BY running_sec DESC;
"
```

典型排障输出特征：
- 1 条连接处于 `active` 或 `idle in transaction`（当前正持有 `product_id = 1` 行锁的“罪魁祸首”）；
- 14 条连接的 `wait_event_type = 'Lock'`、`wait_event = 'transactionid'`，全部堵在 `SELECT ... FROM inventory WHERE product_id = $1 FOR UPDATE` 上！

---

### 3.3 意外收获的资深级生产现象：实验 C2 中“客户端收到 97 个 201，数据库却落了 100 笔单！”

> **请务必停下来重读实验 C2 的这两行真实输出——这是无数工程师上线几年都没亲眼抓到过的教科书级分布式难题！**
> - `GoPulse` 统计 HTTP 状态码：**`[201] : 97`**，`[409] : 119`，**`[503] : 84`**；
> - 数据库最终对账：**`初始库存=100, 剩余库存=0, 实卖订单数=100, 超卖件数=0`**！

**为什么多出了 3 笔“客户端收到 503、数据库却成功提交”的订单？**
1. 这 3 个请求在排队等到第 `1,499ms` 时终于拿到了行锁并向 PostgreSQL 发送了 `COMMIT`。
2. PostgreSQL 已经在磁盘 **WAL（Write-Ahead Log，预写日志，用于保证事务提交即落盘不丢）** 中提交成功（因此数据库里实实在在有 100 笔订单、库存准确归 0、**零超卖**）。
3. 就在 `COMMIT` 响应包飞回 Go 进程的最后一毫秒，`txCtx` 的 `1,500ms` 超时时钟响了！`tx.Commit(txCtx)` 返回 `context.DeadlineExceeded`，Gin 于是向客户端返回了 **`503 DB_OVERLOADED`**！

**这条真实发现直接引出了后端架构的两条黄金铁律**：
- **铁律 1（超时 ≠ 失败，必须幂等重试）**：客户端收到 `503` 或网络超时后如果直接重发一个**不带 `X-Idempotency-Key`** 的新请求，用户就会被扣两笔钱！必须由前端生成全局唯一的 `X-Idempotency-Key` 并在重试时原样携带（`FlashFlow V1` 已通过 `orders.idempotency_key` 唯一约束完整实现）。
- **铁律 2（不要让同步 HTTP 干等数据库重锁）**：将瞬时洪峰承接与慢速落库解耦（V2 异步削峰架构），才能把 HTTP 响应稳定压回毫秒级！

---

### 3.4 为什么“直接把 `DB_MAX_CONNS` 调到 500”不仅救不了 V1，反而会让 PostgreSQL 死得更快？

很多初学者看到 `empty_acquire_total = 863` 的第一反应是：“那我把 `DB_MAX_CONNS` 从 15 改成 500 不就行了？”
**大错特错！**
1. PostgreSQL 是**多进程模型（每个连接 = 1 个独立操作系统进程）**，500 条活跃连接同时争抢 `product_id = 1` 同一把行锁，会引发剧烈的操作系统上下文切换与 PostgreSQL 内部 **LWLock（Lightweight Lock，保护数据库共享内存页与锁表的轻量级内核锁）** 风暴，CPU 瞬间飙到 100%，单行真实吞吐量反而比 15 条连接**更低**！
2. 热点单行争抢的本质瓶颈不在“连接不够多”，而在于**“把数千并发直接压在了磁盘数据库的同一行排他锁上”**。

---

## 4. 架构演进诊断结论：从 V1 通往 V2 的精准手术方案

通过这 5 组 `GoPulse` 实测，V1 模块化单体的全部短板已经量化透明。下一阶段（Stage 3 + `M2-T7` `projects/02-flashflow/v2-distributed`）的每一个中间件引入，都精确对应今天亲手测出的真实痛点——**绝无任何过度设计**：

| V1 实测暴露的真实痛点 | 量化铁证 | V2 分布式演进解法（Stage 3） | 预期收益 |
| :--- | :--- | :--- | :--- |
| **痛点 1：首波缓存未命中击穿回源** | 实验 A 首波 60 并发产生 6~10 次 `cache miss` 同时打 DB | **`singleflight`（同 Key 并发请求合并，Stage 3B 精讲）**：同毫秒 60 个读请求只放 1 个查 DB，其余共享结果 | 彻底消除热点商品过期瞬间的缓存击穿 |
| **痛点 2：热点单行锁打爆连接池 & 503 雪崩** | 实验 C2：RPS 跌至 `84`，P95 `1.52s`，84 次 `503` | **Redis + Lua 原子预扣库存**：把单行竞争从磁盘数据库前移至单线程内存 Redis（微秒级原子执行） | 秒杀接口吞吐跃升至数千 RPS，P95 压回 `< 30ms`，0 超卖 |
| **痛点 3：同步写库抗不住突发洪峰** | 数据库事务一旦含 30ms 耗时吞吐立锁 33 TPS | **Redpanda (Kafka) 异步削峰（Stage 3A 零基础精讲）**：API 受理后快速返回“排队中”，后台 Consumer 按数据库舒适速率平滑落库 | 彻底消除连接池打爆，平滑吸收 10x~50x 瞬时流量洪峰 |
| **痛点 4：DB 写订单与发 MQ 双写一致性难题** | 实验 C2 暴露超时不确定性，直接发 MQ 易丢消息或重复 | **Transactional Outbox（本地消息表：同事务落库订单+待发事件，Stage 3A 精讲）+ 消费者幂等去重表 `consumed_events`** | 保证 At-least-once 投递下的精确一次业务履约，零丢单 |
| **痛点 5：写热点连坐拖垮普通读/登录接口** | 共享同一 `pgxpool` 与单一进程故障域 | **拆分 `order-api` (`:8082`) + `inventory-rpc` (gRPC `:9091`) + 限流/熔断 + Jaeger 链路追踪** | 故障域彻底隔离，跨服务瓶颈在 Jaeger 火焰图一目了然 |

---

## 5. 压测复盘自测题（Check Your Understanding）

1. **指标定因题**：在某次线上压测中，你的接口 P95 从 20ms 涨到 1.5s，但你发现 Go 进程 CPU 只有 8%、PostgreSQL CPU 只有 12%，同时 `flashflow_db_pool_empty_acquire_total` 飙升。请问瓶颈在 CPU 吗？最可能是什么原因？
2. **乐观锁适用边界题**：在实验 D 中，250 个请求抢 50 件货，乐观锁居然还剩 26 件没卖完。如果我们给乐观锁加上“失败后自动 `for i := 0; i < 5; i++` 重试 5 次”，在 1,000 并发抢同一款 iPhone 时能彻底解决问题吗？为什么？

<details>
<summary>点击展开：架构师参考分析思路</summary>

1. **低 CPU 却高延迟 + 连接池排队的真相**：瓶颈**完全不在 CPU**，而是典型的 **I/O 或锁阻塞（Lock Contention）**——大多数时间都耗在“协程挂起等锁/等空闲连接”上，线程处于睡眠状态，所以 CPU 使用率看起来极低！下一步应立刻查 `pg_stat_activity` 的 `wait_event_type = 'Lock'` 与长事务持续时间，而不是盲目扩容服务器 CPU。
2. **乐观锁加循环重试的陷阱**：在极热点单 SKU（1,000 并发抢同一行）场景下，加 5 次重试反而会导致**数据库无效读写放大 5 倍**（每次只有 1 个赢家改成功 `version+1`，其余 999 个全撞车再重查、再撞车，引发重试风暴 Retry Storm）。因此业界共识是：**高冲突单热点写必须用 Redis Lua 内存串行化或队列削峰；乐观锁只适合冲突概率低的多行分散写入场景。**

</details>

> **下一站预告**：现在你已经亲眼看到了同步数据库单体的物理天花板！接下来进入 **Stage 3A（`M2-T5a`）**，我们将从零攻克 **消息队列（Redpanda / Kafka）**，一步步亲手搭建上述 V2 分布式高并发防线，最后回到同台机器把 `FlashFlow V1` 和 `FlashFlow V2` 并排跑 `GoPulse` 压测，亲眼见证架构演进的十倍级量化跃升！
