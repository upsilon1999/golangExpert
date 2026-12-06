# FlashFlow V1 — 模块化单体服务运行与接口实战手册

> **监听端口**：`:8081`（严格对齐 [`docs/design/03-infra-and-docker-design.md`](../../../docs/design/03-infra-and-docker-design.md)）  
> **核心技术栈**：Go 1.23+ · Gin · `pgx/v5 + sqlc` · PostgreSQL 16 · Redis 7 · `golang-jwt/jwt/v5` · `bcrypt` · Prometheus `/metrics`  
> **配套深度文档**：
> - 架构与核心源码导读：[`../docs/v1-architecture.md`](../docs/v1-architecture.md)
> - `GoPulse` 压测打爆诊断报告：[`../docs/v1-loadtest-postmortem.md`](../docs/v1-loadtest-postmortem.md)
> - 架构决策记录：[`ADR-001 模块化单体优先`](../docs/adr/001-modular-monolith-first.md) · [`ADR-002 pgx+sqlc vs ORM`](../docs/adr/002-pgx-sqlc-over-orm.md)

---

## 1. 启动前准备（Windows PowerShell）

### 第一步：启动本机 Docker 核心底座（PostgreSQL 16 + Redis 7）
```powershell
Set-Location E:\workspace\golangExpert\infra
docker compose --profile core up -d
```
等待 `gx-postgres` 与 `gx-redis` 均为 `healthy`（首次启动会自动通过 `01-init-databases.sql` 创建 `flashflow` 数据库并安装 `pg_stat_statements` 扩展）。

### 第二步：启动 FlashFlow V1 服务（终端 A）
```powershell
Set-Location E:\workspace\golangExpert\projects\02-flashflow\v1-monolith
go run ./cmd/server
```
服务启动时会自动完成三件事：
1. 执行内嵌建表迁移 [`migrations/000001_init_schema.up.sql`](./migrations/000001_init_schema.up.sql)；
2. 幂等写入 2 个预设演示账号与 3 个限量秒杀商品；
3. 监听 `:8081` 并暴露 `/healthz`、`/readyz`、`/metrics` 与 `/api/v1/*`。

### 预设演示账号与商品（开箱即用）
| 角色 | 邮箱 | 密码 | 说明 |
| :--- | :--- | :--- | :--- |
| **管理员 (`admin`)** | `admin@flashflow.dev` | `Admin#2026` | 可访问 `/api/v1/admin/*`（创建商品、重置库存、查看压测对账快照） |
| **普通买家 (`user`)** | `demo@flashflow.dev` | `User#2026` | 可浏览商品、参与秒杀下单、查自己订单；访问 `/admin/*` 会被拦截返回 `403` |

预设秒杀商品：
- `#1`：`FLASH-PHONE-001`（AetherPhone 16 Pro 限量秒杀版，￥4999.00，初始库存 50）
- `#2`：`FLASH-GPU-002`（RTX 5090 开发者算力卡，￥12999.00，初始库存 20）
- `#3`：`FLASH-KEYB-003`（Gopher 定制机械键盘，￥599.00，初始库存 100）

---

## 2. 环境变量配置速查表

| 环境变量 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `HTTP_ADDR` | `:8081` | 服务监听地址 |
| `APP_ENV` | `development` | 设为 `production` 时强制拒绝默认开发密钥及实验模式 |
| `DATABASE_URL` | `postgres://postgres:postgres@localhost:5432/flashflow?sslmode=disable` | PostgreSQL 16 连接串 |
| `REDIS_ADDR` | `localhost:6379` | Redis 7 地址 |
| `JWT_SECRET` | 本地开发默认 48 字节串 | HS256 签名密钥（长度强制 `>= 32` 字节） |
| `DB_MAX_CONNS` | `15` | `pgxpool` 最大连接数（压测瓶颈核心观测参数） |
| `DB_QUERY_TIMEOUT` | `3s` | 单次下单数据库事务硬超时（压测实验 C2 建议设为 `1500ms`） |
| `ALLOW_LAB_MODES` | `true` | 是否允许请求切换 `unsafe` / `optimistic` / `work_ms` 实验开关 |
| `SIMULATED_TX_WORK_MS` | `0` | 全局事务内模拟耗时（毫秒），默认 0 |

---

## 3. 全接口清单与 Windows PowerShell 实操演练（终端 B）

> **PowerShell 避坑提示**：Windows PowerShell 5.1 中 `curl` 默认是 `Invoke-WebRequest` 别名；且向外部原生程序 `curl.exe` 传递 JSON 双引号时容易被参数解析剥离引号。因此下文统一采用 **PowerShell 原生 `Invoke-RestMethod` / `Invoke-WebRequest`**（发 JSON 零转义坑），GET 接口亦可直接用 `curl.exe`。

### 3.1 健康探针与 Prometheus 指标
```powershell
curl.exe -s http://127.0.0.1:8081/healthz
curl.exe -s http://127.0.0.1:8081/readyz
# 查看暴露给 Prometheus/Grafana 的核心指标（RED + Go Runtime + pgxpool）
(Invoke-WebRequest -UseBasicParsing http://127.0.0.1:8081/metrics).Content | Select-String "http_requests_total|flashflow_db_pool_"
```

### 3.2 认证、双 Token 轮转与即时登出黑名单
```powershell
# 1. 登录普通用户
$login = Invoke-RestMethod -Method Post -Uri "http://127.0.0.1:8081/api/v1/auth/login" `
  -ContentType "application/json" `
  -Body '{"email":"demo@flashflow.dev","password":"User#2026"}'
$access = $login.data.tokens.access_token
$refresh = $login.data.tokens.refresh_token

# 2. 查看当前资料（GET /api/v1/auth/me）
Invoke-RestMethod -Method Get -Uri "http://127.0.0.1:8081/api/v1/auth/me" `
  -Headers @{ Authorization = "Bearer $access" } | ConvertTo-Json -Depth 4

# 3. 尝试越权访问管理员接口 -> 触发 403 FORBIDDEN（验证 RBAC 鉴权边界）
curl.exe -i -X GET http://127.0.0.1:8081/api/v1/admin/products/1/stats `
  -H "Authorization: Bearer $access"

# 4. 使用 Refresh Token 一次性轮转新双 Token（旧 Refresh 立即作废）
$refreshBody = @{ refresh_token = $refresh } | ConvertTo-Json
$rotated = Invoke-RestMethod -Method Post -Uri "http://127.0.0.1:8081/api/v1/auth/refresh" `
  -ContentType "application/json" -Body $refreshBody
$access2 = $rotated.data.access_token

# 5. 故意重放已消费的旧 Refresh Token -> 立刻返回 401 REFRESH_TOKEN_REUSED！
$refreshBody | curl.exe -i -X POST http://127.0.0.1:8081/api/v1/auth/refresh `
  -H "Content-Type: application/json" -d "@-"
```

### 3.3 商品游标分页、Cache-Aside 防穿透与幂等秒杀下单
```powershell
# 1. 游标分页查询商品列表（无深分页 OFFSET）
curl.exe -s "http://127.0.0.1:8081/api/v1/products?limit=2"

# 2. 商品详情（第 1 次 miss 查库回填 Redis，第 2 次直接命中 Redis）
curl.exe -s http://127.0.0.1:8081/api/v1/products/1
# 访问不存在的商品（第 1 次写短 TTL 空值，第 2 次命中 Null Cache 拦截穿透）
curl.exe -i http://127.0.0.1:8081/api/v1/products/999999

# 3. 携带 X-Idempotency-Key 发起秒杀下单（连续发两次相同 Key，第 1 次 201，第 2 次 200 idempotent_hit=true，只扣 1 次库存！）
# 技巧：通过管道 + `-d "@-"` 把 JSON 从标准输入喂给 curl.exe，彻底规避 PowerShell 5.1 引号剥离坑
'{"product_id":1,"quantity":1}' | curl.exe -i -X POST http://127.0.0.1:8081/api/v1/orders/seckill `
  -H "Content-Type: application/json" `
  -H "Authorization: Bearer $access2" `
  -H "X-Idempotency-Key: my-order-demo-001" `
  -d "@-"

'{"product_id":1,"quantity":1}' | curl.exe -i -X POST http://127.0.0.1:8081/api/v1/orders/seckill `
  -H "Content-Type: application/json" `
  -H "Authorization: Bearer $access2" `
  -H "X-Idempotency-Key: my-order-demo-001" `
  -d "@-"

# 4. 查询当前用户的订单历史（游标分页）
curl.exe -s "http://127.0.0.1:8081/api/v1/orders?limit=10" `
  -H "Authorization: Bearer $access2"
```

---

## 4. 一键运行全部测试与 `GoPulse` 瓶颈压测

### 4.1 零依赖单元测试 + 静态分析 + 竞态检测（随时可跑，不依赖 Docker）
```powershell
Set-Location E:\workspace\golangExpert\projects\02-flashflow\v1-monolith
go vet ./...
go test -v -race ./...
```

### 4.2 真实 PostgreSQL + Redis 并发集成测试（验证 0 超卖、复现超卖、20 并发幂等去重）
```powershell
Set-Location E:\workspace\golangExpert\projects\02-flashflow\v1-monolith
$env:FLASHFLOW_INTEGRATION="1"
go test -v -race -run TestIntegration ./internal/service
```

### 4.3 联动项目一 `GoPulse` 压测打爆 V1（复现 5 组实验）
确保终端 A 已按 `DB_MAX_CONNS=15`、`DB_QUERY_TIMEOUT=1500ms` 启动 V1，然后在终端 B 执行：
```powershell
Set-Location E:\workspace\golangExpert\projects\02-flashflow\v1-monolith
powershell -ExecutionPolicy Bypass -File .\scripts\loadtest-v1.ps1
```
若你同时启动了可观测性栈（`infra/` 下 `docker compose --profile core --profile observability up -d`），压测期间打开 Grafana（`http://localhost:3000`，默认账号 `admin/admin`），即可在预置的 **`golangExpert Local Overview`** 看板中实时看到 `flashflow-v1` 的 **HTTP QPS 骤降与 P95 延迟飙升曲线**！

---

## 5. Stage 2 结业验收自检清单（全打勾即可进入 Stage 3！）

- [ ] 我已跑通 `go vet ./...`、`go test -v -race ./...` 与 `FLASHFLOW_INTEGRATION=1` 真实并发测试。
- [ ] 我已亲手跑通 `scripts/loadtest-v1.ps1`，并亲眼对比过 `unsafe` 超卖、`pessimistic` 打爆连接池（`503 DB_OVERLOADED`）与 `optimistic` 冲突风暴的实测数据。
- [ ] 我能用自己的话解释清楚：为什么 `CHECK (available_stock >= 0)` 拦不住 `unsafe` 丢失更新，以及为什么单靠调大 `DB_MAX_CONNS` 救不了单热点 SKU 秒杀。
- [ ] 我已阅读 [`ADR-001`](../docs/adr/001-modular-monolith-first.md) 与 [`ADR-002`](../docs/adr/002-pgx-sqlc-over-orm.md)，理解“先模块化单体，用压测驱动拆分”的架构师思维。
