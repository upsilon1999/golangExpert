# 04 — Milestone 4 交付规格（V1.0 正式发版收口、全仓自动化回归与端到端彩排）

> **阶段目标**：在主线教材（Stage 0–4）、三大工程项目（`GoPulse` / `FlashFlow` / `AetherGate`）与综合排障/审计/自测题库（`99-labs-and-reviews`）全部完成后，打通“**开箱即学首页体验 + 仓库整洁度 + 全仓 21 模块自动化 CI 回归门禁 + 项目三 Grafana 可视化 + V1.0 全栈真机端到端彩排**”的最后一公里，达到可长期维护、可对外正式发布的 **V1.0 工程交付品质**。

---

## 任务拆解清单（共 4 个小任务，逐个按 `AGENTS.md` 三阶段闭环交付）

### `M4-T1`：根入口体验重构、全局 `.gitignore` 与设计文档终态同步（P1）
- **产出文件**：
  - 升级根目录 `README.md`：
    - 新增**“零基础从第 1 课开跑”全课程直达学习导航地图**，覆盖 `Stage 0` ~ `Stage 4` 全量教材入口、`infra/` Docker 底座、三大核心项目（`01-gopulse`、`02-flashflow` V1/V2、`03-aethergate`）以及 `docs/99-labs-and-reviews/` 速查/排障/审计/毕业自测快捷直达表。
    - 补充 **Windows PowerShell 30 秒快速上手检查**（验证 Go 1.23+、Docker Desktop 与一键运行首个实验）及 `specs/04-v1-release-polish-spec.md` 索引。
  - 新增根目录 `.gitignore`：
    - 统一忽略 Windows/Go 本地构建与剖析产物（`*.exe`、`*.out`、`*.prof`、`*.trace`、`*.test`、`coverage.*`、`bin/`、`.env`、IDE/系统临时文件），防止在 `docs/*/labs/*` 下执行 `go build` / `pprof` 污染 `git status`。
    - 清理工作区当前残留的未跟踪编译产物 `docs/02-backend-engineering/labs/lab01-stdlib-http-server/lab01-stdlib-http-server.exe`。
  - 同步设计文档过时状态措辞：
    - 更新 `docs/design/00-master-architecture.md` 中的 `- **M0（当前）**` 为已完成交付视角；
    - 更新 `docs/design/03-infra-and-docker-design.md` 中的 `（将在 M2-T1 落地）` 为已落地状态。
- **验收门禁**：
  - 零基础学员仅看根 `README.md` 即可零障碍按顺序点击进入所有阶段与实验；
  - 全仓 Markdown 相对链接扫描结果 **`0` 条断链**；
  - `git status` 干净无 `.exe` 等编译产物干扰。

---

### `M4-T2`：全仓 21 模块一键回归脚本 + GitHub Actions CI 质量门禁（P2）
- **产出文件**：
  - `scripts/verify-all.ps1`（Windows PowerShell 5.1+ 兼容的全仓一键回归验收脚本）：
    - 自动递归发现全部 21 个含 `go.mod` 的模块（17 个阶段 Labs/专项套件 + 4 个核心项目模块），依次执行 `go vet ./...` 与 `go test -race -count=1 ./...`；
    - 内置全仓 Markdown 正文相对链接断链检测（自动跳过围栏代码块与模板占位符）；
    - 支持可选参数 `-Filter <substring>`（按路径过滤单模块快速回归）与 `-SkipRace`（无 CGO 环境下仅跑普通单测）；
    - 输出结构化汇总表（总模块数、通过数、失败模块清单、耗时），任一项失败返回非零退出码。
  - `.github/workflows/ci.yml`（GitHub Actions 持续集成门禁）：
    - 在 `push` 与 `pull_request` 事件触发，基于 `ubuntu-latest` + Go 1.23+ 自动遍历全仓全部 `go.mod` 执行 `go vet ./...` 与 `go test -race -count=1 ./...`，并执行 Markdown 断链扫描。
  - 同步在 `README.md` 与 `AGENTS.md` 中补充 `.\scripts\verify-all.ps1` 使用说明。
- **验收门禁**：
  - 在本机 PowerShell 实际运行 `.\scripts\verify-all.ps1`，确保全仓 **21/21 个 Go 模块 `go vet` 与 `go test -race` 100% PASS**、Markdown 断链数 = `0`（若扫描过程中发现任意历史模块存在 `go vet` / `-race` / 端口绑定兼容性缺陷，须当场修复并通过复验）；
  - `.github/workflows/ci.yml` 语法合法、步骤清晰无冗余。

---

### `M4-T3`：项目三 `AetherGate` Grafana 专属仪表盘预置与指标闭环核验（P3-A）
- **产出文件**：
  - 新增 `infra/grafana/provisioning/dashboards/json/aethergate-ai-gateway.json`：
    - 基于 `projects/03-aethergate/internal/telemetry/metrics.go` 已暴露的真实指标与 `infra/prometheus/prometheus.yml`（`job="aethergate-server"`，抓取 `host.docker.internal:8083/metrics`），构建开箱即看的 **4 大观测分组面板**：
      1. **LLM Gateway 吞吐与延迟**：HTTP QPS/错误率（`aethergate_http_requests_total`）、P50/P95/P99 首字延迟 TTFT（`aethergate_llm_ttft_seconds`）、实时在途 SSE 流并发数（`aethergate_active_sse_streams`）；
      2. **流控、Fallback 与成本止损**：RPM/TPM 限流拒绝趋势（`aethergate_ratelimit_rejections_total`）、上游故障切换次数（`aethergate_llm_fallbacks_total`）、客户端断连止损次数（`aethergate_llm_client_cancels_total`）、Token 消耗速率与 `MicroUSD` 折算美元累计成本（`aethergate_llm_tokens_total` / `aethergate_llm_cost_micro_usd_total`）；
      3. **异步计费账本健康度**：账本队列深度（`aethergate_billing_queue_depth`）、入库成功数与 **P0 丢账告警指标**（`aethergate_billing_dropped_records_total`）；
      4. **企业级 RAG 与 Agent 运行态**：文档入库成败统计（`aethergate_rag_ingest_total` / `aethergate_rag_chunks_created_total`）、RRF 混合检索 P95 耗时（`aethergate_rag_hybrid_search_duration_seconds`）、Agent 终态分布与工具耗时（`aethergate_agent_runs_total` / `aethergate_agent_steps_total` / `aethergate_agent_tool_duration_seconds` / `aethergate_worker_tasks_total`）。
  - 核查并确认 `projects/03-aethergate/internal/telemetry/metrics.go` 的指标基数安全说明（提示生产大规模多租户下对 `tenant_id` Label 做基数控制或按 tier 聚合的架构权衡注记）。
  - 更新 `infra/README.md` 与 `projects/03-aethergate/README.md`，补充打开 Grafana `http://localhost:3000` 查看 `AetherGate AI Gateway` 面板的操作指引。
- **验收门禁**：
  - `aethergate-ai-gateway.json` 为合法 JSON 且所有 PromQL 查询中的指标名与 `projects/03-aethergate/internal/telemetry/metrics.go` 100% 精确匹配（无拼写偏差）；
  - 与现有 `golang-expert-overview.json`、`flashflow-v2-distributed.json` 的 Datasource UID、Provisioning 结构完全一致；
  - `projects/03-aethergate` 通过 `go vet ./...` 与 `go test -race ./...`。

---

### `M4-T4`：V1.0 全栈真机 Docker 端到端彩排手册与正式发版终审（P3-B）
- **产出文件**：
  - 新增 `docs/99-labs-and-reviews/04-v1-release-e2e-playbook.md`（一页式《V1.0 全栈真机端到端彩排手册》）：
    - **阶段 1（底座健康检查）**：在 Windows PowerShell 启动 `docker compose --profile all up -d` 并运行 `infra/scripts/verify-infra.ps1`，确认 PostgreSQL (`:5432`)、Redis (`:6379`)、Redpanda (`:19092` / Console `:8085`)、OTel/Prometheus (`:9090`)/Grafana (`:3000`)/Jaeger (`:16686`) 全部 Healthy；
    - **阶段 2（百万级大表与 `GoPulse` 实测）**：运行 `lab03_million_rows.sql` 亲眼验证 `Parallel Seq Scan` → `Index Only Scan (Heap Fetches: 0)` 的千倍加速；
    - **阶段 3（`FlashFlow` V1→V2 演进实测）**：按序启停 `:8081` (V1) 与 `:8082`/`:9091` (V2)，用 `GoPulse` 同硬件压测对比超卖/吞吐/延迟，并在 Redpanda Console、Jaeger 与 Grafana 验证全链路追踪；
    - **阶段 4（`AetherGate` 全链路与真实模型切换彩排）**：启动 `mockllm (:8084)` + `server (:8083)` + `worker`，依次跑通 SSE 流式对话/断连止损/Fallback/429 限流/计费对账、RAG 异步切片与 RRF 混合召回、Agent 多步工具状态机与 SSE 进度流，打开 Grafana 验收新预置的 `AetherGate` 仪表盘，并附一键切换本地 **Ollama** 或真实 OpenAI Compatible API 的 PowerShell 环境变量模板；
    - **阶段 5（清理与归档）**：提供安全的停止与重置数据卷命令。
  - 更新 `docs/99-labs-and-reviews/` 导航（`00`、`03` 互链）与 `PROGRESS.md`（标记 Milestone 4 全部完成，全仓进入 **V1.0 Released** 终态）。
- **验收门禁**：
  - 全手册所有命令 100% 兼容 Windows PowerShell 5.1+（使用 `curl.exe`、`$env:KEY="val"`、无 `&&`）；
  - 所有端口、文件路径、API 路径、环境变量名与 `docs/design/03-infra-and-docker-design.md` 及三大项目代码 100% 一致；
  - 再次执行 `.\scripts\verify-all.ps1`，全仓 21 个 Go 模块 + 全部 Markdown 链接 100% 通过。
