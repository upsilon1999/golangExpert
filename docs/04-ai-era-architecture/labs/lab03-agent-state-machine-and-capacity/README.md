# Mini-Lab 3 — Agent 持久化异步状态机与架构师容量估算 / AST 红线治理实战

> **所属章节**：
> - [04b — Agent 异步工作流编排、持久化状态机与预算熔断](../../04b-agent-workflows-and-state-machine.md)
> - [05 — AI 时代架构师方法论：容量估算、ADR、拆分红线与 AI 代码治理](../../05-architect-mindset-and-ai-code-governance.md)  
> **预计实操时间**：40 ~ 50 分钟  
> **运行环境**：Go 1.23+、Windows PowerShell；**100% 零外部依赖离线可运行**（无需付费 API Key，也无需先起 Docker）。

---

## 1. 目录结构一览

```text
lab03-agent-state-machine-and-capacity/
├── internal/
│   ├── agent/
│   │   ├── types.go        # AgentRun/AgentStep/BudgetPolicy 状态机模型与哨兵错误
│   │   ├── tools.go        # 白名单 ToolRegistry（Schema 校验 + 单工具超时 + UTF-8 安全截断 + 幂等副作用工单台账）
│   │   ├── store.go        # 消费方 Store 小接口 + 内存实现（乐观锁 Version + 租约过期接管 + 取消标记）
│   │   ├── events.go       # 非阻塞 SSE 进度广播 Broker（防慢客户端拖垮后台 Worker）
│   │   ├── llm.go          # 确定性无状态 Mock ReAct LLM（正常多步 / 死循环 / 超步 / Token 暴涨 / 慢工具）
│   │   ├── engine.go       # 持久化状态机执行引擎（检查点重建上下文 + 四维硬熔断 + 故障注入点）
│   │   └── agent_test.go   # 全场景单元测试 + 双阶段崩溃断点续跑与幂等防重验证（-race 通过）
│   ├── capacity/
│   │   ├── calculator.go       # QPS / 带宽 / pgvector HNSW 内存 / 月度 Token 账单 / Little's Law SSE 连接估算器
│   │   └── calculator_test.go  # 与 05 篇手算案例逐项对齐的精度验证测试
│   └── audit/
│       ├── checker.go          # 纯标准库 go/ast 编写的 5 条 AI 代码架构红线静态扫描器
│       └── checker_test.go     # 拦截带病 AI 代码 vs 放行 Spec-Driven 规范代码测试
└── cmd/
    ├── agent-demo/main.go      # 一键演示 Agent 正常协同、两阶段崩溃断点续跑、四维熔断与慢工具降级
    └── architect-tools/main.go # 一键演示 1万→10万→100万 DAU 瓶颈预警 + AST 拦截 AI 高危代码
```

---

## 2. 一键验证静态检查、全量单元测试与 `-race` 竞态检测（Windows PowerShell）

```powershell
Set-Location E:\workspace\golangExpert\docs\04-ai-era-architecture\labs\lab03-agent-state-machine-and-capacity

# 1. 静态检查
go vet ./...

# 2. 运行全部单元测试与 Go 数据竞态检测器（-race）
go test -v -race -count=1 ./...
```

---

## 3. 运行两大实景交互 Demo

### 3.1 实验 3A：亲眼验证 Agent 持久化状态机、双阶段崩溃续跑与四维熔断

```powershell
go run ./cmd/agent-demo
```

**观察重点**：
1. **[场景 1]** 看到完整的 `RUNNING → WAITING_TOOL → RUNNING → COMPLETED` 实时 SSE 事件流、精确累计 Token 与 3 步工具协同结果；
2. **[场景 2]** Worker A 跑完 Step 2 崩溃 → 租约过期后 Worker B 接管，在 Step 3 写完外部工单但检查点未落盘前再次崩溃 → Worker C 接管跑完：亲眼验证 **`search_kb` 和 `calc_token_cost` 仅执行 1 次（零重跑），且 `create_ticket` 虽重调 1 次但外部工单台账严格只有 1 张工单（确定性幂等键防重成功）**；
3. **[场景 3]** 同一套引擎分别拦截了“重复调用死循环”、“超过 `MaxSteps=3`”、“Token 超过 `MaxTotalTokens=5000`”；
4. **[场景 4]** 2 秒慢下游接口在 `150ms` 被单工具超时截断，错误作为 `tool_error` 反馈给 LLM 并收敛出优雅降级结论。

### 3.2 实验 3B：10 倍扩容瓶颈预警 + Go AST 自动化拦截 AI 高危代码

```powershell
go run ./cmd/architect-tools
```

**观察重点**：
1. **[模块 1]** 观察从 1 万 DAU 涨到 10 万、100 万 DAU 时，Go 网关承载 1111 条 SSE 长连接仅消耗 **~35 MB** 内存，真正最先炸掉的竟然是 **PostgreSQL `pgvector` HNSW 索引内存（51.5 GB > 32 GB）** 和 **月度 LLM Token 账单（\$120,000/月）**！
2. **[模块 2]** 亲眼看到 120 行纯标准库 `go/ast` 扫描器瞬间精准报出 AI 生成代码中的 5 条生产级红线违规及行号，理解如何把人类 Review 经验变成 CI 铁律。
