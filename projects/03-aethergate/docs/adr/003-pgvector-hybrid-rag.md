# ADR-003：为什么选择 `PostgreSQL (pgvector + tsvector)` RRF 混合检索而非独立向量数据库（Milvus/Qdrant）？

- **状态**：已采纳（Accepted）
- **所属项目**：`03-aethergate`
- **关联阶段**：Stage 4B（企业级 RAG 知识库引擎）

---

## 1. 背景与约束（Context）

构建企业级 RAG 知识库时，架构师面临两层核心决策：
1. **召回算法选型**：只用“纯语义向量检索（Vector Only）”，还是用“语义向量 + 全文倒排索引 + RRF（Reciprocal Rank Fusion）混合检索”？
2. **检索引擎底座选型**：直接在已有的 **PostgreSQL 16（`pgvector` 扩展 + 内置 `tsvector` GIN 索引）** 里完成存储、租户权限过滤与混合检索，还是额外引入一套独立专用向量数据库（Milvus / Qdrant / Pinecone）+ Elasticsearch？

从 `AetherGate` 的企业多租户场景出发，我们的真实约束非常清晰：
- **严格多租户强隔离**：租户 A 上传的内部运维手册绝不能被租户 B 检索到，而且文档被删除或更新切片时必须立即生效（强一致性，ACID）；
- **精确字面 + 模糊语义双刚需**：工程师在企业知识库里既会用自然语言问“客户端断开连接时怎么防止继续烧钱”（语义匹配），也会直接粘贴报错码 `ERR_PGV_4092`、配置项 `vector_cosine_ops` 或型号 `Aether-X900`（精确词法匹配）；
- **数据体量评估**：中大型企业内部知识库通常在 **1 万 ~ 500 万个文档切片** 之间（对应几千到几十万份文档），单机 PostgreSQL 16 + HNSW 内存完全可控；
- **运维收敛原则**：本地开发机（32GB）与中小团队生产环境希望最小化中间件数量，杜绝“PG 业务库 + 独立向量库 + ES 全文库”三写一致性噩梦。

---

## 2. 备选方案对比（Options Considered）

| 维度 | 方案 A（推荐）：`PostgreSQL 16 (pgvector HNSW + tsvector GIN)` 单 SQL RRF 混合检索 | 方案 B：独立专用向量库（Milvus / Qdrant）+ Elasticsearch + PostgreSQL | 方案 C：纯向量检索（仅 `pgvector` 或仅 Qdrant，无全文检索） | 方案 D：放弃 RAG，直接把所有文档塞进大模型 100 万 Token 长上下文 |
| :--- | :--- | :--- | :--- | :--- |
| **精确错误码/专有名词召回** | **优秀**：`tsvector` GIN 精准命中 `ERR_PGV_4092` / `SetWriteDeadline`，经 RRF 与向量路互补 | **优秀**（ES 中文分词插件更丰富，如 IK/SmartCN） | **差**：纯 Embedding 对罕见错误码、ID、版本号极易漏召回或幻觉匹配 | 中等（上下文过长时存在严重 Lost in the Middle 遗忘效应） |
| **语义近义词理解召回** | **优秀**：`pgvector` HNSW 余弦距离 `<=>` 毫秒级近邻检索 | **优秀** | **优秀** | 优秀 |
| **多租户 ACL 隔离与数据一致性** | **极致简单且强一致**：文档元数据与切片向量在同一 PostgreSQL 数据库内，单事务 `DELETE + INSERT` 原子更新，零双写延迟与越权窗口 | **极高复杂度**：需维护 PG → MQ → 向量库 + ES 的异步同步链路；删文档或改权限时极易出现短暂越权读到脏片段 | 单库一致性好，但召回质量有硬伤 | 无法按海量文档动态按权限拼装 |
| **千万级以内性能与成本** | **极佳**：384 维 100 万切片 HNSW 索引仅占约 ~2.2GB RAM，查询延迟 5~25ms，零新增服务器成本 | **高运维与机器成本**：至少新增 2 套有状态分布式集群，监控、备份、升级成本翻倍 | 延迟低，成本低 | **灾难级推理成本**：每次提问重复传输几十万 Token，TTFT 高达 10~30 秒 |
| **超大规模（> 5000 万切片）扩展性** | **有限**：受限于单机 PostgreSQL 内存与单实例 HNSW 构建时间 | **极强**：原生支持分布式分片、存算分离与 GPU 加速索引 | 受限于底层引擎 | 不可行 |

---

## 3. 最终决策（Decision）

我们决定在 `AetherGate` 采用 **方案 A：PostgreSQL 16（`pgvector` HNSW + `tsvector` GIN）单 SQL CTE RRF 混合检索**（实现见 [`migrations/002_rag_and_agent.sql`](../../migrations/002_rag_and_agent.sql) 与 [`internal/repository/gormrepo/rag_repo.go`](../../internal/repository/gormrepo/rag_repo.go)），核心设计要点如下：

1. **收敛技术栈（Just Use Postgres）**：用同一套 PostgreSQL 16 引擎同时承载关系事务（租户/计费/Agent 状态机）、语义向量（`pgvector`）与全文检索（`GIN`），彻底消除多存储双写一致性灾难与跨库权限同步漏洞。
2. **RRF（Reciprocal Rank Fusion）优雅融合双路不可比分数**：
   - 向量余弦相似度取值 `[0, 1]`，而 PostgreSQL `ts_rank_cd` 全文得分是无界正实数，直接线性加权极易被某一路量纲碾压；
   - RRF 仅使用两路各自的 **排名位次（`ROW_NUMBER()`）** 进行倒数融合（平滑常数 $k=60$）：
     $$\text{RRF}(d) = \frac{1.0}{60 + \text{rank}_{\text{vec}}(d)} + \frac{1.0}{60 + \text{rank}_{\text{fts}}(d)}$$
     单条 PostgreSQL CTE + `FULL OUTER JOIN` 即可在数据库内部一次性完成双路召回、融合打分与 `Top-K` 截断，减少一次网络往返！
3. **攻克 PostgreSQL 三大生产级 RAG 暗坑**：
   - **坑 1：操作符类不匹配失效**：索引显式声明 `USING hnsw (embedding vector_cosine_ops)`，与查询 `<=>` 余弦距离 100% 匹配；
   - **坑 2：PostgreSQL 原生不带中文分词**：在 Go 切片层通过 [`rag.BuildSearchText`](../../internal/rag/chunker.go) 对英文/错误码保留完整词元及下划线子词、对中文生成重叠 Bigram + Unigram 写入 `search_text` 列，配合 `to_tsvector('simple', search_text)` 零 C 插件实现精准中英文混合全文检索；
   - **坑 3：多租户后过滤召回饥饿（Post-Filtering Starvation）**：在只读检索事务内设置 `SET LOCAL hnsw.ef_search = 80`，并将单路候选池放大至 `max(topK * 4, 20)`，保证小租户切片也能稳定召回。

### 附：向量存储与 HNSW 内存容量估算（Back-of-the-Envelope）

以本项目 `vector(384)`（`float32`，单向量 $384 \times 4 = 1,536\text{ B} \approx 1.5\text{ KB}$）和行业常见 `vector(1536)`（$6\text{ KB}$）为例，HNSW 图结构（`m=16`）约需额外 $1.5\times$ 向量裸大小内存：

| 知识切片规模 | `vector(384)` HNSW 估算内存 | `vector(1536)` HNSW 估算内存 | `halfvec(1536)` 半精度 HNSW 估算内存 | 推荐底座策略 |
| :--- | :--- | :--- | :--- | :--- |
| **10 万切片** | ~230 MB | ~900 MB | ~450 MB | 单机 PostgreSQL 轻松全驻内存 |
| **100 万切片** | ~2.3 GB | ~9.0 GB | ~4.5 GB | 单机 PostgreSQL（16~32GB RAM）极佳甜点区 |
| **1,000 万切片** | ~23 GB | ~90 GB | ~45 GB | 启用 `halfvec` + 按 `tenant_id` 分区表，或评估切出专用向量库 |
| **> 5,000 万切片** | > 115 GB | > 450 GB | > 225 GB | **必须迁移至分布式专用向量库（Qdrant / Milvus）** |

---

## 4. 后果与演进触发条件（Consequences & Revisit Triggers）

- **正向收益**：
  - 单库 ACID 强一致：重新入库切片（`ReplaceDocumentChunks`）在单个事务内完成“删旧 + 写新 + 更新 `READY`”，绝无半成品脏读；
  - 多租户隔离天然不可绕过：`WHERE c.tenant_id = $1` 与业务库同源，零越权同步延迟；
  - 精确错误码（`ERR_PGV_4092`）与模糊语义查询均稳定命中 Top-1。
- **接受的代价与缓解措施**：
  - **代价 1**：HNSW 索引构建比 B-Tree 耗时更长且占用较多内存；**缓解**：通过异步队列 Worker 离线批量入库，并在 PostgreSQL 调大 `maintenance_work_mem` 加速索引维护；
  - **代价 2**：`BuildSearchText` 的 Bigram 分词会使 `search_text` 列体积增大约 1.8~2.2 倍，不支持同义词词典扩展；**缓解**：同义语义本就由 `pgvector` 向量路兜底，两路天然互补；若需极致中文 NLP 分词，生产 PG 可安装 `pg_jieba` 或 `zhparser`。
- **何时推翻本决策（架构演进红线）**：
  1. **表级演进（留在 PG 内）**：当总切片数超过 **200 万** 或出现单租户超百万切片引发 HNSW 后过滤延迟 > 150ms 时，先将 `embedding` 切换为 `pgvector 0.7+` 的 `halfvec` 类型并按 `tenant_id` 建立 PostgreSQL 分区表，或在候选 Top-20 后叠加轻量 Cross-Encoder Reranker；
  2. **引擎拆分演进（迁出专用向量库）**：当总切片规模超过 **2,000 万 ~ 5,000 万**、或向量检索 QPS 超过 **1,500 QPS** 导致与主业务事务争抢 CPU/内存缓冲池时，基于 [`domain.RAGRepository`](../../internal/domain/rag.go) 接口新增 `Qdrant/Milvus` 仓储实现（元数据与权限仍由 PG 权威托管），实现平滑演进零重写业务逻辑。
