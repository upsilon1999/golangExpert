# 03b — PostgreSQL 事务 ACID、MVCC 多版本快照、行锁与死锁实战

> **所属阶段**：Stage 2B（上）— PostgreSQL 并发控制与锁内核  
> **建议学习时长**：4 ~ 5 小时  
> **前置阅读**：
> - [03a — PostgreSQL 零基础工程化：`pgxpool`、`golang-migrate` 与 `pgx/v5 + sqlc`](./03a-postgresql-basics-and-pgx-sqlc.md)
> - [07 — 共享内存竞态与 `sync` 并发原语](../01-go-internals/07-sync-primitives-and-memory-model.md)  
> **下一篇**：[03c — PostgreSQL 百万级大表索引内核、执行计划解剖与慢查询调优专项](./03c-postgresql-indexing-and-slow-query-tuning.md)  
> **配套实验**：[Mini-Lab 2 — PostgreSQL + `pgx/v5 + sqlc` 并发超卖、MVCC 与死锁实战](./labs/lab02-pg-lock-and-sqlc/README.md)

---

## 1. 学习目标（学完本篇你能做到什么？）

- [ ] 能够用直白语言讲清 **事务 ACID** 背后的底层工程实现（尤其是 **WAL 预写日志** 如何兼顾性能与断电不丢数据），不再靠死背面试八股文。
- [ ] 能够画出 PostgreSQL **MVCC（多版本并发控制）** 中 `xmin` / `xmax` / `ctid` 的行版本演化图，解释为什么“读不阻塞写、写不阻塞读”，以及 `READ COMMITTED` 与 `REPEATABLE READ` 的快照差异。
- [ ] 能够解释“为什么包了 `BEGIN ... COMMIT` 事务依然会发生并发超卖（更新丢失）”，并在真实 PostgreSQL 中亲手复现超卖后，灵活运用 **原子条件更新、悲观行锁 `SELECT ... FOR UPDATE`、乐观锁 `version` CAS** 三种方案彻底修复。
- [ ] 能够亲手复现双向转账死锁（`SQLSTATE 40P01`），掌握 **固定全局锁序** 防死锁铁律，并能用 `pg_stat_activity` + `pg_blocking_pids()` 在 10 秒内排查线上锁等待故障。

---

## 2. TS / Python 心智对照（打破后端第一大幻觉）

> **一句话建立直觉**：做前端或单进程脚本时，只要把一段逻辑放进同步代码块（或在 Go 里加上 `mu.Lock()`），就意味着“**我没干完之前，别人进不来**”。很多初学者把这种直觉直接套到数据库上，以为“**只要把 `SELECT 查余额` 和 `UPDATE 扣余额` 包进一个数据库事务（`BEGIN ... COMMIT`），就能防并发超卖！**”
> **大错特错！数据库默认事务并不是一把全局互斥锁（Mutex）！** 为了扛住高并发读写，PostgreSQL 默认采用 **MVCC 快照读 + `READ COMMITTED` 隔离级别**——普通 `SELECT` **不加任何锁**，多个并发事务可以同时读到同一份旧余额，然后愉快地互相覆盖写回，把你的 100 块钱卖出 300 块的货！

| 并发控制维度 | Go 单机进程内存（Stage 1） | PostgreSQL 多连接并发（Stage 2B） |
| :--- | :--- | :--- |
| **默认读写互斥性** | 读写同一个 `map` 不加锁直接 Data Race 崩溃 | **MVCC 多版本读不阻塞写、写不阻塞读**；但写-写同一行会自动加行锁排队 |
| **等价于 `sync.Mutex` 的做法** | `mu.Lock()` … `mu.Unlock()` | 显式加悲观行锁 **`SELECT ... FOR UPDATE`**（事务 `COMMIT/ROLLBACK` 时自动解锁） |
| **等价于 `atomic.CompareAndSwap` 的做法** | `atomic.CompareAndSwapInt64(&v, old, new)` | 乐观锁 **`UPDATE ... SET version = version + 1 WHERE id = $1 AND version = $old`** |
| **并发竞态的灾难表现** | 计数少加（`count++` 丢失更新） | **超卖 / 更新丢失（Lost Update）**、账面余额与流水总额对不上 |
| **死锁发生后的结局** | Go 运行时直接 `fatal error: all goroutines are asleep - deadlock!` 整个进程崩溃 | PostgreSQL 后台死锁检测器约 **1 秒后主动牺牲其中一个事务**，返回 **`SQLSTATE 40P01`**，让另一方顺利提交！ |

---

## 3. 核心原理深度剖析

### 3.1 零基础看懂事务 ACID 与 WAL（预写日志）

在金融转账或电商下单场景里，一次业务往往包含多条 SQL（例如：`Alice 扣 100 元` + `Bob 加 100 元` + `写一条流水`）。把这几条 SQL 捆绑成一个**逻辑工作单元**，就是**事务（Transaction）**。它承诺四大特性 **ACID**：

1. **A — 原子性（Atomicity）**：像原子一样不可分割。3 条 SQL 要么全部生效（`COMMIT`），只要第 2 条失败或程序崩了，第 1 条已经做的修改必须全部撤销还原（`ROLLBACK`）。
2. **C — 一致性（Consistency）**：事务前后，数据库必须从一个合法状态流转到另一个合法状态（例如满足 `CHECK (balance_cents >= 0)`、外键约束以及“Alice + Bob 总额恒等于 200 元”的业务守恒定律）。
3. **I — 隔离性（Isolation）**：几十个用户同时发起转账时，互相之间能看到对方改到一半的中间结果吗？隔离级别决定了**并发性能**与**数据一致性**之间的精密权衡（本篇核心！）。
4. **D — 持久性（Durability）**：一旦数据库对你的 Go 程序回复了 `COMMIT OK`，哪怕下一毫秒服务器断电黑屏，这笔钱也绝不会凭空消失！

#### 零基础揭秘：为什么 `COMMIT` 既能做到毫秒级极快，又能保证断电不丢？（WAL 预写日志）
数据库表文件分布在磁盘的成千上万个 8KB 数据页里。如果每次 `COMMIT` 都把散落在磁盘各个角落的数据页原地刷盘（**随机磁盘 I/O**），数据库性能会慢 100 倍！
PostgreSQL 用了一个极简却天才的设计——**WAL（Write-Ahead Logging，预写日志）**：
- **生活类比**：就像掌柜记账。顾客付完钱，掌柜不急着去大仓库翻出 5 本分类总账逐页修改，而是先在手边的**流水日记本（WAL）末尾顺序追加写一行**“Alice -100, Bob +100，已成交”，落笔即告诉顾客“办妥了（`COMMIT` 成功）”！
- 真实的数据页只在内存 **Shared Buffers（共享缓冲池）** 里修改，稍后由后台进程批量刷回磁盘（Checkpoint）。
- 万一还没来得及刷盘机房就断电了，重启时 PostgreSQL 只需按顺序重放一遍日记本（WAL），所有已提交的交易 **100% 满血复活**！

```mermaid
flowchart LR
    APP["Go 应用发 COMMIT"] --> MEM["1. 修改内存 Shared Buffers<br/>标记为脏页（微秒级）"]
    MEM --> WAL["2. 顺序追加写入 WAL 日志<br/>并 fsync 落盘（极快顺序 I/O）"]
    WAL --> OK["3. 立刻返回 COMMIT OK！<br/>（D 持久性已达成）"]
    MEM -. "4. 后台异步 Checkpoint<br/>批量将脏页刷回数据文件" .-> DATA[("磁盘表数据文件<br/>8KB Data Pages")]

    style WAL fill:#e6f4ea,stroke:#1e8e3e
    style OK fill:#e8f0fe,stroke:#1967d2
```

---

### 3.2 MVCC（多版本并发控制）：为什么“读不阻塞写、写不阻塞读”？

先想一个朴素问题：如果管理员正在跑一个耗时 10 秒的全表营收报表 `SELECT SUM(balance_cents) FROM accounts`，此时普通用户来扣款 `UPDATE accounts ...`。如果数据库靠“读锁互斥写锁”来保证隔离，那这 10 秒内全站用户都无法下单，系统直接瘫痪！

PostgreSQL 的破局之道叫做 **MVCC（Multi-Version Concurrency Control，多版本并发控制）**。

#### 用你熟悉的 Git 思维 10 秒看懂 MVCC！
在 PostgreSQL 内部，表里的每一条物理行记录被称为一个**元组（Tuple）**。在 PostgreSQL 眼里，**每一行数据从来不是“被原地涂改的橡皮擦纸条”，而是“不可变的 Git Commit 版本链”**：
- 当你 `UPDATE` 一行数据时，PostgreSQL **不会直接擦掉旧行**，而是：
  1. 给**旧行版本**打上“过期标记”（写入当前事务号到隐藏系统列 **`xmax`**）；
  2. 在数据页空闲处**追加写入一条全新的行版本**（写入当前事务号到隐藏系统列 **`xmin`**，并获得新的物理坐标 **`ctid`**，如从 `(0,1)` 变为 `(0,2)`）！
- 此时：
  - **正在读旧数据的事务**，按自己持有的**快照（Snapshot，类似 Git Checkout 某个 Commit ID）**，继续愉快地读取旧行版本，完全不被正在改数据的写事务阻塞！
  - **写事务**在旁边安心写新版本，也不必等待读事务结束！

```text
账户表 accounts（id = 1, owner = 'mvcc-demo'）底层物理数据页演化过程：

【初始插入（事务号 tx=750 提交）】
  物理位置 ctid=(0,1) | id=1 | balance=10000 | xmin=750 | xmax=0 (有效最新版本)

【此时 TX3（事务号 tx=751）执行 UPDATE balance = 15000 并提交！】
  物理位置 ctid=(0,1) | id=1 | balance=10000 | xmin=750 | xmax=751  <-- 旧版本未立刻删除！供旧快照继续读
  物理位置 ctid=(0,2) | id=1 | balance=15000 | xmin=751 | xmax=0    <-- 新追加写出的行版本！
```

#### 顺手解开一个生产高频隐患：什么是 Dead Tuple 与 `VACUUM`？
既然每次 `UPDATE` 和 `DELETE` 都留下旧行版本，那些**再也没有任何活跃事务需要查看的过期旧版本**，叫做 **死元组（Dead Tuple）**。
- PostgreSQL 内置了一个后台自动清洁工 **`Autovacuum`**，定期扫描并回收这些死元组占用的空间以便复用。
- **架构师必知红线**：如果你线上代码开启了事务却忘记 `Commit/Rollback`（在数据库里显示为 **`idle in transaction` 僵尸长事务**），由于它的旧快照一直没释放，`Autovacuum` **不敢清理在该快照之后产生的所有死元组**！哪怕只挂着一条 3 小时的僵尸事务，高频更新的表也会迅速膨胀几倍（Table Bloat），查询越来越慢！这就是为什么我们在 `03a` 的 `pgxpool` 配置里强行加上了 `idle_in_transaction_session_timeout = 15000`（15 秒自动踢掉僵尸事务）！

---

### 3.3 事务隔离级别：`READ COMMITTED` vs `REPEATABLE READ` vs `SERIALIZABLE`

不同并发事务在“什么时候拍下 MVCC 快照”上的规则不同，就划分出了 SQL 标准的**事务隔离级别（Isolation Levels）**。先用生活大白话扫盲三种常见并发读异常：

1. **脏读（Dirty Read）**：事务 A 读到了事务 B **还没提交**的修改（万一 B 随后回滚，A 读到的就是从未存在过的“脏数据”）。——**PostgreSQL 在所有隔离级别下都彻底杜绝了脏读！**
2. **不可重复读（Non-Repeatable Read）**：事务 A 内前后两次 `SELECT` 同一行，因为中间事务 B 修改并提交了该行，导致事务 A 第二次读到的值变了。
3. **幻读（Phantom Read）**：事务 A 按条件查了一批行（如 `WHERE balance > 100` 共 5 条），中间事务 B 新插入一条 `balance = 200` 并提交，事务 A 再查一次变成了 6 条（多出“幻影行”）。

#### PostgreSQL 隔离级别核心对比表（⚠️ 与 MySQL InnoDB 差异很大！）

| 隔离级别 | PostgreSQL 拍摄 MVCC 快照的时机 | 脏读 | 不可重复读 | 幻读 | 并发更新同一行时的行为 |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **`READ COMMITTED`**（PG **默认**） | **每一条 SQL 语句开始时**，都重新拍一张最新已提交快照 | ❌ 不会 | ⚠️ **可能发生** | ⚠️ 可能发生 | 后者等待前者提交，若前者提交了，后者读取**最新提交行**继续执行（可能触发更新丢失！） |
| **`REPEATABLE READ`** | **整个事务的第一条 SQL 开始时**拍一张固定快照，全事务复用！ | ❌ 不会 | ✅ 杜绝 | ✅ **PG 实现已杜绝！** | 如果发现你正要 `UPDATE` 的行在快照之后已被别人改并提交，PG **直接报错 `SQLSTATE 40001`**，要求应用层重试！ |
| **`SERIALIZABLE`** | 基于 **SSI（可串行化快照隔离）**，追踪读写依赖环 | ❌ 不会 | ✅ 杜绝 | ✅ 杜绝 | 连跨行“写偏斜（Write Skew）”也会被捕获并报错 `SQLSTATE 40001`；性能开销最高 |

> **零基础秒懂什么是“写偏斜（Write Skew）”**：假设医院规定“至少留 1 名值班医生”，现在 Alice 和 Bob 两人都在岗。两人在同一毫秒发起请假事务：Alice 查到在岗人数=2（安全）→ 把自己状态改为请假；Bob 也查到在岗人数=2（安全）→ 把自己状态改为请假。因为两人改的是**不同的两行**，行锁和 `REPEATABLE READ` 都不会拦住，最终酿成 **0 人值班**！只有 `SERIALIZABLE`（或显式对公共计数行加锁）才能拦截这类跨行写偏斜。

看下面这张时序图，它正是我们 [lab02 `ObserveMVCCVisibility`](./labs/lab02-pg-lock-and-sqlc/internal/wallet/service.go#L346-L398) 真实执行的实验过程：

```mermaid
sequenceDiagram
    participant TX1 as TX1 (READ COMMITTED)
    participant TX2 as TX2 (REPEATABLE READ)
    participant PG as PostgreSQL (accounts id=1)
    participant TX3 as TX3 (写事务)

    Note over PG: 初始行版本 ctid=(0,1), balance=10000

    TX1->>PG: BEGIN (RC) & SELECT -> 10000, ctid=(0,1)
    TX2->>PG: BEGIN (RR) & SELECT -> 10000, ctid=(0,1)<br/>【拍下事务级固定快照！】

    TX3->>PG: BEGIN & UPDATE balance = 15000 & COMMIT
    Note over PG: 追加新版本 ctid=(0,2), balance=15000<br/>旧版本 (0,1) 标记 xmax 后仍保留！

    TX1->>PG: 再次 SELECT (重新拍新快照)
    PG-->>TX1: 返回 15000, ctid=(0,2)（不可重复读！）

    TX2->>PG: 再次 SELECT (沿用事务初始快照)
    PG-->>TX2: 仍然返回 10000, ctid=(0,1)（可重复读！）
```

---

### 3.4 先看崩溃现象：为什么包了 `BEGIN ... COMMIT` 依然会严重超卖？

现在来看后端工程师踩过最多坑的经典事故：**“读-改-写（Read-Modify-Write）”更新丢失（Lost Update）**。

假设用户账户有 **¥100.00（`10000` 分）**，同时发来 30 个并发请求，每个请求要扣 **¥10.00（`1000` 分）** 并发放 1 件商品（记一条 `ledger_entries` 扣款流水）。
菜鸟写法 [DeductNaive](./labs/lab02-pg-lock-and-sqlc/internal/wallet/service.go#L49-L87) 把逻辑规规矩矩包在了事务里：
1. `SELECT balance_cents FROM accounts WHERE id = 1`
2. Go 代码判断：`if acc.BalanceCents < 1000 { return ErrInsufficientBalance }`
3. Go 代码算出：`newBalance := acc.BalanceCents - 1000`
4. `UPDATE accounts SET balance_cents = $newBalance WHERE id = 1`
5. `INSERT INTO ledger_entries ...` + `COMMIT`

**为什么就算表上有 `CHECK (balance_cents >= 0)` 约束，它依然会疯狂超卖？** 看毫秒级时序真相：

```mermaid
sequenceDiagram
    participant G1 as 协程 1 (TX1, RC)
    participant G2 as 协程 2 (TX2, RC)
    participant PG as PostgreSQL (初始余额 10000)

    G1->>PG: BEGIN & SELECT balance_cents
    G2->>PG: BEGIN & SELECT balance_cents
    Note over PG: 普通 SELECT 不加行锁！两者同时拿到 10000！
    PG-->>G1: balance = 10000
    PG-->>G2: balance = 10000

    Note over G1: Go 校验 10000 >= 1000 通过<br/>算出 newBalance = 9000
    Note over G2: Go 校验 10000 >= 1000 通过<br/>算出 newBalance = 9000

    G1->>PG: UPDATE SET balance_cents = 9000（拿到行锁）
    G2->>PG: UPDATE SET balance_cents = 9000（被 G1 行锁阻塞等待...）
    G1->>PG: INSERT ledger (-1000) & COMMIT（释放行锁）

    Note over PG: G2 拿到行锁，把 balance 再次覆盖写成 9000！<br/>满足 CHECK(9000 >= 0)！
    G2->>PG: INSERT ledger (-1000) & COMMIT

    Note over PG: 💥 灾难结局：发出了 2 份货（扣款流水 -2000），账面却只少了 1000（余额 9000）！
```

当 30 个并发协程同时冲进来跑 `go run ./cmd/labdemo -mode=naive`，你会亲眼看见：**¥100 余额竟然成功扣了 20~30 次，发出了 ¥200~¥300 的货，账面余额居然还剩 ¥90！**
这比单纯扣成负数更恐怖——因为 `CHECK (balance_cents >= 0)` 根本拦截不到它！

> **补充底层细节——PostgreSQL 的 `EvalPlanQual (EPQ)` 机制**：
> 当 `TX2` 在 `UPDATE` 或 `SELECT ... FOR UPDATE` 处被 `TX1` 的行锁阻塞，等 `TX1` `COMMIT` 释放行锁后，在 `READ COMMITTED` 下 `TX2` 会被唤醒，PostgreSQL 不会傻傻地拿旧快照去执行，而是触发 **`EvalPlanQual`**——**重新读取 `TX1` 刚刚提交的最新行版本**，再重新判断 `WHERE` 条件！
> 正因为 `EvalPlanQual` 的存在：
> - 如果 `TX2` 写的是绝对赋值 `SET balance = 9000`（9000 是在 Go 内存里早就用旧值算死的），重读最新行也没救，照样覆盖丢失！
> - 但如果 `TX2` 写的是**悲观锁 `FOR UPDATE`** 或**原子条件更新 `SET balance = balance - 1000 WHERE balance >= 1000`**，唤醒后重读到最新余额，瞬间就能发现“余额不够了”或“在最新余额基础上精准再减 1000”，100% 杜绝超卖！

---

### 3.5 彻底消灭超卖的三大武器（代码 + 原理逐一解剖）

下面三种方案全部在 `lab02` 中用 `pgx/v5 + sqlc` 完整落地，并在 30 并发压测下实现了 **100% 零超卖、账实完全一致**：

#### 武器 1：单 SQL 原子条件更新（Atomic Conditional Update —— 单行扣款/扣库存性能王者！）
把“校验余额够不够”和“扣减余额”合并到数据库内部同一条 `UPDATE` 语句里，利用 PostgreSQL `UPDATE` 自带的行级排他锁 + `EvalPlanQual` 原子完成：

```sql
-- queries/accounts.sql（对应 Go 方法：DeductAccountBalanceAtomic）
UPDATE accounts
SET balance_cents = balance_cents - $2,
    version       = version + 1,
    updated_at    = NOW()
WHERE id = $1
  AND balance_cents >= $2
RETURNING id, owner, balance_cents, version, created_at, updated_at;
```

- **为什么它最快？** 相比悲观锁（先发一次 `SELECT FOR UPDATE` 再发一次 `UPDATE`），它**直接砍掉一半网络往返（RTT）**，持锁时间缩短到极致！
- **小细节**（见 [DeductAtomic](./labs/lab02-pg-lock-and-sqlc/internal/wallet/service.go#L198-L227)）：当返回 `pgx.ErrNoRows` 时，可能是“账户不存在”也可能是“余额不足”，在错误分支再补查一次 `GetAccount` 即可精准区分两个领域错误（正常成功路径零额外查询）。

#### 武器 2：悲观行锁（Pessimistic Locking — `SELECT ... FOR UPDATE`）
如果扣款前你必须先查出账户的多个字段（例如检查用户是否被风控冻结、VIP 折扣率、单日限额），或者同一笔事务要跨多张表复杂联动，单条 `UPDATE` 表达不了，就必须用 **悲观行锁**：

```sql
-- queries/accounts.sql（对应 Go 方法：GetAccountForUpdate）
SELECT id, owner, balance_cents, version, created_at, updated_at
FROM accounts
WHERE id = $1
FOR UPDATE;
```

- **工作原理**：第一个到达的事务立刻锁住该行，后续到达的所有 `FOR UPDATE` / `UPDATE` 事务全部在数据库内部排队；等前一个事务 `COMMIT` 后，排队的事务通过 `EvalPlanQual` 读到**最新已提交余额**，再决定是否扣款（见 [DeductPessimistic](./labs/lab02-pg-lock-and-sqlc/internal/wallet/service.go#L94-L125)）。
- **必须知道的 3 个 `FOR UPDATE` 生产变体**：
  1. **`FOR NO KEY UPDATE`**：如果不修改主键和唯一键列，它比 `FOR UPDATE` 锁粒度更轻，不会阻塞其他子表的外键插入检查！
  2. **`FOR UPDATE NOWAIT`**：抢不到行锁时**不排队干等**，立刻报错 `SQLSTATE 55P03 (lock_not_available)`，适合极高并发防堆积快速失败。
  3. **`FOR UPDATE SKIP LOCKED`**：**神器！** 遇到已经被别人锁住的行直接跳过，顺手拿下一条空闲行——这是用 PostgreSQL 实现分布式任务抢单队列（以及 Stage 3 的 **Transactional Outbox 并发多 Relay 消费**）的黄金法宝！

#### 武器 3：乐观锁（Optimistic Locking — `version` CAS + 随机抖动重试）
如果你面对的是**读多写少、或者读取后用户要在前端编辑 10 秒才点击保存**的场景，绝不能在读的时候就上悲观锁（否则别人全被卡死 10 秒）。此时用**乐观锁（Compare-And-Swap）**：

```sql
-- queries/accounts.sql（对应 Go 方法：UpdateAccountBalanceOptimistic :execrows）
UPDATE accounts
SET balance_cents = balance_cents - $2,
    version       = version + 1,
    updated_at    = NOW()
WHERE id = $1
  AND version = $3
  AND balance_cents >= $2;
```

- Go 侧流程（见 [DeductOptimistic](./labs/lab02-pg-lock-and-sqlc/internal/wallet/service.go#L129-L191)）：
  1. 普通 `SELECT` 读出 `acc.BalanceCents` 和 `acc.Version`（例如 `version = 1`）；
  2. 执行带 `WHERE version = 1` 的更新，检查 `rowsAffected`；
  3. 如果 `rowsAffected == 1` → 抢赢了，写流水并提交！
  4. 如果 `rowsAffected == 0` → 说明毫秒间被别人抢先改成了 `version = 2`，回滚当前事务，**休眠随机抖动（Jitter，如 2~12ms）后重试**，直至成功、明确余额不足或达到 `maxRetries` 上限！
- **高冲突下的代价警示**：当你跑 `labdemo -mode=optimistic` 让 30 个协程同时抢同一行时，你会直观看到**总尝试次数高达上百次（平均每请求重试 3~6 次）**——这就是**高冲突热点行上的乐观锁重试放大效应**！

---

### 3.6 死锁（Deadlock）成因、自动检测（`40P01`）与生产排障视图

哪怕你老老实实用了 `SELECT ... FOR UPDATE`，在涉及**多行加锁**的场景（比如双向转账：`Alice → Bob` 与 `Bob → Alice` 同时发生），依然会撞上经典的**数据库死锁（Deadlock）**！

```mermaid
sequenceDiagram
    participant TX1 as TX1: Alice(1) → Bob(2)
    participant PG as PostgreSQL 行锁管理器
    participant TX2 as TX2: Bob(2) → Alice(1)

    TX1->>PG: SELECT ... WHERE id = 1 FOR UPDATE
    PG-->>TX1: ✅ 持有 Row 1 行锁
    TX2->>PG: SELECT ... WHERE id = 2 FOR UPDATE
    PG-->>TX2: ✅ 持有 Row 2 行锁

    TX1->>PG: SELECT ... WHERE id = 2 FOR UPDATE（阻塞等待 TX2...）
    TX2->>PG: SELECT ... WHERE id = 1 FOR UPDATE（阻塞等待 TX1...）

    Note over PG: ⏳ 等待图形成环：TX1 ⇄ TX2<br/>经过 deadlock_timeout（默认 1s）死锁检测触发！

    PG-->>TX2: 💥 主动中断牺牲 TX2：ERROR deadlock detected (SQLSTATE 40P01)
    Note over PG: TX2 回滚并释放 Row 2 行锁！
    PG-->>TX1: ✅ TX1 瞬间拿到 Row 2 行锁，顺利完成转账并 COMMIT！
```

#### 防死锁唯一铁律：固定全局加锁顺序（Lock Ordering）
操作系统教科书告诉我们，死锁成立的必要条件之一是**循环等待（Circular Wait）**。只要全系统所有事务在锁多行数据时，**强制按主键升序（先锁 `min(fromID, toID)`，再锁 `max(fromID, toID)`）**加锁（完整实现见 [TransferOrdered](./labs/lab02-pg-lock-and-sqlc/internal/wallet/service.go#L282-L327)）：
- `Alice(1) → Bob(2)`：先抢 Row 1，再抢 Row 2；
- `Bob(2) → Alice(1)`：**同样先抢 Row 1，再抢 Row 2！**
- 两个事务在 Row 1 门口老老实实排成一条直线，**从数学上 100% 根除了环形等待，并发 4000 次也零死锁！**

#### 线上锁等待 10 秒排障 SQL（DBA 级工具箱，可直接复制到 `psql` 运行）
当线上某个接口突然卡住 5 秒不返回、怀疑发生了行锁/表锁堆积时，立刻登录数据库执行下面这条只读诊断 SQL，直接揪出“谁堵死了谁”：

```sql
-- 10 秒定位线上“谁在阻塞谁”及“僵尸长事务（idle in transaction）”
SELECT
    blocked.pid                                   AS blocked_pid,
    blocked.state                                 AS blocked_state,
    NOW() - blocked.query_start                   AS blocked_duration,
    LEFT(blocked.query, 80)                       AS blocked_query,
    pg_blocking_pids(blocked.pid)                 AS blocking_pids,
    blocker.state                                 AS blocker_state,
    NOW() - blocker.xact_start                    AS blocker_tx_age,
    LEFT(blocker.query, 80)                       AS blocker_last_query
FROM pg_stat_activity AS blocked
LEFT JOIN pg_stat_activity AS blocker
       ON blocker.pid = ANY(pg_blocking_pids(blocked.pid))
WHERE cardinality(pg_blocking_pids(blocked.pid)) > 0
   OR (blocked.state = 'idle in transaction' AND NOW() - blocked.xact_start > INTERVAL '5 seconds')
ORDER BY blocked_duration DESC;
```

---

## 4. 高发踩坑与反模式（红黑榜）

### 坑 1：在数据库事务里调用外部 HTTP API / 短信 / 大模型接口
- **❌ 错误写法**：
  ```go
  store.WithTx(ctx, func(q sqlc.Querier) error {
      acc, _ := q.GetAccountForUpdate(ctx, accountID) // 已锁住账户行 + 占住 1 条数据库连接！
      // ❌ 致命架构红线：在事务内调外部支付网关/风控 HTTP API（耗时 800ms ~ 5s）！
      if err := thirdPartyRiskAPI.Check(ctx, acc); err != nil {
          return err
      }
      _, err := q.AddAccountBalance(ctx, ...)
      return err
  })
  ```
- **✅ 正确写法**：**严格遵循“短事务原则”**——把所有耗时外部 I/O（HTTP/RPC/LLM）移到事务**外面**执行！若确实需要先扣款再通知外部系统，使用 Stage 3 精讲的 **Transactional Outbox（本地消息表）** 把外部通知异步解耦，让数据库事务耗时牢牢压在 **1 ~ 10 毫秒**内！

### 坑 2：对没有索引的列执行 `SELECT ... FOR UPDATE`（锁表惨案！）
- **❌ 错误写法**：
  ```sql
  -- 假设 order_no 列忘了建索引！
  SELECT * FROM orders WHERE order_no = $1 FOR UPDATE;
  ```
- **事故原因**：PostgreSQL 扫描全表或大量记录来匹配 `WHERE` 条件时，扫描路径上的锁竞争与 I/O 会急剧放大（而在 MySQL InnoDB 下更是直接锁全表间隙锁！）；在 PostgreSQL 中，即便只锁命中行，无索引全表扫描动辄耗时几百毫秒，导致事务持有连接和锁的时间暴涨几十倍！
- **✅ 正确写法**：凡是出现在 `FOR UPDATE` 或高并发 `UPDATE ... WHERE` 条件里的列，**必须确保已建立精准主键或唯一/B-Tree 索引**（下一篇 `03c` 深入剖析执行计划）。

### 坑 3：乐观锁重试不加随机抖动（Jitter）、不设上限，或对业务错误瞎重试
- **❌ 错误写法**：
  ```go
  for { // ❌ 无上限死循环！且立刻紧密重试导致 30 个协程每次都在同一微秒撞车（活锁）！
      err := tryOptimisticDeduct(ctx, id, amount)
      if err == nil { return nil } // ❌ 连 ErrInsufficientBalance 和 ctx.Canceled 都在傻傻重试！
  }
  ```
- **✅ 正确写法**：像 [DeductOptimistic](./labs/lab02-pg-lock-and-sqlc/internal/wallet/service.go#L129-L191) 那样：**只针对真正的乐观锁版本冲突（`rowsAffected == 0`）或可重试数据库码（`40001`）重试**，强制限制 `maxRetries`，并在每次重试前加受 `ctx.Done()` 保护的随机抖动休眠（Jitter）。

### 坑 4：在 `REPEATABLE READ` 下更新冲突，忘了处理 `SQLSTATE 40001`
- **❌ 错误写法**：以为把事务隔离级别从默认 `READ COMMITTED` 调高到 `REPEATABLE READ` 就“万事大吉”，结果高并发下直接向用户疯狂抛 500 报错 `ERROR: could not serialize access due to concurrent update (SQLSTATE 40001)`。
- **✅ 正确写法**：明确认知 **`REPEATABLE READ` 用“乐观冲突抛错”换取快照一致性**——只要用了 `REPEATABLE READ` 或 `SERIALIZABLE` 且事务内有写操作，应用层**必须捕获 `SQLSTATE 40001` 并执行幂等的事务级重试循环**（借助我们在 `03a` 封装的 `store.WithTxOptions`）：
  ```go
  for attempt := 1; attempt <= 5; attempt++ {
      err := store.WithTxOptions(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(q sqlc.Querier) error {
          // 必须保证闭包内的操作是幂等的，失败回滚后可安全重跑
          return doBusinessUpdate(ctx, q)
      })
      if err == nil {
          return nil
      }
      // 仅对 SQLSTATE 40001（序列化冲突）执行退避重试，其他错误立刻返回！
      if !errors.Is(wallet.TranslatePGError(err), wallet.ErrSerializationFail) {
          return err
      }
      time.Sleep(time.Duration(attempt*10) * time.Millisecond)
  }
  ```

---

## 5. 架构权衡与 AI 代码审计提示

### 5.1 没有银弹：并发扣减/抢单场景四维选型决策矩阵

| 并发控制方案 | 适用场景 | 核心优势 | 代价与天花板 |
| :--- | :--- | :--- | :--- |
| **单 SQL 原子条件更新**<br/>（`WHERE balance >= $2`） | 单行库存/余额扣减、点赞计数 | **性能最高**（1 次 RTT）、代码最简、天然防超卖 | 仅适用于单条 SQL 能表达完的校验规则 |
| **悲观锁**<br/>（`SELECT ... FOR UPDATE`） | 高冲突热点行、扣款前需读字段做多步业务判断、跨表联动（转账+流水+订单） | 冲突时老实排队，**无无效重试浪费 CPU**，逻辑直觉清晰 | 持锁期间占用数据库连接，多行加锁若不排序易死锁 |
| **乐观锁**<br/>（`version` CAS） | 低冲突读多写少、用户表单编辑并发覆盖防护（“该文档已被他人修改，请刷新”） | 读阶段完全无锁、吞吐友好 | **高并发热点行（如秒杀）重试风暴惨烈，吞吐骤降！** |
| **Redis + Lua 原子预扣 + MQ 异步落库** | 几万 QPS 瞬时秒杀热点（超过单机 PG 行锁串行极限 ~数千 TPS） | 内存单线程原子扣减，把流量挡在 PG 之外 | 架构复杂度大增（需引入 Redis + Redpanda + Outbox，**Stage 3 与项目二 V2 实战演进**） |

### 5.2 AI 生成代码审查哨兵
> 如果你让 AI 写 Go + PostgreSQL 扣款、扣库存或转账代码，**审代码时必须盯紧这 4 条致命暗雷**：
> 1. **隐蔽超卖代码**：AI 最常生成“**开了 `tx`，先 `SELECT` 余额，在 Go 里 `if balance < amount`，再 `UPDATE SET balance = $newBalance`**”的玩具代码！它看起来有事务、有 `if` 判断、有单测（因为单测不是并发的！），**上线第一场活动就超卖赔钱！** 审代码见到 `SELECT` 后紧跟 Go 判断再 `UPDATE`，立刻追问：**“加 `FOR UPDATE` 了吗？能改成单 SQL 原子扣减吗？”**
> 2. **多行加锁未排序**：AI 写转账代码时几乎 100% 直接先锁 `fromID` 再锁 `toID`，高并发双向转账直接炸 `40P01` 死锁！必须强制检查是否按 `min(id) → max(id)` 排序。
> 3. **事务内夹带外部网络请求**：AI 喜欢把“扣库存 + 调第三方物流/微信支付 HTTP 接口 + 更新订单状态”全塞进同一个 `WithTx` 闭包里，一遇下游抖动瞬间拖垮全站数据库连接池！
> 4. **缺少 `lock_timeout` 保护**：生产级高并发写事务如果没有连接级或事务级 `SET LOCAL lock_timeout = '5s'`，一旦遇到锁堆积，大量 Goroutine 会无限期挂死直到连接池枯竭。

---

## 6. 动手实验（Hands-on）

现在打开终端，把本篇所有抽象理论变成你亲眼所见的真实 PostgreSQL 输出！

1. **确认本地 Docker PostgreSQL 16 已运行（Windows PowerShell）**：
   ```powershell
   Set-Location E:\workspace\golangExpert\infra
   docker compose --profile core up -d
   ```

2. **一键运行全部 6 大对比实验（MVCC → 超卖复现 → 悲观锁 → 乐观锁 → 原子扣款 → 死锁复现与修复）**：
   ```powershell
   Set-Location E:\workspace\golangExpert\docs\02-backend-engineering\labs\lab02-pg-lock-and-sqlc
   go run ./cmd/labdemo -mode=all
   ```
   **验收观察重点**：
   - 在 **实验 1 (`mvcc`)** 中，核对 `TX3` 提交后 `ctid` 从 `(0,1)` 变成 `(0,2)`、`xmin` 递增，且 `TX1 (RC)` 读到 `15000` 而 `TX2 (RR)` 牢牢停在 `10000`；
   - 在 **实验 2 (`naive` vs 三大修复)** 中，亲眼见证 `naive` 发生 **💥 严重超卖 + 账实不符**，而 `pessimistic`、`optimistic`、`atomic` 全部 **✅ 精确 10 次成功、余额 0、流水 10 笔**，并对比三者耗时与乐观锁重试放大次数；
   - 在 **实验 3 (`deadlock`)** 中，亲眼看到阶段 A 约 1 秒后打印 **`SQLSTATE 40P01`** 死锁牺牲，而阶段 B 固定锁序后 40 次并发双向转账 **0 死锁且总额恒定 `20000` 分**！

3. **运行包含纯单测与真实 PG 并发集成测试的全量 `-race` 测试**（加上 `-count=1` 禁用 Go 测试缓存，避免刚启动 Docker 后命中上次跳过的缓存）：
   ```powershell
   go test -v -race -count=1 ./...
   ```
   **预期输出**：`TestUnit_*` 与 `TestIntegration_*` 全部 `PASS`，零 Data Race 告警！

---

## 7. 思考题与自测（Check Your Understanding）

1. **MVCC 排障题**：运营同事半夜连上生产从库（或主库）开了一个数据库客户端窗口，敲了 `BEGIN; SELECT * FROM accounts LIMIT 10;` 然后没敲 `COMMIT` 就合上电脑睡觉去了。第二天早上，线上订单表的读写延迟暴涨、磁盘莫名多出几十 GB。**请用本篇的 MVCC 与 `Autovacuum` 原理串联解释：为什么一条啥都没改的“只读空事务”能把生产数据库搞瘫痪？工程上如何彻底防住？**
2. **并发架构题**：假设 `FlashFlow` 双十一秒杀某爆款 iPhone，库存只有 100 台，1 秒内涌入 5000 个抢购请求。对比 **乐观锁（`version` CAS）** 和 **单 SQL 原子扣减（`UPDATE ... WHERE stock >= 1`）**：如果有人坚持在秒杀场景用乐观锁，会发生什么灾难？即便换成了单 SQL 原子扣减，单台 PostgreSQL 依然扛不住 5 万 QPS 抢同一行库存，瓶颈卡在哪？
3. **死锁扩展题**：如果一笔批量调账业务需要同时锁住 **5 个随机账户**（`accountIDs := []int64{42, 7, 19, 3, 88}`），你该如何改造加锁代码保证绝对不死锁？能否在 SQL 里直接一句搞定？

<details>
<summary>点击展开：架构师参考分析思路（建议先独立思考 3 分钟再看）</summary>

1. **参考思路 1**：
   - 那个忘记关闭的 `BEGIN` 事务在客户端处于 **`idle in transaction`** 状态，它死死攥着昨晚拍下的那张旧 MVCC 快照不放。
   - 只要这张老快照还活着，PostgreSQL 的 **`Autovacuum`** 就必须假设“这个事务随时可能再来查昨晚的历史数据”，因此**绝对不敢清理昨晚之后全库产生的所有死元组（Dead Tuples）**！
   - 高频更新的表在一夜之间堆积出数千万条无法回收的过期行版本，导致表文件和索引急剧膨胀（Bloat），内存缓存命中率暴跌，磁盘被撑爆。
   - **彻底防御手段**：在 PostgreSQL 服务端配置或 `pgxpool` 连接参数强制开启 **`idle_in_transaction_session_timeout`**（例如 `15s` ~ `60s`），超过阈值数据库自动强杀僵尸会话，同时在监控大屏对长事务年龄告警！
2. **参考思路 2**：
   - **乐观锁在秒杀热点行的灾难**：5000 个请求同时读到 `version = 1`，只有 1 个请求 `UPDATE` 成功把版本改成 `2`，其余 **4999 个请求全部白干一场（`rowsAffected = 0`）并触发重试**；下一轮 4998 个又撞车……总计会放大出数十万次无效 SQL 往返，把数据库 CPU 和网络瞬间打成废铁！
   - **单 SQL 原子扣减的天花板**：虽然它消除了应用层无效重试，但 5 万个请求要修改的都是**同一张表里的同一行热点记录**，PostgreSQL 必须把这 5 万次行锁排队串行化，还要写 WAL 落盘、受限于最大连接数（`max_connections=200`），单行热点写极限通常在每秒几千 TPS 左右。
   - **架构演进方向**：这就是为什么项目二 `FlashFlow V2`（Stage 3）必须把瞬时秒杀预扣前置到 **Redis + Lua 内存原子脚本**，再用 **Redpanda 消息队列** 异步削峰匀速写入 PostgreSQL！
3. **参考思路 3**：
   - **核心思想完全一致——全局排序（Total Ordering）**：先在 Go 代码里对 `accountIDs` 去重并升序排序（`slices.Sort(ids)`），再按排序后的顺序加锁。
   - **更优雅的单 SQL 写法**（还能把 5 次网络往返合并成 1 次！）：
     ```sql
     SELECT id, owner, balance_cents, version
     FROM accounts
     WHERE id = ANY($1::bigint[])
     ORDER BY id ASC
     FOR UPDATE;
     ```
     注意必须显式写 **`ORDER BY id ASC`**，强制 PostgreSQL 按主键严格升序逐行加锁，既省了 4 次 RTT，又从根本上杜绝死锁！

</details>
