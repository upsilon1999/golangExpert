# 04 — 错误处理哲学：`error` 链、`Is`/`As` 与 `panic`/`recover` 红线

> **所属阶段**：Stage 1A（核心容器、抽象机制与错误处理）  
> **建议学习时长**：2 ~ 2.5 小时  
> **前置阅读**：[03a — 结构体组合、隐式 Interface 与著名的 nil 接口陷阱](./03a-composition-and-interfaces.md)、[03b — Go 泛型机制与工程克制使用准则](./03b-generics-and-practical-patterns.md)  
> **下一阶段**：Stage 1B — 并发编程核心（`05-goroutine-and-gmp-scheduler.md`）

---

## 1. 学习目标（学完本篇你能做到什么？）

- [ ] 能够解释 Go **Error-as-Value（错误即普通值）** 的设计本质（内置 `error` 接口），熟练区分普通错误、**哨兵错误（Sentinel Error）**与**自定义结构化错误类型**的适用边界。
- [ ] 能够使用 `fmt.Errorf("...: %w", err)` 构建完整的**分层错误包装链**，熟练运用 `errors.Is`、`errors.As` 与 `errors.Join` 跨多层精准识别根因与提取业务错误码。
- [ ] 能够说出 `%w` 与 `%v` 在包边界封装上的架构差异，并贯彻 **“只处理一次（Handle Once）”** 铁律，彻底告别日志里同一个报错被打印 5 遍的噪音灾难。
- [ ] 能够严守 **`panic` / `recover` 生产红线**：知道 `recover()` 为什么必须直接写在 `defer` 函数体内，明确哪两类极端场景才允许使用 `panic`/`recover`。

---

## 2. TS / Python 心智对照（从你已知的世界切入）

> **一句话建立直觉**：在 JS/Python 中，错误像“高空抛物（`throw/raise`）”——从第 8 层调用栈突然炸开，一路穿透中间 7 层直到被某个遥远的 `try-catch` 接住；而在 Go 中，**错误就像餐厅里每道菜附带的质检单（普通返回值）**——每一层拿到后必须亲眼看一眼 `if err != nil`，当场决定自己修好、记账降级、还是贴上本层上下文标签继续往上交！

| 错误处理维度 | TypeScript / JavaScript | Python | Go（核心心智） |
| :--- | :--- | :--- | :--- |
| **错误表示** | `Error` 异常对象 | `Exception` 异常类继承树 | 内置极简接口 `type error interface { Error() string }`（**任何实现该方法的类型都是 error**） |
| **传播机制** | `throw` 隐式中断并沿调用栈冒泡 | `raise` 隐式中断并冒泡 | **显式作为最后一个返回值** `(val, err)`，由调用方当场 `if err != nil` 决策 |
| **保留根因链** | `new Error("msg", { cause: err })` | `raise NewErr() from err` | **`fmt.Errorf("context: %w", err)`** 自动串联成可解包错误链 |
| **类型/根因判断** | `err instanceof CustomError` | `except CustomError:` | **`errors.Is(err, target)`**（值匹配整条链）与 **`errors.As(err, &target)`**（类型提取整条链） |
| **严重崩溃** | 未捕获异常导致进程退出 | 未捕获异常退出 | **`panic` 仅限不可恢复的程序 Bug/启动致命错**；顶层边界用 `defer + recover()` 兜底防进程雪崩 |

---

## 3. 核心原理深度剖析

### 3.1 `error` 的极简本质与 3 种错误建模方式

在 Go 标准库里，`error` 不是什么神秘的特殊语法，它就是一个只有 1 个方法的普通内置接口：
```go
type error interface {
    Error() string
}
```
日常后端开发中，我们按信息丰富度将错误分为 **3 个层级**：

#### 层级 1：一次性描述性错误（无需调用方程序化判断种类）
```go
if amount <= 0 {
    return fmt.Errorf("amount must be positive, got %d", amount)
}
```

#### 层级 2：哨兵错误（Sentinel Error）—— 供调用方精准分支判断
当调用方需要根据特定错误做不同业务动作（比如“查无此记录 → 返回 HTTP 404”，“库存不足 → 提示前端售罄”）时，导出包级哨兵错误变量（惯例以 `Err` 开头）：
```go
var (
    ErrNotFound     = errors.New("resource not found")
    ErrOutOfStock   = errors.New("stock insufficient")
    ErrUnauthorized = errors.New("unauthorized")
)
```
标准库里最著名的哨兵错误就是 `io.EOF`（读到文件末尾）和 `sql.ErrNoRows`（数据库查无记录）。

#### 层级 3：自定义结构化错误类型（携带 HTTP 状态码、业务码、字段名与底层根因）
在生产级 Web 后端（如后续项目二 `FlashFlow` 和项目三 `AetherGate`）中，我们经常需要把错误映射成统一的 HTTP 响应 `{code: "INSUFFICIENT_STOCK", http_status: 409, message: "..."}`。这时定义结构体并实现 `Error() string` 与 **`Unwrap() error`** 方法（让它无缝融入标准库错误链！）：

```go
type AppError struct {
    Code       string // 机器可读业务错误码，如 "ORDER_NOT_FOUND"
    HTTPStatus int    // 对应的 HTTP 状态码，如 404
    Message    string // 面向用户的安全提示语
    Cause      error  // 内部原始根因错误（记日志用，绝不直接暴露 SQL 细节给前端！）
}

func (e *AppError) Error() string {
    if e.Cause != nil {
        return fmt.Sprintf("[%s] %s: %v", e.Code, e.Message, e.Cause)
    }
    return fmt.Sprintf("[%s] %s", e.Code, e.Message)
}

// 实现 Unwrap() 后，errors.Is 和 errors.As 就能自动穿透 AppError 继续向下查找根因！
func (e *AppError) Unwrap() error {
    return e.Cause
}
```

---

### 3.2 分层错误链（`%w`）与 `errors.Is` / `errors.As` / `errors.Join`

#### 为什么不能用 `err == ErrNotFound`？
在分层架构（`Handler → Service → Repository`）中，每一层都会用 `fmt.Errorf("...: %w", err)` 给错误套上一层“本层正在做什么”的上下文外壳，否则线上日志只剩一句孤零零的 `"record not found"`，你根本不知道是查用户没找到还是查订单没找到！

一旦用 `%w` 包装过，最外层的 `err` 已经是一个包装后的新对象，**`err == ErrNotFound` 会直接变成 `false`！** 此时必须使用标准库提供的错误链穿透函数：

```mermaid
flowchart LR
    H["HTTP Handler 层<br/>收到 err，调用 errors.As / errors.Is"] --> S["Service 层包装<br/>fmt.Errorf(&quot;checkout order=42: %w&quot;, err)"]
    S -- "Unwrap()" --> A["自定义 *AppError<br/>Code: ORDER_NOT_FOUND<br/>HTTPStatus: 404"]
    A -- "Unwrap()" --> R["Repository 层哨兵<br/>ErrNotFound"]
```

- **`errors.Is(err, ErrNotFound)`**：沿着 `Unwrap()` 链条一层层剥开，只要链上任意一环等于 `ErrNotFound`，立刻返回 `true`！
- **`var appErr *AppError; if errors.As(err, &appErr)`**：沿着链条一层层剥开，找到第一个能匹配 `*AppError` 类型的错误并赋值给 `appErr`，提取出它的 `HTTPStatus` 和 `Code`！（注意第二个参数必须是**指向目标错误变量的指针 `&appErr`**！）
- **`errors.Join(err1, err2)`（Go 1.20+）**：当你需要同时收集多个错误（比如批量校验表单字段失败、或者主逻辑报错的同时 `Close()` 清理也报错）时，用 `errors.Join` 把多个错误合并为一个复合错误——并且 **`errors.Is` 和 `errors.As` 可以穿透 `errors.Join` 检查里面的每一个子错误！**
  ```go
  joined := errors.Join(ErrShortName, ErrInvalidEmail) // 自动忽略其中的 nil 错误
  errors.Is(joined, ErrShortName)    // true
  errors.Is(joined, ErrInvalidEmail) // true
  ```

#### `%w` vs `%v` 的边界艺术
- **`%w`（保留错误链）**：适合**同服务内部层级之间**传递，让上层能用 `errors.Is`/`As` 感知底层根因；
- **`%v`（只拼接文本，刻意切断错误链）**：当你开发一个**公共 SDK / 跨领域边界**，不希望调用方耦合到你内部使用的底层数据库驱动错误（比如隐藏 `pgx` 错误，避免将来换库破坏调用方判断）时，用 `%v` 格式化成文本或转换为本包自己的 `AppError`。

---

### 3.3 工程黄金律：“只处理一次（Handle Error Once）”

初学 Go 的工程师最常犯的日志灾难：
- Repository 层出错：打了一行 `log.Error("db query failed", err)`，然后 `return err`；
- Service 层接到 `err`：又打了一行 `log.Error("service checkout failed", err)`，然后 `return err`；
- Handler 层接到 `err`：再打了一行 `log.Error("http handler failed", err)`，返回 500！
**结果一次普通报错在日志平台里刷出 3 条支离破碎的重复报警！**

**铁律**：对于同一个错误，**要么在当前层完全吞掉/降级并记录日志，要么用 `%w` 补充上下文直接向上 `return`——绝不同时打日志又继续上抛！** 最终在**最顶层入口边界（如 HTTP Middleware / gRPC Interceptor / Worker 顶层）**统一打一次包含完整上下文链的结构化日志。

---

### 3.4 `panic` 与 `recover` 的严格红线

#### 1. `panic` 会发生什么？
一旦触发 `panic`（代码手动调用 `panic(...)`，或运行时发生数组越界、解引用 `nil` 指针、写 `nil` Map），当前函数立刻停止向下执行，**开始沿调用栈一路向上逆向执行沿途注册的所有 `defer` 函数**。如果直到当前 Goroutine 最顶层都没有遇到 `recover()`，**整个 Go 进程直接崩溃退出并打印全部堆栈**！

#### 2. `recover()` 的铁律语法（极易写错导致失效！）
`recover()` **只有在 `defer` 直接调用的匿名函数体内部调用才有效**！
```go
// ✅ 正确：recover() 直接位于 defer 匿名函数内
func SafeRun(fn func()) (recoveredErr error) {
    defer func() {
        if r := recover(); r != nil {
            // 将意外 panic 转成普通 error 返回，保护主进程存活！
            recoveredErr = fmt.Errorf("recovered from panic: %v", r)
        }
    }()
    fn()
    return nil
}

// ❌ 错误 1：直接 defer recover() —— 无效！永远拦不住 panic！
// ❌ 错误 2：在 defer 里面再嵌套一层普通函数调 recover() —— 无效！
```

#### 3. 什么时候绝不能用 `panic`？什么时候才允许用？
- **❌ 严禁使用 `panic` 的场景（99% 的情况）**：用户输入非法、数据库查无记录、网络超时、Redis 断开、余额不足、JSON 解析失败——**所有可预期的运行时故障一律返回 `error`！**
- **✅ 仅有的 2 类合法使用场景**：
  1. **程序启动期不可恢复的硬配置/编译期不变量**（如 `regexp.MustCompile(...)`、路由模板语法错误——服务启动失败就该立刻报错退出，不要带病上线）；
  2. **顶层边界的 `recover()` 防雪崩兜底**（如 HTTP Server 每个请求协程、后台异步 Worker 执行单个任务时，用 `defer + recover()` 防止某一个请求的意外 `nil` 指针 Bug 把整个服务里另外 9999 个正常用户的连接全拖死！）。
- **额外警示**：一个 Goroutine 的 `recover()` **只能拦住自己这个 Goroutine 里的 `panic`**，绝拦不住子 Goroutine 里没被捕获的 `panic`（Stage 1B 并发篇会重点强调！）。

---

### 3.5 完整可运行代码剖析

完整分层错误处理与 `recover` 实验位于 `docs/01-go-internals/labs/lab01-slice-map-interface/`（`generics_error_lab.go`）：

```go
package main

import (
	"errors"
	"fmt"
	"net/http"
)

var (
	ErrNotFound   = errors.New("record not found")
	ErrOutOfStock = errors.New("insufficient stock")
)

type AppError struct {
	Code       string
	HTTPStatus int
	Message    string
	Cause      error
}

func (e *AppError) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("[%s] %s: %v", e.Code, e.Message, e.Cause)
	}
	return fmt.Sprintf("[%s] %s", e.Code, e.Message)
}

func (e *AppError) Unwrap() error {
	return e.Cause
}

// SimulateLayeredCheckout 模拟 Repository → Service → Handler 三层错误包装链
func SimulateLayeredCheckout(sku string, stock int) error {
	if sku == "MISSING" {
		repoErr := fmt.Errorf("repo.FindSKU(%q): %w", sku, ErrNotFound)
		return fmt.Errorf("service.Checkout: %w", &AppError{
			Code:       "SKU_NOT_FOUND",
			HTTPStatus: http.StatusNotFound,
			Message:    "商品不存在",
			Cause:      repoErr,
		})
	}
	if stock <= 0 {
		return fmt.Errorf("service.Checkout(sku=%s): %w", sku, &AppError{
			Code:       "OUT_OF_STOCK",
			HTTPStatus: http.StatusConflict,
			Message:    "商品已售罄",
			Cause:      ErrOutOfStock,
		})
	}
	return nil
}

// SafeExecute 演示在顶层边界用 defer + recover 将意外 panic 转化为普通 error
func SafeExecute(fn func()) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic recovered: %v", r)
		}
	}()
	fn()
	return nil
}
```

**本机运行命令（Windows PowerShell）**：
```powershell
Set-Location E:\workspace\golangExpert\docs\01-go-internals\labs\lab01-slice-map-interface
go test -v -run TestErrorHandlingPhilosophy ./...
```

---

## 4. 高发踩坑与反模式（红黑榜）

### 坑 1：继续用 `err == ErrNotFound` 判断被 `%w` 包装后的错误
- **❌ 错误写法**：
  ```go
  err := SimulateLayeredCheckout("MISSING", 10)
  if err == ErrNotFound { // 永远是 false！因为外层套了 Service 和 AppError 两层外壳
      // 永远进不来！
  }
  ```
- **✅ 正确写法**：
  ```go
  if errors.Is(err, ErrNotFound) { // 穿透整条错误链，精准命中！
      // 返回 404
  }
  ```

### 坑 2：使用 `errors.As` 时忘了传二级指针，或误用 `%v` 导致错误链断裂
- **❌ 错误写法**：
  ```go
  // 1. 误用 %v 包装：fmt.Errorf("wrap: %v", ErrNotFound) —— 错误链已断，errors.Is 返回 false！
  // 2. errors.As 传值而非指针：var ae *AppError; errors.As(err, ae) —— 运行期直接 panic！
  ```
- **✅ 正确写法**：
  ```go
  // 必须用 %w 保留链；errors.As 第二个参数必须是 &ae（指向 *AppError 变量的指针）
  var ae *AppError
  if errors.As(err, &ae) {
      fmt.Println("HTTPStatus =", ae.HTTPStatus, "Code =", ae.Code)
  }
  ```

### 坑 3：用 `_` 静默忽略关键 I/O 错误（如 `json.Unmarshal`、`tx.Commit()`、`file.Close()`）
- **❌ 错误写法**：`_ = db.Exec(...)` 或 `raw, _ := json.Marshal(data)` —— 故障被彻底掩盖，上线后数据悄无声息损坏，排查毫无头绪！
- **✅ 正确写法**：所有可能影响状态正确性的错误都必须显式处理；在 `golangci-lint` 中默认开启 `errcheck` 规则自动拦截。

---

## 5. 架构权衡与 AI 代码审计提示

### 5.1 没有银弹：哨兵错误 vs 自定义错误结构体

| 方案 | 适用场景 | 代价与风险 |
| :--- | :--- | :--- |
| **哨兵错误 `var ErrXxx = errors.New(...)`** | 简单固定的领域状态信号（如 `ErrNotFound`、`ErrDuplicateKey`） | 无法携带动态字段（如具体哪个参数错了、HTTP 状态码是多少） |
| **自定义结构化错误 `*AppError`** | Web/gRPC 统一错误码体系、需要透传状态码/业务码/脱敏提示语 | 需记得实现 `Unwrap() error`，且切记按 `03a` 篇红线**不要返回具体类型的 `nil` 指针** |

### 5.2 AI 生成代码审查哨兵
> 审 AI 生成的 Go 错误处理代码时，盯紧这 3 类最高发隐患：
> 1. **在 `fmt.Errorf` 里随手写 `%v` 或 `%s` 而不是 `%w`**：一旦 AI 写了 `fmt.Errorf("query user: %v", err)`，上层 `errors.Is(err, sql.ErrNoRows)` 立刻全线失效，404 全变成 500！
> 2. **把 `err.Error()` 原文直接塞进 HTTP JSON 返回给前端**：AI 写 Gin/HTTP Handler 时常写 `c.JSON(500, gin.H{"error": err.Error()})`，直接把 PostgreSQL 表结构、SQL 语句或内部 IP 暴露给黑客！正确做法是通过 `*AppError.Message` 返回脱敏提示，原始 `Cause` 只进服务端日志。
> 3. **每层既 `slog.Error` 又 `return err`**：审查调用链，严格执行“下层只 `%w` 包装上抛，最顶层入口统一记日志”。

---

## 6. 动手实验（Hands-on）

- **实验目标**：运行 `lab01-slice-map-interface` 全量实验与演示程序，验证分层 `%w` 错误链、`errors.Is`/`errors.As`/`errors.Join` 以及 `SafeExecute` 的 `recover` 保护。
- **操作步骤**：
  1. 在 Windows PowerShell 中运行完整实验验证：
     ```powershell
     Set-Location E:\workspace\golangExpert\docs\01-go-internals\labs\lab01-slice-map-interface
     go run .
     go vet ./...
     go test -v -race ./...
     ```
  2. 尝试在 `generics_error_lab.go` 中把 `AppError.Unwrap()` 注释掉再跑一次 `TestErrorHandlingPhilosophy`，亲眼观察 `errors.Is(err, ErrNotFound)` 为什么立刻失败，深刻记住 `Unwrap()` 的作用（测完记得恢复）。
- **预期输出 / 验收标准**：
  - `go vet ./...` 零警告；
  - `go test -v -race ./...` 全部子测试（Slice / Map / String / Interface / Generics / Error Handling）100% `PASS`。

---

## 7. 思考题与自测（Check Your Understanding）

1. **错误链排障题**：为什么在 `AppError` 结构体上实现了 `Unwrap() error` 之后，即使 `Service` 层又用 `fmt.Errorf("...: %w", appErr)` 包了一层，最外层 `Handler` 依然能同时做到 `errors.Is(err, ErrNotFound) == true` 且 `errors.As(err, &ae) == true`？
2. **多错误聚合题**：假设一个表单校验函数需要一次性把“用户名太短”和“邮箱格式错误”两个问题都收集起来返回给调用方，且希望调用方还能用 `errors.Is` 单独检查其中某一个错误。你会用 Go 1.20+ 的哪个标准库函数？
3. **崩溃边界题**：你在 HTTP Handler 中开启了一个子协程 `go sendAuditLog()`，子协程内部发生了空指针 `panic`。请问 HTTP 框架最外层中间件里的 `defer recover()` 能拦住这次 `panic` 吗？如果拦不住，应该怎么办？

<details>
<summary>点击展开：架构师参考分析思路（建议先独立思考 3 分钟再看）</summary>

1. **多级 `Unwrap` 链穿透原理**：  
   `fmt.Errorf("...: %w", appErr)` 返回的标准库包装错误自带 `Unwrap() error`，返回里面的 `appErr`；而 `appErr.Unwrap()` 又返回里面的 `repoErr`；`repoErr` 的 `Unwrap()` 最终返回 `ErrNotFound`。`errors.Is` 和 `errors.As` 内部就是在一个循环里不断调用 `Unwrap()` 逐层检查，因此能够完整穿透任意深度！
2. **使用 `errors.Join(err1, err2)`**：  
   Go 1.20 引入的 `errors.Join` 会自动忽略里面的 `nil` 错误，并将所有非 `nil` 错误组装成一个支持 `Unwrap() []error` 多错误树的对象，既能一次性打印全部错误，又完全兼容 `errors.Is` 和 `errors.As` 逐一检索。
3. **跨 Goroutine 的 `panic` 绝对拦不住！**  
   HTTP 中间件的 `recover()` 只对**当前处理请求的那个 Goroutine** 生效！子协程 `go sendAuditLog()` 一旦发生未捕获 `panic`，会**直接击穿并杀死整个 Go 后端进程**！  
   **生产铁律**：凡是手动 `go func()` 启动的后台协程，内部第一行必须自带 `defer recover()` 兜底并记录完整堆栈告警（例如封装统一的 `SafeGo(fn)` 工具函数——我们将在 Stage 1B 深入并发生命周期管理）。

</details>

---

> **Stage 1A 圆满通关！** 恭喜你完整打通了 Go 从零基础语法到内存模型、Slice/Map/String 底层、组合与隐式接口、泛型以及错误处理哲学的全部非并发核心内功！  
> **下一阶段预告**：在 **Stage 1B（`M1-T3`）** 中，我们将正式进入 Go 最引以为傲的王牌战场——并发编程核心（GMP 调度深度对比 JS Event Loop、Channel 并发模式、`sync` 原语与竞态抓虫、`context.Context` 全链路取消）。
