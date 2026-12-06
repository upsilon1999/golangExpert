# 04a — Redis 底层架构、`go-redis/v9` 工程化与高并发缓存三大灾难防御

> **所属阶段**：Stage 2B（下）— Redis 高并发缓存架构实战  
> **建议学习时长**：3.5 ~ 4.5 小时  
> **前置阅读**：
> - [03c — PostgreSQL 百万级大表索引内核、执行计划解剖与慢查询调优专项](./03c-postgresql-indexing-and-slow-query-tuning.md)
> - [07 — 共享内存竞态与 `sync` 并发原语](../01-go-internals/07-sync-primitives-and-memory-model.md)  
> **下一篇**：[04b — 生产级安全鉴权：密码慢哈希、JWT 双 Token 轮转吊销、RBAC 与 Web 安全防线](./04b-jwt-rbac-and-web-security.md)  
> **配套实验**：[Mini-Lab 3 — PostgreSQL 百万级大表调优 + Redis 缓存三防 + JWT/RBAC 安全鉴权实战](./labs/lab03-pg-million-rows-and-redis/README.md)

---

## 1. 学习目标（学完本篇你能做到什么？）

- [ ] 能够讲清 Redis **“纯内存 + 单线程命令执行 + I/O 多路复用”** 为什么能扛住 10 万 QPS，并能反推出为什么一条 `KEYS *` 或一个 BigKey 会把整台 Redis 瞬间打卡。
- [ ] 能够根据业务场景精准选择 Redis 五大核心数据结构（`String` / `Hash` / `List` / `Set` / `ZSet`），并能编写生产级 `go-redis/v9` 客户端（含超时护栏、`redis.Nil` 区分与 `Pipeline` 批量减 RTT）。
- [ ] 能够画出 **Cache-Aside（旁路缓存）** 读写流程，并用并发交错时序图推导清楚“为什么写操作要**先更新 DB、再删除缓存**”，而不是先删缓存或直接覆盖写缓存。
- [ ] 能够彻底分清 **缓存穿透（Penetration）、缓存击穿（Breakdown）、缓存雪崩（Avalanche）** 的不同成因，并写出生产级三防代码（空值占位符 + `singleflight` 合并回源 + TTL 随机抖动），在本地 Docker Redis 中亲眼量化验证防穿透与防击穿效果。

---

## 2. TS / Python 心智对照（为什么不能只用 Go 进程里的 `map` 做缓存？）

> **一句话建立直觉**：做前端或单体脚本时，你可能习惯在进程内存里建一个 `const cache = new Map()` 或 Stage 1 写的并发 LRU Cache。但一旦后端部署了 **3 台 Go 服务实例** 做负载均衡：
> 1. 实例 A 把商品价格改成了 99 元并清掉了自己内存里的旧缓存，**实例 B 和 C 内存里依然存着过期的 199 元**！
> 2. 每次上线发版重启 Go 进程，进程内缓存瞬间清空归零，流量直接把 PostgreSQL 打垮！  
> **Redis** 就是一台独立部署、所有 Go 实例共享的**超高速分布式内存状态中心**——而且最令前端同学亲切的是：它的核心引擎模型和 **Node.js 的单线程 Event Loop + 非阻塞 I/O 多路复用**如出一辙！

| 缓存与状态维度 | 前端 / 单进程内存缓存（JS `Map` / Go LRU） | 分布式内存引擎（Redis 7 + `go-redis/v9`） |
| :--- | :--- | :--- |
| **共享范围** | 仅限当前单个进程，多实例间数据天然分裂 | **所有后端服务副本共享同一份热状态视图**，重启业务进程不丢缓存 |
| **并发执行模型** | Go 多协程访问 `map` 必须自己加 `sync.Mutex` | **单线程按序执行命令**，单条命令（如 `INCR`、`SET NX`）天生原子无锁竞争 |
| **访问耗时量级** | 纳秒级（进程内直接读内存） | **亚毫秒级（0.2 ~ 1 ms，一次内网 TCP RTT）**，比磁盘数据库复杂查询快 10 ~ 100 倍 |
| **容量与淘汰** | 吃业务进程堆内存，容易拖垮 Go GC 或 OOM | 独立内存配额（如 `maxmemory 512mb`）+ 内置 **LRU/LFU 自动淘汰策略** + 键级 **TTL 自动过期** |
| **能力边界** | 只能做简单键值存取 | 原生提供计数器、排行榜（`ZSet`）、去重集合（`Set`）、分布式锁、Lua 原子脚本（Stage 3 秒杀核心！） |

---

## 3. 核心原理深度剖析

### 3.1 为什么“单线程”的 Redis 反而能扛住 10 万 QPS？

很多刚接触后端的同学第一反应是困惑：“现在服务器都是 16 核 32 核，Redis 核心执行命令竟然只用 1 个线程，岂不是很慢？”
恰恰相反，Redis 快到离谱靠的是三大底层基因：
1. **100% 纯内存操作**：内存读写是纳秒级（比机械盘快十万倍，比 SSD 也快百倍），Redis 的性能瓶颈几乎从来不是 CPU，而是**内存带宽与网络 I/O**。
2. **单线程执行命令 = 零锁竞争 + 零线程上下文切换**：多核多线程访问共享内存数据结构时，光加解锁（Mutex）和跨核缓存行同步就会吃掉巨额开销；Redis 干脆让 1 个主线程专心把所有命令排队一个个极速干完，代码极简且**每条单命令天然具备原子性**！
3. **I/O 多路复用（I/O Multiplexing，Linux `epoll`）**：和 Node.js / Go `netpoller` 一样，Redis 用 1 个事件循环同时监听成千上万条客户端 TCP Socket，谁有数据到达就立刻处理谁，绝不傻等某一个慢客户端。

> **进阶辟谣（Redis 6.0+ 多线程 I/O）**：Redis 6.0 以后确实引入了多线程，但它**仅仅用于并发读取 Socket 网络字节流和把响应写回 Socket（Network I/O Threads）**，真正操作内存数据结构执行命令的**核心主线程依然是单线程**！

```mermaid
flowchart LR
    C1["Go 实例 1 (连接池)"] --> Mux["I/O 多路复用 (epoll)<br/>+ 可选多线程网络读写"]
    C2["Go 实例 2 (连接池)"] --> Mux
    C3["Go 实例 3 (连接池)"] --> Mux
    Mux --> Queue["命令事件队列"]
    Queue --> Main["Redis 核心单线程引擎<br/>纯内存顺序原子执行（微秒级）"]
    Main --> Mem[("内存数据结构<br/>String / Hash / List / Set / ZSet")]

    style Main fill:#e8f0fe,stroke:#1967d2
    style Mem fill:#e6f4ea,stroke:#1e8e3e
```

**立刻推出一条保命的架构推论（红线！）**：
既然核心主线程是单线程排队干活，如果某个研发在线上执行了一条耗时 **500ms 的慢命令**（例如 `KEYS *` 扫描 1000 万个 Key，或者一次性 `HGETALL` 一个装了 50 万个字段的 **BigKey**），这 500ms 内**全站所有其他用户的登录、下单、查缓存请求都会被迫在队列里全部卡死超时**！这和在 Node.js 主线程里写了一个同步 `while` 死循环阻塞 Event Loop 是**一模一样的灾难**！

---

### 3.2 五大核心数据结构选型速查 + 持久化与淘汰策略扫盲

不要只会拿 Redis 当 `GET / SET` 存大段 JSON 字符串！用对数据结构能省 80% 内存和带宽：

| 数据结构 | 底层直觉类比 | 典型命令 | 后端黄金实战场景 |
| :--- | :--- | :--- | :--- |
| **`String`** | JS 的 `string` / `number` | `GET` / `SET k v EX 300` / `INCR` / `SET k v NX EX 10` | 缓存序列化对象、JWT 吊销黑名单、计数器/防刷限流、分布式锁（`NX` = 不存在才写入） |
| **`Hash`** | JS 的扁平对象 `Record<string, string>` | `HGET` / `HSET` / `HINCRBY` / `HMGET` | 需频繁修改其中**某 1 个字段**的对象（如购物车增减单品数量、商品多维统计），免去反序列化整个 JSON |
| **`List`** | 双向链表队列 | `LPUSH` / `RPOP` / `LRANGE` / `BRPOP` | 轻量级队列、最新动态时间轴（配合 `LTRIM` 严控最大长度防变 BigKey） |
| **`Set`** | 无序去重集合（JS `Set`） | `SADD` / `SISMEMBER` / `SINTER` / `SCARD` | 点赞/抽奖去重、标签交集（共同关注） |
| **`ZSet`（有序集合）** | 带分值 `score` 自动排序的 `Set` | `ZADD` / `ZREVRANGE` / `ZRANGEBYSCORE` | **实时热销排行榜**、按时间戳作 `score` 的**延时任务队列**、**滑动窗口限流** |

#### 零基础 60 秒扫盲：持久化（RDB vs AOF）与内存淘汰策略（Eviction Policy）
- **持久化（Persistence，防止 Redis 重启数据全空）**：
  - **RDB（Redis Database，内存快照）**：每隔一段时间把内存全量拍一张二进制压缩照片存磁盘。**优点**：文件小、重启恢复极快；**缺点**：两次快照之间宕机会丢几分钟数据。
  - **AOF（Append Only File，追加命令日志）**：类似 PostgreSQL 的 WAL，每执行一条写命令就顺序追加到日志文件末尾（通常配 `appendfsync everysec`，最多丢 1 秒数据）。生产环境常开启 **RDB + AOF 混合持久化**。
- **内存淘汰策略（`maxmemory-policy`，当内存写满 `maxmemory` 上限时怎么办？）**：
  - **纯缓存实例**（丢了可以从 DB 重建）：配 **`allkeys-lru`**（LRU = Least Recently Used，自动踢掉**最近最久没被访问**的 Key）或 `allkeys-lfu`（LFU = Least Frequently Used，踢掉**访问频次最低**的 Key）。
  - **既当缓存又存重要状态（如分布式锁、JWT Refresh 白名单、秒杀库存）**：**绝不能配 `allkeys-lru`**（否则会把登录态或扣一半的库存给误删了！），应当**缓存与业务状态分库/分实例隔离**，状态实例配 **`noeviction`**（内存满时宁可报错告警也绝不静默删数据）或 **`volatile-lru`**（仅淘汰带过期时间的缓存 Key）！

---

### 3.3 `go-redis/v9` 生产级客户端与 Pipeline（管道）批量加速

看一眼 [client.go](./labs/lab03-pg-million-rows-and-redis/internal/cache/client.go) 的生产初始化规范：
```go
rdb := redis.NewClient(&redis.Options{
    Addr:         addr,
    PoolSize:     30,              // 连接池大小，通常与 Go 实例并发度匹配
    MinIdleConns: 5,               // 保持少量热连接，避免冷启动首请求握手抖动
    DialTimeout:  2 * time.Second, // 建连超时
    ReadTimeout:  1 * time.Second, // 读超时：Redis 本该亚毫秒返回，超过 1 秒说明异常，快失败防拖垮 Go 协程！
    WriteTimeout: 1 * time.Second,
    PoolTimeout:  2 * time.Second, // 等不到空闲连接时快失败
})
```

#### 必知工程细节 1：`redis.Nil` 不是错误！
当 Key 不存在时，`rdb.Get(ctx, key).Result()` 会返回哨兵错误 **`redis.Nil`**。
- `errors.Is(err, redis.Nil)` → **正常缓存未命中（Cache Miss）**，走回源 DB 逻辑；
- 其他 `err != nil`（如 `context deadline exceeded`、连接断开）→ **Redis 基础设施故障**！记录告警日志后，核心读接口可优雅降级查 DB（配合限流防止 DB 被打垮），绝不能让缓存挂了导致整个商品详情页白屏！

#### 必知工程细节 2：用 `Pipeline`（管道）消灭 N 次网络往返（RTT）
假设你要批量预热 100 个商品缓存：
- **❌ 逐条 `for` 循环调 `rdb.Set(...)`**：每次都要发包 → 等 Redis 处理 → 收回包，100 次就是 **100 个网络 RTT**（内网哪怕 0.5ms 也要 50ms，跨机房直接 200ms+）！
- **✅ `rdb.Pipeline()`**（完整代码见 [product_cache.go](./labs/lab03-pg-million-rows-and-redis/internal/cache/product_cache.go#L79-L93)）：客户端把 100 条 `SET` 打包成 **1 个 TCP 大包** 发过去，Redis 连续算完打包返回——**100 次 RTT 骤降为 1 次 RTT**！

```mermaid
sequenceDiagram
    participant Go as Go 服务
    participant R as Redis 7

    Note over Go,R: ❌ 逐条 SET（N 次网络往返 RTT，耗时线性累加）
    Go->>R: SET product:1 ...
    R-->>Go: OK (RTT #1)
    Go->>R: SET product:2 ...
    R-->>Go: OK (RTT #2)
    Go->>R: SET product:3 ...
    R-->>Go: OK (RTT #3)

    Note over Go,R: ✅ Pipeline 管道批量（100 条打包成 1 次 RTT！）
    Go->>R: [SET product:1, SET product:2, ..., SET product:100]
    R-->>Go: [OK, OK, ..., OK] (仅 1 次 RTT！)
```

  > **重要边界提醒**：`Pipeline` 只是网络打包优化，**不是原子事务**（执行过程中其他客户端的命令可以插队）；需要多条命令原子执行时，请用 Stage 3 的 **Lua 脚本**！

---

### 3.4 Cache-Aside（旁路缓存）模式与双写一致性深剖

工业界 **90% 以上**的业务缓存采用的是 **Cache-Aside（旁路缓存）** 模式——应用代码亲自协调 Redis 和数据库：
- **读流程**：先读 Redis → 命中直接返回；未命中则读 PostgreSQL → 回写 Redis（带 TTL）→ 返回。
- **写流程（黄金铁律）**：**先更新 PostgreSQL 数据库，再删除（Invalidate）Redis 缓存！**

#### 灵魂拷问：为什么不“先删缓存再改 DB”？为什么不“改 DB 后直接写新缓存”？

很多初学者写更新接口时，凭直觉会写出这两种**并发必出脏数据**的方案：

1. **❌ 为什么不“先删缓存，再更新 DB”？**
   - 协程 A 刚删完缓存，还没来得及提交 DB 新价格（99 元）；
   - 此时并发读请求 B 进来，发现缓存空了，立刻去 DB 读到**旧价格（199 元）**并写回 Redis；
   - 随后协程 A 把 DB 改成了 99 元——结果 **DB 是 99 元，Redis 里永久躺着脏数据 199 元**，直到 TTL 过期！
2. **❌ 为什么不“更新 DB 后，直接把新值 SET 进缓存”？**
   - 第一，**写写并发乱序覆盖**：协程 A 改价格为 99 元、协程 B 紧接着改价格为 88 元（DB 最终落盘 88 元）；但如果网络略微抖动，协程 B 先写完缓存 88 元，协程 A 慢半拍把 99 元覆盖写进缓存——**DB 是 88，Redis 永远是旧值 99**！
   - 第二，**浪费内存（Lazy Loading 原则）**：很多写完的数据根本没人读，删除缓存让真正有人读的时候再按需加载（且适合多表聚合复杂对象）。

```mermaid
sequenceDiagram
    participant W as 写请求 A (改价 199→99)
    participant R as 并发读请求 B
    participant DB as PostgreSQL (真相源)
    participant Cache as Redis 缓存

    Note over W,Cache: ✅ 正确顺序：先更新 DB，再删除缓存（DEL）
    W->>DB: 1. UPDATE products SET price = 99 WHERE id = 1001 (COMMIT)
    W->>Cache: 2. DEL lab03:product:1001
    R->>Cache: 3. GET lab03:product:1001 → Miss
    R->>DB: 4. SELECT price FROM products WHERE id = 1001 → 99
    R->>Cache: 5. SET lab03:product:1001 = 99 (EX 300+jitter)
```

> **架构师诚实权衡（没有 100% 免费的强一致）**：即便用“先更新 DB，再删缓存”，在极端微秒级时序下（读请求刚从 DB 读出旧值被 GC 卡顿 2 秒，期间写请求改完 DB 并删完缓存，读请求醒来把旧值写进 Redis），仍存在极小概率短暂不一致。因此生产必须叠加两道护栏：
> 1. **任何缓存 Key 都必须设置合理的过期时间 TTL**（最终一致性兜底）；
> 2. 若删缓存那一步因网络抖动失败，对一致性敏感的核心业务可通过消息队列异步重试删除（或订阅 DB Binlog/WAL 异步失效，Stage 3 会深入讲）。

---

### 3.5 高并发缓存三大灾难全景攻防（穿透 / 击穿 / 雪崩）

这三个名词名字极像，面试和线上故障极高频！一张对比表彻底分清它们的**作案手法**与**精准解药**：

| 灾难名称 | 一句话定性（别再混了！） | 案发现场长什么样？ | 生产级防御组合拳 |
| :--- | :--- | :--- | :--- |
| **1. 缓存穿透<br/>（Penetration）** | **查不存在的数据**（Redis 没有，DB 也没有） | 黑客/Bug 疯狂请求 `id=-999` 或随机不存在的 UUID，每次都穿透缓存直打 DB | ① 入口参数校验（拒掉 `id <= 0` 等非法输入）<br/>② **空值占位符（`"__NULL__"` + 短 TTL 30s）**<br/>③ 海量随机恶意 ID 场景前置 **布隆过滤器（Bloom Filter）** |
| **2. 缓存击穿<br/>（Breakdown）** | **1 个超级热点 Key 突然过期** | 顶流明星发微博 / 秒杀爆款商品 `id=1001` 缓存到期瞬间，**2000 个并发**同时判定 Miss 冲向 DB（惊群效应 Cache Stampede） | ① 进程内 **`golang.org/x/sync/singleflight`**（把 N 次并发回源合并为 **1 次**！）<br/>② 超高并发多副本可加分布式互斥锁或**逻辑过期 + 异步续期** |
| **3. 缓存雪崩<br/>（Avalanche）** | **大批 Key 同一秒集体过期**（或 Redis 整机宕机） | 凌晨批量把 10 万个商品按固定 `TTL = 1 小时` 预热进 Redis，1 小时整点全部同时过期，DB 瞬间窒息 | ① **TTL 叠加随机抖动**（如 `5m + rand(0, 60s)` 错峰过期）<br/>② Redis 哨兵/集群高可用防单点宕机<br/>③ 业务层限流/熔断降级保住 DB 底盘 |

> **零基础 30 秒看懂什么是布隆过滤器（Bloom Filter）？**  
> 如果黑客每次都换一个全新的随机不存在 UUID（如 `uuid-1`, `uuid-2`, ..., `uuid-10000000`），光靠“空值占位符”会把 Redis 内存写爆！**布隆过滤器**是一块极紧凑的二进制位数组（Bit Array）+ 多个哈希函数：把 DB 里所有真实存在的 ID 映射进去打上 `1` 标记（存 **1 亿个 ID 仅需 ~120MB 内存**）。请求进来先问布隆过滤器：
> - 它说 **“不存在”** → **100% 绝对不存在**，直接拦截拒之门外，保护 Redis 和 DB！
> - 它说 **“可能存在”** → 允许放行查缓存/DB（存在极小概率如 1% 的**误判率**，但不影响正确性，唯一代价是不支持直接删除元素）。

```mermaid
flowchart TD
    Req["200 并发请求 GET /products/1001"] --> CheckCache{"Step 1: 查 Redis"}
    CheckCache -- "命中正常 JSON" --> ReturnOK["直接返回商品（< 1ms）"]
    CheckCache -- "命中空值占位 '__NULL__'" --> Return404["拦截穿透！直接返回 404（保护 DB）"]
    CheckCache -- "Cache Miss（未命中）" --> SF["Step 2: 进入 singleflight.Group.Do(key)<br/>200 个并发只放行 1 个代表去查 DB！"]
    SF --> DB["Step 3: 仅 1 次查询 PostgreSQL<br/>（使用 WithoutCancel + 3s 独立超时）"]
    DB -- "DB 查到商品" --> WriteVal["回写 Redis（TTL = 5m + 随机抖动防雪崩）"] --> CopyRet["返回结构体值拷贝给全部 200 协程"]
    DB -- "DB 返回 ErrNotFound" --> WriteNull["回写 Redis '__NULL__'（短 TTL 30s + 抖动防穿透）"] --> Return404

    style SF fill:#e8f0fe,stroke:#1967d2
    style Return404 fill:#e6f4ea,stroke:#1e8e3e
```

#### 深度解剖：生产级 `singleflight` 代码里的 2 个“魔鬼级架构细节”！
翻开我们在 `lab03` 中落地的 [GetProductProtected](./labs/lab03-pg-million-rows-and-redis/internal/cache/product_cache.go#L161-L206)，盯紧下面两行大多数网上教程（和 AI！）都会写错的代码：

```go
v, err, _ := s.sfGroup.Do(key, func() (any, error) {
    // 魔鬼细节 1：必须用 context.WithoutCancel(ctx) + 独立短超时！
    // 为什么？如果第 1 个冲进 singleflight 的用户手机信号断了取消了请求 ctx，
    // 直接传原 ctx 会把共享 DB 查询一起取消，瞬间连坐后面 199 个无辜等待的用户全部报错！
    loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
    defer cancel()

    p, dbErr := s.store.GetProduct(loadCtx, id)
    if errors.Is(dbErr, ErrNotFound) {
        _ = s.kv.Set(loadCtx, key, nullSentinel, WithTTLJitter(s.nullTTL, 10*time.Second))
        return nil, ErrNotFound
    }
    // ... 回写缓存（带随机 TTL 抖动）
    return p, nil
})
if err != nil {
    return nil, err
}
// 魔鬼细节 2：返回值的浅/深拷贝，绝不把同一个 *Product 指针直接共享给 200 个协程！
// 否则任意一个上游 Handler 修改了 p.PriceCents，就会引发多核并发 Data Race！
src := v.(*Product)
copied := *src
return &copied, nil
```

---

## 4. 高发踩坑与反模式（红黑榜）

### 坑 1：在线上敲 `KEYS *` 查找或批量删除缓存
- **❌ 错误写法**：`rdb.Keys(ctx, "user:*")` —— 时间复杂度 `O(N)`，若库里有 500 万 Key，Redis 单线程直接卡死几秒，触发全站大面积超时告警！
- **✅ 正确写法**：使用游标渐进式扫描 **`SCAN`**（`rdb.Scan(ctx, cursor, "user:*", 100)`），每次只扫 100 个，不阻塞主线程；批量删大 Key 用异步非阻塞命令 **`UNLINK`** 替代同步 **`DEL`**！

### 坑 2：写入缓存不设 TTL，把 Redis 当永久数据库用
- **❌ 错误写法**：`rdb.Set(ctx, key, val, 0)`（TTL=0 代表永不过期！几个月后冷数据把内存撑爆）。
- **✅ 正确写法**：一切缓存必须强制指定 `baseTTL + randomJitter`，并结合业务冷热评估最大内存占用。

### 坑 3：制造 BigKey（单个 String > 10KB 或单个 Hash/List/ZSet 元素 > 5000）
- **❌ 错误写法**：把一整个平台 5 万条商品的 JSON 拼成 1 个 20MB 的大字符串塞进 `all_products` Key。每次有人读，网卡被打满、单线程拷贝阻塞几十毫秒、Go 侧反序列化触发疯狂 GC！
- **✅ 正确写法**：按粒度拆分（如 `product:<id>`），大集合做分片（Sharding）或只保留 Top N（如 `LTRIM` 保留最近 100 条）。

### 坑 4：防穿透空值占位符设太长 TTL（或忘记在新增数据时清理空值）
- 如果某个新商品刚上架前 1 秒被人查过一次写入了 `"__NULL__"`，若空值 TTL 设成了 1 小时，新商品上架后 1 小时内全站用户都看不到！
- **✅ 正确写法**：空值占位符 TTL 必须**短**（通常 15 ~ 60 秒），且在创建/上架新商品的写路径中主动 `DEL` 一次对应 Key。

---

## 5. 架构权衡与 AI 代码审计提示

### 5.1 没有银弹：什么时候**不该**加 Redis 缓存？
1. **写远大于读的数据**（如高频写入的日志、实时轨迹点）：刚写完缓存还没被人读就被改失效了，纯属徒增复杂度与延迟。
2. **强实时一致性要求极高的资金账户余额**：扣款校验必须以 PostgreSQL 事务行锁为准（`03b`），绝不能拿缓存里的余额当扣款依据！
3. **本就可以靠 PostgreSQL 一个 0.03ms 覆盖索引搞定的低 QPS 查询**：如果数据库 CPU 才 5%，过早引入 Redis 只会白白多维护一套双写一致性与故障面。

### 5.2 AI 生成代码审查哨兵
> 如果你让 AI 帮你写 Go + Redis 缓存代码，审代码时必盯紧这 4 处高危雷区：
> 1. **裸写 `rdb.Get` 没判断 `errors.Is(err, redis.Nil)`**：把缓存未命中当报错直接返回 500，或者把 Redis 宕机当 Miss 却没打任何告警日志。
> 2. **缓存写操作写成“先 `Del` 缓存，再 `Update` DB”**，或者 `Set` 时固定写死 `5 * time.Minute` 毫无随机抖动。
> 3. **给 `singleflight.Do` 直接传入请求 `ctx` 且直接返回共享指针 `*Model`**：前者有取消连坐雪崩风险，后者有并发修改 Data Race 风险！
> 4. **清理某前缀缓存时 AI 偷懒生成 `rdb.Keys(ctx, prefix+"*")`**：线上执行即 P0 事故，必须打回改用精准 Key 管理或 `Scan` + `Unlink`！

---

## 6. 动手实验（Hands-on）

在 `lab03` 中亲自量化验证缓存穿透与缓存击穿（真实对接本机 Docker Redis 7）：

```powershell
Set-Location e:\workspace\golangExpert\docs\02-backend-engineering\labs\lab03-pg-million-rows-and-redis
go run ./cmd/lab03 --mode=redis
go test -race -count=1 -v ./internal/cache
```

**预期实测输出（验收标准）**：
- **缓存穿透（50 次查 `ID=-999`）**：裸 Cache-Aside 打中 DB **50 次** → 生产三防版仅打中 **1 次**（98% 拦截在 Redis 层）！
- **缓存击穿（200 并发抢未命中热点 `ID=1001`）**：裸 Cache-Aside 触发惊群打中 DB **200 次** → `singleflight` 版仅打中 **1 次**，且 `-race` 检测零数据竞态！

---

## 7. 思考题与自测（Check Your Understanding）

1. **原理题**：为什么我们在 `GetProductProtected` 的 `singleflight` 回调函数里，要用 `context.WithoutCancel(ctx)` 再套一个独立的 3 秒 `WithTimeout`，而不是直接传原始的 `ctx`？如果不包 `WithTimeout` 直接传 `context.Background()` 又会有什么隐患？
2. **故障推演题**：某秒杀大促前，运营用脚本把 50,000 个活动商品一次性预热进 Redis，统一设置 `TTL = 1800s`（30 分钟）。大促开场前 29 分钟系统稳如泰山，第 30 分钟整数据库 CPU 突然飙升到 100% 并全站报 502。请诊断这是“穿透、击穿还是雪崩”？给出 2 条立即可落地的根治措施。
3. **一致性权衡题**：在“先更新 DB，再删缓存”模式里，如果 DB 更新成功了，但紧接着调用 `redis.Del(key)` 时因为网络闪断返回了 `i/o timeout`，你会如何设计兜底策略？是否应该因此回滚 DB 事务？

<details>
<summary>点击展开：架构师参考分析思路（建议先独立思考 3 分钟再看）</summary>

1. **参考思路 1**：
   - 不用原始 `ctx`：因为 `singleflight` 让 200 个并发请求共享第 1 个协程的 DB 查询。若第 1 个请求客户端中途断连导致 `ctx` 取消，直接透传会让本次共享查询立刻中断，导致其余 199 个正常请求全部无辜失败。
   - 不能裸传无超时的 `context.Background()`：如果此时 DB 发生锁阻塞或网络黑洞，没有超时的回源协程会无限挂起，把 `singleflight` 队列里所有等待者全部永远卡死并引发 Goroutine 泄漏！因此“脱钩上游取消（`WithoutCancel`）+ 施加独立有界超时（`WithTimeout(3s)`）”是黄金搭档。
2. **参考思路 2**：这是教科书级的 **缓存雪崩（Cache Avalanche）**——50,000 个热点 Key 在同一秒集体过期。根治措施：① 预热与回写全部强制叠加随机抖动 `TTL = 1800s + rand(0, 600s)`，把失效流量摊平到 10 分钟窗口里；② 对最核心的 Top 100 爆款商品采用 `singleflight` 防击穿 + 后台定时主动续期（提前刷新，不在请求路径中同时过期）。
3. **参考思路 3**：**通常不应回滚已成功的 DB 业务事务**（比如用户已经付款成功或商家已经改价落盘，不能因为旁路缓存网络抖动就把核心交易作废，且 Redis 删除失败往往本身是短暂超时，甚至可能服务端已经删掉了只是回包丢了）。工程上的分级兜底方案：① 立即对 `Del` 做 1~2 次短间隔内存重试（如 50ms）；② 仍失败则打高优告警日志，并把待删除 `key` 投递到异步重试队列（或利用订阅 PG WAL/Outbox 异步补偿删除）；③ 最底层有合理的 TTL（如 5 分钟）保证最终自愈。

</details>
