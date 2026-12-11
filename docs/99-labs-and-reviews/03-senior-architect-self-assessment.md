# 03 — 资深架构师系统设计综合自测题库与 L1–L4 能力评估表

> **所属模块**：`docs/99-labs-and-reviews/` — `golangExpert` 全课程毕业大考与架构师能力体检  
> **建议完成时长**：6 ~ 8 小时（建议先用 20 分钟完成 L1–L4 自评打分，再按“每题先独立在纸上/白板画出架构图并写满 20 分钟 → 再展开架构师满分参考方案自评”的节奏攻克 6 道综合大题）  
> **前置总汇**：
> - [00 — 全阶段架构术语速查表 & 18 条 AI 红线约束手册（V1.0）](./00-glossary-and-ai-guardrails.md)
> - [01 — 7 大高仿真线上故障排查实验室](./01-troubleshooting-labs.md) · [01a — 百万级大表慢接口深度解剖](./01a-million-row-slow-api-deep-dive.md)
> - [02 — 12 道 AI 生成 Go 代码审计题（上）](./02-ai-generated-go-code-reviews.md) · [02b — 下篇](./02b-ai-code-reviews-security-distributed-ai.md)
> - [04 — V1.0 全栈真机 Docker 端到端彩排手册](./04-v1-release-e2e-playbook.md)
> - [05 — 架构师心法、容量估算与 AI 代码治理](../04-ai-era-architecture/05-architect-mindset-and-ai-code-governance.md)

---

## 1. 学习目标与毕业体检说明

完成本综合自测卷后，你将能够客观回答一个最核心的职业问题：**“经过从零基础 Go 到三大真实项目的系统训练，我距离 AI 时代能独当一面的资深全栈架构师，到底还有哪些短板？”**

- [ ] 用量化证据对照 **L1 → L4 八维架构师能力雷达表** 给自己打出真实客观的 100 分自评成绩，并精准锁定需要回炉补强的具体文档章节。
- [ ] 掌握面对任意复杂后端/AI 系统设计题时的 **“6 步架构师标准答题框架”** 与 **Back-of-the-Envelope 容量估算速查公式**，告别面对开放式架构题“想到哪说到哪、没有数据支撑”的窘境。
- [ ] 独立完成贯穿 **并发内核 → 千万大表重构 → 高并发秒杀演进 → 大促应急排障指挥 → 企业级 AI 平台底座 → AI 研发团队治理** 的 **6 道架构师综合大题**，每一题均包含**容量估算、架构图示、核心选型 ADR Trade-off 与评分细则**。
- [ ] 跑通贯穿三大实战项目（`GoPulse` / `FlashFlow` / `AetherGate`）与两套实验套件的 **毕业全量实操验收清单**。

---

## 2. TS / Python 工程师 → AI 时代资深架构师的心智跃迁终检

在正式打分前，先用 1 分钟核对你的工程视角是否已经完成从 **“功能交付者”** 到 **“系统结果责任人”** 的根本转换：

| 面对同一个问题 | 3 年前端 / 业务开发者视角 | AI 时代资深 Go 架构师视角 |
| :--- | :--- | :--- |
| **写一个列表或导出接口** | 接口通了、测试库 50 条数据 10ms 返回，提测下班 | 先问 **3 年后表有多少行？** 查 `EXPLAIN (ANALYZE, BUFFERS)` 看是否 `Index Only Scan`，防深 `OFFSET`、防 N+1、防全量导出 OOMKill |
| **遇到高并发或慢下游** | 加 `Promise.all` 并发请求，超时就前端加个 loading 骨架屏 | 先画**并发背压与超时边界**：Worker Pool 限流、熔断隔离、`SafeSingleflight` 合并回源、四维超时与 `ctx.Done()` 级联止损 |
| **选数据库/队列技术栈** | “大厂都在用微服务 + Kafka，咱们新项目也直接全套上吧！” | 先算 **QPS / 团队人数 / 一致性边界**，写 ADR 讲清为什么先模块化单体、什么时候用 `sqlc` vs `GORM`、什么时候 Redis 队列足够而不上 Kafka |
| **线上突然报警变慢** | 赶紧重启一下试试，或者到处加 `console.log` 重新发版 | **先保现场再止血**：按 10 分钟 SOP 抓 `pprof` / Jaeger 瀑布图 / `pg_stat_statements` / Redpanda Lag，拿铁证定层再一击必杀 |
| **团队广泛使用 AI 编程** | AI 写代码真快，能编译通过、简单测一下没报错就直接 Merge | **AI 负责样板提效，人类死守 18 条架构红线**：Spec 先行、CI 强制 `go vet` + `-race`、人工 5 分钟精准审计并发/事务/租户隔离与计费收尾 |

---

## 3. L1–L4 全维度架构师能力评估表（满分 100 分）

### 3.1 四阶能力跃迁全景图（对齐 `docs/design/00-master-architecture.md`）

```mermaid
flowchart LR
    L1["L1（<60分）<br/>合格 Go 开发者<br/>掌握语法、指针、切片、<br/>Channel/Mutex 与基础单测"] --> L2["L2（60~74分）<br/>独立后端工程师<br/>掌握 Gin/Clean Arch、PG 事务锁、<br/>大表索引与 Redis 三防"]
    L2 --> L3["L3（75~87分）<br/>资深后端工程师<br/>掌握 Redpanda MQ、Outbox、gRPC、<br/>高可用容错与 10 分钟排障 SOP"]
    L3 --> L4["L4（88~100分）<br/>AI 时代全栈资深架构师<br/>掌握多方案 Trade-off、LLM/RAG/Agent 底座、<br/>容量估算与团队 AI 代码治理"]

    style L1 fill:#f1f3f4,stroke:#5f6368
    style L2 fill:#e8f0fe,stroke:#1a73e8
    style L3 fill:#fef7e0,stroke:#f9ab00
    style L4 fill:#e6f4ea,stroke:#1e8e3e,stroke-width:2px
```

### 3.2 八维量化自评表（请诚实按“已亲手验证做到”给分！）

> **打分规则**：每一维度有 4 档行为证据，**只有当你不查资料就能讲清原理、且亲手跑过对应代码/实验时，才能给自己该档分数**。把 8 个维度的得分相加即得你的综合分（满分 100 分）。

| 维度与权重 | L1 起步（25% 分） | L2 胜任（50% 分） | L3 资深（75% 分） | L4 架构师标杆（100% 分） | 短板精准回炉章节 |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **D1. Go 语言与并发内核**（15 分） | 懂值/指针、Slice、Interface、基本 `go` 与 `chan`（4 分） | 会写 Worker Pool、`Mutex`/`errgroup`、避免 `nil` 接口与切片污染（8 分） | 能用 `-race` 根治 Data Race、设计零泄漏 `Context` 树与 `pprof`/`trace` 调优（11 分） | 讲透 GMP 调度/逃逸分析/三色 GC 与 `GOMEMLIMIT`，独立交付 `GoPulse` 级高并发引擎（15 分） | [Stage 1 全套](../01-go-internals/05-goroutine-and-gmp-scheduler.md) · [GoPulse](../../projects/01-gopulse/docs/architecture.md) |
| **D2. HTTP 工程化与安全边界**（10 分） | 会用 Gin 写 CRUD 路由与 JSON 校验（3 分） | 配齐 `*http.Server` 四大超时、优雅停机、Clean Arch 分层与 DI（5 分） | 懂 TCP `TIME_WAIT` 与 `http.Transport` 池调优、防 Gin `Context` 异步串号与 `Abort` 陷阱（8 分） | 系统落地密码哈希、JWT 强验签/吊销、SQL 白名单、IDOR/SSRF 全链路安全红线（10 分） | [Stage 2-01](../02-backend-engineering/01-net-http-internals-and-graceful-shutdown.md) · [04b 安全](../02-backend-engineering/04b-jwt-rbac-and-web-security.md) |
| **D3. PG 事务、锁与百万大表调优**（15 分） | 会写基础 SQL 与 CRUD 迁移（4 分） | 理解 MVCC、行锁、`FOR UPDATE` 固定锁序防死锁，会用 `pgx+sqlc` 或 `GORM`（8 分） | 会用 `EXPLAIN (ANALYZE, BUFFERS)` 建覆盖索引 + Keyset 游标 + 批处理消除 N+1（11 分） | 能独立主导千万级大表慢接口改造、`CONCURRENTLY` 零停机迁移，并写出 `sqlc` vs `GORM` 选型 ADR（15 分） | [03b 事务](../02-backend-engineering/03b-postgresql-transactions-mvcc-and-locks.md) · [01a 百万大表专项](./01a-million-row-slow-api-deep-dive.md) · [GORM vs sqlc](../04-ai-era-architecture/01-gorm-in-production-and-orm-vs-sqlc.md) |
| **D4. Redis 缓存与高可用稳定性**（10 分） | 会用 Redis 做基础 `GET/SET` 缓存（3 分） | 掌握 Cache-Aside 顺序、随机抖动 TTL、空值防穿透与 Lua 原子锁释放（5 分） | 会手写/落地 `SafeSingleflight`、令牌桶限流、三态熔断器与指数退避 Full Jitter 重试（8 分） | 能在大促突发 10 倍流量下设计分层降级、强弱依赖隔离与无单点打穿防线（10 分） | [04a Redis](../02-backend-engineering/04a-redis-internals-and-caching-patterns.md) · [Stage 3-04a 高可用](../03-distributed-arch/04a-resilience-patterns.md) |
| **D5. MQ、gRPC 与分布式一致性**（15 分） | 听过 Kafka/MQ 概念，知道用于异步解耦（4 分） | 讲清 Topic/Partition/Offset/Consumer Group，能用 `franz-go` 手动提交 Offset（8 分） | 能落地 Redis+Lua 原子扣减、Transactional Outbox、消费幂等、毒丸 DLQ 与 gRPC 拦截器（11 分） | 能把单体平滑演进为分布式（`FlashFlow V1→V2`），并清晰划定“Redis 作业队列 vs Kafka”与“不拆微服务”边界（15 分） | [Stage 3-01a/01b/02/03](../03-distributed-arch/01a-mq-concepts-and-redpanda-architecture.md) · [FlashFlow V2](../../projects/02-flashflow/docs/v2-architecture.md) |
| **D6. 可观测性与 10 分钟排障 SOP**（10 分） | 靠本地打日志排查基础 Bug（3 分） | 会配 `slog` 结构化日志、Prometheus 指标与 Jaeger 基础埋点（5 分） | 避开高基数 Label 爆炸，能用 `pprof` + Jaeger + `pg_stat_statements` 定位真实瓶颈（8 分） | 熟练运用 10 分钟排障 SOP 现场止血定层，跑通全部 7 大高仿真故障排查实验室（10 分） | [Stage 3-04b 可观测](../03-distributed-arch/04b-observability-and-troubleshooting-sop.md) · [01 排障实验室](./01-troubleshooting-labs.md) |
| **D7. AI Native 后端架构（Gateway/RAG/Agent）**（15 分） | 会用官方 SDK 调一次大模型接口（4 分） | 理解 SSE 协议、Embedding 余弦相似度、文档切片与 Tool Calling 基本流程（8 分） | 能落地 SSE 防缓冲流控、`WithoutCancel` 计费、整数 `MicroUSD`、`pgvector` RRF 混合检索（11 分） | 独立设计多租户 AI 网关 + RRF 防泄露隔离 + Agent 持久化检查点状态机与四维熔断（`AetherGate`）（15 分） | [Stage 4-03/04a/04b](../04-ai-era-architecture/03-llm-gateway-and-streaming-architecture.md) · [AetherGate](../../projects/03-aethergate/docs/architecture.md) |
| **D8. 容量估算、ADR 与 AI 代码治理**（10 分） | 能用 AI 辅助生成业务代码提高日常效率（3 分） | 能粗算 QPS/存储，能用清单审出 AI 常见语法与泄漏 Bug（5 分） | 能独立写出结构严谨的 ADR、完成 12 道 AI 代码审计题并精准下达返工指令（8 分） | 能在团队落地 Spec-Driven + 18 条红线 CI 自动化门禁，完成精确容量与成本评估并驱动架构演进（10 分） | [Stage 4-05 心法](../04-ai-era-architecture/05-architect-mindset-and-ai-code-governance.md) · [02/02b 审计题](./02-ai-generated-go-code-reviews.md) |

### 3.3 总分诊断与下一步行动建议

| 你的自评总分 | 当前定位 | 行动指南 |
| :--- | :--- | :--- |
| **88 ~ 100 分** | **L4 · AI 时代全栈资深架构师就绪** | 你已具备独立扛起高并发 Go 后端与 AI 基础设施底座的能力！可直接把三大项目压测报告、ADR 与 6 道系统设计题沉淀为面试/晋升作品集。 |
| **75 ~ 87 分** | **L3 · 资深 Go 后端工程师** | 传统分布式与高可用已很扎实，重点查漏补缺 **D7（AI Native 架构）** 或 **D8（容量估算与 AI 治理）**，把 `03-aethergate` 与设计题 5、6 吃透即可跃迁 L4。 |
| **60 ~ 74 分** | **L2 · 独立后端工程师** | 单体工程化过关，但分布式一致性（Outbox/MQ/锁）、百万大表索引调优或线上排障工具链还不够熟练。建议集中精做 [01 排障实验室](./01-troubleshooting-labs.md) 与 `FlashFlow V2`。 |
| **< 60 分** | **L1 · Go 转型筑基期** | 切忌贪快跳步！先回炉把 `02` 上篇（Case 01–06）与 `Stage 1` 并发/内存 Mini-Labs 亲手敲通，确保 `-race` 和 `pprof` 成为肌肉记忆再向上跃迁。 |

---

## 4. 系统设计答题 6 步框架 & 容量估算速查卡片

面对任何一道开放式系统设计题（无论是架构评审还是大厂资深/架构师面试），**绝对不要上来就画一堆中间件方框**！严格遵循下面 **6 步法**：

```mermaid
flowchart LR
    S1["1. 澄清边界与 SLA<br/>核心场景 / P99 / 一致性 / 安全红线"] --> S2["2. 容量估算<br/>峰值 QPS / 存储 / 内存 / 带宽 / 成本"]
    S2 --> S3["3. 分层架构与数据流<br/>读写分离 / 同步 vs 异步边界"]
    S3 --> S4["4. 核心模型与关键路径<br/>表结构 / 索引 / 锁 / 状态机 / 协议"]
    S4 --> S5["5. 高可用与故障兜底<br/>限流 / 熔断 / 幂等 / DLQ / 断连止损"]
    S5 --> S6["6. 演进路线与 ADR<br/>先单体还是拆服务？10倍流量怎么扩？"]
```

### Back-of-the-Envelope 容量估算黄金基准卡（必背量级）

| 维度 | 常用速算公式与经验基准（单机 / 常见云规格参考） |
| :--- | :--- |
| **日活 / 日请求 → 峰值 QPS** | `1 天 ≈ 86,400 秒 ≈ 10^5 秒`；均摊 `avgQPS = 日总量 / 10^5`；常规业务峰值系数 **`3~5x`**，大促/秒杀峰值系数 **`20~100x`**。 |
| **单机 Go HTTP 网关** | 纯转发/轻量 JSON：单核约 `5,000 ~ 10,000 QPS`；4C8G 容器保守按 `5,000 ~ 15,000 QPS`；SSE 长连接每条连接约占 `16~32 KB` 内存（1 万并发长连接约 200~350 MB 内存）。 |
| **PostgreSQL 16（单主库）** | 8C16G SSD：简单主键点查 `10,000+ QPS`，带索引写事务 `2,000 ~ 4,000 TPS`；热点单行加锁更新极限仅 `~300 ~ 800 TPS`（超过必须上 Redis 预扣/分段锁！）；单服务 `pgxpool MaxConns` 控在 `10 ~ 30`。 |
| **Redis 7（单节点）** | 简单命令/短 Lua 脚本单实例稳定 **`50,000 ~ 80,000 QPS`**；内存估算 = `Key 数 × (Key 字节 + Val 字节 + 约 64~100B 元数据开销)` × `1.3`（碎片安全系数）。 |
| **Redpanda / Kafka** | 单分区顺序写入轻松 `50,000+ msg/s`；**最大并行消费度 = Partition 分区数**（如需 12 个消费协程并行，Topic 至少设 12 个分区）。 |
| **`pgvector` 向量存储** | 1536 维 `float32` 向量单条占 `1536 × 4 = 6 KB`；开启 HNSW 索引内存约占原始向量的 **`1.5 ~ 2.5 倍`**（100 万条 1536 维向量：原始约 6GB，HNSW 索引约 9~15GB）。 |
| **LLM Token 与成本速算** | 中文 1 字 ≈ `0.7 ~ 1.5 Token`（保守按 1:1 估），英文 1 词 ≈ `1.3 Token`；流式输出速度约 `30 ~ 80 tokens/s`；**1,000,000 MicroUSD = \$1**。 |

---

## 5. 6 道资深架构师系统设计综合实战大题（L1 → L4 全覆盖）

> **做题铁律**：每道题请先自己拿笔在纸上画 **架构图 + 容量估算 + 关键表/接口 + 2 个以上 ADR 权衡**（限时 20 分钟），再点开折叠区的《架构师满分参考方案》逐条对答案、给自己打分！

---

### 设计题 1（L1–L2 · 并发内核与资源隔离）：高并发多租户 Webhook 回调投递与巡检引擎

#### 题目背景与硬约束
你正在为一家支付/SaaS 平台设计 Go 后台服务 **`HookPulse`**，负责在业务事件发生后，向 500 个外部租户配置的 HTTPS Webhook 地址推送 JSON 回调：
- **流量与 SLA**：日常 `500 QPS`，业务高峰 `5,000 QPS`；要求首轮投递 P95 `< 300ms`（网络正常租户）；
- **残酷现实**：外部租户服务器质量参差不齐——**租户 A 的回调接口经常卡死 30 秒不回包、偶尔返回 503**，而租户 B 的接口一直 20ms 极速响应；
- **核心考题**：如何用 Go 并发内核设计这套引擎，确保：① 租户 A 彻底卡死时**绝不拖垮租户 B 的投递**；② 失败支持指数退避重试 + 验签防篡改 + 幂等去重；③ 长期运行 30 天**零 Goroutine 泄漏、零 `TIME_WAIT` 端口枯竭、零 OOMKill**？

<details>
<summary>点击展开：架构师满分参考方案 + 评分细则（20 分）</summary>

#### 1. 容量与并发边界估算
- 高峰 `5,000 QPS`，假设健康租户平均 RT = `50ms`，按利特尔法则（Little's Law：`并发数 = QPS × 平均耗时`）：
  $$\text{健康在途并发} = 5000 \times 0.05 = 250$$
- 若某坏租户占 10% 流量（`500 QPS`）且每次卡死 `5s` 超时，无隔离时将瞬间霸占 `500 × 5 = 2,500` 个 Worker，立刻把全局 500 个 Worker 池彻底饿死！
- **结论**：必须同时落地 **“全局有界 Worker Pool + 按租户独立信号量（舱壁隔离 Bulkhead：像远洋轮船的水密隔舱，单舱进水不沉整船）+ 按租户三态熔断器”**！

#### 2. 系统架构与背压隔离图

```mermaid
flowchart LR
    In["业务事件入口<br/>(幂等 event_id + HMAC-SHA256 签名)"] --> Q["持久化队列<br/>(PG/Redis 延迟重试队列)"]
    Q --> Pool["全局有界 Worker Pool<br/>(例如 512 Workers, 零无上限 go func)"]
    Pool --> Iso{"按 tenant_id 舱壁隔离<br/>① 单租户最大并发 <= 16<br/>② 单租户三态熔断器 (Open 快速失败)"}
    Iso -- "熔断打开 / 达上限" --> Retry["指数退避 + Full Jitter<br/>(1s/2s/4s/8s/16s) 满5次入 DLQ"]
    Iso -- "放行" --> Client["全局复用调优 *http.Client<br/>MaxIdleConnsPerHost=64<br/>ResponseHeaderTimeout=3s<br/>排空关闭 resp.Body (限读 64KB)"]
    Client --> Ext["外部租户 HTTPS<br/>(SSRF 防护：拨号阶段拦截内网 IP!)"]

    style Iso fill:#fef7e0,stroke:#f9ab00
    style Client fill:#e6f4ea,stroke:#1e8e3e
```

#### 3. 关键 Go 工程与安全设计点
1. **防慢租户拖垮全场（舱壁 + 熔断）**：
   - 维护按 `tenant_id` 分片的并发配额（单租户最多同时占用 16 并发）+ 三态熔断器（连续失败/超时率 > 50% 熔断 30 秒，拒绝流量直接延后重试，绝不占住全局 Worker）；
   - 单次投递强锁总超时 `5s`，`http.Transport` 设 `ResponseHeaderTimeout: 3s`、`MaxIdleConnsPerHost: 64`，读取响应体时用 `io.LimitReader(resp.Body, 64*1024)` + `io.Copy(io.Discard, ...)` + `resp.Body.Close()`，既防恶意租户返回 1GB 响应体打爆内存，又保 TCP 连接复用防 `TIME_WAIT` 耗尽！
2. **防 SSRF（服务端请求伪造，极易漏分的架构师安全点！）**：
   - 租户 Webhook URL 是外部可控输入——攻击者可能填 `http://127.0.0.1:6060/debug/pprof` 诱导你的后端去探测内网服务！必须在自定义 `net.Dialer.Control` 阶段（DNS 解析成真实 IP 后、TCP 建连前）**拦截 `127.0.0.0/8`、`10.0.0.0/8`、`169.254.169.254` 等内网/云元数据 IP**，同时防 **DNS Rebinding（攻击者域名先返回合法公网 IP 骗过前置校验、真正发请求瞬间再切换解析到内网 `127.0.0.1` 的绕过攻击）**！
3. **签名与接收端幂等契约**：
   - 请求头带 `X-Event-ID`（幂等键）、`X-Timestamp`（防 5 分钟重放攻击）、`X-Signature: sha256=<HMAC(secret, ts+"."+body)>`。
4. **优雅停机与零泄漏**：
   - `signal.NotifyContext` 收到 `SIGTERM` 后停止拉取新任务，等待在途 Worker 在 15 秒内落盘状态后退出；独立 `127.0.0.1:6060` 挂 `pprof` + 容器配 `GOMEMLIMIT`。

#### 4. 自评评分细则（满分 20 分）
- 算出利特尔法则在途并发并识别“慢租户饿死全局池”问题（4 分）
- 设计有界 Worker Pool + 按租户舱壁隔离/熔断器（5 分）
- 写出 `http.Transport` 调优 + `LimitReader` 排空关闭 `resp.Body` + 防泄漏退出路径（5 分）
- 覆盖指数退避 Full Jitter 重试/DLQ + HMAC 签名防重放 + 拨号期 SSRF 内网 IP 拦截（6 分）

</details>

---

### 设计题 2（L2 · 千万级大表与慢接口系统重构）：5,000 万行财务账单中心慢接口重构

#### 题目背景与硬约束
某 B2B 财务 SaaS 系统的 `ledger_entries` 账单表已增长至 **5,000 万行**（按 `tenant_id` 隔离，单大客户最多 800 万行）。近期客诉不断：
1. 客户在后台按“状态 + 创建时间倒序”翻到第 500 页时，接口耗时 **12 秒**，PG CPU 冲到 **95%**；
2. 每页还要返回关联的 3 张发票凭证号，日志显示单个列表请求发出 **22 条 SQL**；
3. 大客户点击“导出近一年 30 万条账单 CSV”，经常把 2GB 内存的 Go 容器直接打成 **OOMKill (137)**；
- **核心考题**：给出从 **零停机索引改造 → SQL 与分页重构 → 批量导出架构改造 → 长期冷热归档演进** 的完整重构方案，并说明为什么不能直接停机改表。

<details>
<summary>点击展开：架构师满分参考方案 + 评分细则（15 分）</summary>

#### 1. 证据定层与四病同治路线图

```mermaid
flowchart TD
    Old["现状 5000 万行账单表<br/>OFFSET 10000 + SELECT * + COUNT(*) + N+1 + 同步全量导出"] --> F1["第一步：证据化诊断<br/>pg_stat_statements + EXPLAIN (ANALYZE, BUFFERS)"]
    F1 --> F2["第二步：零停机覆盖索引<br/>CREATE INDEX CONCURRENTLY<br/>(tenant_id, status, created_at DESC, id DESC) INCLUDE (amount, currency)"]
    F2 --> F3["第三步：接口协议与 SQL 瘦身<br/>Keyset 游标 (created_at, id) < ($1, $2) + LIMIT+1<br/>+ 1 次 WHERE entry_id = ANY($1) 灭 N+1"]
    F3 --> F4["第四步：大导出异步化与流式化<br/>202 Accepted → Redis 作业队列 → Worker 游标分批写对象存储 (内存恒定 5MB)"]
    F4 --> F5["第五步：长期演进<br/>PostgreSQL 按月 RANGE 分区表 + 18 个月前冷数据归档对象存储"]

    style F2 fill:#e8f0fe,stroke:#1a73e8
    style F4 fill:#e6f4ea,stroke:#1e8e3e
```

#### 2. 关键技术细节与 Trade-off
1. **为什么严禁裸 `CREATE INDEX`？**
   - 在 5,000 万行表上裸建索引会加 `SHARE` 锁，**直接阻塞所有写入（INSERT/UPDATE/DELETE）长达数分钟引发全站雪崩**！必须使用 **`CREATE INDEX CONCURRENTLY`**（不阻塞线上读写，注意不能放在事务块内执行，失败后若残留 `INVALID` 索引须清理重建）。
2. **如何解决产品经理“非要显示总页数”的冲突（架构师沟通 Trade-off）？**
   - 百万级大表每次翻页实时精确 `COUNT(*)` 在 PG MVCC 下必扫海量索引页。
   - **三档折中方案**：① 推荐把 UI 改为“上一页 / 下一页 / 加载更多”（`LIMIT+1` 零成本判 `hasMore`）；② 若必须展示总数，首页可展示近似值（`pg_class.reltuples` 或带 5 分钟 TTL 的 Redis 缓存计数）或设上限文案“超过 10,000+ 条，请缩小筛选时间范围”。
3. **为什么导出要从“同步 HTTP 流”进一步演进为“异步任务 + 游标分批写 S3/OSS”？**
   - 导出 30 万行 CSV 耗时可能达 20~60 秒，用户弱网断连或关页面会白跑数据库；更优架构是走 **Redis 轻量作业队列（`asynq`）**：接口秒返 `202 Accepted` + `job_id`，Worker 用 Keyset 游标每次 `LIMIT 2000` 边查边流式写入对象存储并更新进度，完成后通知用户下载预签名 URL，Go 内存峰值恒定 `< 10MB`！
4. **演进触发条件（何时上分区表？）**：
   - 单表突破 5,000 万~1 亿行或单表体积超宿主机内存 2 倍、历史账单按月归档需求明确时，引入 PostgreSQL 原生 **`PARTITION BY RANGE (created_at)`**，旧月份直接 `DETACH PARTITION` 秒级归档，彻底消除大面积 `DELETE` 导致的 `VACUUM` 膨胀！

#### 3. 自评评分细则（满分 15 分）
- 强调先查 `pg_stat_statements` + `EXPLAIN (ANALYZE, BUFFERS)` 与 `CONCURRENTLY` 零锁表建覆盖索引（4 分）
- 写出联合覆盖索引字段排序规则（等值列 `tenant_id, status` 在前，排序列 `created_at DESC, id DESC` 在后，`INCLUDE` 非过滤展示列）+ Keyset 游标 + `ANY($1)` 消 N+1（5 分）
- 给出产品侧 `COUNT(*)` 折中方案 + 异步作业队列游标分批导出防 OOM + 按月分区归档演进线（6 分）

</details>

---

### 设计题 3（L3 · 高并发写热点与演进式分布式架构）：50,000 QPS 限量秒杀与订单系统演进

#### 题目背景与硬约束
某电商平台要承接一场“10,000 件限量爆品整点秒杀”活动：
- **平时流量**：`200 QPS`（单体架构 `FlashFlow V1` 跑得很滋润）；
- **整点 10 秒瞬间洪峰**：`50,000 QPS` 抢同一 SKU，要求 **零超卖、零少卖、不丢已扣库存的订单、不拖垮平时普通商品下单**；
- **核心考题**：请画出从 **V1 模块化单体 → V2 分布式高可用** 的演进架构图，重点讲清：① 为什么 PostgreSQL 扛不住 50,000 QPS 抢同一行？② Redis+Lua 扣完后怎么防止“Redis 扣了、DB/MQ 崩了”的一致性裂缝？③ 库存服务何时该用 gRPC 拆分、何时不该拆？

<details>
<summary>点击展开：架构师满分参考方案 + 评分细则（20 分）</summary>

#### 1. 容量分析：为什么必须演进（拒绝拍脑袋上分布式）
- 同一 SKU 在 PostgreSQL 中对应**同一行记录**。行锁是严格串行的，单行更新加网络/WAL 落盘耗时按 `2ms` 计，PG 物理极限理论值仅 `1000 / 2 = 500 TPS`！
- `50,000 QPS` 瞬间涌入 PG，连接池 `MaxConns=30` 毫秒级打满，其余 49,970 请求排队超时并拖垮整库普通订单！
- **演进触发条件成立**：单行写热点超出关系库串行锁极限 **100 倍**，必须把高频库存预扣上移到单线程内存引擎 **Redis（单机稳扛 5~8 万 QPS）**，并用 **Redpanda（Kafka）** 异步削峰填谷！

#### 2. V2 分布式秒杀全链路架构图

```mermaid
flowchart LR
    U["50,000 QPS 洪峰"] --> GW["入口防线<br/>单用户限流 + 令牌桶 + 售罄本地标志"]
    GW --> Lua["Redis 7 单条 Lua 原子脚本<br/>① 查用户幂等去重 SISMEMBER<br/>② 查 stock >= qty<br/>③ DECRBY + SADD 一步原子完成"]
    Lua -- "库存不足 / 重复抢购<br/>(98% 流量 1ms 挡在最外层!)" --> Reject["快速返回 409/200 已抢光"]
    Lua -- "预扣成功 (仅 10,000 笔真单)" --> MQ["Redpanda Topic: seckill_orders<br/>Partition Key = user_id/sku_id<br/>Acks = AllISR"]
    MQ --> Cons["订单消费组 (franz-go)<br/>DisableAutoCommit + 幂等表"]
    Cons --> PG["PostgreSQL 同事务落盘：<br/>① INSERT orders (UNIQUE request_id)<br/>② INSERT outbox_events<br/>(事务成功后手动 Commit Offset)"]
    PG --> Relay["Outbox Relay (SKIP LOCKED)<br/>可靠通知履约/物流 + 定时对账补偿"]
    Cons -. "gRPC (带超时+熔断)" .-> Inv["独立库存中心 (gRPC :9091)<br/>真实仓配扣减与超时未支付回补"]

    style Lua fill:#fef7e0,stroke:#f9ab00
    style PG fill:#e6f4ea,stroke:#1e8e3e
```

#### 3. 三大核心一致性缝隙与架构封堵方案
1. **缝隙 A（Redis Lua 预扣成功，但在写 Redpanda 前 Go 进程突然崩溃怎么办？）**：
   - 现象：Redis 少扣了 1 件，但没生成订单（发生“少卖”）。
   - **封堵方案**：① 同步 `ProduceSync` 失败立刻执行逆向 Lua 归还库存与用户占位；② 极端进程强杀（`SIGKILL`）无法走 `defer`，通过 **延迟对账任务（T+5 分钟对比 Redis 已扣清单 vs PG 订单表）** 把 5 分钟未落单的预占自动回补回库存池，同时给订单设 15 分钟未支付自动关单回补机制！
2. **缝隙 B（订单落 PG 后还要通知积分/物流，双写怎么保一致？）**：
   - 绝不“写完 PG 直接发 MQ”，而是订单写入与 `outbox_events` **同库同事务原子提交**，由后台 Relay（`FOR UPDATE SKIP LOCKED`）异步可靠投递。
3. **缝隙 C（ADR：什么时候用 gRPC 拆出独立库存服务，什么时候坚决不拆？）**：
   - **不拆的理由**：日常 200 QPS、仅 3 人团队时，拆微服务只会把 `0.01ms` 函数调用变成带网络抖动、分布式事务、独立部署与 Trace 排查成本的远程 RPC！
   - **必须拆的触发条件**：① 订单与库存需要独立弹性扩缩容（秒杀洪峰只扩下单与预扣层）；② 库存服务要被商城、门店 POS、B2B 分销等多条业务线复用，需要 Protobuf 强契约与 HTTP/2 多路复用高性能内网通信（参考 [FlashFlow ADR-004](../../projects/02-flashflow/docs/adr/004-grpc-inventory-split.md)）。

#### 4. 自评评分细则（满分 20 分）
- 量化论证 PG 单行锁极限（~500 TPS）与 Redis+MQ 削峰的演进必然性（4 分）
- 写出单条 Lua 脚本同时完成“防重复抢购 + 查库存 + 原子扣减”（5 分）
- 讲清“Redis 扣后进程崩溃少卖对账回补”与“PG + Outbox + 消费幂等 + 手动 Commit Offset”（6 分）
- 给出清晰的 gRPC 拆分边界 ADR（何时拆、何时坚决不拆）与超时未支付库存回补闭环（5 分）

</details>

---

### 设计题 4（L3 · 全链路稳定性与线上 10 分钟应急指挥）：大促晚 8 点复合雪崩现场救火

#### 题目背景与硬约束
大促晚 8 点 05 分，值班群突然红警炸屏，你作为现场总指挥接管排障：
- **告警 1（Grafana）**：订单提交与商品详情接口 P99 从 `35ms` 飙升至 **`6.5s`**，网关开始大面积报 `502 / 504`；
- **告警 2（PG 监控）**：PostgreSQL CPU `99%`，活跃连接数卡死在连接池上限 `30/30`；
- **告警 3（Redpanda Console `:8085`）**：订单履约消费组 `Consumer Lag` 在 3 分钟内从 `0` 直线飙升至 **`200,000`**，且某 1 个 Partition 的 Offset 纹丝不动；
- **核心考题**：作为资深架构师，请按 **T+0~T+3 分钟（定层取证）→ T+3~T+6 分钟（保命止血）→ 事后根治架构改造** 写出完整现场指挥脚本！

<details>
<summary>点击展开：架构师满分参考方案 + 评分细则（15 分）</summary>

#### 1. 10 分钟证据化排障决策树

```mermaid
flowchart TD
    T0["T+0: 严禁盲目重启! 先开四大观测面板并行取证"] --> E1["① Jaeger 慢 Trace 瀑布图<br/>确认卡在 PG AcquireConn / 慢 SQL / 还是下游 RPC"]
    T0 --> E2["② PG: pg_stat_activity + pg_blocking_pids<br/>查是否出现 idle in transaction 僵尸锁或全表扫慢 SQL"]
    T0 --> E3["③ Redis: INFO stats + SLOWLOG<br/>看缓存命中率是否断崖下跌 (热点过期击穿)"]
    T0 --> E4["④ Redpanda Console (:8085)<br/>定位卡死的 Partition Offset 与毒丸消息内容"]

    E1 & E2 & E3 --> Fix1["T+4 止血组合拳：<br/>1. pg_terminate_backend 清理超长僵尸事务释放锁<br/>2. 开启入口限流与热点商品静态兜底降级<br/>3. 紧急隔离毒丸 Offset 恢复主消费车道"]
    E4 --> Fix1
    Fix1 --> Root["复盘根治：<br/>SafeSingleflight + 随机 TTL + 覆盖索引 +<br/>idle_in_transaction_session_timeout + 自动 DLQ"]

    style T0 fill:#fce8e6,stroke:#d93025
    style Fix1 fill:#fef7e0,stroke:#f9ab00
    style Root fill:#e6f4ea,stroke:#1e8e3e
```

#### 2. 完整 3 阶段现场指挥脚本
1. **T+0 ~ T+3 分钟（拿铁证，严禁拍脑袋猜代码或立刻重启毁现场）**：
   - **查数据库锁与慢 SQL**：执行 `SELECT pid, state, wait_event, now()-query_start AS dur, pg_blocking_pids(pid) AS blockers, left(query, 120) FROM pg_stat_activity WHERE state != 'idle' ORDER BY dur DESC LIMIT 10;`，一眼分辨是“僵尸长事务阻塞全库锁”还是“热点缓存失效引发千条相同 `SELECT` 打爆 CPU”；
   - **查 Jaeger + Redis**：看详情页慢 Trace 是卡在 `pgxpool.Acquire`（连接池耗尽）还是某条 SQL；查 `redis-cli INFO stats` 的 `keyspace_hits / keyspace_misses` 验证是否发生缓存雪崩/击穿；
   - **查 Redpanda 卡死分区**：在 Redpanda Console (`:8085`) 切到 Lag 纹丝不动的那个 Partition，直接查看 `Current Offset` 对应那条消息的 JSON 内容与消费者报错日志——99% 是遇到 1 条**格式毒丸消息**（或依赖被 PG 拖垮导致消费超时触发频繁 Rebalance 风暴）！
2. **T+3 ~ T+6 分钟（先止血保核心交易链路）**：
   - 若发现 `idle in transaction` 僵尸会话卡死几十个写进程：立刻 `SELECT pg_terminate_backend(pid);` 强断僵尸连接秒级释放行锁；
   - 若发现热点商品缓存击穿把 PG CPU 打满：开启 API 网关非核心接口降级（关闭推荐/评论等弱依赖）、拉起热品静态缓存兜底、入口限流把进入 DB 的流量压回安全水位；
   - 若发现单条毒丸卡死 Redpanda 分区：保存该消息现场后通过运维开关跳过/转存至 DLQ，立刻疏通 20 万积压并临时水平扩容 Consumer 实例数（最高扩至等于 Partition 数）加速消化 Lag！
3. **事后架构根治（杜绝二次复发）**：
   - **PG 硬护栏**：强制配置 `idle_in_transaction_session_timeout = '10s'` 与 `statement_timeout = '5s'`；
   - **缓存防击穿**：热点详情页全量接入 `SafeSingleflight`（`WithoutCancel` + 独立超时）+ 基础 TTL 随机抖动；
   - **MQ 免疫毒丸**：消费者强制区分“永久格式错（直进 DLQ）”与“瞬时依赖错（指数退避重试 + 熔断）”，绝不无限重试卡死分区！

#### 3. 自评评分细则（满分 15 分）
- 强调“不盲目重启、先取证”并能准确列出 Jaeger + `pg_stat_activity`/`pg_blocking_pids` + Redis `INFO stats` + Redpanda Console 4 件套（5 分）
- 给出切实可执行的 T+3~T+6 止血动作（杀僵尸事务、降级弱依赖、疏通毒丸分区并按分区数扩消费者）（5 分）
- 给出“永不复发”的数据库超时护栏 + `SafeSingleflight` + 自动 DLQ 根治方案（5 分）

</details>

---

### 设计题 5（L4 · AI Native 企业级后端底座全栈设计）：多租户 LLM Gateway + 混合 RAG + Agent 平台

#### 题目背景与硬约束
公司准备推出面向 200 家 B 端企业的智能知识助手平台（对标 `AetherGate`），由你担任首席架构师设计 Go 后端底座，必须同时支撑：
1. **LLM Gateway**：高峰 **500 并发 SSE 流式对话**，支持多上游模型路由与故障自动切换，按租户实施 **RPM + TPM（Token 级）分布式限流** 与精准计费（不允许浮点误差、不允许用户点击停止生成就白嫖丢账）；
2. **企业级 RAG 知识库**：共 200 家租户、总计 **50 万份企业文档**（平均每份 4 页 ≈ 10 个切片 → 总计 **500 万个切片**），支持中文语义检索 + 精准型号/专有名词关键词检索，且**绝对严禁跨租户泄露任何一条文档**；
3. **异步多步 Agent 工作流**：支持调用“查知识库”“创建审批工单（写副作用）”等工具，单次任务可能运行 30 秒 ~ 3 分钟，要求**实时推送执行进度、服务重启可断点恢复、绝不被幻觉死循环烧穿预算或被提示词注入越权**。
- **核心考题**：给出完整的 **容量与成本估算 + 系统全景架构图 + 3 个核心选型 ADR（`GORM` vs `sqlc`、Redis 作业队列 vs Redpanda、`pgvector` vs 独立向量库）+ 四大核心生产红线设计**。

<details>
<summary>点击展开：架构师满分参考方案 + 评分细则（20 分）</summary>

#### 1. Back-of-the-Envelope 容量与成本估算（架构师硬核功底）
- **SSE 网关长连接与内存**：500 并发流式连接 × 32KB/连接 ≈ **16 MB**（极其轻量，2 台 4C8G Go 实例高可用即可轻松扛下 10 倍峰值 = 5,000 并发）。
- **RAG 向量存储与内存预算（关键瓶颈！）**：
  - 总切片数 = `50 万文档 × 10 切片 = 500 万切片`；
  - 若直接用 1536 维 `float32`（每条 6 KB）：原始向量约 `30 GB`，HNSW 索引约 `45~60 GB` 内存！
  - **架构师成本优化洞察**：在 `pgvector 0.7+` 中采用 **`halfvec(1536)`（16 位半精度浮点向量，精度几乎无损但体积直降 50%）** 或选用 **512/1024 维 Matryoshka（套娃可裁剪维度）Embedding 模型**，内存占用立刻砍半至 **15~25 GB**，一台 32GB/64GB 内存的 PostgreSQL 即可丝滑全内存命中 HNSW 索引！
- **月度 Token 成本估算**：
  - 假设日均 5 万次对话，平均每次输入 2,000 Tokens + 输出 500 Tokens：
  - 日耗输入 `100M Tokens`、输出 `25M Tokens`；按输入 `\$0.5 / 1M`、输出 `\$1.5 / 1M` 计，日成本 ≈ `\$50 + \$37.5 = \$87.5/天`，月成本 ≈ **`\$2,625/月`**——这立刻说明了为什么必须做 **TPM 租户预算限流 + 客户端断连毫秒级掐断上游 + Agent 死循环硬熔断**（少做任何一项，月账单都可能飙到 `\$20,000+`）！

#### 2. 多租户 AI 平台全景架构图

```mermaid
flowchart TB
    FE["客户端 / 调试端"] --> GW["AetherGate API Server (Go + Gin :8083)<br/>API Key 鉴权 / 多租户隔离 / SSE 流控"]

    subgraph LLM["1. LLM Gateway 流式链路"]
        GW --> RL["Redis Lua 原子限流<br/>RPM + TPM 预扣 & 断连回补"]
        RL --> Router["多上游权重路由<br/>仅首字节前允许 Fallback!"]
        Router --> Upstream["上游 LLM / MockLLM (:8084)<br/>无全局短 Timeout + ResponseHeaderTimeout<br/>bufio.Reader + X-Accel-Buffering:no + Flush"]
        Upstream -. "断连/结束: WithoutCancel + 2s超时" .-> Ledger["PG 计费账本 (int64 MicroUSD)"]
    end

    subgraph RAG["2. 企业级混合 RAG 链路"]
        GW -- "上传文档 202 (只传 doc_id)" --> RQ["Redis 作业队列 (noeviction + AOF)"]
        RQ --> W1["Ingest Worker<br/>[]rune 切片 + Overlap + 标题注入 + Embedding"]
        W1 --> PGV["PostgreSQL 16 + pgvector<br/>HNSW (vector_cosine_ops <=>) + GIN (tsvector)"]
        GW -- "混合检索 RRF<br/>两路 CTE 强锁 WHERE tenant_id=$1<br/>+ plainto_tsquery + iterative_scan" --> PGV
    end

    subgraph AGENT["3. Agent 持久化异步状态机"]
        GW -- "提交任务 202 + SSE 进度订阅" --> RQ
        RQ --> W2["Agent Worker<br/>PG 检查点 (agent_runs/steps + 乐观锁 version)<br/>四维硬熔断 + 运行时强注 tenant_id<br/>+ 确定性幂等键 runID:step-N:tool"]
        W2 --> PGV
    end

    style RL fill:#fef7e0,stroke:#f9ab00
    style PGV fill:#e8f0fe,stroke:#1a73e8
    style W2 fill:#e6f4ea,stroke:#1e8e3e
```

#### 3. 三大架构决策 ADR 摘要
1. **ADR-1（数据层：`GORM` + 原生 SQL 混合，而非全量手写 `sqlc`）**：AI 平台包含多租户、API Key、路由策略、知识库文档、计费账单、Agent 运行态等十余张复杂关系表，业务迭代极快，用 GORM（严格在 Repository 隔离 PO 与 Domain、禁用生产 `AutoMigrate`、零值更新用 `Select`/`map`）可提效 3 倍；而 **`pgvector` RRF 混合检索等性能敏感复杂 SQL 退回原生参数化 SQL**，兼顾效率与掌控力！
2. **ADR-2（异步队列：专用 Redis `noeviction+AOF` 任务队列，而非强上 Kafka/Redpanda）**：文档切片入库和 Agent 执行是典型的**“单消费者后台长作业 + 重试 + 状态追踪 + 优先级”**模型，不需要 Kafka 的多下游广播和回溯日志；收敛基础设施复杂度，等未来出现百万级审计事件流多方订阅时再引入 Redpanda！
3. **ADR-3（检索底座：PostgreSQL `pgvector` + `tsvector` 统一引擎，而非引入独立 Milvus/ES）**：500 万切片在 `pgvector`（`halfvec` + HNSW + `iterative_scan`）单引擎完全胜任，且天然具备**与多租户权限表、文档软删状态的 ACID 强一致性**，彻底消灭“PG 删了文档但 Milvus/ES 里还能搜出脏数据”的双写一致性噩梦！

#### 4. 四大核心红线落点
- **SSE 双阶段 Context**：上游拉流绑 `r.Context()`（用户点停止立刻断流省钱），流后 TPM 回补与 `int64 MicroUSD` 计费切 `context.WithoutCancel(r.Context())` + 2 秒超时；
- **RAG 多租户防泄露**：中文 `[]rune` 切片 + 两路 CTE 同绑 `WHERE tenant_id = $1` + 参数化 `plainto_tsquery` + 小租户开 `hnsw.iterative_scan = relaxed_order`；
- **Agent 零信任与四维熔断**：Tool Schema 严禁暴露 `tenant_id`/`user_id`；写工具带确定性幂等键 `runID:step-N:tool`；`MaxSteps` + 调前/调后 `MaxTotalTokens` + 双超时 + 重复调用签名检测；终态落盘用独立短超时 `context.Background()`！

#### 5. 自评评分细则（满分 20 分）
- 做出完整的切片向量内存估算（提出 `halfvec`/降维优化加分）与月度 Token 成本测算（5 分）
- 画出覆盖 LLM Gateway / RAG / Agent 的清晰分层架构图（4 分）
- 讲透三大选型 ADR 权衡理由与演进边界（`GORM`+原生SQL、Redis 队列 vs Kafka、`pgvector` vs 独立向量库）（6 分）
- 准确命中 SSE 双阶段 Context/MicroUSD、RAG 双 CTE 租户隔离、Agent 零信任与四维熔断全部红线（5 分）

</details>

---

### 设计题 6（L4 · AI 时代团队技术治理）：把失控的 AI 编程团队拉回工程正轨

#### 题目背景与硬约束
你刚空降担任一家创业公司的首席后端架构师。团队有 **10 名工程师**（其中 7 名是从前端/Python 转型过来的），全员重度使用 AI 写 Go 后端。过去 2 个月代码产出量涨了 3 倍，但线上 P1/P2 事故暴增：Goroutine 泄漏 OOM、GORM 零值更新失效、IDOR 越权、深分页打死 PG 层出不穷。
- **核心考题**：如何在**不剥夺团队使用 AI 提效红利**的前提下，用 2 周时间落地一套可量化、低摩擦的 **“AI 时代 Go 工程治理体系”**？

<details>
<summary>点击展开：架构师满分参考方案 + 评分细则（15 分）</summary>

#### 1. “事前约束 → 事中机审 → 事后复盘”三道防线闭环

```mermaid
flowchart LR
    P1["第一道防线：写前 Spec-Driven<br/>① 仓库内置 AGENTS.md（粘贴 18 条总控红线）<br/>② 重大改动先写 1 页 Mini-ADR 与契约再让 AI 写代码"] --> P2["第二道防线：CI 自动化机器守门（0 人力成本）<br/>① go vet + golangci-lint (bodyclose/rowserrcheck/noctx/gosec)<br/>② 强制 go test -race ./... 全绿<br/>③ 核心 SQL/越权/幂等回归单测门禁"]
    P2 --> P3["第三道防线：5 分钟高价值人工 Review<br/>① PR 模板 4 项硬声明（并发/事务/租户/收尾Ctx）<br/>② 架构师专审机器拦不住的业务语义与容量边界<br/>③ 每次事故沉淀为新的 AI 审计题与红线条款"]

    style P1 fill:#e8f0fe,stroke:#1a73e8
    style P2 fill:#fef7e0,stroke:#f9ab00
    style P3 fill:#e6f4ea,stroke:#1e8e3e
```

#### 2. 2 周落地执行排期（可量化验收）
- **第 1~3 天（立规矩与建基座）**：
  - 将 [00-glossary-and-ai-guardrails.md](./00-glossary-and-ai-guardrails.md#02-一键复制全阶段-18-条-ai-红线总控提示词stage-04-完整合集) 的 **18 条全栈 Go 红线** 直接写入仓库 `AGENTS.md` / `.cursorrules`，作为全员 AI 工具的默认系统约束；
  - 统一脚手架底座：封装好团队共用的 `SafeSingleflight`、带四大超时与优雅停机的 HTTP Server 模板、带 `TraceContextHandler` 的 `slog`、带租户强绑定的 Repository 基座，**消灭 80% 重复踩坑空间**！
- **第 4~7 天（CI 硬门禁上线）**：
  - 在 GitHub Actions / GitLab CI 强制拦截：① `go vet ./...`；② `golangci-lint`（开启 `bodyclose`、`sqlclosecheck`、`rowserrcheck`、`noctx`、`gosec`、`errcheck`）；③ `go test -race ./...`；④ 简单自定义脚本扫描 PR Diff：禁止生产代码出现 `AutoMigrate`、`bufio.NewScanner`（SSE 目录）、无 `json:"-"` 的密码字段、裸 `http.ListenAndServe`。
- **第 8~14 天（团队能力拔高与度量闭环）**：
  - 用本仓库的 **12 道 AI 代码审计题（`02` + `02b`）** 组织 2 场 90 分钟工作坊，让 7 名转型工程师亲手跑 `ai-code-review-suite` 与 `-tags=showrace`，建立跨语言肌肉记忆；
  - 建立 **3 个量化治理指标**：① CI 静态/竞态拦截率；② 线上泄漏/慢SQL/越权类事故月度清零趋势；③ PR 平均 Review 耗时控制在 15 分钟内。

#### 3. 自评评分细则（满分 15 分）
- 明确划分“AI 提效样板区”与“人类架构师严审红线区”，落地 Spec-Driven + `AGENTS.md` 写前护栏（5 分）
- 给出具体的 CI 自动化工具链（`go vet` / `golangci-lint` 具体 linter / `-race` / Diff 检查）（5 分）
- 给出 2 周可执行排期、公用安全脚手架封装及可量化的治理验收指标（5 分）

</details>

---

## 6. 毕业实战总验收清单（Capstone Verification）

完成理论大考后，请在 Windows PowerShell 中依次跑通本仓库的 **核心项目与两大实验套件**，用 100% 真实绿灯为你的 `golangExpert` 自学之旅画上圆满句号！

```powershell
# 1) 验收项目一：GoPulse（Stage 1 并发压测引擎）
Set-Location E:\workspace\golangExpert\projects\01-gopulse
go vet ./...
go test -race -count=1 ./...

# 2) 验收项目二：FlashFlow（V1 单体 + V2 分布式秒杀系统）
Set-Location E:\workspace\golangExpert\projects\02-flashflow\v1-monolith
go vet ./...
go test -race -count=1 ./...

Set-Location E:\workspace\golangExpert\projects\02-flashflow\v2-distributed
go vet ./...
go test -race -count=1 ./...

# 3) 验收项目三：AetherGate（Stage 4 AI 网关 + RAG + Agent 后端）
Set-Location E:\workspace\golangExpert\projects\03-aethergate
go vet ./...
go test -race -count=1 ./...

# 4) 验收 7 大线上故障排查实验室套件
Set-Location E:\workspace\golangExpert\docs\99-labs-and-reviews\labs\troubleshooting-suite
go vet ./...
go test -race -count=1 ./...
go run ./cmd/troubleshoot --lab=all

# 5) 验收 12 道 AI 生成 Go 代码审计套件
Set-Location E:\workspace\golangExpert\docs\99-labs-and-reviews\labs\ai-code-review-suite
go vet ./...
go test -race -count=1 ./...
go run ./cmd/audit --case=all
```

### 毕业结语

恭喜你走完了从 **Go 零基础** 到 **AI 时代全栈资深架构师** 的完整实战闭环！记住贯穿全课程的一句话：

> **AI 可以用 10 秒钟生成 500 行看起来优雅无比的 Go 代码，但只有真正理解内存、并发、锁、索引、一致性、成本与故障排障的人类架构师，才能决定这 500 行代码上线后是稳定印钞机，还是半夜三点的 P0 灾难。**

随时把以下四份随身武器加入你的收藏夹：
- [00 — 全阶段架构术语速查表 & 18 条 AI 红线约束手册（V1.0）](./00-glossary-and-ai-guardrails.md)
- [01 — 7 大高仿真线上故障排查实验室](./01-troubleshooting-labs.md)
- [02 / 02b — 12 道高仿真 AI 生成 Go 代码审计题库](./02-ai-generated-go-code-reviews.md)
- [04 — V1.0 全栈真机 Docker 端到端彩排手册（一页式实操验收）](./04-v1-release-e2e-playbook.md)
