# Mini-Lab 3 — PostgreSQL 百万级大表慢查询调优 + Redis 缓存三防 + JWT/RBAC 安全鉴权实战

> **配套理论文档**：
> - [03c — PostgreSQL 百万级大表索引内核、执行计划解剖与慢查询调优专项](../../03c-postgresql-indexing-and-slow-query-tuning.md)
> - [04a — Redis 底层架构、`go-redis/v9` 工程化与高并发缓存三大灾难防御](../../04a-redis-internals-and-caching-patterns.md)
> - [04b — 生产级安全鉴权：密码慢哈希、JWT 双 Token 轮转吊销、RBAC 与 Web 安全防线](../../04b-jwt-rbac-and-web-security.md)

---

## 1. 实验目标

通过一套开箱即跑的 Go 工程化实验，让你在**本机 Docker PostgreSQL 16 + Redis 7** 中亲眼见证并量化验证 6 个真实生产级后端核心现象：

1. **百万行数据全表扫描 vs `INCLUDE` 覆盖索引**：对比无二级索引（`Parallel Seq Scan` 扫 ~200MB 数据页）与联合覆盖索引 + `VACUUM ANALYZE`（`Index Only Scan` + `Heap Fetches: 0`），感受 **百倍 ~ 千倍** 延迟骤降。
2. **深分页 `OFFSET 450000` vs 游标分页（Keyset Pagination）**：验证为什么深翻页下即使有索引 `OFFSET` 也会慢如蜗牛，而 `(created_at, id) < ($2, $3)` 无论翻到第几百万页都恒定 **< 1ms**。
3. **大表 `COUNT(*)` 估算、`pg_stat_statements` Top 慢 SQL 与游标分批流式防 OOM**：掌握生产级大表统计、线上抓慢 SQL 与低内存导出套路。
4. **Redis 缓存穿透（Penetration）**：对比 50 次恶意查不存在的商品 ID，亲眼看到裸 Cache-Aside 被穿透 50 次 vs `__NULL__` 空值占位拦截 98%。
5. **Redis 缓存击穿（Breakdown）**：对比 200 并发同时未命中同一热点商品，裸写法触发 200 次 DB 惊群 vs `singleflight` 合并为 **1 次** DB 回源。
6. **生产级认证授权闭环**：实测 `bcrypt` 慢哈希、JWT 双 Token 签发、**`alg:none` 攻击与 Payload 篡改拦截**、Refresh Token 轮转与重放检测、Redis 黑名单即时吊销，以及 RBAC 401/403/200 权限矩阵。

---

## 2. 目录结构

```text
lab03-pg-million-rows-and-redis/
├── cmd/lab03/main.go               # 一键命令行演示入口（支持 --mode=all|pg|redis|auth）
├── internal/
│   ├── pgbench/
│   │   ├── pool.go                 # 生产级 pgxpool 连接池配置
│   │   ├── benchmark.go            # 百万行高速灌库、覆盖索引、EXPLAIN 解析、Keyset 游标、流式导出、pg_stat_statements
│   │   └── benchmark_test.go       # 游标单测 + 真实 PG 集成测试
│   ├── cache/
│   │   ├── client.go               # 生产级 go-redis/v9 客户端封装
│   │   ├── product_cache.go        # 裸 Cache-Aside vs 三防（空值占位 + singleflight + TTL Jitter）+ Pipeline 预热
│   │   └── product_cache_test.go   # 穿透/击穿/雪崩/更新删缓存单测 + 真实 Redis 集成测试
│   └── auth/
│       ├── password.go             # bcrypt 慢哈希与常量时间校验
│       ├── jwt.go                  # HS256 JWT 双 Token、alg 白名单、Refresh 轮转与 Redis 黑名单吊销
│       ├── middleware.go           # AuthMiddleware (401) + RequireRoles RBAC (403)
│       └── auth_test.go            # 全量安全攻击用例与 RBAC 表格驱动测试
├── go.mod
└── README.md
```

---

## 3. 运行步骤（Windows PowerShell）

### 第一步：确认本机 Docker 基础底座已启动

```powershell
Set-Location e:\workspace\golangExpert\infra
docker compose --profile core up -d
docker ps --format "table {{.Names}}\t{{.Status}}\t{{.Ports}}"
```

确认看到 `gx-postgres`（`:5432`）和 `gx-redis`（`:6379`）均为 `healthy`。

### 第二步：运行静态检查与带竞态检测的完整测试

```powershell
Set-Location e:\workspace\golangExpert\docs\02-backend-engineering\labs\lab03-pg-million-rows-and-redis
go vet ./...
go test -race -count=1 -v ./...
```

> **提示**：即便未启动 Docker，所有离线单元测试（游标编码、穿透/击穿/雪崩逻辑、`bcrypt`、JWT 攻防与 RBAC）也会 100% 通过；启动 Docker 后集成测试将自动连上真实 PostgreSQL 与 Redis 验证端到端行为。

### 第三步：运行百万级大表 + Redis + 安全鉴权一键量化实验

```powershell
# 全量运行（默认自动灌入 1,000,000 行测试订单，首次约 2~5 秒，二次运行自动复用）
go run ./cmd/lab03 --mode=all --rows=1000000

# 也可以按需单独运行某一项：
go run ./cmd/lab03 --mode=pg --rows=1000000
go run ./cmd/lab03 --mode=redis
go run ./cmd/lab03 --mode=auth

# 如需清空表并重新灌库：
go run ./cmd/lab03 --mode=pg --rows=1000000 --reseed
```

---

## 4. 预期输出参考（本机 32GB Docker 实测样本）

```text
[准备] 已高速灌入 1000000 行测试订单，耗时: 2.446s

[场景 A] 用户订单列表查询（WHERE user_id=42 AND status='paid' ORDER BY created_at DESC, id DESC LIMIT 20）
  ├─ 优化前（无二级索引）      : Parallel Seq Scan  | 耗时:    32.39 ms | Buffers: shared hit=14915 read=10813
  ├─ 创建覆盖索引+VACUUM 耗时  : 1.712s
  └─ 优化后（INCLUDE 覆盖索引）: Index Only Scan    | 耗时:     0.03 ms | Buffers: shared hit=1 read=3 | Heap Fetches: 0
  ★ 加速比: 约 1199.6 倍！

[场景 B] 深分页对比（翻到第 450000 行之后的 20 条已支付订单，结果一致性=true）
  ├─ 传统 OFFSET 450000        : Index Only Scan    | 耗时:    55.67 ms | Buffers: shared hit=1 read=4209
  └─ 游标分页 Keyset           : Index Only Scan    | 耗时:     0.04 ms | Buffers: shared hit=4 read=1 | Heap Fetches: 0
  ★ 深分页加速比: 约 1465.0 倍！

[场景 A] 缓存穿透对比（50 次恶意请求不存在的商品 ID=-999）
  ├─ 裸 Cache-Aside（无空值占位） : 数据库被打中 50 次！
  └─ 生产三防版（__NULL__ 短 TTL） : 数据库仅被打中 1 次（98% 拦截在 Redis 层）！

[场景 B] 缓存击穿对比（200 并发同时未命中同一爆款热点 ID=1001）
  ├─ 裸 Cache-Aside（无 singleflight） : 触发缓存惊群，数据库同时被打中 200 次！
  └─ 生产三防版（singleflight 合并）   : 数据库仅被打中 1 次，其余 199 个协程共享结果！

[4] RBAC 鉴权矩阵:
  ├─ 无 Token 访问管理员接口      : HTTP 401 (未认证)
  ├─ 普通 user 访问管理员接口     : HTTP 403 (无权限)
  ├─ admin 正常访问管理员接口     : HTTP 200 (放行)
  └─ admin 登出/封禁写入黑名单后  : HTTP 401 (立即吊销生效！)
```

---

## 5. 进阶自查实验（强烈建议自己试一遍！）

1. **亲手验证“索引失效”**：打开 `docker exec -it gx-postgres psql -U postgres`，分别运行下面两条 SQL，对比执行计划为何从 `Index Only Scan` 瞬间退化成 `Seq Scan`：
   ```sql
   EXPLAIN (ANALYZE, BUFFERS)
   SELECT id, amount_cents FROM lab03_orders WHERE user_id + 0 = 42 AND status = 'paid';

   EXPLAIN (ANALYZE, BUFFERS)
   SELECT id, amount_cents FROM lab03_orders WHERE status = 'paid' AND user_id = 42;
   ```
2. **观察 Redis 黑名单 Key 与 TTL**：在 PowerShell 执行 `docker exec -it gx-redis redis-cli --scan --pattern "lab03:*"` 观察空值占位符与认证黑名单的存储形态（注意：绝不用 `KEYS *`！）。
