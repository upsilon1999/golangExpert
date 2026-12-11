# 03 — 本机 Docker 基础设施与端口规划设计（32GB 内存环境）

> 本文档是 `infra/` 目录的架构设计规范。所有服务端口、Docker Compose Profile、内存上限、健康检查及数据卷命名均以本文档为**唯一真相源**，防止各阶段与三大项目间出现端口冲突或资源浪费。

---

## 1. 设计目标与硬件约束

- **宿主环境**：Windows + Docker Desktop，本机内存 **32GB**。
- **建议 Docker 内存分配**：WSL2 / Docker Desktop 内存上限配置 `8GB` ~ `12GB` 即可丝滑运行全部中间件与可观测性组件。
- **按需启动（Docker Compose Profiles）**：虽然 32GB 内存很充裕，但为了保持教学节奏清晰（学 Stage 2 时不需要启动 Redpanda 和 Jaeger 干扰视线），统一通过 `--profile` 分层启停：
  - `core`：PostgreSQL 16（含 `pgvector`）+ Redis 7（Stage 2、项目二 V1、项目三核心）
  - `mq`：Redpanda + Redpanda Console（Stage 3、项目二 V2）
  - `observability`：OpenTelemetry Collector + Prometheus + Grafana + Jaeger（Stage 3–4、全链路可观测）
  - `all`：一键启动全部组件

---

## 2. 全局统一端口分配表（严禁冲突）

### 2.1 Docker 中间件与可观测性端口
| 服务名 | 镜像 | Profile | 宿主机端口 | 容器内端口 | 用途说明 |
| :--- | :--- | :--- | :--- | :--- | :--- |
| `postgres` | `pgvector/pgvector:pg16` | `core`, `all` | `5432` | `5432` | 统一数据库引擎，预创建 `flashflow` 与 `aethergate` 库，并默认开启 `pg_stat_statements` 慢查询统计扩展 |
| `redis` | `redis:7-alpine` | `core`, `all` | `6379` | `6379` | 缓存、Lua 秒杀库存、分布式锁、限流、项目三轻量任务队列 |
| `redpanda` | `redpandadata/redpanda:v24.2.x` | `mq`, `all` | `19092` | `19092` | Kafka 协议外部接入端口（Go 程序本机连 `localhost:19092`） |
| `redpanda-admin` | （同上容器） | `mq`, `all` | `19644` | `9644` | Redpanda Admin API |
| `redpanda-console` | `redpandadata/console:v2.7.x` | `mq`, `all` | `8085` | `8080` | **零基础 MQ 可视化面板**：浏览 Topic/Partition/消息/Lag |
| `otel-collector` | `otel/opentelemetry-collector-contrib` | `observability`, `all` | `4317` (gRPC)<br/>`4318` (HTTP) | `4317`<br/>`4318` | 统一接收 Go 应用上报的 Trace 与 Metrics |
| `prometheus` | `prom/prometheus` | `observability`, `all` | `9090` | `9090` | 指标抓取与 PromQL 查询界面 |
| `grafana` | `grafana/grafana` | `observability`, `all` | `3000` | `3000` | 预置仪表盘（默认 `admin/admin`，本地学习免复杂配置） |
| `jaeger` | `jaegertracing/all-in-one` | `observability`, `all` | `16686` | `16686` | 分布式链路追踪 UI（查看全链路 Span 火焰图） |

### 2.2 本机 Go 应用服务端口规划
| 所属阶段 / 项目 | 服务名称 | 本机监听端口 | 备注 |
| :--- | :--- | :--- | :--- |
| Stage 1 / 项目一 | `gopulse` pprof 调试端口（可选开启） | `6060` | 仅开启 `--pprof` 参数时监听 |
| Stage 2 练习 | `net/http` / Gin 教学示例 | `8080` | 阶段练习专用 |
| 项目二 V1 | `flashflow-v1` 单体 HTTP API | `8081` | 含 `/metrics` 暴露给 Prometheus |
| 项目二 V2 | `flashflow-order-api` HTTP API | `8082` | 避免与 V1 冲突，方便同机对比 |
| 项目二 V2 | `flashflow-inventory-rpc` gRPC | `9091` | 独立库存微服务 gRPC 端口 |
| 项目三 | `aethergate-server` HTTP API | `8083` | 兼容 OpenAI API + RAG + Agent API + `/metrics` |
| 项目三 | `aethergate-mockllm` Mock LLM Server | `8084` | 模拟 OpenAI Chat SSE / Embeddings / 故障注入 |
| 项目三 | `aethergate-worker` Async Worker 探针 | `8086` | 异步 RAG 入库 / Agent 状态机 Worker 的 `/healthz` 与 `/metrics` |

> **设计亮点**：所有组件和应用端口完全错开，学员甚至可以在同一台 32GB 机器上同时运行 `FlashFlow V1`、`FlashFlow V2` 和 `AetherGate` 做横向对比，零端口冲突。

---

## 3. 本机内存预算估算（32GB 宿主机绰绰有余）

| 组件 | `mem_limit` 上限 | 空闲常态占用 | 压测峰值预估 |
| :--- | :--- | :--- | :--- |
| PostgreSQL 16 (`pgvector`) | `1.5 GB` | ~120 MB | ~600 MB |
| Redis 7 | `512 MB` | ~20 MB | ~150 MB |
| Redpanda（单节点 `--smp 1 --memory 512M`） | `1 GB` | ~350 MB | ~600 MB |
| Redpanda Console | `256 MB` | ~40 MB | ~80 MB |
| OTel Collector + Prometheus + Grafana + Jaeger | `2 GB` 合计 | ~350 MB | ~900 MB |
| **基础设施总计** | **~5.3 GB 上限** | **~0.9 GB 常态** | **~2.3 GB 峰值** |

即使全套 `all` Profile 全开并叠加 Go 应用和压测工具，总内存占用也不超过 4~5GB，在 32GB 本机上完全无压力。

---

## 4. `infra/` 目录结构与初始化约定（已在 M2-T1 落地）

```text
infra/
├── docker-compose.yml              # 统一分层编排文件（支持 core/mq/observability/all）
├── .env.example                    # 本地密码、端口等默认配置（安全边界说明）
├── .gitignore                      # 防止本地 .env 密钥配置提交入库
├── README.md                       # Windows PowerShell 启停、健康检查、重置数据操作指南
├── scripts/
│   └── verify-infra.ps1            # Windows PowerShell 一键基础设施健康与扩展验收脚本
├── postgres/
│   └── init/
│       └── 01-init-databases.sql   # 容器首次启动自动建库（flashflow、aethergate）并启用 vector 与 pg_stat_statements 扩展
├── prometheus/
│   └── prometheus.yml              # 抓取 host.docker.internal:8080/8081/8082/8083/8086 指标配置
├── otel/
│   └── otel-collector-config.yaml  # OTLP 接收 → 转发至 Jaeger 与 Prometheus
└── grafana/
    └── provisioning/               # 自动挂载 Datasource 与预置 Dashboard JSON，开箱即看
```

### 关键体验保障（面向 Windows + Docker Desktop）
1. **宿主机通信**：Prometheus 抓取本机运行的 Go 进程指标时统一使用 `host.docker.internal:<port>`，在 Windows Docker Desktop 下开箱即用。
2. **健康检查（`healthcheck`）与慢查询预装**：PostgreSQL（`pg_isready`，启动参数配置 `-c shared_preload_libraries=pg_stat_statements` 支撑慢接口系统排查）、Redis（`redis-cli ping`）、Redpanda（`rpk cluster health`）全部配置健康检查，确保一键启动后依赖顺序可靠。
3. **一键重置干净环境**：在 `infra/README.md` 提供精确的 PowerShell 命令，允许学员随时通过 `docker compose --profile all down -v` 清空脏数据重新做实验。
