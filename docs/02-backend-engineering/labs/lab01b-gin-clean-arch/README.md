# Mini-Lab 1B：Gin 生产级架构、统一错误映射与务实版 Clean Architecture 实验

> **类型**：Mini-Lab（架构分层 + 依赖反转 + 可测试性实战）  
> **前置阅读**：[02 — 从 `net/http` 到 Gin 生产架构、Clean Architecture 与手动依赖注入](../../02-gin-production-architecture.md)  
> **核心训练能力**：搭建清晰的分层工程目录（`domain` / `service` / `repository` / `transport/httpapi` / `cmd/server`）、使用 Gin + `log/slog` + 统一错误映射中间件、通过“消费方定义小接口 + 手动 DI”实现零 HTTP/零 DB 依赖的极速单元测试

---

## 1. 目录结构与依赖方向一览

```text
lab01b-gin-clean-arch/
├── cmd/server/main.go                    # Composition Root（唯一组装全部依赖的入口 + http.Server 优雅停机）
└── internal/
    ├── config/config.go                  # 12-Factor 环境变量强类型配置 + Fail-Fast 校验
    ├── domain/                           # 【核心层】纯业务实体 + 领域哨兵错误（零 Gin/零 DB 依赖！）
    ├── service/                          # 【用例层】定义 ProductRepository 小接口 + 核心业务规则 + 纯内存单测
    ├── repository/memory/                # 【数据适配层】隐式实现 service.ProductRepository
    └── transport/httpapi/                # 【HTTP 适配层】Gin 路由、DTO 校验、统一错误映射、slog 中间件
```

---

## 2. 一键运行静态检查与全量测试（Windows PowerShell）

```powershell
Set-Location E:\workspace\golangExpert\docs\02-backend-engineering\labs\lab01b-gin-clean-arch

# 1. 静态代码分析
go vet ./...

# 2. 运行全部单元测试（含纯 Service 层 Fake 测试 + Gin 端到端 httptest + 并发 -race 检测）
go test -v -race ./...
```

---

## 3. 启动真实服务并验证接口（Windows PowerShell）

打开 **终端 A** 启动服务（设置可选写接口密钥 `ADMIN_API_KEY`）：

```powershell
Set-Location E:\workspace\golangExpert\docs\02-backend-engineering\labs\lab01b-gin-clean-arch
$env:ADMIN_API_KEY="dev-secret-123"
go run ./cmd/server
```

打开 **终端 B** 验证统一响应信封与错误映射：

```powershell
# 1. 查询商品列表
curl.exe -i http://localhost:8080/api/v1/products

# 2. 不带密钥创建商品 -> 401 UNAUTHORIZED
curl.exe -i -X POST http://localhost:8080/api/v1/products `
  -H "Content-Type: application/json" `
  -d '{"sku":"KB-999","name":"静音键盘","price_cent":29900,"stock":15}'

# 3. 故意传非法参数（price_cent=0）-> 400 VALIDATION_FAILED
curl.exe -i -X POST http://localhost:8080/api/v1/products `
  -H "Content-Type: application/json" `
  -H "X-API-Key: dev-secret-123" `
  -d '{"sku":"A","name":"短SKU","price_cent":0,"stock":1}'

# 4. 正常创建 -> 201 Created；再发一次同样 SKU -> 409 DUPLICATE_SKU
curl.exe -i -X POST http://localhost:8080/api/v1/products `
  -H "Content-Type: application/json" `
  -H "X-API-Key: dev-secret-123" `
  -d '{"sku":"KB-999","name":"静音键盘","price_cent":29900,"stock":15}'
```

测试完毕后，在终端 A 按 `Ctrl+C`，观察 `gin_graceful_shutdown_started` 与 `gin_server_stopped_cleanly` 优雅停机日志。
