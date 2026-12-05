# golangExpert：从零基础 Go 到 AI 时代全栈资深架构师

> 专为拥有 **3 年前端（JavaScript / TypeScript / Python）背景**、渴望补齐后端与分布式内功、在 AI 时代建立不可替代架构壁垒的工程师打造的系统化自学课程与实战工程集。

---

## 为什么做这套体系？

市面上绝大多数 Go 教程存在两个极端：
- **太浅**：从 `for` 循环讲到写一个增删改查 Demo，学完依然不懂并发、不懂事务、不懂高可用，代码一上线就泄漏、死锁、超卖。
- **太跳**：一上来就堆砌 K8s 和十几个微服务，没有前置铺垫，前端转全栈的同学根本看不懂“为什么要这么拆”。

`golangExpert` 采用 **TS/Python 心智迁移 + 底层原理图解 + 演进式真实项目 + 故障排查实验室 + AI 代码审计** 五位一体路线，让你在 **本机 Docker（32GB 内存友好）** 环境中，从零跑通工业级后端与 AI 基础设施架构。

---

## 学习全景地图

```mermaid
flowchart TD
    M0["M0: 治理与设计基座<br/>AGENTS / 详细设计 / Specs"] --> M1["M1: Stage 0 & 1 + 项目一 GoPulse<br/>TS/Python→Go 迁移、并发内核、内存与 pprof"]
    M1 --> M2["M2: Stage 2 & 3 + 项目二 FlashFlow<br/>net/http → Gin、pgx+sqlc、Redis、Redpanda MQ、gRPC、可观测性"]
    M2 --> M3["M3: Stage 4 + 项目三 AetherGate<br/>GORM vs sqlc、LLM Gateway、SSE 流控、pgvector RAG、Agent 状态机"]
```

### 三大递进式完整项目

| 项目 | 对应阶段 | 核心技术栈 | 核心架构训练目标 |
| :--- | :--- | :--- | :--- |
| **`01-gopulse`**<br/>高并发压测与巡检引擎 | Stage 1 | 纯 Go 标准库（零数据库） | Worker Pool、Channel 流水线、Context 取消、`sync.Pool`、`-race` 竞态排查、`pprof` 调优 |
| **`02-flashflow`**<br/>演进式秒杀与订单系统 | Stage 2–3 | Gin + `pgx/v5 + sqlc` + PostgreSQL + Redis + **Redpanda (Kafka)** + gRPC + OTel/Prometheus/Grafana/Jaeger | **先写 V1 单体再压垮它**，再演进到 V2：Redis+Lua 防超卖、MQ 削峰、Outbox 最终一致性、限流熔断与全链路观测 |
| **`03-aethergate`**<br/>AI 网关 + RAG + Agent 后端 | Stage 4 | Gin + **GORM** + `pgvector` + Redis + 轻量异步队列 + OpenAI 协议兼容 + 内置 Mock LLM | 多模型路由与 Fallback、SSE 流式透传与断连取消、TPM/RPM 限流计费、向量+全文混合检索、长任务状态机 |

---

## 本仓库导航

- **协作规则与质量红线**：[AGENTS.md](./AGENTS.md)
- **分阶段交付进度看板**：[PROGRESS.md](./PROGRESS.md)
- **详细设计文档（先读这里建立全局观）**：
  - [总体架构与技术选型设计](./docs/design/00-master-architecture.md)
  - [全量课程大纲（Stage 0–4）](./docs/design/01-curriculum-syllabus.md)
  - [三大核心项目架构设计](./docs/design/02-projects-architecture.md)
  - [本机 Docker 基础设施与端口规划](./docs/design/03-infra-and-docker-design.md)
- **规范与交付 Specs**：
  - [自学文档编写规范与验收标准](./specs/00-self-study-doc-spec.md)
  - [M1 交付规格（Stage 0–1 + GoPulse）](./specs/01-stage-0-1-spec.md)
  - [M2 交付规格（Stage 2–3 + FlashFlow）](./specs/02-stage-2-3-spec.md)
  - [M3 交付规格（Stage 4 + AetherGate）](./specs/03-stage-4-spec.md)

---

## 推荐本机环境

- **Go**：`1.23+`（建议最新稳定版）
- **Docker**：Docker Desktop（本机 32GB 内存，建议给 WSL2 / Docker 分配 8GB–12GB 内存上限，即可轻松运行全部中间件与可观测性栈）
- **IDE**：VS Code（配 Go 官方插件）或 GoLand
- **终端**：Windows PowerShell 5.1+ / Windows Terminal / Git Bash

---

## 自学建议（如何最大化吸收？）

1. **不要只看不敲**：每个模块都配有 Mini-Lab 或故障排查实验，务必亲手运行 `go test -race`、亲手用 `pprof` 抓一次泄漏。
2. **先想权衡，再看答案**：遇到架构思考题和 ADR（架构决策记录）时，先用 5 分钟写下自己的选择与理由，再对照参考分析。
3. **善用 AI，但守住架构底线**：可以让 AI 辅助生成样板代码，但并发边界、事务范围、错误处理、资源关闭必须自己过审——这也是我们在 `99-labs-and-reviews/` 中专门设置「AI 代码审计」的原因。
