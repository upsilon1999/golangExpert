# 03c — PostgreSQL 百万级大表索引内核、执行计划解剖与慢查询调优专项

> **所属阶段**：Stage 2B（下）— PostgreSQL 百万级大表性能优化实战  
> **建议学习时长**：4.5 ~ 5.5 小时  
> **前置阅读**：
> - [03a — PostgreSQL 零基础工程化：`pgxpool`、`golang-migrate` 与 `pgx/v5 + sqlc`](./03a-postgresql-basics-and-pgx-sqlc.md)
> - [03b — PostgreSQL 事务 ACID、MVCC 多版本快照、行锁与死锁实战](./03b-postgresql-transactions-mvcc-and-locks.md)  
> **下一篇**：[04a — Redis 底层架构、`go-redis/v9` 工程化与高并发缓存三大灾难防御](./04a-redis-internals-and-caching-patterns.md)  
> **配套实验**：[Mini-Lab 3 — PostgreSQL 百万级大表调优 + Redis 缓存三防 + JWT/RBAC 安全鉴权实战](./labs/lab03-pg-million-rows-and-redis/README.md)

---

## 1. 学习目标（学完本篇你能做到什么？）

- [ ] 能够画出 PostgreSQL **B-Tree（平衡多路搜索树）** 的 3 层物理页结构，解释为什么 100 万行数据全表扫描要扫 ~200MB（几十毫秒到数秒），而命中索引只需要读 3 ~ 4 个 8KB 数据页（亚毫秒）。
- [ ] 能够按**最左前缀原则（等值列在前、排序/范围列在后）**设计高效的联合索引，讲清**回表（Heap Fetch）**的代价，并利用 **`INCLUDE` 覆盖索引 + `VACUUM` 可见性映射**实现真正的 `Index Only Scan (Heap Fetches: 0)`。
- [ ] 能够逐行读懂 **`EXPLAIN (ANALYZE, BUFFERS)`** 输出中的核心指标（`Seq Scan` / `Index Only Scan`、`Buffers: shared hit/read`、`Heap Fetches`、`rows` 估算偏差），并一眼识破导致索引失效的 7 种高频 SQL 写法。
- [ ] 能够解释为什么深分页 **`OFFSET 450000`** 即使有索引也会触发性能雪崩，并亲手用 **游标分页（Keyset Pagination，`(created_at, id) < ($2, $3)`）**、**大表行数估算**、**游标分批流式防 OOM** 与 **`pg_stat_statements`** 完成端到端百万级调优闭环。

---

## 2. TS / Python 心智对照（为什么“本地 100 条飞快，上线 100 万条崩溃”？）

> **一句话建立直觉**：做前端开发时，你的数据几乎全在浏览器内存里——就算拿 `orders.filter(o => o.userId === 42).sort(...).slice(0, 20)` 暴力扫一遍 5000 条 JSON，V8 引擎几毫秒也算完了，因为内存随机访问是纳秒级的。  
> **但在后端数据库里，数据安静地躺在磁盘上以 8KB 为单位切块存放（Data Pages）！** 一张 100 万行的订单表很容易达到 200MB ~ 1GB。如果你不建合适的索引，或者写出了让索引失效的 SQL，PostgreSQL 每次查询都被迫把整张表几万个数据页从头翻到尾（**全表扫描 `Seq Scan`**）——1 个请求拖慢 100ms 还不算完，100 个并发用户一进来，磁盘 I/O 和 CPU 瞬间被打到 100%，整站雪崩！

| 数据查询维度 | 前端内存集合（TS / Python） | 后端数据库（PostgreSQL 百万级大表） |
| :--- | :--- | :--- |
| **无索引按条件查找** | `arr.filter(...)` 内存线性扫 `O(N)`，几千条无感 | **`Seq Scan` 全表扫描 `O(N)`**：把几万个 8KB 数据页搬进内存逐行过滤，高并发必崩 |
| **加速查找的数据结构** | `Map` / `Set`（哈希表，内存常驻） | **B-Tree 索引（磁盘友好的多路平衡树）**：支持等值、范围（`<`/`>`/`BETWEEN`）与天然有序排序 |
| **分页切第 20000 页** | `arr.slice(400000, 400020)` 数组下标直达 `O(1)` | **`OFFSET 400000 LIMIT 20` 绝不是下标直达！** DB 必须老老实实数过并扔掉前 40 万行（`O(offset)`）；必须改用 **Keyset 游标分页 `O(log N)`** |
| **获取总条数** | `arr.length` 读数组头字段 `O(1)` | **因为 MVCC 多版本机制，PG 无法维护全局精确 `length`！** `SELECT COUNT(*)` 必须扫描全表/全索引，百万行极慢 |
| **查全量导出** | 一次 `const list = await fetchAll()` | **一次性 `CollectRows` 几十万行直接触发 Go 进程 OOMKill！** 必须按游标分批流式消费 |

---

## 3. 核心原理深度剖析

### 3.1 零基础看懂 B-Tree 索引：为什么 3 层树就能管住 1000 万行？

先用生活场景建立直觉：
假设你手里有一本 **2000 页、未按拼音排序的《全城订单流水账》**，现在让你找出“`user_id = 42` 的所有订单”。
- **没有索引（`Seq Scan` 全表扫描）**：你只能从第 1 页翻到第 2000 页，眼睛扫过全部 100 万行，把 `user_id = 42` 的抄下来。
- **有了 B-Tree 索引（Balanced Tree，多路平衡搜索树）**：就像给这本书专门编了一套**按 `user_id` 从小到大排好序的多级目录**：
  1. **第 1 层（根页 Root Page，1 个 8KB 页）**：只写了几百个大区间路标，比如 `[1..5000] → 去分支页 A`、`[5001..10000] → 去分支页 B`；
  2. **第 2 层（分支页 Internal Page）**：再细分一次，比如 `[1..100] → 去叶子页 L1`、`[101..200] → 去叶子页 L2`；
  3. **第 3 层（叶子页 Leaf Page，且相邻叶子页用双向链表串联）**：按顺序紧密排列着 `(user_id=42, ctid=(128, 5))`——其中 **`ctid`** 就是我们在上一篇 `03b` 见过的**主表物理坐标（第几号数据页、第几条元组）**！

**算一笔震撼的硬件账（扇出 Fan-out）**：
PostgreSQL 每个数据页固定 **8KB（8192 字节）**。一个 B-Tree 内部节点页大约能放 **~300~500 个路标指针**：
- 第 1 层（根页）：1 页
- 第 2 层（分支页）：~400 页
- 第 3 层（叶子页）：`400 × 400 = 160,000` 个叶子页，每页存 ~200 条索引项 → **仅仅 3 层高度就能容纳 3,200 万条记录！**

这意味着：**不管表里有 10 万行还是 1000 万行，沿着 B-Tree 从根走到叶子，最多只需要读取 3 ~ 4 个 8KB 页（约 32 KB），耗时 0.03 毫秒！** 而且因为所有叶子页按序用双向链表串在一起，一旦定位到起点，`ORDER BY ... LIMIT 20` 只需顺着链表拿 20 条就收工，连排序（`Sort`）都省了！

```mermaid
flowchart TD
    Root["第 1 层：根页 Root Page (8KB)<br/>[user_id: 1..6000 → B1] | [6001..12000 → B2] | [12001..20000 → B3]"]
    Root --> B1["第 2 层：分支页 B1 (8KB)<br/>[1..100 → L1] | [101..200 → L2] | ..."]
    Root --> B2["分支页 B2 (8KB)"]
    B1 --> L1["第 3 层：叶子页 L1（有序双向链表）<br/>(user=42, paid, 2026-12-06, id=980042) → ctid=(1042,3)<br/>(user=42, paid, 2026-12-05, id=960042) → ctid=(1010,7)"]
    L1 <--> L2["叶子页 L2（双向链表相连，范围扫描/排序直接顺藤摸瓜）"]
    L1 -. "如果不覆盖：按 ctid 跳回主表捞字段<br/>（称为 回表 / Heap Fetch）" .-> Heap[("主表堆文件 Heap Table<br/>25,000+ 个 8KB 数据页 (~200MB)")]

    style Root fill:#e8f0fe,stroke:#1967d2
    style L1 fill:#e6f4ea,stroke:#1e8e3e
    style Heap fill:#fce8e6,stroke:#d93025
```

---

### 3.2 联合索引与最左前缀原则（Composite Index & Leftmost Prefix）

真实业务极少只按单列查询，最常见的是多条件组合：
```sql
SELECT id, user_id, status, amount_cents, item_sku, created_at
FROM lab03_orders
WHERE user_id = $1 AND status = $2
ORDER BY created_at DESC, id DESC
LIMIT 20;
```

如果我们建了一棵联合 B-Tree 索引 `(user_id, status, created_at DESC, id DESC)`，它在叶子页里长什么样？
想象一本**公司花名册**，排序规则是：**先按“部门”排；同一部门内再按“职级”排；同部门同职级再按“入职时间倒序”排**。

由此直接推导出**最左前缀原则（Leftmost Prefix Rule）**：
1. **✅ 查 `user_id = 42`**：从最左边第 1 列开始，完美命中索引！
2. **✅ 查 `user_id = 42 AND status = 'paid'`**：第 1、2 列连续命中，而且这批记录在叶子页里**天然已经按 `created_at DESC, id DESC` 排好序**，数据库连内存排序都不用做，顺手摘前 20 条就结束！
3. **❌ 只查 `status = 'paid'`（跳过了最左列 `user_id`）**：就像在“先按姓、再按名”排序的通讯录里找“所有叫‘伟’的人”——不同姓氏底下都有叫“伟”的，分散在整本书各处，**无法直接从树根二分定位**，B-Tree 失效！
4. **⚠️ 黄金列顺序口诀：等值列在前，范围/排序列在后（Equality before Range/Sort）**：
   - 假设你把索引建成了 `(created_at DESC, user_id)`，而查询是 `WHERE user_id = 42 AND created_at > '2026-06-01'`：因为第 1 列是范围查询，在 `created_at > '2026-06-01'` 对应的海量时间片段里，`user_id = 42` 是零散分布的，索引过滤效率暴跌！
   - 反之，建成 `(user_id, status, created_at DESC, id DESC)`，先用等值条件 `user_id = 42 AND status = 'paid'` 瞬间锁定极窄的连续区间，再在区间内直接按 `created_at DESC, id DESC` 顺序扫描——这才是**高并发索引设计的教科书标准**！

> **新手高频误区澄清**：在 SQL 语句里写 `WHERE status = 'paid' AND user_id = 42`（把 `status` 写在前面），**不会导致联合索引 `(user_id, status)` 失效**！PostgreSQL 查询优化器（Planner）足够聪明，会自动重排 `AND` 两侧的等值条件顺序；真正导致失效的是**压根没传最左列 `user_id`**！

---

### 3.3 回表（Heap Fetch）与覆盖索引（`INCLUDE`）+ PostgreSQL 可见性映射揭秘

看清一个非常容易被忽略的二次开销：**回表（Heap Fetch）**。
- 假设我们只建了普通联合索引 `(user_id, status, created_at DESC, id DESC)`，但业务 `SELECT` 还要返回 `amount_cents` 和 `item_sku`。
- 数据库顺着 B-Tree 找到 20 条索引项后，发现叶子页里**没有 `amount_cents` 和 `item_sku`**，于是不得不拿着 20 个 `ctid` 坐标，分别跳回主表堆文件（Heap Table）做 **20 次随机页读取** 把字段捞出来——这就是 **`Index Scan`（索引扫描 + 回表）**。如果一次查 2000 条，就要随机跳回主表 2000 次！

**终极杀招：PostgreSQL 11+ 原生 `INCLUDE` 覆盖索引（Covering Index）！**
```sql
CREATE INDEX idx_lab03_orders_user_status_created_id
ON lab03_orders (user_id, status, created_at DESC, id DESC)
INCLUDE (amount_cents, item_sku);
```
- **它干了什么？** `INCLUDE` 告诉 PostgreSQL：“不要把 `amount_cents` 和 `item_sku` 放进上层根页/分支页参与排序比较，只把它们**顺手抄一份附在最底层的叶子页里**！”
- **两大好处**：
  1. 根页和分支页依然极其苗条，B-Tree 高度不膨胀；
  2. 查询需要的所有 6 个字段（`id, user_id, status, created_at, amount_cents, item_sku`）**100% 全部被索引叶子页覆盖**！数据库连主表堆文件都不用碰一下，直接升级为最顶级的 **`Index Only Scan`（仅索引扫描）**！

#### 架构师级进阶细节：为什么有时建了覆盖索引，`Heap Fetches` 依然不是 0？
还记得上一篇 `03b` 讲的 **MVCC（`xmin` / `xmax`）** 吗？
PostgreSQL 的索引叶子页里**不存事务可见性信息（`xmin` / `xmax`）**！所以数据库光看索引叶子页，原本并不知道“这行数据是不是被别的未提交事务改过、对当前快照是否可见”。
为了解决这个问题，PostgreSQL 为每张主表维护了一张极小的位图——**可见性映射（Visibility Map，简称 VM）**：
- 每当后台 **`Autovacuum`（或你手动执行 `VACUUM ANALYZE`）** 巡检完某个 8KB 主表数据页，确认该页内所有行都对所有活跃事务可见时，就会在 VM 里把该页对应的 bit 标为 `1（all-visible）`；
- 执行 `Index Only Scan` 时，PG 先瞟一眼内存里的 VM：如果该页是 `all-visible`，**直接放行零回表（`Heap Fetches: 0`）**！否则才回主表检查一次 MVCC 可见性。
- 这就是为什么在 `lab03` 里建完覆盖索引后，我们紧跟了一句 `VACUUM ANALYZE lab03_orders`，随后在实测计划里亲眼看到了完美的 **`Heap Fetches: 0`**！

---

### 3.4 零基础逐行解剖 `EXPLAIN (ANALYZE, BUFFERS)`

不要靠“感觉”猜 SQL 快不快，后端调优的唯一语言是**执行计划（Execution Plan）**。记住下面这条诊断金句：
```sql
EXPLAIN (ANALYZE, BUFFERS)
SELECT id, user_id, status, amount_cents, item_sku, created_at
FROM lab03_orders
WHERE user_id = 42 AND status = 'paid'
ORDER BY created_at DESC, id DESC
LIMIT 20;
```
> **⚠️ 生产绝对红线**：`EXPLAIN` 只做估算不执行；而 **`EXPLAIN ANALYZE` 会真实执行这条 SQL**！如果你要诊断 `UPDATE` 或 `DELETE` 语句，**必须**包在 `BEGIN; EXPLAIN (ANALYZE, BUFFERS) DELETE ...; ROLLBACK;` 中，否则线上数据就真被你删光了！

下面直接对比我们在 `lab03` **1,000,000 行真实 Docker PostgreSQL 16** 上跑出来的优化前后执行计划：

#### 优化前（无二级索引）：
```text
Parallel Seq Scan on lab03_orders ...
  Buffers: shared hit=14915 read=10813     <-- 一共扫了 25,728 个 8KB 页 ≈ 201 MB！
Execution Time: 32.39 ms                   <-- 仅本机独占 SSD 缓存下就耗时 32ms，高并发或冷磁盘直接飙到数秒！
```

#### 优化后（`INCLUDE` 联合覆盖索引 + `VACUUM ANALYZE`）：
```text
Limit  (cost=0.42..3.49 rows=20 width=48) (actual time=0.016..0.018 rows=20 loops=1)
  Buffers: shared hit=1 read=3
  ->  Index Only Scan using idx_lab03_orders_user_status_created_id on lab03_orders
        (cost=0.42..5.02 rows=30 width=48) (actual time=0.015..0.017 rows=20 loops=1)
        Index Cond: ((user_id = '42'::bigint) AND (status = 'paid'::text))
        Heap Fetches: 0
        Buffers: shared hit=1 read=3
Planning Time: 0.082 ms
Execution Time: 0.027 ms
```

**一张表教你 5 秒读懂执行计划里的所有核心数字**：

| 计划字段 | 含义（人话解读） | 架构师重点盯什么？ |
| :--- | :--- | :--- |
| **扫描节点类型** | `Index Only Scan`（仅扫索引零回表）> `Index Scan`（扫索引+回表）> `Bitmap Heap Scan`（先扫索引收集一批主表页号做成位图，再按物理页顺序批量回表以减少磁盘随机跳动，适合命中数百~数千行的中等范围查询）> `Seq Scan`（全表扫描） | 大表点查/分页看到 **`Seq Scan`** 或 **`Parallel Seq Scan`** 立刻亮红灯！ |
| **`(cost=0.42..5.02 rows=30)`** | 优化器执行前的**估算代价**（非毫秒）与估算行数 | 对比估算 `rows` 和后面的真实 `actual rows`：若相差 10 倍以上，说明统计信息过时，速跑 **`ANALYZE`**！ |
| **`(actual time=0.015..0.017 rows=20 loops=1)`** | 真实耗时（启动时间..总时间，单位 **ms**）、真实返回行数、循环次数 | 注意 `loops`！若嵌套循环 `loops=10000`，节点真实总耗时 = `actual time × loops`！ |
| **`Buffers: shared hit=1 read=3`** | **全计划最诚实的指标！** `hit` = 命中内存缓冲池页数，`read` = 穿透读磁盘/OS缓存页数（每页 8KB） | **耗时受 CPU/缓存冷热波动，但 `Buffers` 页数永远客观！** 本例从 **25,728 页（201MB）** 暴降到 **4 页（32KB）**，降低 **6432 倍 I/O**！ |
| **`Heap Fetches: 0`** | `Index Only Scan` 期间被迫回主表核对可见性的次数 | 越接近 0 越好；若极大，说明表久未 `VACUUM` 或更新过于频繁 |
| **`Filter` vs `Index Cond`** | `Index Cond` 是直接走 B-Tree 精准定位；`Filter` 是捞出来后再逐行丢弃 | 如果看到 `Rows Removed by Filter: 999980`，说明索引没拦住，全靠蛮力过滤！ |

---

### 3.5 深分页 `OFFSET` 性能雪崩 → 游标分页（Keyset / Seek Pagination）

前端做列表页最习惯传 `?page=22501&pageSize=20`，对应 SQL：
```sql
-- ❌ 传统深分页：翻到第 45 万行之后的 20 条
SELECT id, user_id, status, amount_cents, item_sku, created_at
FROM lab03_orders
WHERE status = 'paid'
ORDER BY created_at DESC, id DESC
LIMIT 20 OFFSET 450000;
```

**为什么即使已经建了完美的覆盖索引 `idx_lab03_orders_status_created_id`，`OFFSET 450000` 依然慢如蜗牛？**
因为 B-Tree 是一棵动态变化的树（随时有新行插入、旧行删除），它**根本不知道“第 450,000 条在哪里”**！PostgreSQL 只能老老实实顺着索引叶子页从第 1 条开始数：数完并扔掉 450,000 条（白白扫描了 **4,210 个数据页 ≈ 33MB**！），才把第 450,001 ~ 450,020 条还给你！如果爬虫把 `page` 传到 `50000`，整台数据库瞬间被拖死！

**生产级破局方案：游标分页（Keyset Pagination / Seek Method）**
既然上一页最后一条记录的排序坐标 `(created_at, id)` 我们已经拿在手里了，下一页直接告诉数据库：“**别从头数了，直接用 B-Tree 二分跳到 `(created_at, id) < ($2, $3)` 后面拿 20 条！**”

```sql
-- ✅ 游标分页（PostgreSQL 原生支持行值元组比较！）
SELECT id, user_id, status, amount_cents, item_sku, created_at
FROM lab03_orders
WHERE status = $1
  AND (created_at, id) < ($2, $3)
ORDER BY created_at DESC, id DESC
LIMIT 20;
```

```mermaid
flowchart LR
    subgraph Bad["❌ OFFSET 450000（O(offset) 越翻越慢）"]
        O1["从叶子页第 1 行开始"] --> O2["逐条扫描并扔掉前 450,000 行<br/>（读 4,210 个页 / 耗时 55.67ms）"] --> O3["取出最后 20 行"]
    end
    subgraph Good["✅ Keyset 游标分页（O(log N) 恒定亚毫秒）"]
        K1["带上一页末尾 (created_at, id)"] --> K2["B-Tree 3 步直接二分定位起点<br/>（仅读 5 个页 / 耗时 0.04ms）"] --> K3["顺链表直取 20 行"]
    end

    style O2 fill:#fce8e6,stroke:#d93025
    style K2 fill:#e6f4ea,stroke:#1e8e3e
```

**落地游标分页必须守住的 2 个工程细节**（详见 [benchmark.go](./labs/lab03-pg-million-rows-and-redis/internal/pgbench/benchmark.go#L52-L79)）：
1. **必须加唯一主键 `id` 做平局打破者（Tie-Breaker）**：高并发下同一微秒内可能诞生多笔 `created_at` 相同的订单。如果你只用 `WHERE created_at < $2`，相同时间戳的订单会被**静默漏掉**！必须用复合条件 `(created_at, id) < ($2, $3)`，并确保索引尾部包含 `(created_at DESC, id DESC)`。
2. **用 Base64URL 封装不透明游标（Opaque Cursor）**：就像 GitHub / Stripe / Twitter API 的 `next_cursor`，后端把 `{t, id}` 编码为字符串发给前端，前端翻下一页原样回传，避免把数据库内部字段结构耦合死在前端代码里。
3. **顺便附赠的红利**：在不断有新订单插入的实时信息流里，`OFFSET` 翻页会出现**上一页末尾重复出现在下一页开头**的漂移 Bug；而 Keyset 游标分页锚定了绝对坐标，**天生零漂移、零重复**！

---

### 3.6 百万级大表三大隐形杀手：`COUNT(*)`、大结果集 OOM 与 `pg_stat_statements`

#### 杀手 1：为什么大表 `SELECT COUNT(*)` 很慢？怎么破？
很多前端页码组件动不动要求后端返回 `total: 1000000`。但在 PostgreSQL 里，因为 MVCC 多版本机制，不同事务同时刻看到的“有效行数”可能不同，PG **无法在表头存一个全局精确计数器**——每次 `SELECT COUNT(*)` 都必须实打实扫描整张表或整个索引！
- **百万行实测（`lab03`）**：精确 `COUNT(*)` 耗时 `20 ~ 25ms`（在千万行/带 `WHERE` 过滤表上动辄数秒），而估算仅需 `1.5ms`（且大表规模无论涨到 1 亿行依然恒定）。
- **架构师 3 级替代方案**：
  1. **系统表毫秒估算**（适合后台看板/总览）：`SELECT reltuples::bigint FROM pg_class WHERE oid = 'lab03_orders'::regclass;`（由 `ANALYZE`/`VACUUM` 定期刷新，误差通常在 1%~5%）；
  2. **产品交互降级（推荐！）**：移动端/电商搜索直接采用“加载更多 / 游标翻页”，或限制只查 `LIMIT 1001` 展示“超过 1000 条”；
  3. **独立汇总表 / Redis 计数器**：确实需要强精确展示的局部统计（如某用户待支付订单数），在写入订单的同一事务里维护 `user_order_stats` 小表。

#### 杀手 2：大结果集全拉内存引发 Go 进程 OOMKill
在做财务对账导出或离线统计时，千万不要写：
```go
// ❌ 致命反模式：一次性把 50 万行全部 CollectRows 进切片，内存瞬间暴涨数百 MB 触发 OOMKill！
rows, _ := pool.Query(ctx, "SELECT * FROM lab03_orders WHERE status = 'paid'")
all, _ := pgx.CollectRows(rows, pgx.RowToStructByName[OrderRow])
```
也不要用一条单一超长事务挂着 `pgx.Rows` 慢慢跑 30 分钟（会长时间占用连接池并产生长快照阻挡 `Autovacuum`！）。
- **✅ 正确工程模式（见 `StreamOrdersKeysetBatches`）**：用 **游标分页按固定批次（如每批 500 ~ 2000 行）短查询流式拉取并处理**。每批耗时仅 1~2ms，连接即用即还，Go 内存占用恒定在 **`O(batchSize)`**！

#### 杀手 3：线上变慢怎么第一时间抓住元凶？`pg_stat_statements` 实战
我们在 M2-T1 的 `infra/docker-compose.yml` 里已经为你预加载了 PostgreSQL 生产标配扩展 **`pg_stat_statements`**（通过 `shared_preload_libraries=pg_stat_statements`）。它会在数据库内核里自动把结构相同、参数不同的 SQL 归一化为模板指纹（如 `WHERE status = $1`），持续统计：
- `calls`：调用次数
- `mean_exec_time`：单次平均耗时（抓**单次巨慢 SQL**）
- `total_exec_time`：累计总耗时（抓**“单次 20ms 但每秒调 500 次”的高频 CPU 吸血鬼**——线上故障一半都是这类 SQL 造成的！）

```sql
-- 线上慢接口排障必备 Top 10 慢 SQL 查询（按累计总耗时排序）
SELECT calls,
       round(mean_exec_time::numeric, 2) AS mean_ms,
       round(total_exec_time::numeric, 2) AS total_ms,
       rows,
       left(query, 100) AS query_sample
FROM pg_stat_statements
ORDER BY total_exec_time DESC
LIMIT 10;
```

---

## 4. 高发踩坑与反模式（红黑榜：7 大索引失效 & 线上事故雷区）

### 坑 1：在索引列上套函数或算术运算（索引瞬间失效！）
- **❌ 错误写法**：
  ```sql
  -- B-Tree 存的是原始 user_id 和 created_at，不是运算后的结果，优化器被迫全表扫描！
  SELECT * FROM lab03_orders WHERE user_id + 0 = 42;
  SELECT * FROM lab03_orders WHERE DATE(created_at) = '2026-05-01';
  ```
- **✅ 正确写法**（保持索引列“裸奔”，把计算挪到常量一侧，或建表达式索引）：
  ```sql
  SELECT * FROM lab03_orders WHERE user_id = 42;
  SELECT * FROM lab03_orders
  WHERE created_at >= '2026-05-01 00:00:00+00'
    AND created_at <  '2026-05-02 00:00:00+00';
  ```

### 坑 2：前导通配符模糊匹配 `LIKE '%keyword%'`
- **❌ 错误写法**：`WHERE item_sku LIKE '%0042'`（B-Tree 按字符串从左到右字典序排列，左边未知就无法二分定位，必全表扫描）。
- **✅ 正确写法**：
  - 前缀匹配 `LIKE 'SKU-0042%'` 可正常命中 B-Tree（如果数据库字符排序规则不是 `C Locale`，建索引时加上操作符类 `text_pattern_ops` 即可支持前缀索引）；
  - 确实需要中缀/全文模糊搜索时，使用 PostgreSQL 原生 **`pg_trgm`（三元组切片扩展，把字符串拆成连续 3 字符碎片）+ GIN 索引（Generalized Inverted Index，倒排索引，类似一本书末尾按关键词反查页码的索引）**，或原生全文检索 `tsvector`（词干分词向量）。

### 坑 3：低基数列（Low Cardinality，指这一列里不重复的取值非常少，如只有 3 种状态的 `status` 或只有 true/false 的 `is_deleted`）盲目建单列 B-Tree
- **❌ 错误写法**：给只有 `paid(60%) / pending(20%) / cancelled(20%)` 3 个值的 `status` 建单列索引，然后查 `WHERE status = 'paid'`。优化器一算要回表捞 60% 的行，比直接顺序全表扫描还慢，于是**直接弃用索引**！
- **✅ 正确写法**：
  - 要么作为高选择性联合索引的一部分（如 `(user_id, status, created_at DESC)`）；
  - 如果业务只关心占比极小的那部分数据（例如只占 1% 的 `pending` 待处理订单），用 PostgreSQL 杀手锏——**部分索引（Partial Index）**：
    ```sql
    CREATE INDEX idx_orders_pending_only
    ON lab03_orders (created_at DESC)
    WHERE status = 'pending';
    ```
    索引体积骤减 **99%**，写入开销几乎为零，查询快到飞起！

### 坑 4：线上高峰期直接跑裸 `CREATE INDEX`（锁死整张表写入！）
- **❌ 错误写法**：
  ```sql
  -- 裸 CREATE INDEX 在建索引期间会持有 SHARE 锁，阻塞全表所有 INSERT / UPDATE / DELETE！
  -- 百万/千万级大表建索引要几十秒，全站下单接口直接超时雪崩！
  CREATE INDEX idx_orders_user ON lab03_orders (user_id);
  ```
- **✅ 正确写法**：
  ```sql
  -- 生产环境给大表加索引，铁律必须带 CONCURRENTLY（不阻塞并发读写）！
  CREATE INDEX CONCURRENTLY idx_orders_user ON lab03_orders (user_id);
  ```
  > **注意**：`CREATE INDEX CONCURRENTLY` 不能放在 `BEGIN ... COMMIT` 事务块内执行；如果中途失败会留下 `INVALID` 状态索引，排查后需 `DROP INDEX CONCURRENTLY` 重建。

### 坑 5：索引建越多越好？（写放大陷阱）
- 每多建 1 个二级索引，表上每一次 `INSERT` / `DELETE` 及涉及索引列的 `UPDATE`，都必须同步修改所有对应 B-Tree 并多写大量 WAL 日志，还挤压内存 `Shared Buffers`！
- **架构经验值**：核心高频写表（订单、流水）的二级索引通常控制在 **3 ~ 5 个以内**，定期通过 `pg_stat_user_indexes`（查看 `idx_scan = 0`）清理从未被使用过的僵尸索引。

---

## 5. 架构权衡与 AI 代码审计提示

### 5.1 没有银弹：分页方案与索引策略选型权衡

| 维度 | 传统 `OFFSET / LIMIT` | 游标分页（Keyset Pagination） |
| :--- | :--- | :--- |
| **适用场景** | 内部低频运营后台、数据总量确定且很小（< 1 万行）、强需求“直接跳到第 17 页” | 所有面向 C 端的列表、订单流水、信息流、API 开放接口、批量同步导出 |
| **深页性能** | `O(offset)` 线性恶化，深页必拖垮 DB | `O(log N)` 恒定亚毫秒，100 万页也一样快 |
| **并发写入稳定性** | 有新数据插入时会出现重复/漏项漂移 | 绝对坐标锚定，天然零漂移 |
| **代价与妥协** | 必须配合最大翻页深度限制（如最多允许翻前 100 页） | 不支持随机跳转到任意页码（只能上一页/下一页） |

### 5.2 AI 生成代码审查哨兵
> 如果你让 AI 帮你写 Go 列表查询接口、SQL 或数据库迁移脚本，它最常犯的 4 个隐蔽生产错误是：
> 1. **默认一律生成 `LIMIT $1 OFFSET $2` + 顺手再来一条 `SELECT COUNT(*)`**：只要是面向用户的订单/日志/消息列表，立刻打回，要求改为 **Keyset 游标分页 `(created_at, id) < ($2, $3)`** 并去掉无谓的精确 `COUNT(*)`！
> 2. **写 `SELECT *` 破坏覆盖索引**：即使你精心建了 `INCLUDE` 覆盖索引，AI 随手一句 `SELECT *` 把 100KB 的 `payload`/`body` 大字段也捞进来，瞬间把 `Index Only Scan` 打回 `Index Scan` 频繁回表，还撑爆网络带宽！
> 3. **迁移脚本里给已有大表写裸 `CREATE INDEX` 漏写 `CONCURRENTLY`**：大表上线发布直接锁死业务写入！
> 4. **给大表全量导出写出 `pgx.CollectRows` 一次性加载**：审代码时凡看到没带 `LIMIT` 的 `SELECT`，立刻追问“如果表里有 100 万行，Go 进程内存会不会 OOM？”

---

## 6. 动手实验（Hands-on）

完整可运行代码与 100 万行自动化压测对比程序已就绪：
- 实验目录：[labs/lab03-pg-million-rows-and-redis/README.md](./labs/lab03-pg-million-rows-and-redis/README.md)
- 核心代码：[internal/pgbench/benchmark.go](./labs/lab03-pg-million-rows-and-redis/internal/pgbench/benchmark.go)

**操作步骤（Windows PowerShell）**：
```powershell
# 1. 启动 PostgreSQL 16 + Redis 7（如已启动可跳过）
Set-Location e:\workspace\golangExpert\infra
docker compose --profile core up -d

# 2. 运行百万行大表索引覆盖扫描、深分页与慢查询诊断实验
Set-Location e:\workspace\golangExpert\docs\02-backend-engineering\labs\lab03-pg-million-rows-and-redis
go run ./cmd/lab03 --mode=pg --rows=1000000
```

**预期实测现象（验收标准）**：
1. 场景 A：优化前 `Parallel Seq Scan` 读取约 **25,000+ 个数据页**；建 `INCLUDE` 联合覆盖索引并 `VACUUM ANALYZE` 后，切换为 `Index Only Scan` + **`Heap Fetches: 0`**，仅读 **4 个数据页**，耗时从几十毫秒降至 **~0.03 ms**（加速 **600 ~ 1200 倍**）。
2. 场景 B：同样翻到第 **450,000 行** 且结果完全一致，`OFFSET 450000` 耗时 ~50ms（读 4200+ 页），而 Keyset 游标分页仅 **0.04 ms**（加速 **1400 倍**）。
3. 场景 E：`pg_stat_statements` 准确输出刚才执行的 Top 慢查询榜单。

---

## 7. 思考题与自测（Check Your Understanding）

1. **原理题**：某表有联合索引 `(user_id, created_at DESC)`，研发写了一条查询 `SELECT id, amount_cents FROM orders WHERE user_id = 42 ORDER BY created_at DESC LIMIT 20`，用 `EXPLAIN (ANALYZE, BUFFERS)` 发现走了 `Index Scan` 但耗时依然偏高，且 `Buffers: shared read=18`。如果把索引改成 `(user_id, created_at DESC) INCLUDE (amount_cents)`，**刚建完索引立刻查询却发现 `Heap Fetches: 20`**，为什么没有变成 `0`？怎么解决？
2. **架构权衡题**：产品经理坚持要在 500 万行的订单列表底部放一个“跳到第 N 页”的页码条。作为后端架构师，你既不能让数据库被深分页打崩，又要给产品一个可落地的折中方案，你会提出哪 2 种务实解法？
3. **排障题**：通过 `pg_stat_statements` 发现两条 SQL：SQL-A 单次平均耗时 `800ms`，每天调用 `10 次`（总计 8 秒）；SQL-B 单次平均耗时 `18ms`，每秒调用 `400 次`（每分钟总计 432 秒 CPU）。线上数据库 CPU 持续 95% 告警，你应该优先优化哪一条？为什么？

<details>
<summary>点击展开：架构师参考分析思路（建议先独立思考 3 分钟再看）</summary>

1. **参考思路 1**：PostgreSQL 的索引叶子页不存 MVCC 事务可见性（`xmin/xmax`），`Index Only Scan` 依赖主表的 **Visibility Map（可见性映射）** 判断数据页是否“全员可见（all-visible）”。刚灌库或频繁更新后、还没来得及跑 `VACUUM` 时，VM 尚未标记这些页，所以 PG 仍需回主表核对 20 次可见性（`Heap Fetches: 20`）。执行 `VACUUM ANALYZE orders`（或合理调优 `Autovacuum` 阈值）刷新 VM 后，`Heap Fetches` 就会归零。
2. **参考思路 2**：
   - **解法一（限制最大可跳页数 + 延迟关联）**：和产品对齐真实用户几乎不会手动翻过第 100 页（像 Google/淘宝那样限制最多翻前 50~100 页，想找更早的订单请用时间范围/关键词筛选）；若必须在可控深度内跳页，也可用“子查询仅走覆盖索引取 20 个 `id`，外层再 `JOIN` 主表捞大字段”的**延迟关联（Deferred Join）**减少回表量。
   - **解法二（默认游标翻页 + 异步导出）**：普通浏览强制使用 Keyset 游标分页（“上一页 / 下一页”），需要查半年历史全量数据走异步导出任务（后台游标分批流式写 CSV/Excel 传对象存储）。
3. **参考思路 3**：**毫无疑问优先优化 SQL-B！** 线上拖垮数据库的头号杀手通常是按 **`total_exec_time`（总耗时占比）** 排第一的高频中等慢查询：SQL-B 每秒吃掉 `0.018s × 400 = 7.2` 个完整 CPU 核的计算时间，直接打满 8 核数据库！把 SQL-B 从 18ms 优化到 0.3ms，CPU 立刻从 95% 跌回 10%。SQL-A 只适合在解决燃眉之急后再单独治理（防止阻塞单次用户请求或报表超时）。

</details>
