# 04a — 企业级 RAG 流水线、Embedding 向量直觉与 `pgvector` RRF 混合检索

> **所属阶段**：Stage 4B（上）— AI Native 后端知识引擎与混合检索架构  
> **建议学习时长**：4.5 ~ 6 小时  
> **前置阅读**：
> - [03 — LLM Gateway 流式背压代理、多路由降级与 Token 限流计费](./03-llm-gateway-and-streaming-architecture.md)
> - [02 — 轻量级异步作业队列（`asynq` / Redis Streams）与 Kafka/Redpanda 架构选型](./02-task-queue-vs-event-stream.md)
> - [03c — PostgreSQL 百万级大表索引原理与慢查询调优](../02-backend-engineering/03c-postgresql-indexing-and-slow-query-tuning.md)
> - [02b — Map、String 与 UTF-8 底层机制](../01-go-internals/02b-map-string-utf8-internals.md)  
> **下一篇**：[04b — Agent 异步工作流编排、持久化状态机与预算熔断](./04b-agent-workflows-and-state-machine.md)  
> **配套实验**：[Mini-Lab 2 — LLM Gateway 流式背压/断连止损/TPM 限流与 `pgvector` RRF 混合检索实战](./labs/lab02-llm-gateway-and-rag/README.md)

---

## 1. 学习目标（学完本篇你能做到什么？）

- [ ] 能够从零 AI 算法背景出发，用直白的几何坐标与具体数值讲清 **Embedding（词/句向量）** 与 **余弦相似度 / 余弦距离（`<=>`）** 的本质，彻底消除对“高维向量”的数学恐惧。
- [ ] 能够说出 **RAG（检索增强生成）**、**超长上下文（Long Context）** 与 **模型微调（Fine-Tuning）** 的选型边界，并画出完整的企业级 **离线异步入库 + 在线混合召回** 双流水线架构图。
- [ ] 能够设计并写出 **Go UTF-8 `[]rune` 安全、Markdown 章节感知、带 Overlap 重叠窗口与标题增强** 的生产级文档切片器（Chunker），杜绝中文按字节腰斩乱码与段落断主语问题。
- [ ] 能够讲透 PostgreSQL **`pgvector` HNSW 索引** 的分层跳表导航原理，精准规避 **操作符类不匹配（`vector_l2_ops` vs `vector_cosine_ops`）** 与 **多租户过滤召回饥饿（Post-Filtering Starvation）** 两大生产级血坑。
- [ ] 能够独立编写并跑通 **PostgreSQL 单 SQL CTE 混合检索**（`pgvector` 向量召回 + `tsvector` GIN 全文检索 + **RRF 倒数排名融合**），解决纯向量漏查错误码、纯关键词漏查同义语义的双重盲区。

---

## 2. TS / Python 心智对照（从你已知的世界切入）

> **一句话建立直觉**：很多写过 Python RAG Demo 的同学，以为 RAG 就是“10 行 LangChain 代码把一个 PDF 喂进 Chroma 内存向量库，再调一次 `similarity_search()`”。  
> **但真正的企业级 Go RAG 后端，本质上是一套带语义理解能力的“多租户分布式搜索引擎”**：
> - **离线入库**绝不能在 HTTP 上传接口里同步干（解析 + 调 Embedding API 动辄 20 秒，直接把接口超时打爆），必须丢给我们在 [上一篇 02](./02-task-queue-vs-event-stream.md) 学过的 **Redis 异步作业队列**；
> - **在线检索**绝不能只靠“纯向量搜索”——向量擅长理解“客户端断连怎么防白烧钱”这种模糊语义，但遇到精确型号 `Aether-X900`、错误码 `ERR_PGV_4092` 或函数名 `SetWriteDeadline` 时经常一本正经胡说八道！因此生产级 RAG 的黄金标配是 **向量检索 + 关键词全文检索 + RRF 混合融合**！

| 核心维度 | 前端 / 传统后端直觉 | Python RAG 玩具脚本 | 企业级 Go + PostgreSQL (`pgvector`) RAG 架构 |
| :--- | :--- | :--- | :--- |
| **搜索匹配方式** | SQL `LIKE '%关键词%'` 或 ElasticSearch 精确分词匹配（换个同义词就搜不到） | 往往只做纯向量检索（搜精准错误码/专有名词经常排不进前 10） | **双路混合召回 + RRF 融合**：`pgvector` HNSW 语义召回 + PostgreSQL `tsvector` GIN 全文召回，单库 ACID 一致 |
| **数据库选型** | 业务数据放 MySQL/PG | 动不动引入独立 Milvus / Qdrant / Pinecone 向量库，制造双写一致性与权限同步噩梦 | **收敛技术栈（Just Use Postgres）**：千万级切片以内直接复用 PostgreSQL 16 (`pgvector`)，多租户 `WHERE tenant_id = ?` 原生同事务隔离 |
| **文档切片处理** | JS `str.slice(0, 500)` 按 UTF-16 码元切，很少考虑中文多字节截断 | Python `str[0:500]` 按字符切，但单线程慢且容易忽略章节上下文丢失 | **Go 严格按 `[]rune` 切片（严禁按 `len(s)` 字节切！）** + Markdown 标题上下文注入 + Overlap 重叠窗口 |
| **入库执行模式** | 同步接口 `POST /upload` 等处理完再返回 | 脚本一次性跑完本地文件夹 | **上传秒回 `202 Accepted` → Redis 异步队列 Worker 幂等切片/向量化 → 更新文档状态** |

---

## 3. 核心原理深度剖析

### 3.1 为什么需要 RAG？对比 Long Context 与微调（Fine-Tuning）

在给企业落地 AI 知识库时，老板和产品经理最常问你一个架构问题：“**现在大模型都支持 100 万 Token 超长上下文了，而且还能微调（Fine-Tuning），为什么我们还要费劲搭 RAG？**”

直接用下面这张架构决策对比表一针见血回答清楚：

| 维度 | 直接塞进长上下文（Long Context） | 模型微调（Fine-Tuning / LoRA） | **企业级 RAG（检索增强生成）** |
| :--- | :--- | :--- | :--- |
| **知识体量上限** | 最多几十份文档（10万~100万 Token） | 适合内化风格/格式/领域表达，**不擅长死记海量精确事实** | **无上限**（百万级文档切片，每次只精准捞最相关的 5~10 段喂给模型） |
| **每次提问成本与延迟** | 极高！每次都重传 20 万 Token，首字延迟（TTFT）动辄 10~30 秒，账单爆炸 | 推理快，但**训练成本高、周期长** | **极低且稳定**：每次 Prompt 仅增加 ~2,000~4,000 Token 精准上下文 |
| **知识更新时效** | 实时，但无法扩展 | 极差（公司今天改了报销制度，难道今晚重新训练一次模型？） | **秒级生效**（数据库更新/删除文档切片，下一次提问立刻生效） |
| **权限隔离（ACL）** | 难以按用户精细拼接 | **几乎不可能**（模型权重把所有人的数据搅在一起，极易越权泄密！） | **天然强隔离**（检索 SQL 强制带 `WHERE tenant_id = $1 AND acl_group = ...`） |
| **幻觉与可溯源引用** | 上下文过长时易出现 **Lost in the Middle（中间信息遗忘）** | 无法给出原文档出处页码 | **强溯源**：每个检索片段自带 `doc_title` / `section` / `chunk_id`，回答可精准标注 `[来源1]` |

**一句话总结**：**RAG 的本质 = 给大模型配一位“毫秒级翻书找原话、且严格遵守公司保密权限的超级图书管理员”**。

企业级 RAG 永远由 **两条解耦流水线** 组成：

```mermaid
flowchart TB
    subgraph Offline["一、离线异步入库流水线（Write Path：抗长耗时）"]
        U["用户上传 PDF / Markdown / HTML"] --> API1["API 校验并存原文<br/>秒回 202 Accepted (status=PENDING)"]
        API1 --> Q[("Redis 异步作业队列<br/>(asynq / Streams)")]
        Q --> W["RAG Worker 进程<br/>1. 文本清洗与 Markdown 切片<br/>2. 批量调 Embedding API<br/>3. 生成中英文 search_text"]
        W --> PG[("PostgreSQL 16 + pgvector<br/>vector(N) HNSW 索引<br/>+ tsvector GIN 全文索引")]
    end

    subgraph Online["二、在线混合检索与生成流水线（Read Path：低延迟）"]
        Ask["用户提问 Query"] --> Prep["并行预处理<br/>1. Query 向量化<br/>2. Query 分词构造 tsquery"]
        Prep --> Vec["路 1：pgvector HNSW<br/>余弦距离 <=> 召回 Top-K"]
        Prep --> FTS["路 2：PostgreSQL GIN<br/>tsvector 全文召回 Top-K"]
        Vec --> RRF["RRF 倒数排名融合<br/>(单 SQL FULL OUTER JOIN)"]
        FTS --> RRF
        RRF --> Rerank["可选：Cross-Encoder 精排<br/>Top-20 -> Top-5"]
        Rerank --> Prompt["组装带 [来源引用] 的 Prompt<br/>+ 透传给 LLM Gateway 流式作答"]
    end

    PG -.-> Vec
    PG -.-> FTS
```

---

### 3.2 零数学恐惧：用 30 秒建立 Embedding 向量与余弦相似度直觉

听到 **Embedding（嵌入向量）**、**高维空间**、**余弦相似度（Cosine Similarity）**，零算法基础的工程师最容易发怵。其实把它类比成 **“语义 GPS 经纬度”**，10 秒就能彻底看透！

#### 1) 什么是 Embedding？
人类看文字靠理解意思，计算机只认数字。**Embedding 模型**（如 OpenAI `text-embedding-3-small`、开源 `BGE-M3`）干的唯一一件事，就是**把任意一段文本翻译成一串固定长度的小数数组 `[]float32`**（例如 1536 个小数）——这串小数就是这段话在“语义宇宙”里的 GPS 坐标！

为了让你肉眼看懂，我们把 1536 维缩小到 **3 个直白维度**：`[Go并发维度, 数据库维度, 水果维度]`：
- 句子 A：**`"Go 通过 Context 取消上游请求止损"`** → 坐标向量 $\vec{A} = [0.95,\ 0.10,\ 0.00]$
- 句子 B：**`"客户端断开连接时如何停止白烧钱"`** → 坐标向量 $\vec{B} = [0.92,\ 0.08,\ 0.00]$
- 句子 C：**`"PostgreSQL 联合索引最左前缀原则"`** → 坐标向量 $\vec{C} = [0.05,\ 0.98,\ 0.00]$
- 句子 D：**`"今天买的红富士苹果非常甜"`** → 坐标向量 $\vec{D} = [0.00,\ 0.00,\ 0.99]$

**惊人的魔法发生了**：句子 A 和句子 B **字面上几乎没有重合的词**，但它们在语义坐标系里的**箭头方向几乎重合**！而句子 D 指向了完全垂直的“水果轴”！

#### 2) 怎么用数学衡量“两段话有多像”？三种距离公式与 `pgvector` 运算符

在 `pgvector` 中你会见到 3 个奇怪的 SQL 运算符：`<=>`、`<->`、`<#>`。记住它们唯一对应的物理含义：

| 衡量方式 | 数学公式 | `pgvector` 运算符 | 直观含义与适用场景 |
| :--- | :--- | :--- | :--- |
| **余弦距离（Cosine Distance）**（**文本 RAG 首选！**） | $1 - \frac{\vec{A} \cdot \vec{B}}{\|\vec{A}\|\|\vec{B}\|}$ | **`<=>`** | **只看两个箭头的夹角，不在乎箭头长短！** 范围 `[0, 2]`：**`0` 表示完全同向（相似度 `1.0`）**，`1` 表示完全无关（正交 90°），`2` 表示完全相反。即使一段话长、一段话短，只要主题方向一致，余弦相似度依然接近 `1.0`！ |
| **欧氏距离（L2 Distance）** | $\sqrt{\sum (A_i - B_i)^2}$ | **`<->`** | 两个坐标点之间的直线距离（类似地图上两点直线公里数）。如果向量未做归一化，长短差异会影响距离。 |
| **负内积（Negative Inner Product）** | $-(\vec{A} \cdot \vec{B})$ | **`<#>`** | 计算速度最快（省掉开方除法）。**当且仅当所有向量都已做 L2 单位归一化（模长 $\|\vec{v}\| = 1$）时**，内积与余弦相似度完全等价！（注意 `pgvector` 取负号是为了统一用 `ORDER BY ... ASC` 升序找最相似！） |

**亲手算一次 3 维余弦相似度（彻底破除神秘感）**：
- 设 $\vec{v_1} = [1,\ 2,\ 0]$，$\vec{v_2} = [10,\ 20,\ 0]$（方向完全相同，只是 $\vec{v_2}$ 长 10 倍）：
  - 点积 $\vec{v_1} \cdot \vec{v_2} = 1\times 10 + 2\times 20 + 0\times 0 = 50$
  - 模长 $\|\vec{v_1}\| = \sqrt{1^2+2^2} = \sqrt{5}$，$\|\vec{v_2}\| = \sqrt{10^2+20^2} = 10\sqrt{5}$
  - 余弦相似度 $= \frac{50}{\sqrt{5} \times 10\sqrt{5}} = \frac{50}{50} = 1.0$，对应 `pgvector` 余弦距离 `<=>` $= 1 - 1.0 = 0.0$！
- 设 $\vec{v_3} = [0,\ 0,\ 5]$（水果轴，与 $\vec{v_1}$ 夹角 90°）：
  - 点积 $= 1\times 0 + 2\times 0 + 0\times 5 = 0$ → 余弦相似度 $= 0.0$，余弦距离 `<=>` $= 1.0$！

---

### 3.3 文档切片（Chunking）：决定 RAG 效果 70% 成败的隐形核心

为什么不能把一整篇 30 页的技术文档直接算成一个向量塞进数据库？
1. **语义稀释（Semantic Dilution）**：一篇 30 页文档既讲了登录鉴权、又讲了数据库备份、又讲了退款流程——全部揉成 1 个向量后，坐标落在所有主题的“几何平均值”上，结果搜哪个主题相似度都不高！
2. **上下文爆炸与噪声干扰**：就算搜到了整篇 30 页文档，塞进 Prompt 既浪费海量 Token，又让大模型被无关段落带偏产生幻觉。

因此必须将长文档切分为大小适中的片段（**Chunk**，中文通常建议 **300 ~ 600 个字符**）。工程上最常用的 4 种切片策略：

| 切片策略 | 核心做法 | 优点与局限 |
| :--- | :--- | :--- |
| **1. 固定长度 + 重叠窗口（Fixed-size + Overlap）** | 每 500 字符切一块，相邻两块重叠 80 字符（Overlap 15%~20%） | 实现最简单，Overlap 可防止关键事实恰好卡在切割线上被劈两半；缺点是可能把完整段落/表格劈断 |
| **2. 递归结构感知切片（Markdown / 段落优先）**（**生产性价比最高！**） | 优先按 `## 标题` → `\n\n 段落` → `。句号` 递归切分；仅当单段超长时才退化为 `[]rune` 重叠滑窗 | **天然保留语义边界**，且可将 `[文档标题 / 章节标题]` 拼在每个 Chunk 头部（**上下文增强 Contextual Chunking**），彻底解决孤立段落“丢失主语”的顽疾！ |
| **3. 父子块检索（Parent-Child / Small-to-Big）** | 用 200 字**小块（Child）**算向量精准匹配，命中后把对应的 1000 字**父段落（Parent）**喂给 LLM | 兼顾“小块检索精准”与“大块生成上下文完整”，适合技术手册/法律条文 |
| **4. 语义切片（Semantic Chunking）** | 逐句算 Embedding，发现相邻两句余弦相似度骤降时下刀 | 语义边界最自然，但入库阶段 Embedding 计算开销大 5~10 倍，通常仅用于高价值核心知识库 |

> **Go 语言切片专属红线（关联 Stage 1 [02b UTF-8 机制](../01-go-internals/02b-map-string-utf8-internals.md)）**：  
> 在 Go 里 `s[0:500]` 切的是 **字节（byte）** 而不是字符！一个 UTF-8 汉字占 **3 个字节**。如果你拿字节索引去切中文文档，大概率把一个汉字的 3 个字节硬生生腰斩成 `2 字节 + 1 字节`，产生非法 UTF-8 乱码（`\xe6\x8c`），不仅让前端显示黑菱形问号（Unicode 替换符 `\ufffd`），传给 PostgreSQL 时还会直接触发 `ERROR: invalid byte sequence for encoding "UTF8"` 写入崩溃！  
> **铁律**：Go 中任何中文文本切片，**必须先转为 `[]rune`（或使用 `utf8.RuneCountInString`）按 Unicode 码点切分**！

---

### 3.4 拆透 `pgvector` HNSW 索引原理与两大生产血坑

当你的知识库只有 500 个切片时，PostgreSQL 全表顺序扫描算 500 次余弦距离只需 1 毫秒，根本不需要索引。  
但当企业知识库涨到 **50 万~500 万个切片**（每个 1536 维）时，全表精确扫描（Exact KNN）每次查询要算 500 万次 1536 维浮点乘加——单次查询飙到 **3~10 秒**，CPU 直接打满 100%！

为什么传统 B-Tree 索引救不了向量搜索？因为 B-Tree 只能给**一维标量**（如 `age=25`、`created_at > ...`）排大小，而 1536 维空间里的点**不存在一维全序大小关系**！

所以 `pgvector` 引入了近似最近邻（**ANN，Approximate Nearest Neighbor**）索引——生产首选 **HNSW（Hierarchical Navigable Small World，分层可导航小世界图）**！

#### 1) 30 秒看懂 HNSW 的核心直觉：“高速路 → 国道 → 村道”多层导航图

不要被名字吓住，HNSW 的思想和你平时用高德地图从北京开车去杭州西湖一模一样——**它就是把 Redis 跳表（Skip List）的思想搬进了高维图空间**：

```mermaid
flowchart TB
    subgraph L2["Layer 2（国家高速层：极稀疏，长距离大步跳跃）"]
        A2(("入口节点 A")) --- B2(("枢纽节点 B"))
    end
    subgraph L1["Layer 1（省道主干层：中等密度，快速逼近区域）"]
        A1(("A")) --- C1(("C")) --- B1(("B")) --- D1(("D"))
    end
    subgraph L0["Layer 0（社区街道层：包含全部 100 万向量，精细寻址）"]
        A0(("A")) --- E0(("E")) --- C0(("C")) --- F0(("F")) --- B0(("B")) --- G0(("目标最相似块!")) --- D0(("D"))
    end

    A2 -. "1. 在顶层大步跳到离 Query 最近的 B" .-> B2
    B2 -. "2. 降落到 Layer 1 枢纽 B" .-> B1
    B1 -. "3. 在中层微调逼近目标区" .-> B0
    B0 -. "4. 在底层局部邻居精细锁定 Top-K" .-> G0
```

查询时无需扫描 100 万个点，只需从顶层入口大步跃迁几十跳就能落到目标向量的紧邻社区，将时间复杂度从 `O(N)` 暴降到 **`O(log N)`（毫秒级）**！

#### 2) 必须掌握的 3 个 HNSW 关键参数与内存预算

```sql
CREATE INDEX idx_rag_chunks_embedding_hnsw
    ON rag_chunks USING hnsw (embedding vector_cosine_ops)
    WITH (m = 16, ef_construction = 64);
```

- **`m`（默认 `16`）**：每个节点在每层最多连几条“道路”（邻边数）。越大召回率越高，但索引内存与构建时间成正比上升（生产通常 `16`~`32`）。
- **`ef_construction`（默认 `64`）**：**建索引时**搜索候选邻居的队列宽度。越大图质量越高、召回越准，构建越慢（不影响查询延迟，生产常设 `64`~`128`）。
- **`hnsw.ef_search`（默认 `40`，查询时动态可调）**：**查询时**探索候选队列的宽度！在只读事务里执行 `SET LOCAL hnsw.ef_search = 100;` 就能立竿见影用极小延迟代价换取更高召回率！
- **内存估算常识（容量评估必备）**：100 万条 `vector(1536)` 原始数据占 `1,000,000 × 1536 × 4 bytes ≈ 6.1 GB`；HNSW 图索引自身额外约占原始向量的 `1.5x ~ 2x` 内存。如果预算紧张，可使用 `pgvector 0.7+` 的 **`halfvec`（半精度 16-bit 浮点）**，内存瞬间砍半且召回率损失不到 0.5%！

#### 2.5) 顺手答疑：`pgvector` 里还有个 `IVFFlat` 索引，为什么我们选 `HNSW`？

| 维度 | **HNSW（生产默认首选）** | **IVFFlat（倒排聚类文件）** |
| :--- | :--- | :--- |
| **建索引前提** | **空表即可直接建索引**，增量实时插入对召回率几乎无损 | **必须先灌满代表性数据再建索引**（否则聚类中心跑偏，新插入数据召回率断崖下跌） |
| **查询速度与召回率** | 同召回率下 **查询更快、召回上限更高** | 查询稍慢，且需要定期 `REINDEX` 重算聚类中心 |
| **内存与构建开销** | 构建时间稍慢、索引占用内存较大 | 构建极快、索引内存占用更小（适合内存极度吃紧的静态离线库） |

#### 3) `pgvector` 线上最惨烈的两大血坑（90% 初学者必踩！）

1. **血坑一：操作符类（Operator Class）写错，HNSW 索引完全失效退化为全表扫描！**
   - 建索引时写了 `USING hnsw (embedding vector_l2_ops)`（对应 `<->` 欧氏距离），查询 SQL 却写了 `ORDER BY embedding <=> $1`（余弦距离）！
   - **后果**：PostgreSQL **不会报错**，而是默默放弃 HNSW 索引，退回耗时 5 秒的 `Seq Scan`！
   - **铁律**：`<=>`（余弦距离）**必须**配 `vector_cosine_ops`；`<->`（L2）配 `vector_l2_ops`；`<#>`（内积）配 `vector_ip_ops`；并用 `EXPLAIN (ANALYZE, BUFFERS)` 亲眼核对出现 **`Index Scan using idx_..._hnsw`**！

2. **血坑二：多租户过滤导致“召回饥饿（Post-Filtering Starvation）”！**
   - 场景：你的 `rag_chunks` 表存了 100 个租户共 100 万条切片，其中小客户 `tenant-small` 只有 500 条（占总表 0.05%）。
   - 执行 SQL：`SELECT * FROM rag_chunks WHERE tenant_id = 'tenant-small' ORDER BY embedding <=> $1 LIMIT 10;`
   - **底层发生了什么灾难？** 传统 HNSW 会先在**全表 100 万条**里按默认 `ef_search = 40` 找出全局最像的 40 条，**然后再拿 `WHERE tenant_id = 'tenant-small'` 去过滤这 40 条**！结果这 40 条全都是其他大客户的文档，过滤完竟然返回了 **`0` 条结果**！
   - **3 种工业级解法**：
     1. **`pgvector 0.8+` 开启迭代扫描（最优雅！）**：在只读事务内执行 `SET LOCAL hnsw.iterative_scan = relaxed_order;`——当过滤后不够 `LIMIT 10` 时，`pgvector` 会自动扩大图搜索范围继续往外捞，直到凑齐 10 条为止！
     2. **调大 `SET LOCAL hnsw.ef_search = 100~200`** 并搭配应用层过采样（Oversampling，例如查 `LIMIT 50` 再做融合）；
     3. **超大表物理隔离**：对百万级多租户场景，按 `tenant_id` 做 **PostgreSQL 列表/哈希分区表（Partitioning）**，每个分区拥有独立 HNSW 小图，彻底根治跨租户干扰！

---

### 3.5 终极武器：向量 + 全文检索的 RRF（倒数排名融合）混合召回

#### 1) 为什么“纯向量”和“纯全文”各自都有致命盲区？

在 Mini-Lab 2B 中，我们设计了 2 个极端真实的线上查询，亲眼证明了单路检索的脆弱性：
- **纯向量的致命盲区（精确标识 / 生僻词）**：运维同学查 **`"ERR_PGV_4092 怎么修复"`** 或 **`"Aether-X900 固件版本"`**。Embedding 模型在训练时根本没见过你公司内部定义的错误码 `ERR_PGV_4092`，它只能靠“怎么修复”去猜大概语义，结果把毫不相干的故障文档排在了第 1 名！
- **纯关键词（`tsvector` / BM25）的致命盲区（口语同义表达）**：新人问 **`"前端页面断开后怎么避免白烧钱"`**，而内部文档写的是 *“当用户中途关闭浏览器时，透传 `r.Context()` 取消上游推理以止损 Token 费用”*——两句话字面词元几乎零重合，纯全文检索直接返回 **0 条命中**！

#### 2) 为什么不能直接把 `0.7 × 余弦相似度 + 0.3 × 全文分` 相加？

很多初学者第一反应是“加权平均：`score = 0.7 * vec_sim + 0.3 * ts_rank`”。这在生产环境是**调参噩梦**：
- 余弦相似度分布在 `[0.4, 0.95]`，而 PostgreSQL `ts_rank_cd` 分布在 `[0.01, 0.35]`（或者 ES BM25 分布在 `[1.5, 45.0]`，无固定上界！）；
- 换一个 Embedding 模型或者换一篇长短不同的文档，两路分数的量纲和分布瞬间漂移，昨天调好的权重明天全失效！

#### 3) RRF（Reciprocal Rank Fusion，倒数排名融合）公式详解

学术界与工业界（Elasticsearch、OpenSearch、Weaviate、PostgreSQL RAG 最佳实践）公认最稳健、零量纲焦虑的融合算法，就是 **RRF（倒数排名融合）**：**抛弃原始分数绝对值，只看文档在各自榜单里的“名次（Rank）”**！

$$\text{RRF}(d) = \sum_{r \in \{\text{vec},\ \text{fts}\}} \frac{w_r}{k + \text{rank}_r(d)}$$

- $\text{rank}_r(d)$：文档 $d$ 在第 $r$ 路召回中的排名（从 **`1`** 开始；若未进入该路候选集，则该项贡献为 **`0`**）。
- $w_r$：该路权重（默认两路等权 $w_{\text{vec}} = 1.0,\ w_{\text{fts}} = 1.0$）。
- $k$：平滑常数，工业界标准经验值为 **`60`**。

**为什么 $k = 60$ 如此神奇？亲手算一组数字立刻顿悟！**

| 文档 | 向量路排名 `vec_rank` | 全文路排名 `fts_rank` | RRF 得分计算过程（$k=60$） | RRF 最终分 | 排名结论 |
| :--- | :---: | :---: | :--- | :---: | :--- |
| **文档 X（双路共振）** | 第 2 名 | 第 2 名 | $\frac{1}{60+2} + \frac{1}{60+2} = 0.01613 + 0.01613$ | **`0.03226`** | **第 1 名！**（两路都认可，稳居榜首） |
| **文档 Y（单路偏科）** | 第 1 名 | 未命中（0） | $\frac{1}{60+1} + 0$ | `0.01639` | 第 2 名（仅靠单路第 1 赢不了双路第 2！） |
| **文档 Z（错误码特攻）** | 第 4 名 | 第 1 名 | $\frac{1}{60+4} + \frac{1}{60+1} = 0.01563 + 0.01639$ | **`0.03202`** | **精准反超单路偏科！**（哪怕向量仅排第 4，靠精确关键词第 1 照样稳赢！） |

**看懂了平滑常数 $k=60$ 的精髓了吗？**
- 如果没有 $k$（即 $k=0$），第 1 名是 `1/1 = 1.0`，第 2 名骤降到 `1/2 = 0.5`，第 1 名的垄断优势过强，导致单路第 1 强压双路第 2+第 2；
- 加上 $k=60$ 后，第 1 名（`1/61 ≈ 0.01639`）和第 2 名（`1/62 ≈ 0.01613`）差距被温和压平，**同时被“语义”和“关键词”两路都选中的文档会立刻产生强烈的“双路共振”，稳稳浮到最顶部！**

> **实战避坑发现（我们在 Mini-Lab 2 测试中真实踩到并修复的隐蔽细节！）**：  
> 给 `vector_candidates` 必须加一道 **最低余弦相似度门槛**（例如 `WHERE (1.0 - (embedding <=> $2::vector)) >= 0.25`）！  
> **为什么？** 如果你的库里只有少量文档且不设最低门槛，一条语义完全不相关（余弦相似度只有 `0.14`）的文档依然会被强行排成 `vec_rank = 2`；万一它又碰巧命中了一个停用词（如“避免”、“怎么”），拿到 `fts_rank = 1`，它就会凭空获得双路叠加分把真正的高相关答案挤下去！加上最低相似度阈值，彻底过滤“蹭排名的低质噪声”！

#### 4) 零基础 30 秒扫盲 PostgreSQL 全文检索（`tsvector` / `tsquery` / `@@` / `GIN`）与中文分词方案

在看最终混合检索 SQL 之前，如果你此前从未用过 PostgreSQL 全文检索，请先用“**纸质书末尾的索引词表**”秒懂这 4 个专属名词：
- **`tsvector`（Text Search Vector，文档词表）**：把一篇文档拆成去重后的词元与位置清单，例如 `'err_pgv_4092':1 '索引':5 '重建':9`。它不是 Embedding 浮点向量，而是**文本关键词清单**！
- **`tsquery`（Text Search Query，查词表达式）**：把用户的提问转为带逻辑运算符的查询表达式，例如 `'err_pgv_4092' | '修复'`（`|` 代表 `OR`，`&` 代表 `AND`）。
- **`@@`（匹配运算符）**：PostgreSQL 用来判断 `文档词表 @@ 查词表达式` 是否命中的布尔运算符（返回 `true` / `false`）；命中后再用 **`ts_rank_cd(tsv, query)`** 按词频与邻近度打分。
- **`GIN`（Generalized Inverted Index，广义倒排索引）**：和传统 B-Tree 按整行值排序不同，GIN 维护一张 **`词元 → [行号1, 行号42, 行号908]`** 的映射字典。查 `'err_pgv_4092'` 时直接 `O(1)/O(log N)` 瞬间定位所有包含该错误码的切片，彻底告别慢如蜗牛的 `LIKE '%ERR_PGV_4092%'` 全表扫描！

**标准 `pgvector/pgvector:pg16` Docker 镜像的中文全文检索现实方案**：  
很多教程照抄英文文档写 `to_tsvector('english', content)`，结果中文用户一跑全傻眼：**PostgreSQL 官方镜像自带 `'english'` 和 `'simple'` 分词器，并不认识中文词语（中文词之间没空格），也没有预装第三方 C 扩展 `zhparser`！**

在工程落地中有两条清晰路径：
1. **零插件开箱即用方案（本仓库 Mini-Lab 2 & 项目三 `AetherGate` 采用）**：
   - 在 Go 入库与查询两侧复用同一个轻量分词函数 `BuildSearchableText(text)`：英文单词、错误码（`err_pgv_4092`）、产品型号（`aether-x900`）完整保留，连续中文字符切分为 **2-gram（双字滑动词元）**（如 `"混合检索"` → `"混合 合检 检索"`）；
   - 将预处理后的 `search_text` 存入表列，配合 PostgreSQL 生成列 `tsv tsvector GENERATED ALWAYS AS (to_tsvector('simple', search_text)) STORED` + `GIN` 索引！
   - 效果：**零自定义镜像编译负担**，在标准 `pgvector/pgvector:pg16` 容器里就能毫秒级精准召回中英文混合与精确错误码！
2. **中大型中文专精进阶方案**：自定义 Docker 镜像安装 **`zhparser`（基于 SCWS）** 或 **`pg_jieba`** 中文分词扩展，或结合 PostgreSQL 内置的 **`pg_trgm`** 三元组模糊索引。

---

### 3.6 完整可运行代码剖析（来自 Mini-Lab 2）

完整可运行代码（含离线内存等价引擎与真实 PostgreSQL 16 `pgvector` SQL 仓储）位于 [`labs/lab02-llm-gateway-and-rag/internal/rag/`](./labs/lab02-llm-gateway-and-rag/internal/rag/)。下面重点解剖生产级 **单 SQL CTE RRF 混合检索**（`pgvector_store.go`）：

```sql
-- 1. 在只读事务内按需微调 HNSW 搜索宽度，不影响连接池其他会话：
--    SET LOCAL hnsw.ef_search = 100;
--    (pgvector 0.8+ 多租户高过滤场景可加: SET LOCAL hnsw.iterative_scan = relaxed_order;)

WITH vector_candidates AS (
    SELECT
        id,
        doc_title,
        content,
        (1.0 - (embedding <=> $2::vector)) AS vec_sim,
        ROW_NUMBER() OVER (ORDER BY embedding <=> $2::vector ASC, id ASC) AS vec_rank
    FROM lab02_rag_chunks
    WHERE tenant_id = $1
      AND (1.0 - (embedding <=> $2::vector)) >= 0.25   -- 过滤极低相似度噪声，防蹭 RRF 排名！
    ORDER BY embedding <=> $2::vector ASC, id ASC
    LIMIT $4                                           -- 候选召回池（如 Top-20）
),
fts_candidates AS (
    SELECT
        id,
        doc_title,
        content,
        ts_rank_cd(tsv, to_tsquery('simple', $3)) AS fts_score,
        ROW_NUMBER() OVER (ORDER BY ts_rank_cd(tsv, to_tsquery('simple', $3)) DESC, id ASC) AS fts_rank
    FROM lab02_rag_chunks
    WHERE tenant_id = $1
      AND $3 <> ''
      AND tsv @@ to_tsquery('simple', $3)              -- 命中 GIN 倒排索引！
    ORDER BY fts_score DESC, id ASC
    LIMIT $4
)
SELECT
    COALESCE(v.id, f.id) AS id,
    COALESCE(v.doc_title, f.doc_title) AS doc_title,
    COALESCE(v.content, f.content) AS content,
    COALESCE(v.vec_rank, 0) AS vec_rank,
    COALESCE(f.fts_rank, 0) AS fts_rank,
    COALESCE(v.vec_sim, 0.0) AS vec_sim,
    COALESCE(f.fts_score, 0.0) AS fts_score,
    (
        COALESCE(1.0 / ($5 + v.vec_rank), 0.0) +       -- 向量路 RRF 贡献（$5 = 60.0）
        COALESCE(1.0 / ($5 + f.fts_rank), 0.0)         -- 全文路 RRF 贡献
    ) AS rrf_score
FROM vector_candidates v
FULL OUTER JOIN fts_candidates f ON v.id = f.id        -- FULL OUTER JOIN：单路命中也能保留，双路命中分数相加！
ORDER BY rrf_score DESC, vec_sim DESC, id ASC
LIMIT $6;                                              -- 最终精简返回 Top-5 喂给 LLM（或送 Cross-Encoder 精排）
```

> **精排延伸（Cross-Encoder Rerank 放在哪？）**：  
> RRF 融合属于 **双塔粗排 + 排名融合（毫秒级）**，适合把百万切片快速筛到 **Top-20**。如果你对问答准确率要求极高（如金融/法务知识库），可以在 RRF 输出 Top-20 后，再额外加一步 **Cross-Encoder Rerank 模型**（如 `BGE-Reranker-v2-m3` / Cohere Rerank），把 `(Query, Chunk)` 拼在一起做深度交叉注意力打分，选出最终 **Top-5** 拼进 Prompt——这组 **“HNSW + FTS → RRF (Top-20) → Rerank (Top-5)”** 三段式漏斗，正是目前大厂企业级 RAG 的黄金标准架构！

**本机运行验证命令（Windows PowerShell）**：
```powershell
Set-Location E:\workspace\golangExpert\docs\04-ai-era-architecture\labs\lab02-llm-gateway-and-rag

# 零外部依赖直接运行离线测试与三路检索横向对比 Demo
go test -v -race -run TestUnit ./internal/rag
go run ./cmd/rag-hybrid-demo
```

---

## 4. 高发踩坑与反模式（红黑榜）

### 坑 1：Go 中按 `len(str)` 字节切分中文文档，直接腰斩 UTF-8 字符
- **❌ 错误写法**：
  ```go
  // 灾难！中文在 UTF-8 中占 3 字节，s[0:500] 极易把第 167 个汉字拦腰劈开！
  // 结果产生非法字节序列 \xe6\x8c，写入 PostgreSQL 直接报错崩溃！
  chunk := text[start : start+500]
  ```
- **✅ 正确写法**：
  ```go
  // 永远先转为 []rune 按 Unicode 字符数切片（且按 Markdown 标题 + 段落优先）！
  runes := []rune(text)
  chunk := string(runes[start:end])
  ```

### 坑 2：HNSW 索引操作符类与查询运算符不匹配，索引形同虚设
- **❌ 错误写法**：
  ```sql
  -- 建索引默认/错用了 vector_l2_ops（欧氏距离 <->）
  CREATE INDEX idx_emb ON rag_chunks USING hnsw (embedding vector_l2_ops);
  -- 查询却用了余弦距离 <=> -> PostgreSQL 静默退化为全表 Seq Scan！
  SELECT id FROM rag_chunks ORDER BY embedding <=> $1 LIMIT 10;
  ```
- **✅ 正确写法**：
  ```sql
  -- 严格配对：余弦距离 <=> 必须搭配 vector_cosine_ops！
  CREATE INDEX idx_emb ON rag_chunks USING hnsw (embedding vector_cosine_ops)
      WITH (m = 16, ef_construction = 64);
  ```

### 坑 3：拼接 SQL 字符串拼向量或把用户输入直接塞进 `to_tsquery()` 触发语法报错 / 注入
- **❌ 错误写法**：
  ```go
  // 危险！用户输入 "C++ & (error:500)" 直接拼进 to_tsquery 会立刻引发 PostgreSQL 语法崩溃！
  sql := fmt.Sprintf("... WHERE tsv @@ to_tsquery('simple', '%s')", userQuery)
  ```
- **✅ 正确写法**：
  ```go
  // 严格使用参数化查询 $1/$2/$3，并在构造 tsquery 前过滤所有特殊操作符（& | ! ( ) : * ' \）并用单引号包裹每个安全词元！
  ftsQuery := buildSafeORQuery(TokenizeMixed(userQuery))
  rows, err := tx.Query(ctx, hybridSQL, tenantID, vecLiteral, ftsQuery, candidateK, rrfK, finalTopK)
  ```

### 坑 4：忘记在两路 CTE 中同时加 `WHERE tenant_id = $1`，导致多租户机密泄露！
- **❌ 错误写法**：只在最外层 `SELECT ... WHERE tenant_id = $1` 过滤，或者向量 CTE 忘了加 `tenant_id`——不仅把跨租户结果塞进了 `LIMIT 20` 挤占名额，严重时在 `FULL OUTER JOIN` 后直接把竞争对手的机密文档拼接进了当前用户的回答里！
- **✅ 正确写法**：**纵深防御（Defense in Depth）**——`vector_candidates` CTE 和 `fts_candidates` CTE 内部都**强制显式写 `WHERE tenant_id = $1`**，并编写跨租户隔离单元测试（如 `TestUnit_HybridRRFBeatsPureVectorAndPureKeyword` 中的 `chunk-other-tenant` 断言）作为 CI 必过门禁！

### 坑 5：长文档切片不做双重重叠检查或丢失标题上下文
- **❌ 错误写法**：直接把原始段落切碎入库，某切片内容是 *“它支持自动冷却 15 秒并切换到备用节点”*——脱离了上一行的标题 `## 多上游权重路由`，“它”是谁完全丢失，检索时语义严重退化！
- **✅ 正确写法**：切片时将 `[文档标题 / 章节标题]` 自动拼接到每个 Chunk 头部，且保证“段落聚合 Overlap”与“超长单段硬切 Overlap”互斥执行，不产生重复拼接碎片。

---

## 5. 架构权衡与 AI 代码审计提示

### 5.1 没有银弹：`pgvector` vs 专用向量数据库（Milvus / Qdrant）

| 维度 | PostgreSQL + `pgvector`（推荐绝大多数团队） | 专用向量数据库（Milvus / Qdrant / Pinecone） |
| :--- | :--- | :--- |
| **最佳适用规模** | **千万级向量切片以内**（涵盖 95% 企业级知识库、SaaS 多租户 RAG、个人/团队 Agent） | **数千万 ~ 十亿级向量**、极高 QPS（>5,000 QPS 向量检索）、多集群水平分片 |
| **数据一致性与权限** | **完胜**：切片表与用户/租户/权限表在同一个 PG 事务里，删文档秒删向量，零双写脏数据 | 需要维护 PG ↔ 向量库同步管道（Outbox/CDC），容易出现“文档删了但向量还能搜出来”的泄密事故 |
| **混合检索能力** | 原生单 SQL 搞定 `pgvector` + `tsvector` + 业务结构化过滤（如 `status='PUBLISHED' AND created_at > ...`） | 需单独适配各厂商自研 DSL 与混合检索语法 |
| **运维复杂度** | **极低**：复用现有 PG 备份、主从复制、监控与 DBA 技能 | 需额外维护分布式集群（etcd / MinIO / 对象存储 / 协调节点），内存与运维成本陡增 |

### 5.2 AI 生成代码审查哨兵

> 如果你让 AI 帮你生成 Go + `pgvector` RAG 检索代码，审代码时必须用“放大镜”查这 5 处高发暗雷：
> 1. **搜 `len(text)` / `text[i:j]`**：AI 写 Go 切片器常顺手用字节切片，遇到中文必出乱码！必须改为 `[]rune`。
> 2. **搜 `USING hnsw` 与 `<=>` / `<->`**：核对建索引的 operator class（`vector_cosine_ops`）与查询语句运算符（`<=>`）是否 100% 匹配！
> 3. **搜 `plainto_tsquery` 与 `'english'`**：AI 默认生成 `plainto_tsquery('english', $1)`——不仅中文几乎完全失效，而且默认用 `AND (&)` 逻辑，用户多打一个废词（如“请问 ERR_PGV_4092 怎么修复啊”）就导致全文检索 **0 命中**！
> 4. **搜 `tenant_id` 与最低相似度门槛**：检查两个 CTE 内部是否都做了租户强隔离，以及向量路是否过滤了极低相似度噪声（防蹭 RRF 排名）。
> 5. **搜 `POST /documents` 是否同步调 Embedding API**：AI 写上传接口喜欢在 HTTP Handler 里一个 `for` 循环同步调 50 次 Embedding API——高并发上传直接把请求超时打挂；必须改成投递给异步任务队列（`asynq` / Redis Streams）！

---

## 6. 动手实验（Hands-on）

- **实验目录**：[`docs/04-ai-era-architecture/labs/lab02-llm-gateway-and-rag`](./labs/lab02-llm-gateway-and-rag/README.md)
- **实验目标**：亲眼对比按字节切片乱码 vs `[]rune` 安全切片，并用同一套 3 类真实查询验证 **纯向量、纯全文与 RRF 混合检索** 在内存引擎与真实 **PostgreSQL 16 (`pgvector` HNSW + GIN)** 上的完全一致效果！
- **操作步骤（Windows PowerShell）**：
  1. 离线运行单元测试与内存混合检索对比 Demo（无需 Docker）：
     ```powershell
     Set-Location E:\workspace\golangExpert\docs\04-ai-era-architecture\labs\lab02-llm-gateway-and-rag
     go test -v -race -run TestUnit ./internal/rag
     go run ./cmd/rag-hybrid-demo
     ```
  2. （强烈推荐）启动 `infra/` 核心底座（PostgreSQL 16 `pgvector`），运行真实数据库 HNSW + GIN + RRF 单 SQL CTE 检索：
     ```powershell
     Set-Location E:\workspace\golangExpert\infra
     docker compose --profile core up -d

     Set-Location E:\workspace\golangExpert\docs\04-ai-era-architecture\labs\lab02-llm-gateway-and-rag
     $env:REQUIRE_DOCKER="1"
     go test -v -race -run TestIntegration_PGVector ./internal/rag
     Remove-Item Env:REQUIRE_DOCKER

     # 带 -pg 参数，直接对比内存 RRF 与真实 pgvector SQL RRF 的精确得分！
     go run ./cmd/rag-hybrid-demo -pg
     ```
- **预期输出 / 验收标准**：
  - `[实验 1]` 中清晰看到 `NaiveByteChunk(10 bytes)` 出现 `\xe6\x8c` 损坏字节（`包含损坏 UTF-8? true`），而 `SplitMarkdown` 全程 `乱码=false` 且保留了 `[AetherGate 运维手册 / 章节名]` 头部；
  - `[实验 2]` 与 `[实验 3]`（真实 PostgreSQL `pgvector`）输出**小数点后 5 位完全一致**的 RRF 分数：
    - 查 `"ERR_PGV_4092 怎么修复"`：纯向量误排 `chunk-sse-cancel` 第 1，**RRF 稳稳把 `chunk-err-4092` 拉回第 1（`RRF=0.03202, VecRank=4, FTSRank=1`）**；
    - 查 `"前端页面断开后怎么避免白烧钱"`：纯全文 `(无命中!)`，**RRF 稳稳将 `chunk-sse-cancel` 排第 1（`RRF=0.01639`）**；
    - 查 `"pgvector HNSW 混合检索 RRF 原理"`：**`chunk-rag-rrf` 双路均列第 1（`RRF=0.03279`）强势登顶**！

---

## 7. 思考题与自测（Check Your Understanding）

1. **排障实战题**：某 SaaS 知识库上线了 `pgvector` HNSW 索引（数据量 80 万行，涵盖 200 个租户）。某天一家刚注册的新小客户（只上传了 30 篇文档，共 200 个切片）投诉：“我刚上传了文档，搜里面的原话竟然经常返回空结果！”你检查了数据确实已入库且 Embedding 非空。请分析最可能的底层根因，并给出至少 2 种生产修复方案。
2. **算法直觉题**：假设你的知识库里有两份文档：文档 A 在向量检索排第 3、全文检索排第 2；文档 B 在向量检索排第 1、但全文检索完全没命中。当 RRF 平滑常数 $k = 60$ 且两路权重均为 `1.0` 时，**哪篇文档最终排在前面？** 如果你的业务是“代码仓库 / 错误码字典搜索”（极度看重精确词匹配），你应该如何微调 RRF 公式中的参数？
3. **架构演进题**：公司业务发展迅速，现在知识库需要支持“文档更新覆盖（用户修改了原 PDF 重新上传）”和“文档秒级删除”。如果在 `rag_chunks` 表中直接把文档拆成了 50 行切片，你该如何设计数据表主键、外键/版本字段与更新事务，避免“旧切片残留导致 AI 同时搜出新旧两版冲突规则”的严重线上事故？

<details>
<summary>点击展开：架构师参考分析思路（建议先独立思考 3 分钟再看）</summary>

1. **参考思路 1（多租户 HNSW Post-Filtering 召回饥饿）**：
   - **根因**：小客户的 200 条切片只占 80 万总表的 `0.025%`。执行 `WHERE tenant_id = 'small' ORDER BY embedding <=> $1 LIMIT 10` 时，HNSW 默认先按 `ef_search = 40` 在全局 80 万条里找 40 个最近邻，再过滤 `tenant_id`——大概率这 40 条里一条都不属于该小客户，最终返回 0 条！
   - **修复方案**：
     1. **最直接（`pgvector 0.8+`）**：在只读查询事务内执行 `SET LOCAL hnsw.iterative_scan = relaxed_order;` 并适当增大 `SET LOCAL hnsw.ef_search = 100`，让引擎过滤不足时自动向外迭代扩展扫描；
     2. **混合兜底**：叠加本篇的 `tsvector` GIN 全文路（GIN 索引配合 `tenant_id` 过滤不受 HNSW 近似截断影响），保证关键词原话 100% 召回；
     3. **数据量大后的架构升级**：对超大租户或整体表按 `tenant_id` 建立 **PostgreSQL 分区表**，或为切片数极少的小租户走 `tenant_id` B-Tree 索引后的局部精确扫描（200 行暴力算余弦只需 <0.5ms！）。

2. **参考思路 2（RRF 计算与业务调权）**：
   - **计算结果**：
     - 文档 A：$\frac{1}{60+3} + \frac{1}{60+2} = 0.01587 + 0.01613 = \mathbf{0.03200}$
     - 文档 B：$\frac{1}{60+1} + 0 = \mathbf{0.01639}$
     - **文档 A 稳稳胜出**（分差几乎是 2 倍），体现了 RRF 奖励“多路共识”的特性。
   - **代码库/错误码字典调优**：提高全文路权重 $w_{\text{fts}}$（例如 $w_{\text{vec}} = 0.8,\ w_{\text{fts}} = 1.5$），或稍微调小 $k$（如 $k=30$）让精确匹配 Top-1 获得更强的头部拉升力；同时在切词器中保留大小写敏感或特殊符号（如 `_`、`-`、`.`）的完整标识符词元。

3. **参考思路 3（文档更新防新旧切片混战的原子切换设计）**：
   - **常见反模式**：更新文档时直接追加插入新切片，或者“先删旧切片 → 再花 10 秒调 Embedding API → 再插新切片”（中间 10 秒用户完全搜不到该文档！）。
   - **架构师标准方案（版本号原子切换 / 同事务替换）**：
     1. Worker 在后台先把新文档完整切片并**全部调完 Embedding API**（此时旧版本依然正常对外提供检索，零停机窗口！）；
     2. 方案 A（同事务原子替换）：开启一个极短的 PostgreSQL 事务：`DELETE FROM rag_chunks WHERE doc_id = $1;` → `COPY / 批量 INSERT` 新切片 → `UPDATE documents SET status = 'READY', version = version + 1 WHERE id = $1;` → `COMMIT`！（依托 PG MVCC 快照隔离，在线读者要么看到完整的旧版，要么看到完整的新版，绝不会出现“空窗期”或“新旧混杂”！）；
     3. 方案 B（多版本灰度）：`documents` 表记录 `active_version`，新切片以 `version = v+1` 写入，全部落库后再单条 SQL 原子更新 `documents.active_version = v+1`，检索时关联/过滤 `active_version`，后台定时异步清理旧版本垃圾切片！

</details>
