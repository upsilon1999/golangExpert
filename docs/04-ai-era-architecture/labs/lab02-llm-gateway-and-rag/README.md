# Mini-Lab 2 — LLM Gateway 流式背压/断连止损/TPM 限流与 `pgvector` RRF 混合检索实战

> **所属章节**：
> - [03 — LLM Gateway 流式背压代理、多路由降级与 Token 限流计费](../../03-llm-gateway-and-streaming-architecture.md)
> - [04a — 企业级 RAG 流水线、Embedding 原理与 `pgvector` RRF 混合检索](../../04a-rag-and-pgvector-hybrid-search.md)  
> **预计实操时间**：45 ~ 60 分钟  
> **运行环境**：Go 1.23+、Windows PowerShell；**所有核心实验均可零外部依赖离线运行**，启动 `infra/`（`--profile core`）后可额外体验真实 Redis Lua 限流与 PostgreSQL `pgvector` HNSW + GIN RRF 查询！

---

## 1. 目录结构一览

```text
lab02-llm-gateway-and-rag/
├── internal/
│   ├── gateway/
│   │   ├── types.go          # OpenAI 兼容协议模型、整数 MicroUSD 计费与 Token 粗估
│   │   ├── mockllm.go        # 内置零成本 Mock LLM 上游（SSE 吐字 / 429 / 500 / 断连计数）
│   │   ├── router.go         # 优先级分层 + 加权负载均衡 + 故障冷却 + 首字节前 Fallback 策略
│   │   ├── ratelimit.go      # 两阶段 RPM+TPM 限流（内存版 + 生产级 Redis Lua 原子脚本版）
│   │   ├── billing.go        # 非阻塞有界缓冲 Channel 异步计费账本 + RequestID 幂等去重
│   │   ├── proxy.go          # SSE 零缓冲透传（ResponseController.Flush + bufio.Reader + Context 止损）
│   │   └── gateway_test.go   # 离线单元测试（-race 验证）+ Redis Lua 集成测试
│   └── rag/
│       ├── chunker.go        # 反面教材（字节切片乱码）vs 生产级 []rune Markdown 上下文切片器
│       ├── embedding.go      # 8 维可解释语义坐标 Embedder、余弦相似度/距离、L2 距离计算
│       ├── hybrid.go         # 中英文混合 2-gram 分词 + 内存双路召回与 RRF 倒数排名融合
│       ├── pgvector_store.go # 真实 PostgreSQL 16 + pgvector HNSW + GIN tsvector 单 SQL CTE 混合召回
│       └── rag_test.go       # 离线单元测试 + Docker pgvector 集成测试
└── cmd/
    ├── gateway-demo/main.go    # 一键体验 SSE 转发、断连止损、429 无缝降级、RPM 拦截与异步账本
    └── rag-hybrid-demo/main.go # 一键体验字节切片乱码、纯向量/纯全文盲区与 RRF 混合检索登顶（支持 -pg）
```

---

## 2. 第一步：零外部依赖，直接跑通全部离线测试与 `-race` 竞态检查（Windows PowerShell）

无需任何付费 API Key，也无需先启动 Docker：

```powershell
Set-Location E:\workspace\golangExpert\docs\04-ai-era-architecture\labs\lab02-llm-gateway-and-rag

# 1. 静态检查
go vet ./...

# 2. 运行全部单元测试并开启 Go 数据竞态检测（-race）
go test -v -race -run TestUnit ./...
```

---

## 3. 第二步：运行两大实景交互 Demo（亲眼看到核心现象）

### 3.1 实验 2A：LLM Gateway 流式代理、断连止损与 429 自动降级

```powershell
go run ./cmd/gateway-demo
```

**观察重点**：
1. **[场景 1]** 实时看到 SSE 逐字流式吐出，结束时从上游尾包拿到精确 `usage`，并写入整数 `MicroUSD` 异步账本；
2. **[场景 2]** 客户端读完 3 帧后主动调用 `cancel()` 断连，上游全量本应吐 21 帧，实际仅吐约 3~4 帧即立刻中止（`CanceledStreams=1`），且已吐出的部分 Token 仍被本地估算并准确记账（防止用户白嫖）；
3. **[场景 3]** 注入主通道 `429` 限流故障后，网关在首字节发出前自动无缝切换至 `deepseek-backup`，客户端完全无感收到 `HTTP 200`；
4. **[场景 4]** 第 4 次请求命中租户 `RPM=3` 配额上限，网关直接返回 `HTTP 429` 与 `Retry-After`，零上游调用浪费。

### 3.2 实验 2B：UTF-8 切片乱码现形 + 纯向量 vs 纯全文 vs RRF 混合召回

```powershell
go run ./cmd/rag-hybrid-demo
```

**观察重点**：
1. **[实验 1]** `NaiveByteChunk(10 bytes)` 把中文腰斩，产生 `HasInvalidUTF8 == true` 乱码；`SplitMarkdown` 全程基于 `[]rune` 切片并自动注入文档标题与章节上下文；
2. **[实验 2]**
   - 查生僻错误码 `ERR_PGV_4092`：纯向量迷茫，RRF 稳稳将 `chunk-err-4092` 排第 1；
   - 查口语同义表达 `前端页面断开后怎么避免白烧钱`：纯关键词弱/漏召回，RRF 稳稳将 `chunk-sse-cancel` 排第 1；
   - 查语义 + 专有名词混合问题：`chunk-rag-rrf` 双路同时上榜，RRF 分数大幅领跑！

---

## 4. 第三步（可选进阶）：连接本机 Docker PostgreSQL (`pgvector`) 与 Redis 7 跑真实中间件集成实验

启动 `infra/` 核心底座：

```powershell
Set-Location E:\workspace\golangExpert\infra
docker compose --profile core up -d
docker compose --profile core ps
```

确认 `gx-postgres` 与 `gx-redis` 均为 `(healthy)` 后，回到实验目录执行真实 `pgvector` HNSW + Redis Lua 验证：

```powershell
Set-Location E:\workspace\golangExpert\docs\04-ai-era-architecture\labs\lab02-llm-gateway-and-rag

# 1. 强制运行全部单元测试 + Redis Lua + PostgreSQL pgvector HNSW/GIN 集成测试
$env:REQUIRE_DOCKER="1"
go test -v -race -count=1 ./...
Remove-Item Env:REQUIRE_DOCKER

# 2. 带 -pg 参数运行 RAG Demo，亲眼验证真实 pgvector 单 SQL CTE 混合检索！
go run ./cmd/rag-hybrid-demo -pg
```
