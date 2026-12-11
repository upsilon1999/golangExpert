# `infra/` — 本机 Docker 基础设施底座与零基础操作指南

> **所属阶段**：Milestone 2（服务 Stage 2 ~ Stage 4 全部后端、分布式与 AI 工程实验）  
> **建议学习与搭建时长**：45 ~ 60 分钟  
> **前置阅读**：[Stage 0 环境搭建指南](../docs/00-onboarding/01-dev-environment-setup.md)、[本机 Docker 基础设施与端口规划设计](../docs/design/03-infra-and-docker-design.md)

---

## 1. 学习目标（完成本节后你能做到什么？）

- [ ] 能够说清本机基础设施中 **PostgreSQL（`pgvector`）、Redis、Redpanda（Kafka）、可观测性四件套（OTel / Prometheus / Grafana / Jaeger）** 各自解决什么问题，不再面对一堆容器名一头雾水。
- [ ] 能够准确区分 Docker 中的**三种网络通信地址**（`localhost:<宿主端口>`、`服务名:<容器端口>`、`host.docker.internal:<宿主Go端口>`），并解释为什么 Redpanda 必须配置双监听地址。
- [ ] 能够使用 Windows PowerShell 按学习阶段通过 `--profile`（`core` / `mq` / `observability` / `all`）分层启停环境，运行一键验收脚本确认全绿通过，并安全区分 `stop`、`down` 与 `down -v`。
- [ ] 能够排查 Windows 常见端口冲突（如 `3000` / `5432`）、PostgreSQL 初始化脚本不重新执行等高频坑，并审出 AI 生成 `docker-compose.yml` 中的典型生产隐患。

---

## 2. TS / Python 心智对照（从你已知的世界切入）

> **一句话建立直觉**：做前端时，你习惯敲一行 `pnpm dev` 就把整个应用跑起来；做后端时，你的 Go 代码就像“餐厅厨师”，它需要**冰柜（PostgreSQL 持久存数据）、备菜台（Redis 毫秒级缓存）、传菜排队叫号机（Redpanda 消息队列）和厨房监控摄像头（Prometheus/Grafana/Jaeger）**协同工作。`docker-compose.yml` 就是帮你把整间厨房一键拉起来的“总控开关”。

| 工程维度 | 前端 / Python 本地开发习惯 | 后端容器基础设施心智（Docker Compose） |
| :--- | :--- | :--- |
| **依赖启动方式** | `pnpm dev` / `python app.py` 启动单个进程 | `docker compose --profile <组名> up -d` 按需拉起一组隔离的后台中间件容器 |
| **状态持久化** | 代码改动直接落盘在本地文件夹 | 容器本身是“用完即毁的临时沙盒”，数据库文件必须挂载到**命名数据卷（Named Volume）**才能在重启后保留 |
| **服务间寻址** | 所有服务都在 `localhost:<port>` | 容器拥有独立的**桥接网络（Bridge Network：`gx-net`）**；容器之间互访不能用 `localhost`，而要用 Compose 服务名（内置 DNS 自动解析） |
| **按阶段开关** | 多个 npm scripts 区分 `dev:mock` / `dev:full` | **Docker Compose Profiles（`--profile`）**：学 Stage 2 只开 `core`，学 Stage 3 再叠加 `mq` 和 `observability`，干净省资源 |
| **本地配置覆盖** | `.env.local` 覆盖默认端口和 API 地址 | `infra/.env` 覆盖 `docker-compose.yml` 的 `${VAR:-默认值}`；未建 `.env` 时自动使用内置默认值 |

### 零基础速懂：这 8 个容器分别干什么？

| Profile 分组 | 容器服务 | 宿主机端口 | 一句话大白话定位 | 对应学习阶段 |
| :--- | :--- | :--- | :--- | :--- |
| `core` | **`postgres`** (`pgvector/pgvector:pg16`) | `5432` | **关系型 + AI 向量二合一数据库**：既能存订单/库存跑 **ACID 事务**（原子性/一致性/隔离性/持久性，确保扣款与下单要么全成功要么全回滚，Stage 2B 精讲），又能直接存 AI 文本向量做 RAG 检索 | Stage 2、项目二、项目三 |
| `core` | **`redis`** (`redis:7-alpine`) | `6379` | **超高速内存键值引擎**：扛热点读缓存、秒杀 Lua 原子扣库存、分布式锁、限流与项目三异步任务队列（已开启 **AOF 持久化**，即 Append-Only File 追加写日志，避免重启后内存数据清空） | Stage 2–4、项目二、项目三 |
| `mq` | **`redpanda`** (`v24.2.20`) | `19092` (Kafka)<br/>`19644` (Admin) | **消息队列（Message Queue，100% 兼容 Kafka 协议）**：像餐厅取号机，把突发高并发请求先排队接住，削峰异步处理 | Stage 3、项目二 V2 |
| `mq` | **`redpanda-console`** (`v2.7.1`) | `8085` | **MQ 可视化浏览器界面**：零 MQ 基础学员打开浏览器就能亲眼看见消息、分区和消费堆积进度 | Stage 3、项目二 V2 |
| `observability` | **`otel-collector`** (`0.114.0`) | `4317` (gRPC)<br/>`4318` (HTTP) | **遥测数据统一收发室（OpenTelemetry Collector）**：通过标准 **OTLP（OpenTelemetry Protocol，开放遥测协议）** 统一接收 Go 应用上报的链路追踪和指标，再分发给 Jaeger 和 Prometheus | Stage 3–4、项目二 V2、项目三 |
| `observability` | **`prometheus`** (`v2.55.1`) | `9090` | **时序指标数据库**：每 5 秒去你的 Go 服务 `/metrics` 拉一次 QPS、延迟、Goroutine 数量并存档，支持用 **PromQL**（Prometheus 查询语言）聚合计算 | Stage 2–4、项目二、项目三 |
| `observability` | **`grafana`** (`11.3.0`) | `3000` | **可视化监控大屏**：把 Prometheus 的枯燥数字画成折线图/状态灯，已预置数据源与总览看板（`admin/admin`） | Stage 3–4、项目二、项目三 |
| `observability` | **`jaeger`** (`1.62.0`) | `16686` | **全链路追踪火焰图（Distributed Tracing）**：记录一个 HTTP 请求从 Gin → Redis → PostgreSQL → Redpanda → gRPC 每一步花了多少毫秒 | Stage 3–4、项目二 V2、项目三 |

---

## 3. 核心原理深度剖析（彻底打通三大初学者盲区）

### 3.1 全局网络拓扑与“三种地址视角”

前端开发者第一次用 Docker Compose，**80% 的连接报错都源于搞混了“谁在访问谁”**。请先看清下面这张全景网络拓扑图：

```mermaid
flowchart LR
    subgraph Host["Windows 宿主机（你的电脑）"]
        Browser["浏览器<br/>Console:8085 / Prom:9090<br/>Grafana:3000 / Jaeger:16686"]
        GoApp["本机 Go 应用进程<br/>Stage2 :8080 | FlashFlow :8081/:8082<br/>AetherGate :8083/:8086 | MockLLM :8084"]
    end

    subgraph Net["Docker 桥接网络：gx-net"]
        subgraph Core["Profile: core"]
            PG["postgres<br/>容器 :5432 ↔ 宿主 :5432"]
            RD["redis<br/>容器 :6379 ↔ 宿主 :6379"]
        end

        subgraph MQ["Profile: mq"]
            RP["redpanda<br/>内 :9092 | 外 :19092 ↔ 宿主 :19092"]
            RPC["redpanda-console<br/>容器 :8080 ↔ 宿主 :8085"]
        end

        subgraph Obs["Profile: observability"]
            OTEL["otel-collector<br/>:4317/:4318 ↔ 宿主 :4317/:4318<br/>指标出口 :8889"]
            JG["jaeger<br/>OTLP :4317 | UI :16686 ↔ 宿主 :16686"]
            PROM["prometheus<br/>容器 :9090 ↔ 宿主 :9090"]
            GRAF["grafana<br/>容器 :3000 ↔ 宿主 :3000"]
        end
    end

    GoApp -- "① localhost:5432 / 6379 / 19092" --> PG
    GoApp -- "① localhost:6379" --> RD
    GoApp -- "① localhost:19092" --> RP
    GoApp -- "① OTLP localhost:4317/4318" --> OTEL

    RPC -- "② 容器内 DNS: redpanda:9092" --> RP
    OTEL -- "② 容器内 DNS: jaeger:4317" --> JG
    PROM -- "② 容器内 DNS: otel-collector:8889" --> OTEL
    PROM -- "② 容器内 DNS: redpanda:9644" --> RP
    GRAF -- "② prometheus:9090 & jaeger:16686" --> PROM
    GRAF --> JG

    PROM -. "③ 穿透回宿主机: host.docker.internal:8081/8082/8083/8086" .-> GoApp
    Browser -- "① localhost:8085 / 9090 / 3000 / 16686" --> RPC
```

请牢记这**三条铁律（三种网络视角）**：
1. **视角 ①：宿主机（Windows 上的 Go 程序或浏览器）访问容器** → 用 **`localhost:<宿主机映射端口>`**。例如 Go 连接 PostgreSQL 写 `localhost:5432`，连接 Redpanda 写 `localhost:19092`。
2. **视角 ②：容器访问另一个容器（同在 `gx-net` 网络内）** → 用 **`<Compose 服务名>:<容器内监听端口>`**。在容器眼里，`localhost` 指的是**容器自己**，不是 Windows 电脑也不是别的容器！所以 `grafana` 连 Prometheus 写的是 `http://prometheus:9090`，`redpanda-console` 连 Redpanda 写的是 `redpanda:9092`。
3. **视角 ③：容器反向访问 Windows 宿主机上的 Go 程序** → 用 **`host.docker.internal:<Go 服务端口>`**。在 [prometheus/prometheus.yml](./prometheus/prometheus.yml) 中，Prometheus 容器要定期抓取你本机运行的 `FlashFlow (:8081)`，因此目标地址必须是 `host.docker.internal:8081`（Docker Desktop 在 Windows 下原生解析该域名指向宿主机）。

---

### 3.2 为什么 Redpanda 必须配“双监听地址”（Kafka 新手头号大坑）？

如果你只给 Redpanda 配一个地址，一定会在“宿主机 Go 程序能连上”和“容器内 Console 能连上”之间二选一崩溃。原因在于 **Kafka 协议的元数据宣告（Advertised Address）握手机制**：

```mermaid
sequenceDiagram
    participant Go as 宿主机 Go 客户端 (franz-go)
    participant RP as Redpanda 容器
    participant UI as 容器内 Redpanda Console

    Note over Go,RP: 场景 A：宿主机连 external 端口 (19092)
    Go->>RP: 1. 首次握手连接 localhost:19092
    RP-->>Go: 2. 返回集群元数据："请连我的 external 地址 localhost:19092"
    Go->>RP: 3. 后续所有发消息/消费都连 localhost:19092 ✅

    Note over UI,RP: 场景 B：同网络容器连 internal 端口 (9092)
    UI->>RP: 1. 首次握手连接 redpanda:9092
    RP-->>UI: 2. 返回集群元数据："请连我的 internal 地址 redpanda:9092"
    UI->>RP: 3. 后续浏览 Topic/Partition 都连 redpanda:9092 ✅
```

如果把外部监听错配成 `redpanda:9092`，宿主机 Go 客户端第一步虽然能打通 `localhost:19092`，但收到 Broker 返回的元数据 `"redpanda:9092"` 后，Windows 宿主机根本不认识 `redpanda` 这个容器域名，立刻报 `lookup redpanda: no such host`！我们的 [docker-compose.yml](./docker-compose.yml) 已经彻底把 `internal://redpanda:9092` 和 `external://localhost:19092` 拆开，开箱即稳。

---

### 3.3 PostgreSQL 首次初始化钩子与慢查询/向量扩展机制

我们的 [01-init-databases.sql](./postgres/init/01-init-databases.sql) 完成了两件看似简单、但初学者极易踩坑的关键工作：
1. **自动建业务库**：除了默认 `postgres` 库，自动创建 `flashflow`（项目二）和 `aethergate`（项目三），实现项目间数据隔离。
2. **双扩展跨库安装**：
   - **`vector`（`pgvector`）**：让 PostgreSQL 原生支持向量类型与相似度索引，支撑 Stage 4 / 项目三的 RAG 混合检索；
   - **`pg_stat_statements`**：PostgreSQL 官方慢查询统计视图，记录所有 SQL 的执行次数、总耗时、平均耗时，支撑 Stage 2B 和 Stage 3B 的“10 分钟慢接口排障 SOP”。

**必须理解的 3 个底层细节**：
- **细节 A（预加载动态库）**：`pg_stat_statements` 需要挂载到 PostgreSQL 内核查询钩子上，光写 `CREATE EXTENSION` 不够，必须在数据库进程启动前传入 `-c shared_preload_libraries=pg_stat_statements`（已在 `docker-compose.yml` 中配置好）。
- **细节 B（扩展是库级别的）**：PostgreSQL 的 `EXTENSION` 绑定在单个 Database 内，而不是整个实例全局生效。所以在 `01-init-databases.sql` 中，必须用 `\connect flashflow`、`\connect aethergate` 逐库切换并分别执行 `CREATE EXTENSION`。
- **细节 C（仅首次空卷执行）**：官方镜像的 `/docker-entrypoint-initdb.d/` 目录**只在 `postgres_data` 数据卷为空的第一次启动时运行**。如果之后改了初始化 SQL，仅靠 `restart` 或 `down` 不会重新触发，必须用 `down -v` 删除旧数据卷后重新 `up -d`。

---

### 3.4 可观测性四件套数据流（Push vs Pull 协作）

```mermaid
flowchart LR
    App["本机 Go 服务<br/>(FlashFlow / AetherGate)"]

    App -- "Push 推模式<br/>OTLP Trace & Metrics<br/>localhost:4317 (gRPC)<br/>localhost:4318 (HTTP)" --> OTel["OTel Collector<br/>统一收发与批处理<br/>(memory_limiter + batch)"]
    OTel -- "转发 Traces<br/>jaeger:4317" --> Jaeger["Jaeger<br/>链路追踪存储与 UI<br/>localhost:16686"]
    OTel -- "暴露 Metrics<br/>otel-collector:8889" --> Prom["Prometheus<br/>每 5 秒 Pull 拉取指标<br/>localhost:9090"]
    App -. "暴露 /metrics<br/>被 host.docker.internal 定期拉取" .-> Prom
    Prom --> Graf["Grafana 统一看板<br/>localhost:3000<br/>(已自动挂载数据源与总览仪表盘)"]
    Jaeger --> Graf
```

- **为什么 Jaeger 不把 `4317/4318` 暴露到宿主机？**  
  因为宿主机 `4317/4318` 端口已经统一交给 **OTel Collector** 作为“唯一收发室”。你的 Go 代码永远只对接 `localhost:4317`，未来哪怕生产环境把后端从 Jaeger 换成阿里云 SLS、Datadog 或 Tempo，**一行 Go 代码都不用改**，只需要改 `otel-collector-config.yaml` 的 `exporters`！这就是“通过抽象层解耦厂商锁定”的架构思维。

---

## 4. Windows PowerShell 实操：分层启停、验证与重置

> **前提确认**：请先确保 Docker Desktop 已启动（任务栏小鲸鱼图标稳定运行），且已按 [Stage 0 指南](../docs/00-onboarding/01-dev-environment-setup.md) 为 WSL2 分配了 `8GB ~ 12GB` 内存（32GB 宿主机推荐 `10GB`）。

### 步骤 1：进入 `infra/` 目录并检查端口占用

打开 Windows PowerShell，切换到仓库的 `infra/` 目录：

```powershell
Set-Location E:\workspace\golangExpert\infra
```

（可选）如果你希望自定义密码或改端口（例如前端项目占用了 `3000` 端口），先从模板复制一份 `.env`；如果全部采用默认端口，**直接跳过此步也能正常启动**：

```powershell
Copy-Item .env.example .env
```

**启动前快速检查核心端口是否被 Windows 已有程序占用**（如果没有输出，说明端口空闲）：

```powershell
$ports = 5432, 6379, 19092, 8085, 4317, 4318, 9090, 3000, 16686
Get-NetTCPConnection -State Listen -ErrorAction SilentlyContinue |
    Where-Object { $ports -contains $_.LocalPort } |
    Select-Object LocalAddress, LocalPort, OwningProcess |
    Sort-Object LocalPort
```

> 如果发现某个端口（如 `3000` 或 `5432`）已有进程监听，可以运行 `Get-Process -Id <OwningProcess>` 查明是哪个程序占用了它，选择关闭该程序，或者在 `infra/.env` 中修改对应端口。

---

### 步骤 2：按当前学习阶段选择 Profile 启动

本底座按 `docs/design/03-infra-and-docker-design.md` 严格控制内存上限（全开 `all` 上限仅约 **5.3 GB**，常态占用仅 **~0.9 GB**，在 32GB 宿主机上毫无压力）：

| 你正在学什么阶段？ | 推荐启动命令（PowerShell） | 启动的容器 | 内存上限合计 |
| :--- | :--- | :--- | :--- |
| **Stage 2 / 项目二 V1 / 项目三核心** | `docker compose --profile core up -d` | `postgres` + `redis` | `2.0 GB` |
| **Stage 3A（零基础学 MQ）** | `docker compose --profile core --profile mq up -d` | `core` + `redpanda` + `redpanda-console` | `3.25 GB` |
| **Stage 3B（可观测性与排障 SOP）** | `docker compose --profile core --profile observability up -d` | `core` + `otel-collector` + `prometheus` + `grafana` + `jaeger` | `4.0 GB` |
| **项目二 V2 / 全量体验** | `docker compose --profile all up -d` | 全部 8 个容器 | `~5.25 GB` |

首次运行会自动拉取镜像（取决于网速可能需要 1~3 分钟）。启动后查看容器状态与健康检查：

```powershell
docker compose --profile all ps
```

等待 `gx-postgres`、`gx-redis`、`gx-redpanda`、`gx-prometheus`、`gx-grafana` 的 `STATUS` 列显示为 **`(healthy)`** 即可。

---

### 步骤 3：运行一键验收脚本（强推荐）

我们提供了兼容 Windows PowerShell 5.1+ 的自动验收脚本 [verify-infra.ps1](./scripts/verify-infra.ps1)，它会逐项探测端口、容器健康状态、PostgreSQL `flashflow`/`aethergate` 双库和 `vector` + `pg_stat_statements` 扩展、Redis `PING`、Redpanda 集群健康以及全部 Web UI 可达性：

```powershell
# 如果只启动了 core（Stage 2 阶段）：
.\scripts\verify-infra.ps1 -Profile core

# 如果启动了全量 all：
.\scripts\verify-infra.ps1 -Profile all
```

**预期验收输出（全绿 PASS）**：

```text
========================================================================
golangExpert Infrastructure Verification | Profile: core
========================================================================
[PASS] Docker Daemon                          Engine v2x.x.x

--- [core] PostgreSQL 16 (pgvector) & Redis 7 ---
[PASS] PostgreSQL TCP :5432                   localhost:5432
[PASS] PostgreSQL pg_isready                  /var/run/postgresql:5432 - accepting connections
[PASS] PostgreSQL shared_preload_libraries    value=pg_stat_statements
[PASS] PG DB 'flashflow' extensions           installed=[pg_stat_statements,vector]
[PASS] PG DB 'aethergate' extensions          installed=[pg_stat_statements,vector]
[PASS] Redis TCP :6379                        localhost:6379
[PASS] Redis PING                             reply=PONG

========================================================================
Summary: 8 passed, 0 failed
========================================================================
```

> **提示（PowerShell 执行策略）**：如果 Windows 首次运行 `.ps1` 提示“无法加载文件，因为在此系统上禁止运行脚本”，请用以下命令仅对本次调用临时放行（无需修改系统全局策略）：
> ```powershell
> powershell -ExecutionPolicy Bypass -File .\scripts\verify-infra.ps1 -Profile core
> ```

---

### 步骤 4：亲手体验每个中间件与 Web 控制台

跑完脚本后，建议亲手敲一遍下面 4 组命令，建立肌肉记忆：

1. **体验 PostgreSQL（确认双库 + 扩展 + 慢查询视图可用）**：
   ```powershell
   # 列出所有数据库（应看到 flashflow 与 aethergate）
   docker exec -it gx-postgres psql -U postgres -c "\l"

   # 验证 aethergate 库的 pgvector 与 pg_stat_statements 均可直接查询
   docker exec -it gx-postgres psql -U postgres -d aethergate -c "SELECT '[1,2,3]'::vector <-> '[1,2,4]'::vector AS l2_dist;"
   docker exec -it gx-postgres psql -U postgres -d flashflow -c "SELECT count(*) AS tracked_sqls FROM pg_stat_statements;"
   ```

2. **体验 Redis（写入并读取一个带 60 秒过期的键值）**：
   ```powershell
   docker exec -it gx-redis redis-cli SET hello "golangExpert" EX 60
   docker exec -it gx-redis redis-cli GET hello
   docker exec -it gx-redis redis-cli TTL hello
   ```

3. **体验 Redpanda + 可视化 Console（需先启动 `mq` 或 `all`）**：
   ```powershell
   # 用 Redpanda 自带命令行工具 rpk 创建一个测试 Topic 并发送一条消息
   docker exec -it gx-redpanda rpk topic create demo.orders -p 3
   "order-1001" | docker exec -i gx-redpanda rpk topic produce demo.orders
   ```
   然后打开浏览器访问 **[http://localhost:8085](http://localhost:8085)**，点击左侧 **Topics → `demo.orders` → Messages**，你就能亲眼看到刚刚发出的 `"order-1001"` 消息以及 3 个 Partition！

4. **体验可观测性三大 Web UI（需先启动 `observability` 或 `all`）**：
   - **Prometheus Targets**：打开 [http://localhost:9090/targets](http://localhost:9090/targets) —— `prometheus` 与 `otel-collector` 应显示绿色 `UP`（此时你的 Go 服务 `8080/8081/8082/8083/8086` 尚未启动，显示 `DOWN` 是完全正常的，等运行 FlashFlow / AetherGate Server & Worker 后会自动变绿）。
   - **Grafana 监控看板**：打开 [http://localhost:3000](http://localhost:3000)，用默认账号 `admin` / 密码 `admin` 登录（首次弹窗可点右下角 **Skip** 跳过改密）。无需手动配置数据源，点击左侧菜单 **Dashboards → `golangExpert` 文件夹** 即可直接打开全套 **3 张预置开箱即看仪表盘**：

     | 预置仪表盘名称 | Dashboard 文件 | 核心观测内容与适用阶段 |
     | :--- | :--- | :--- |
     | **`golangExpert Local Overview`** | [golang-expert-overview.json](./grafana/provisioning/dashboards/json/golang-expert-overview.json) | 全仓所有抓取目标 `UP/DOWN` 状态、Go 运行时 Goroutine 数与堆内存、基础 HTTP RED 指标（Stage 2–4 通用） |
     | **`FlashFlow V1 vs V2 Distributed Pipeline`** | [flashflow-v2-distributed.json](./grafana/provisioning/dashboards/json/flashflow-v2-distributed.json) | 项目二 V1 (`:8081`) vs V2 (`:8082`) 吞吐/P95 同屏对比、连接池争用、Outbox 积压、`singleflight` 合并与 429 限流 |
     | **`AetherGate AI Gateway & RAG/Agent`** | [aethergate-ai-gateway.json](./grafana/provisioning/dashboards/json/aethergate-ai-gateway.json) | 项目三 `server (:8083)` + `worker (:8086)` 全景监控：HTTP QPS/5xx/TTFT 分位数/在途 SSE 流、RPM/TPM 限流/Fallback/断连止损/USD 成本、异步计费账本 **P0 丢账告警**、RAG 入库/RRF 混合检索耗时与 Agent 状态机运行态 |

   - **Jaeger 链路追踪**：打开 [http://localhost:16686](http://localhost:16686)，确认页面正常加载（Stage 3B 接入 OTel SDK 后，所有 HTTP/DB/MQ/gRPC 调用链火焰图都会出现在这里）。

---

### 步骤 5：日常停机与“一键彻底重置干净环境”

学完当天内容后，请务必分清下面三条命令的**数据保留差异**：

| 需求场景 | PowerShell 命令 | 容器还在吗？ | 数据卷（数据库表/消息）还在吗？ |
| :--- | :--- | :--- | :--- |
| **下班/暂停释放内存（保留一切）** | `docker compose --profile all stop` | 在（已停止） | **保留**（下次 `up -d` 秒恢复） |
| **移除容器并重建网络（保留数据）** | `docker compose --profile all down` | 移除 | **保留**（数据库表和 Redis AOF 还在） |
| **实验做乱了，彻底清空重置出厂状态** | `docker compose --profile all down -v` | 移除 | **全部清空！**（下次 `up -d` 会重新执行 `01-init-databases.sql`） |

> **关键细节**：由于我们使用了 `profiles`，执行 `down` 或 `down -v` 时**一定要带上 `--profile all`**，否则 Docker Compose 默认只会停止未绑定 Profile 的服务，导致 `core`/`mq`/`observability` 的容器留在后台没关掉！

### 常用连接串与控制台地址速查（Stage 2–4 直接复用）

| 用途 | 连接地址 / URL | 备注 |
| :--- | :--- | :--- |
| PostgreSQL（项目二 `flashflow`） | `postgres://postgres:postgres@localhost:5432/flashflow?sslmode=disable` | 已预装 `vector` + `pg_stat_statements` |
| PostgreSQL（项目三 `aethergate`） | `postgres://postgres:postgres@localhost:5432/aethergate?sslmode=disable` | 已预装 `vector` + `pg_stat_statements` |
| Redis 7 | `localhost:6379`（无密码，DB `0`） | 已开 AOF 与 `volatile-lru` |
| Redpanda (Kafka 协议) | `localhost:19092` | `twmb/franz-go` Seed Broker |
| OTel Collector (OTLP) | gRPC: `localhost:4317` / HTTP: `http://localhost:4318` | Go OTel SDK 上报入口 |
| Redpanda Console UI | `http://localhost:8085` | 浏览 Topic / Partition / Offset / Lag |
| Prometheus UI | `http://localhost:9090` | 查看 `/targets` 抓取状态与 PromQL |
| Grafana 监控面板 | `http://localhost:3000` | 默认账号 `admin` / 密码 `admin` |
| Jaeger 链路追踪 UI | `http://localhost:16686` | 查看跨服务调用火焰图（Trace / Span） |

---

## 5. 高发踩坑与反模式（红黑榜）

### 坑 1：修改了 `01-init-databases.sql`，只重启容器却死活不生效
- **❌ 错误做法**：修改完 SQL 后执行 `docker compose --profile core restart postgres`，进库发现新表/新库/新扩展压根没出现。
- **✅ 正确做法**：理解 `/docker-entrypoint-initdb.d/` **仅在空数据卷首次启动时执行**。若要重新跑初始化脚本，先执行 `docker compose --profile core down -v` 清空旧卷，再 `docker compose --profile core up -d`。

### 坑 2：在容器配置里写 `localhost` 想访问 Windows 宿主机上的 Go 服务
- **❌ 错误做法**：在 `prometheus.yml` 里把抓取目标写成 `localhost:8081`，结果 Prometheus 报 `dial tcp 127.0.0.1:8081: connect: connection refused`。
- **✅ 正确做法**：记住“容器里的 `localhost` 是容器自己”。从容器访问 Windows 宿主机上跑的 Go 服务，统一写 `host.docker.internal:8081`（并且 `docker-compose.yml` 中已为 Prometheus 配好 `extra_hosts: ["host.docker.internal:host-gateway"]`，兼容 Linux 与 Windows）。

### 坑 3：在 Windows PowerShell 5.1 中直接用 Linux 风格的 `curl` 命令
- **❌ 错误做法**：在 PowerShell 5.1 里敲 `curl -s http://localhost:9090/-/healthy`，报错 `找不到与参数名称“s”匹配的参数`（因为 PowerShell 默认把 `curl` 映射为 `Invoke-WebRequest` 别名，参数完全不同！）。
- **✅ 正确做法**：显式加上 `.exe` 后缀使用 Windows 内置的真 curl：`curl.exe -s http://localhost:9090/-/healthy`，或使用纯 PowerShell 原生命令 `(Invoke-WebRequest -UseBasicParsing http://localhost:9090/-/healthy).Content`。

### 坑 4：前端开发习惯占用了 `3000` 端口导致 Grafana 起不来
- **❌ 错误做法**：电脑后台开着 Next.js / React / NestJS 占着 `3000` 端口，启动 `observability` 报错 `Bind for 0.0.0.0:3000 failed: port is already allocated`，然后去硬改 `docker-compose.yml` 把容器内部 `:3000` 也改坏了。
- **✅ 正确做法**：**永远只改宿主机映射端口（冒号左边）**，不要动容器内部端口（冒号右边）。只需复制 `.env.example` 为 `.env`，修改 `GRAFANA_PORT=3001` 即可无侵入避让。

### 坑 5：国内网络直接拉取 Docker Hub 镜像超时或并发中断
- **❌ 错误做法**：遇到 `context deadline exceeded` 或 `failed size validation` 后反复重敲 `--profile all up -d` 同时并发拉 7 个大镜像。
- **✅ 正确做法**：打开 **Docker Desktop → Settings → Docker Engine**，按网络环境配置可用的镜像加速源（`registry-mirrors`）或代理（**Settings → Resources → Proxies**），点击 **Apply & restart**；首次拉取建议按 `core` → `mq` → `observability` 分批执行 `up -d` 避免单次并发过高被镜像源限流，镜像落盘缓存后即可随时秒级 `all` 一键启停。

---

## 6. 架构权衡与 AI 代码审计提示

### 6.1 基础设施架构 Trade-off（没有银弹）

| 选型决策 | 本仓库方案 | 备选方案 | 架构权衡与为什么这么选？ |
| :--- | :--- | :--- | :--- |
| **向量数据库** | PostgreSQL 16 + `pgvector` 扩展 | 独立部署 Milvus / Qdrant 集群 | 遵循 **"Just Use Postgres"** 原则：减少运维组件、让业务元数据与向量共处同一 ACID 事务（避免双写不同步），在百万级以下文档规模游刃有余 |
| **本机消息队列** | Redpanda 单节点（Kafka 兼容） | 原版 Apache Kafka（JVM + KRaft/ZK） | 100% 保持 Kafka 协议与 Go 客户端（`franz-go`）知识迁移，同时免去 JVM 吃内存和集群配置噩梦，自带 Console UI 对零基础极度友好 |
| **Redis 淘汰策略** | `--maxmemory-policy volatile-lru` | `allkeys-lru` | 本课程的 Redis 同时承担**缓存**（有 TTL）和**秒杀库存/锁/任务队列**（无 TTL）。若选 `allkeys-lru`，内存一满可能把队列任务或锁给删掉导致线上事故；`volatile-lru` 只淘汰带过期时间的缓存键，守住核心状态底线 |
| **镜像版本管理** | 锁定具体版本号（如 `v24.2.20`、`11.3.0`） | 全部写 `:latest` | `:latest` 随时可能跨大版本升级导致配置字段废弃（例如 OTel 曾废弃 `logging` exporter 改为 `debug`），锁版本是工程可复现的第一底线 |

### 6.2 AI 生成 Docker Compose 审查哨兵

> 在真实工作中，你很可能会让 AI 帮你生成 `docker-compose.yml` 或监控配置文件。**AI 生成基础设施代码时，以下 4 个隐蔽坑出现频率极高，Review 时必须逐行盯紧**：
> 1. **给极简 `scratch`/distroless 镜像硬塞 `curl`/`wget` 健康检查**：像 `otel/opentelemetry-collector-contrib`、`jaegertracing/all-in-one`、`redpandadata/console` 这类极简安全镜像为了缩小体积、减少攻击面，内部**不包含任何 Linux 命令行工具（无 `sh`/`curl`/`wget`）**，只打包了单个可执行二进制文件。AI 经常习惯性给每个服务套模板写 `test: ["CMD", "curl", "-f", ...]`，导致容器启动后永远卡死在 `unhealthy` 状态，甚至把 `depends_on: condition: service_healthy` 的上游全部卡死！
> 2. **OTel Collector 照搬过时的 `logging` exporter**：新版 OTel Collector（`>=0.100`）已移除 `logging` 导出器，必须改用 `debug` 导出器，否则容器启动直接退出报错。
> 3. **PostgreSQL 扩展只开不预加载 / 只在默认库装**：AI 经常写出 `CREATE EXTENSION pg_stat_statements;`，却忘了在 `command` 里加 `-c shared_preload_libraries=pg_stat_statements`，或者忘了对新 `CREATE DATABASE` 出来的业务库执行 `\connect` 后再安装扩展。
> 4. **忽略 `mem_limit` 与默认弱口令泄露**：AI 生成的本地 Compose 通常不设内存限制（压测时容易把 WSL2 内存吃干拖死宿主机），且经常把明文密码硬编码而不是走 `${VAR:-default}` + `.env`（且忘了将 `.env` 加入 `.gitignore`）。

---

## 7. 动手实验与思考自测（Check Your Understanding）

### 动手小任务（5 分钟验证）
1. 仅启动 `core` Profile：`docker compose --profile core up -d`。
2. 运行 `.\scripts\verify-infra.ps1 -Profile core`，确认 8 项检查全部 `[PASS]`。
3. 执行 `docker compose --profile all stop`，再用 `docker compose --profile core up -d` 重新拉起，观察启动耗时是不是从几十秒缩减到了 1~2 秒。
4. 切回 `docker compose --profile all up -d`，运行 `.\scripts\verify-infra.ps1 -Profile all`，并打开浏览器逐一确认 `8085`、`9090`、`3000`、`16686` 四个控制台页面均正常显示。

### 架构思考题

1. **网络排障题**：假设你在 Stage 3 启动了 `all` Profile，并在 Windows 本机运行了 `FlashFlow V2`（监听 `8082`）。此时你发现 **Go 程序连不上 Redpanda**，且 **Prometheus Targets 页面里 `flashflow-v2-order-api` 显示 `DOWN`**。请分别指出排查这两类连接故障时，你最先要核对哪个地址/端口？
2. **数据卷与初始化题**：你在项目二开发过程中，手动往 `01-init-databases.sql` 里新增了一行 `CREATE DATABASE demo_test;`，然后运行了 `docker compose --profile core down` 再 `docker compose --profile core up -d`。请问 `demo_test` 库会被创建出来吗？为什么？
3. **运维安全与权衡题**：为什么我们在 `redis` 容器里配置了 `mem_limit: 512m`，而 Redis 自身的 `--maxmemory` 却只配了 `384mb` 而不是 `512mb`？

<details>
<summary>点击展开：架构师参考分析思路（建议先独立思考 3 分钟再看）</summary>

1. **网络排障参考思路**：
   - **Go 连不上 Redpanda**：核对 Go 客户端填写的 Broker 地址是否是 **`localhost:19092`**（而非容器内部端口 `9092` 或容器名 `redpanda:9092`），同时检查 `docker compose --profile all ps` 确认 `gx-redpanda` 已进入 `healthy` 状态。
   - **Prometheus 抓 `flashflow-v2-order-api` 显示 `DOWN`**：首先确认本机 `http://localhost:8082/metrics` 在浏览器能直接访问；如果本机能访问但 Prometheus 容器抓不到，检查 `prometheus.yml` 是否用了 `host.docker.internal:8082`（而非 `localhost:8082`），以及 Windows 防火墙是否拦截了来自 WSL2 虚拟网卡的 `8082` 端口访问。
2. **数据卷与初始化参考思路**：
   - **不会被创建**。因为 `docker compose down`（不带 `-v`）会**保留 `postgres_data` 命名数据卷**。重新 `up -d` 时，PostgreSQL 启动脚本检测到 `/var/lib/postgresql/data` 已有数据文件，就会直接跳过 `/docker-entrypoint-initdb.d/` 下的所有初始化脚本。要重新触发初始化，必须执行 `docker compose --profile all down -v` 删除旧卷（或者在生产/不想丢数据的情况下，直接用 `psql` / 迁移工具增量建库，而不依赖首次初始化脚本）。
3. **Redis 内存余量参考思路**：
   - Redis 的 `--maxmemory 384mb` 只统计**纯数据键值内存**，不包括客户端 TCP 连接缓冲区、Lua 脚本运行内存、以及开启 `--appendonly yes` 后后台做 **AOF Rewrite（追加日志定期瘦身重写）** 时的额外内存开销。如果把 `--maxmemory` 设满到 `512mb`，一旦触发 AOF 重写或突发并发连接，整个容器实际内存会瞬间冲破 `mem_limit: 512m`，被 Linux 内核直接 **OOM Kill（Out Of Memory Kill，内存超限强制终止进程）**！预留 25% 左右余量（384mb / 512m）是生产容器化部署的基本安全缓冲。

</details>
