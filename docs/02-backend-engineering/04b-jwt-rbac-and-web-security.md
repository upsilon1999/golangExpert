# 04b — 生产级安全鉴权：密码慢哈希、JWT 双 Token 轮转吊销、RBAC 与 Web 安全防线

> **所属阶段**：Stage 2B（下）— 后端身份认证、权限控制与安全边界  
> **建议学习时长**：3.5 ~ 4.5 小时  
> **前置阅读**：
> - [02 — 从 `net/http` 到 Gin 生产架构、Clean Architecture 与手动依赖注入](./02-gin-production-architecture.md)
> - [04a — Redis 底层架构、`go-redis/v9` 工程化与高并发缓存三大灾难防御](./04a-redis-internals-and-caching-patterns.md)  
> **下一阶段**：Stage 2 里程碑实战 — 项目二 `FlashFlow` V1 模块化单体与压测瓶颈诊断（即将开启 `M2-T4`）  
> **配套实验**：[Mini-Lab 3 — PostgreSQL 百万级大表调优 + Redis 缓存三防 + JWT/RBAC 安全鉴权实战](./labs/lab03-pg-million-rows-and-redis/README.md)

---

## 1. 学习目标（学完本篇你能做到什么？）

- [ ] 能够讲清为什么数据库绝不能存明文或裸 `SHA-256` 密码，并能用 Go 官方扩展库 `golang.org/x/crypto/bcrypt` 实现带随机盐（Salt）的慢哈希与常量时间校验。
- [ ] 能够亲手解剖 **JWT（JSON Web Token）** 的三段式结构（`Header.Payload.Signature`），彻底破除“JWT 加密不可见”的误区，并精准拦截 **`alg: none` 算法绕过**、**Payload 篡改**与**时序攻击**。
- [ ] 能够设计并落地生产级 **Access + Refresh 双 Token 架构**，结合 **Redis Refresh 白名单轮转（Rotation + 重放检测）** 与 **Access 剩余寿命黑名单**，彻底解决“JWT 无法登出和踢人下线”的经典死穴。
- [ ] 能够清晰区分 **认证（401）vs 授权 RBAC（403）** 并落地中间件链，同时建立覆盖 **水平越权（IDOR）、SQL 注入、CORS 白名单、XSS/CSRF 与基础登录防爆破** 的全栈安全防线。

---

## 2. TS / Python 心智对照（从“前端存 Token”切换到“后端守卫信任边界”）

> **一句话建立直觉**：做前端开发时，登录鉴权对你而言通常只有 3 步：`POST /login` 拿到 `token` → 塞进 `localStorage` 或 Cookie → Axios 拦截器往请求头挂 `Authorization: Bearer <token>`。  
> **但切换到后端架构师视角，第一条铁律就是：永远不要相信来自客户端的任何字节（Never Trust Client Input）！** 浏览器里的按钮隐藏、前端路由守卫、甚至前端发来的 `user_id` 和 `role`，黑客用一行 `curl` 就能在 1 秒内全部绕过！**真正守住公司数据底线的，永远是后端每一条接口上的加密验签、权限核对与参数化查询！**

| 安全与鉴权维度 | 前端工程师熟悉的世界 | 后端架构师必须守住的防线（Go 实战） |
| :--- | :--- | :--- |
| **用户密码** | 表单里收集明文密码通过 HTTPS 发给后端 | 后端入库前必经 **`bcrypt` / `argon2id` 慢哈希 + 随机盐**，连 DBA 拿到整库也反推不出原密码 |
| **JWT 令牌** | 调 `jwtDecode(token)` 直接在前端读用户名和角色 | JWT 只是 **Base64URL 编码 + 防篡改数字签名**（明文可见！）；后端必须严校算法白名单 + 签名 + 过期 + 吊销黑名单 |
| **登出 / 封号** | 前端 `localStorage.removeItem('token')` 就算退出 | 如果黑客提前抄走了 Token，只删前端没用！后端必须用 **短命 Access + Redis 黑名单 + Refresh 轮转销毁**让令牌立即作废 |
| **权限控制** | 前端 `v-if="user.role === 'admin'"` 隐藏按钮 | 后端路由挂 **RBAC 中间件（`403`）**，且单条资源查询必须做 **归属权校验（防水平越权 IDOR）** |
| **防注入攻击** | 框架模板（React/Vue）默认转义 HTML 防 XSS | 后端所有 SQL 严禁字符串拼接，100% 使用 **`$1` 参数化查询 + `sqlc`** |

---

## 3. 核心原理深度剖析

### 3.1 密码存储底线：为什么绝不能用 `MD5` 或 `SHA-256` 存密码？

初学者常以为：“我不存明文，我把密码算一个 `sha256(password)` 再存数据库，很安全吧？”
**非常危险！一旦数据库脱库，这种密码几分钟就被破解一大半！** 原因有二：
1. **相同密码哈希值完全一样（彩虹表攻击）**：如果 1000 个用户都用了 `123456`，裸 `SHA-256` 算出的哈希一模一样，黑客对照预先算好的“常见密码哈希字典（彩虹表）”瞬间秒解！
2. **`SHA-256` 天生太快了！**：`SHA-256` 是为了高速校验文件完整性设计的，一块消费级 RTX 显卡每秒可以暴力尝试 **上百亿次** `SHA-256`！哪怕你手动拼了随机盐（Salt），8 位普通密码照样几小时被暴力跑穿。

**工业界正确武器：自适应慢哈希算法 `bcrypt`（或更新一代的 `argon2id`）**
- **为什么提及 `argon2id`？** `argon2id` 是 OWASP 最新推荐的**内存硬（Memory-Hard）慢哈希算法**——不仅消耗 CPU，还强制占用几十 MB 内存，能进一步抗衡专业矿机（ASIC）与高端 GPU；而 **`bcrypt`** 生态最普及、零额外 C 依赖、Go 官方 `golang.org/x/crypto/bcrypt` 原生支持，在绝大多数业务系统中依然是完全合格的生产标准。
- **自动加随机盐（Salt）**：哪怕两个用户密码都是 `GoArchitect#2026`，`bcrypt` 每次都会自动生成 16 字节真随机盐并嵌在结果串里，存库的两条哈希完全不同（详见 `TestBcryptPasswordHashAndVerify` 验证）。
- **故意拖慢计算速度（Cost 因子）**：`bcrypt.DefaultCost = 10` 会执行 $2^{10} = 1024$ 轮密钥扩展，正常登录用户多等 **35 ~ 80 毫秒**完全无感（我们的 `lab03` 实测 `36ms`），但黑客的 GPU 暴力破解算力直接暴跌 **10 万倍以上**！
- **踩坑提醒**：`bcrypt` 内部只截取密码前 **72 字节**，因此在 [password.go](./labs/lab03-pg-million-rows-and-redis/internal/auth/password.go) 中我们显式校验 `8 <= len(plain) <= 72`，防止超长密码被静默截断。

---

### 3.2 彻底解剖 JWT：它不是加密，而是“带防伪钢印的明文通行证”

一条标准的 JWT 长这样，由英文句点 `.` 分隔为 **3 段 Base64URL 字符串**：

```text
eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9   .   eyJzdWIiOiJ1c2VyLTQyIiwicm9sZSI6ImFkbWluIiwidHlwIjoiYWNjZXNzIiwiZXhwIjoxNzgwMzA4OTAwfQ   .   9aX8k...
└───────────── 第一段 Header ─────────────┘   └───────────────────────── 第二段 Payload (Claims) ─────────────────────────┘   └── 第三段 Signature ──┘
       {"alg":"HS256","typ":"JWT"}                 {"sub":"user-42","role":"admin","typ":"access","jti":"...","exp":...}          HMAC-SHA256(Header.Payload, Secret)
```

看清三大本质（打破 90% 新手的认知误区）：
1. **Header 和 Payload 只是 Base64URL 编码，不是加密！** 任何人把前两段扔进浏览器控制台 `atob()` 就能瞬间看清里面的所有字段。因此 **Payload 严禁存放密码、身份证号、手机号、银行卡号等敏感信息**！
2. **安全的核心在第三段 Signature（签名）**：服务端用只有自己知道的高强度密钥 `Secret`（至少 32 字节 / 256-bit），对 `Header + "." + Payload` 计算 **HMAC-SHA256**。黑客如果把 Payload 里的 `"role":"user"` 偷偷改成 `"role":"admin"`，他没有服务端 `Secret`，算不出匹配的新签名，验签瞬间报错！
3. **两大必须写进代码肌肉记忆的验签红线**（已在 [jwt.go](./labs/lab03-pg-million-rows-and-redis/internal/auth/jwt.go#L240-L289) 完整实现）：
   - **防 `alg: none` 绕过与 `RS256 → HS256` 算法混淆攻击**：JWT 规范里历史上存在 `"alg": "none"`（免签名模式）；另外，常见签名算法分两大类——**对称签名 `HS256`**（签发和验签共用同一把保密 `Secret`）和 **非对称签名 `RS256`**（私钥签发、**公开的公钥**验签）。如果服务端原本用 `RS256`，却傻傻按 Token Header 里自己写的 `alg` 决定验签方式，黑客就能把 Header 改成 `HS256`，并用人人都能下载到的**公开公钥**作为 `HS256` 密钥伪造任意管理员签名！**铁律：验签前必须强制白名单断言 `hdr.Alg == "HS256"`**（使用工业界库 `github.com/golang-jwt/jwt/v5` 时，必须显式传 `jwt.WithValidMethods([]string{"HS256"})`！）。
   - **防时序攻击（Timing Attack）**：普通字符串比较 `gotSig == expectedSig` 会在第 1 个不匹配字节立刻返回，黑客通过统计微秒级耗时差异可逐字节猜出签名。**铁律：必须使用常量时间比对 `hmac.Equal(gotSig, expectedSig)`**（或 `crypto/subtle.ConstantTimeCompare`）！

---

### 3.3 破除 JWT 死穴：Access + Refresh 双 Token 轮转与 Redis 即时吊销

纯无状态 JWT 有一个臭名昭著的死穴：**发出去的 Token 在过期之前收不回来！**
如果给单个 JWT 设了 7 天有效期，用户第 1 天发现账号被盗立刻点击“退出登录 / 修改密码”，黑客手里抄走的那个 JWT 在剩下 6 天里**依然有效**！

**工业界标准解药：双 Token + Redis 轻量状态混合架构（在 `lab03` 已完整跑通）**
1. **短命 Access Token（有效期 15 分钟，`typ: "access"`）**：随每次业务请求放在 `Authorization: Bearer <access>`，高频接口快速验签；万一被盗，自然暴露窗口极短。
2. **长命 Refresh Token（有效期 7 天，`typ: "refresh"`）**：仅用于调用 `POST /api/v1/auth/refresh` 换取新 Token，**严禁被业务接口接受**（我们代码里强制校验 `claims.Typ == "access"`），且其唯一编号 **`jti`** 登记在 **Redis 白名单**（`auth:refresh:<jti>`）中！
3. **Refresh Token Rotation（一次性轮转 + 盗用重放检测）**：每次用 Refresh Token 换新双 Token 时，服务端立刻把旧 `jti` 从 Redis 删除并签发全新 `jti`。如果黑客盗用了一个已经被合法用户刷新过的旧 Refresh Token，服务端发现白名单里已查无此 `jti`，立刻抛出 **`ErrRefreshReused`**（生产中可直接触发风控告警并强制该用户全端下线）！
4. **即时登出 / 封禁黑名单（极低内存开销）**：当用户主动点击“登出”或管理员封禁该账号时，服务端把当前 Access Token 的 `jti` 写入 Redis 黑名单 **`auth:blacklist:<jti>`**，并把 **TTL 精确设为 `time.Until(exp)`（令牌剩余寿命，最多 15 分钟）**！令牌一过期黑名单自动消失，Redis 内存占用微乎其微，却换来了**毫秒级全站即时吊销**！

```mermaid
sequenceDiagram
    participant C as 客户端
    participant API as Go 后端 (AuthMiddleware)
    participant R as Redis (白名单 & 黑名单)

    Note over C,R: 阶段 1：登录颁发双 Token
    C->>API: POST /login (校验 bcrypt 密码)
    API->>R: SET auth:refresh:<r_jti1> = userID (EX 7d)
    API-->>C: 返回 AccessToken(15m) + RefreshToken(7d)

    Note over C,R: 阶段 2：正常调用业务接口
    C->>API: GET /orders (Bearer AccessToken)
    API->>API: 1. 强校 alg==HS256 + hmac.Equal + typ==access + 未过期
    API->>R: 2. GET auth:blacklist:<a_jti1> (未命中 = 未吊销)
    API-->>C: 200 OK

    Note over C,R: 阶段 3：Access 过期 → Refresh 一次性轮转
    C->>API: POST /auth/refresh (RefreshToken #1)
    API->>R: 检查并 DEL auth:refresh:<r_jti1> → 写入新 <r_jti2>
    API-->>C: 返回全新 AccessToken #2 + RefreshToken #2

    Note over C,R: 阶段 4：主动登出 / 封禁即时失效
    C->>API: POST /logout (AccessToken #2)
    API->>R: SET auth:blacklist:<a_jti2> = 1 (EX 剩余有效期)
    C->>API: 再次携 AccessToken #2 调接口
    API-->>C: 401 Unauthorized（立刻拦截！）
```

> **使用工业界库 `github.com/golang-jwt/jwt/v5` 的等价写法提示**：在项目二 `FlashFlow` 及真实项目中，我们通常选用成熟的 `github.com/golang-jwt/jwt/v5`（而在 `lab03` 我们用纯标准库实现了完整底层让你彻底看透每一字节）。使用 `jwt/v5` 验签时，切记传递强制选项：
> ```go
> token, err := jwt.ParseWithClaims(raw, &MyClaims{}, keyFunc,
>     jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}), // 必加！防 alg:none / RS256 混淆
>     jwt.WithExpirationRequired(),                                  // 必加！强制要求存在 exp 字段
> )
> ```

---

### 3.4 RBAC 权限中间件与最容易被忽略的“水平越权（IDOR）”

先把两个天天被混用的概念钉死在脑海里：
- **认证（Authentication，简称 AuthN）**：回答 **“你是谁？”** → 没带 Token、Token 过期、签名不对、已被吊销，统一返回 **`401 Unauthorized`**。
- **授权（Authorization，简称 AuthZ / RBAC）**：回答 **“你有没有资格干这件事？”** → 你已经成功证明你是普通用户 `user-100`，但你试图调用 `DELETE /api/v1/admin/products/1001`，必须返回 **`403 Forbidden`**！

在 Go（`net/http` 或 Gin）中，两者天然拆成两层可自由组合的中间件（见 [middleware.go](./labs/lab03-pg-million-rows-and-redis/internal/auth/middleware.go)）：
1. `AuthMiddleware(mgr)`：验签、查黑名单，把 `Claims` 放进未导出自定义 Key 的 `context.Context`（注意 Stage 1 红线：绝不用裸字符串 `"user"` 当 `context.WithValue` Key！）。
2. `RequireRoles("admin")`：从 Context 取出 `Claims`，核对 `Role` 是否在白名单内，不在直接返 `403` 并终止链条（在 Gin 中务必 `c.AbortWithStatusJSON(403, ...); return`！）。

#### 🚨 后端头号高危业务漏洞：水平越权（IDOR — Insecure Direct Object Reference）
即使你的 JWT 验签和 RBAC 中间件写得无懈可击，80% 的初级后端依然会写出下面这个致命漏洞：
```go
// ❌ 致命水平越权（IDOR）！用户 A（id=100）登录后，直接把 URL 里的订单号改成用户 B 的订单 9999，
// 接口竟然把别人的收货地址、手机号和订单详情全吐出来了！
func (h *OrderHandler) GetOrder(w http.ResponseWriter, r *http.Request) {
    orderID := parseID(r.PathValue("id"))
    order, err := h.repo.GetOrderByID(r.Context(), orderID) // 没校验归属权！
    writeJSON(w, order)
}
```
- **✅ 正确铁律（数据归属权双锁）**：所有涉及个人数据的查询/修改/删除 SQL，**永远从服务端可信 `Claims.Sub` 取当前登录用户 ID**（绝不信任前端 Body/Query 传来的 `user_id`！），并在 SQL `WHERE` 条件里写死归属权过滤：
  ```sql
  SELECT id, item_sku, amount_cents, status
  FROM orders
  WHERE id = $1 AND user_id = $2; -- $2 必须来自已验签的 JWT Claims.Sub！
  ```

---

### 3.5 后端 Web 安全五大必修边界

1. **SQL 注入（SQL Injection）零容忍**：
   - **❌ 灾难写法**：`fmt.Sprintf("SELECT * FROM users WHERE email = '%s'", req.Email)`。黑客输入 `' OR '1'='1` 直接拖光整张表，输入 `'; DROP TABLE orders; --` 直接删库！
   - **✅ 唯一根治法**：100% 使用参数化查询占位符（`$1, $2`）+ `sqlc`；占位符只传递“数据值”，数据库内核在语法树解析阶段就把数据与 SQL 指令彻底隔离！
   - **隐蔽角落（动态排序 `ORDER BY`）**：SQL 占位符无法用于列名或 `ASC/DESC`，此时**绝不能直接拼接前端传来的 `sortBy` 字符串**，必须用代码级白名单 `switch` 映射：
     ```go
     var orderClause string
     switch req.SortBy {
     case "price_asc":  orderClause = "price_cents ASC, id ASC"
     case "price_desc": orderClause = "price_cents DESC, id DESC"
     default:           orderClause = "created_at DESC, id DESC"
     }
     ```
2. **CORS（跨域资源共享）白名单铁律**：
   - 浏览器同源策略的本质是保护用户；配置后端 CORS 中间件时，**严禁把 `AllowOrigins: ["*"]` 与 `AllowCredentials: true` 同时开启**（或反射任意 `Origin` 头），必须从环境变量读取明确受信任的前端域名白名单（如 `https://app.example.com`）。
3. **XSS / CSRF 与前端 Token 存放权衡**：
   - **XSS（跨站脚本注入）**：若页面存在 XSS 漏洞，放在 `localStorage` 里的 Token 会被恶意 JS 一行读走；后端接口应保持 JSON 返回并设置 `X-Content-Type-Options: nosniff`，对用户输入的富文本严格做消毒白名单。
   - **CSRF（跨站请求伪造）**：若把 Refresh Token 放在浏览器 Cookie 中自动携带，必须显式设置 **`HttpOnly`**（JS 读不到，防 XSS 盗取）+ **`Secure`**（仅 HTTPS 传输）+ **`SameSite=Lax` 或 `Strict`**（阻断跨站恶意表单自动带 Cookie）！因此现代主流高安全 SPA 架构常采用：**Access Token 仅放前端内存变量（页面刷新后静默刷出），Refresh Token 放 `HttpOnly + Secure + SameSite=Strict` Cookie**。
4. **防信息泄露与账号枚举**：
   - 登录失败时，**不要区分返回“该邮箱未注册”和“密码错误”**，统一返回 `401: "invalid email or password"`，防止黑客批量撞库探测已注册账号清单；
   - 任何 500 报错绝不把原始 `pgconn.PgError`、表名、SQL 语句或堆栈吐给前端，只记录在服务端 `slog` 日志并返给前端通用 `request_id`。
5. **登录与敏感接口防暴力撞库（基于 Redis 计数器）**：
   - 哪怕用了 `bcrypt`，如果黑客开 500 台肉鸡对同一账号每秒发起 500 次登录尝试，依然会把你的 CPU 跑满（每次 `bcrypt` 吃 36ms CPU）！
   - **必备防线**：基于 Redis 对 `login:fail:<ip>` 和 `login:fail:<email>` 实施频率限制（例如 15 分钟内连续失败 5 次即返回 `429 Too Many Requests`）。注意一个经典并发坑：不要分成两步 `INCR` 后如果 `count == 1` 再 `EXPIRE`（若进程在两步之间崩溃，Key 将永久不过期导致用户被永久封号！）；Redis 7+ 可用 `Pipeline` 组合 **`INCR` + `ExpireNX`（仅当无过期时间时设 TTL）**：
     ```go
     pipe := rdb.Pipeline()
     cntCmd := pipe.Incr(ctx, "login:fail:"+clientIP)
     pipe.ExpireNX(ctx, "login:fail:"+clientIP, 15*time.Minute)
     if _, err := pipe.Exec(ctx); err == nil && cntCmd.Val() > 5 {
         // 返回 429 Too Many Requests
     }
     ```
     更精细的令牌桶与原子 Lua 滑动窗口限流我们将在 **Stage 3B（`04a-resilience-patterns.md`）** 深入展开。

---

## 4. 高发踩坑与反模式（红黑榜）

### 坑 1：把 JWT 密钥写死在代码里，或用 `"secret123"` 这种弱密钥
- **❌ 错误写法**：`var jwtSecret = []byte("my-secret-key")` 提交到 GitHub。一旦代码仓库泄露，或者黑客拿常用字典离线跑几秒，就能随意签发全站任意管理员 Token！
- **✅ 正确写法**：密钥必须通过环境变量 / 密钥管理系统（KMS / Vault）注入，启动时 Fail-Fast 强制校验长度 **`>= 32 字节（256-bit）`**（正如我们在 `NewTokenManager` 中的硬校验）。

### 坑 2：不区分 `Access Token` 和 `Refresh Token` 类型
- **❌ 错误写法**：两个 Token 用同一密钥签发、字段一模一样只是过期时间不同。结果用户（或黑客）直接拿着 7 天有效期的 Refresh Token 放进 `Authorization: Bearer` 调业务接口，短命 Access Token 的安全设计形同虚设！
- **✅ 正确写法**：Claims 中强制携带 `typ: "access"` / `typ: "refresh"`（或使用两把完全不同的签名密钥），验签入口强断言类型。

### 坑 3：忘记用 `hmac.Equal` 比对签名，或验签没锁死 `alg`
- 见上文 3.2 节，这二者是安全审计报告里最高频的 2 个高危 CVE 根因。

### 坑 4：Gin 鉴权中间件里漏写 `return`（重温 Stage 2A 红线）
- **❌ 错误写法**：`c.AbortWithStatusJSON(401, ...)` 后忘记 `return`，紧接着下面又写了其他逻辑甚至误调了 `c.Next()`。
- **✅ 正确写法**：任何鉴权拦截响应后，**下一行永远紧跟 `return`**！

---

## 5. 架构权衡与 AI 代码审计提示

### 5.1 没有银弹：三大后端会话认证架构选型矩阵

| 方案 | 原理 | 优点 | 代价与适用边界 |
| :--- | :--- | :--- | :--- |
| **传统有状态 Session + Redis** | 发一个随机不透明 `SessionID` 放 Cookie，用户信息全存 Redis | 天然支持即时踢人、改权限立刻生效、前端完全看不到内部字段 | 每次请求必须查一次 Redis；跨域/多端（App+小程序+Web）配置略繁琐；非常适合中后台管理系统 |
| **纯无状态单 JWT** | 服务端只验签名，完全不查库不查 Redis | 极简、零外部状态依赖 | **无法主动吊销/踢人、改角色延迟生效**；仅适合极短命内部服务间凭证（如 1~5 分钟） |
| **Access + Refresh 双 Token + Redis 轻量黑/白名单（推荐！）** | 短命 Access（15m）+ Redis 吊销黑名单 + 长命 Refresh（7d）一次性轮转 | 兼顾多端通用性、低存储成本与**即时吊销/防重放盗用** | 复杂度略高于纯 JWT；最适合现代全栈 SaaS、电商（项目二 `FlashFlow`）与开放 API 平台 |

### 5.2 AI 生成代码审查哨兵
> 如果你让 AI 帮你写 Go 登录、JWT 或权限代码，它最常犯的 5 个安全漏洞是：
> 1. **直接用 `sha256.Sum256` 存密码，或者为了省事明文比对**：立刻打回，强制改用 `bcrypt` / `argon2id`！
> 2. **用 `jwt.Parse` 时不校验签名算法白名单（漏写 `WithValidMethods` 或 `token.Method.(*jwt.SigningMethodHMAC)` 校验）**：存在致命 `alg:none` 或 `RS256→HS256` 混淆漏洞！
> 3. **把用户提交的 `req.UserID` 直接塞进 SQL `WHERE user_id = $1` 而不从 JWT Context 提取**：直接送出水平越权（IDOR）大漏洞！
> 4. **给 `GET /users/:id` 直接 `json.Marshal(userModel)` 把 `PasswordHash` 字段序列化吐给前端**：结构体密码字段必须打上 **`json:"-"`** 铁锁！
> 5. **生成动态筛选/排序 SQL 时直接 `fmt.Sprintf("ORDER BY %s", sort)`**：高危 SQL 注入，必须改成 `switch` 固定白名单！

---

## 6. 动手实验（Hands-on）

在 `lab03` 中亲自跑通密码哈希、JWT 攻防、Refresh 轮转重放拦截、Redis 即时吊销与 RBAC 矩阵：

```powershell
Set-Location e:\workspace\golangExpert\docs\02-backend-engineering\labs\lab03-pg-million-rows-and-redis
go run ./cmd/lab03 --mode=auth
go test -race -count=1 -v ./internal/auth
```

**预期验收标准**：
1. `TestJWTDualTokenSecurityAndRevocation` 完整拦截 **Refresh 冒充 Access**、**`alg:none` 伪造攻击**、**Payload 角色篡改**、**旧 Refresh Token 重放**、**黑名单即时吊销**与**超时过期**；
2. `TestRBACMiddleware` 精准返回 `401`（无 Token / 非法 Token）、`403`（普通用户调管理员接口）、`200`（管理员放行）以及吊销后的 `401`！

---

## 7. 思考题与自测（Check Your Understanding）

1. **安全攻防题**：假设攻击者通过某次前端 XSS 漏洞窃取了一名用户的 `Refresh Token`（此时用户的合法浏览器也还持有同一份 `Refresh Token`）。在我们的 **Refresh Token Rotation（一次性轮转）** 机制下，当攻击者和合法用户先后去刷新 Token 时会发生什么？系统如何感知到令牌已经失窃？
2. **权限设计题**：为什么在写 `GET /api/v1/orders/:id` 接口时，哪怕已经在路由层挂了 `AuthMiddleware` 和 `RequireRoles("user", "admin")`，依然必须在业务层校验 `order.UserID == claims.Sub`（管理员除外）？如果普通用户访问了不属于自己的订单 ID，应该返回 `403` 还是 `404`？各有什么考量？
3. **架构设计题**：如果某个拥有 10 万在线用户的系统发生严重安全事件，需要**瞬间强制某个用户名下在手机、网页、iPad 上登录的 5 个 Access Token 全部同时失效**，但你手头并没有把这 5 个 Access Token 的 `jti` 存进黑名单，你会怎么利用 Redis 设计一个 `O(1)` 内存的“按用户维度全端踢下线”机制？

<details>
<summary>点击展开：架构师参考分析思路（建议先独立思考 3 分钟再看）</summary>

1. **参考思路 1**：在一次性轮转机制下，每个 Refresh Token 的 `jti` 只能使用 1 次，用完即从 Redis 删除并换发新 `jti`。无论谁先一步刷新成功，后一步拿着旧 `Refresh Token` 去刷新的那一方都会立刻命中“白名单查无此 `jti`”并触发 **`ErrRefreshReused` 重放告警**！服务端一旦检测到已轮转的旧 `jti` 被重放，即可 100% 断定该令牌家族已泄露，立即吊销该用户全部活跃 Refresh Token，强迫用户重新输入密码登录，彻底把黑客踢出局。
2. **参考思路 2**：路由层 RBAC 只能校验**垂直权限（你是不是登录用户/管理员）**，管不了**水平权限（这条订单是不是你自己的）**，缺少归属校验就是高危 IDOR 漏洞。返回 **`404 Not Found`** 往往比 `403 Forbidden` 更安全（在非公开资源场景下），因为 `403` 会向攻击者泄露“这个订单 ID 确实存在，只是不属于你”（存在资源 ID 枚举风险），而 `404` 同时隐藏了资源是否存在与归属信息。
3. **参考思路 3**：非常经典的架构优化——**“用户级令牌版本 / 撤销时间戳（`auth:user_revoked_before:<userID>`）”**！踢人或修改密码时，只需往 Redis 写入 1 个 Key：`auth:user_revoked_before:user-42 = 当前Unix时间戳`（TTL 设为 Access Token 的最大有效期 15 分钟即可）。`AuthMiddleware` 验签时，只需额外比对一行：**如果 `claims.IAT < revokedBefore`，说明该 Token 是在改密/踢人之前签发的，全部直接拒绝返回 `401`！** 1 个 Key 就能瞬间作废该用户在全平台 100 台设备上的所有旧 Access Token！

</details>
