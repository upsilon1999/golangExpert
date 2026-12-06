# 00b — Go 零基础语法基石：函数、闭包、defer、数组与结构体全解

> **所属阶段**：Stage 1A（Go 零基础完整语法与内存模型）  
> **建议学习时长**：2.5 ~ 3 小时  
> **前置阅读**：[00a — 程序结构、变量常量、类型与控制流](./00a-syntax-basics-types-and-control-flow.md)  
> **下一篇**：[01 — 内存模型、值语义、指针与方法接收者](./01-memory-values-pointers.md)

---

## 1. 学习目标（学完本篇你能做到什么？）

- [ ] 能够熟练编写 Go 的多返回值函数、命名返回值、可变参数函数（`...T`）以及一等公民函数类型，并清楚解释**闭包（Closure）**如何按引用捕获外部变量。
- [ ] 能够用执行时序图说清 **`defer` 的两大核心深水规则**：**参数在注册时立即求值（Eager Evaluation）** vs 闭包延迟求值，以及 `defer` 修改命名返回值的真实执行顺序。
- [ ] 能够区分 Go 的**定长数组 `[N]T`** 与动态切片 `[]T`，理解为什么 `[3]int` 与 `[4]int` 是完全不同的类型且数组赋值会完整拷贝内存。
- [ ] 能够熟练定义、初始化和比较 **结构体（Struct）**，掌握匿名结构体、构造函数惯用法 `NewXxx(...)`、结构体标签（Struct Tag）与 `encoding/json` 基础序列化规则。

---

## 2. TS / Python 心智对照（从你已知的世界切入）

> **一句话建立直觉**：Go 的函数像 JS 一样是“一等公民”且支持闭包，但没有默认参数和函数重载；Go 的结构体则像“**只存数据、没有继承树、没有构造器魔法的纯值对象**”——需要行为时再通过方法（`01` 篇）或组合（`03a` 篇）按需装配。

| 语法维度 | TypeScript / JavaScript | Python | Go（核心心智） |
| :--- | :--- | :--- | :--- |
| **多返回值** | 返回数组 `[a, b]` 或对象 `{a, b}` 解构 | 返回元组 `return a, b` | **原生多返回值** `func fn() (int, error)`，极常用于 `(value, ok)` 与 `(result, err)` |
| **默认参数 / 函数重载** | 支持默认参数 `x = 1` 与 TS 重载签名 | 支持默认参数与关键字参数 | **刻意不支持默认参数和重载**（保证调用点一眼看清签名）；复杂配置用 Config 结构体或 Functional Options 模式 |
| **可变参数** | Rest 参数 `(...args: number[])` | `*args` | **`nums ...int`**（函数体内表现为一个 `[]int` 切片），展开传参用 `nums...` |
| **资源清理** | `try { ... } finally { ... }` | `with ... as ...:` | **`defer`**：在注册行**立刻算好参数值**，压入后进先出栈，在 `return` 赋值之后、函数真正退出前执行 |
| **定长数组** | 无真正定长值数组（`Array` 都是动态堆对象） | `list` 是动态列表 | **`[N]T` 是编译期定长值类型**，长度属于类型的一部分，赋值/传参发生整块值拷贝 |
| **数据模型** | `interface` / `type` / `class` | `dataclass` / `class` | **`struct`**：内存连续的值聚合体；靠首字母大小写控导出，靠 **Struct Tag** 控 JSON/DB 映射 |

---

## 3. 核心原理深度剖析

### 3.1 函数全语法：多返回值、命名返回值与可变参数

#### 1. 基本签名与多返回值
Go 把参数类型写在变量名**后面**（这让复杂函数指针和嵌套类型从左到右阅读极顺畅）。如果连续多个参数类型相同，可以合并书写：

```go
// a, b 共享类型 int；返回两个值（商和余数）
func divMod(a, b int) (int, int) {
    return a / b, a % b
}
```
在 Go 工程中，最常见的两种多返回值惯用法：
- **`(val, ok)` 模式**（comma-ok）：表示“查到了吗 / 成功了吗”（例如 Map 取值、类型断言）；
- **`(result, err)` 模式**：表示“结果 + 可能发生的错误”（Go 错误处理核心）。

#### 2. 命名返回值（Named Return Values）与裸返回（Naked Return）
你可以给返回值起名字，它们相当于在函数开头就声明好的零值局部变量：
```go
func calcArea(width, height int) (area int, valid bool) {
    if width <= 0 || height <= 0 {
        return 0, false // 推荐：即使命名了返回值，也显式写出返回内容
    }
    area = width * height
    valid = true
    return // “裸返回”：自动返回当前 area 和 valid 的值（仅限极短函数！）
}
```
> **工程规范**：命名返回值最大的两个价值是：
> 1. 当返回多个同类型值时充当文档（例如 `(lat, lng float64)` 一眼分清经纬度）；
> 2. 配合 `defer` 在函数退出前统一包装或补充 `err`（见 3.3 节）。
> 但在超过 10 行的函数里**严禁使用裸返回 `return`**，否则读代码的人必须回头翻函数签名才能猜返回了什么。

#### 3. 可变参数（Variadic Functions）与切片展开
在最后一个参数类型前加 `...`，即可接收任意个数的该类型参数：
```go
func sum(nums ...int) int {
    total := 0
    for _, n := range nums { // 在函数内部，nums 就是一个普通的 []int 切片
        total += n
    }
    return total
}

// 调用方式 1：直接传 0 个或多个离散参数
_ = sum()          // 0
_ = sum(1, 2, 3)   // 6

// 调用方式 2：把已有切片展开传入（注意三个点写在切片后面！）
scores := []int{10, 20, 30}
_ = sum(scores...) // 60
```

---

### 3.2 一等公民函数与闭包（Closure）

在 Go 中，**函数本身就是一种值**——可以赋给变量、作为参数传给另一个函数、也可以作为返回值返回。

```go
// 定义一种函数类型，极大提升回调签名的可读性
type NumberPredicate func(int) bool

func filter(nums []int, keep NumberPredicate) []int {
    out := make([]int, 0)
    for _, n := range nums {
        if keep(n) {
            out = append(out, n)
        }
    }
    return out
}
```

#### 闭包的本质：函数 + 它捕获的外部变量引用
当一个内层匿名函数引用了外层函数的局部变量时，这个“匿名函数 + 外部变量环境”就构成了**闭包（Closure）**。即使外层函数已经返回，只要闭包还活着，被捕获的变量就会继续存活在**堆内存（Heap，程序运行期间可跨函数长期存活的共享内存区，由垃圾回收器自动清理）**中，不会随外层函数销毁：

```text
c1 := newCounter(0)    ──► 闭包 c1 ──► 独立的堆内存盒子 [ count = 0 → 1 → 2 ]
c2 := newCounter(100)  ──► 闭包 c2 ──► 独立的堆内存盒子 [ count = 100 → 101 ]
```

```go
// newCounter 每次调用都会创建一个全新的独立计数状态
func newCounter(start int) func() int {
    count := start // 被下面的匿名函数捕获！
    return func() int {
        count++ // 按引用修改同一个 count 变量
        return count
    }
}

c1 := newCounter(0)
fmt.Println(c1(), c1()) // 1, 2（状态持续累加）

c2 := newCounter(100)
fmt.Println(c2())       // 101（c1 与 c2 各自独立，互不干扰）
```

> **核心提示**：闭包捕获的是外部变量的**引用（内存地址）**，而不是创建闭包那一瞬间的快照值！这一点和 JavaScript 的闭包心智完全一致。

---

### 3.3 `defer` 深水区：求值时机与命名返回值交互

在 Stage 0 你已经知道 `defer` 是**后进先出（LIFO）**的资源释放栈。但要想真正不踩 `defer` 的坑，必须吃透下面两条**决定性的底层规则**：

1. **规则一（参数立即求值 / Eager Evaluation）**：执行到 `defer fn(arg1, arg2)` 这一行时，**`arg1`、`arg2` 的值当场就会被计算并拷贝保存**，而不是等到函数退出时才计算！
2. **规则二（`return` 并非原子操作）**：在底层，Go 的 `return expr` 会拆成严格的三步执行：

```mermaid
sequenceDiagram
    participant Body as 函数体执行
    participant Ret as 返回值槽位
    participant Stack as defer LIFO 栈
    participant Caller as 调用方

    Body->>Stack: 1. 遇到 defer fn(x)：立刻计算参数 x 并压栈
    Body->>Ret: 2. 遇到 return expr：把 expr 写入返回值槽位
    Ret->>Stack: 3. 按后进先出顺序依次执行所有 defer（此时可修改命名返回值！）
    Stack->>Caller: 4. 把返回值槽位的最终值交还给调用方
```

来看一个**初学者 90% 会答错的经典对比**（在 `lab00` 中可直接运行验证）：

```go
// 案例 A：参数立即求值（结果打印 10，不是 20！）
func deferEagerArg() int {
    x := 10
    defer func(v int) {
        // v 在注册 defer 那一刻就被锁定为 10 了！
        fmt.Println("参数立即求值 v =", v)
    }(x)
    x = 20
    return x // 返回值未命名：第 2 步把 20 写进匿名返回槽，第 3 步执行 defer 打印 10，最终返回 20
}

// 案例 B：闭包延迟读取 + 修改命名返回值（最终返回 21，不是 20！）
func deferModifyNamedReturn() (result int) {
    result = 10
    defer func() {
        // 没有通过参数传值，而是闭包按引用直接访问命名返回值 result！
        // 执行到此处时，return 已经把 20 写入 result，defer 再加 1 变成 21！
        result++
    }()
    return 20 // 拆解：① result = 20  ② 执行 defer: result++ (变成 21)  ③ 返回 21
}
```

**生产实战价值**：理解了规则二，你就懂了为什么 Go 后端经常用命名返回值 `(err error)` 配合 `defer` 在函数出口统一补充错误上下文或检查 `rows.Close()` 的报错！

---

### 3.4 定长数组 `[N]T`：为什么有数组还要学切片？

在 Go 中，**数组（Array）是长度固定、内存连续的值类型**：
```go
var a [3]int                 // [0, 0, 0]
b := [3]int{10, 20, 30}      // 显式指定长度
c := [...]int{10, 20, 30}    // 让编译器数元素个数，类型依然是 [3]int
```

数组有两个极其鲜明的特性，必须记住：
1. **长度是类型的一部分**：`[3]int` 和 `[4]int` 在编译器眼里是**两种完全不同的类型**，无法互相赋值，也不能传给同一个函数。
2. **数组是纯值拷贝**：执行 `d := b` 或把数组传给函数时，Go 会把整个数组的所有字节完整复制一份！如果数组有 100 万个元素，一次传参就会复制 8MB 内存。

> **结论**：正因为数组长度写死且传参开销大，在 Go 业务代码里 **99% 的场景都使用动态切片 `[]T`**（底层指向一个数组，传递成本极小，将在 `02a` 篇深讲）。定长数组只用在固定字节块场景，比如 SHA-256 哈希 `[32]byte`、UUID `[16]byte`、IPv4 地址 `[4]byte`。

---

### 3.5 结构体（Struct）完整语法与 JSON 序列化入门

Go 没有 `class`，所有业务实体（用户、订单、配置、HTTP 请求体）全部用 **`struct`** 表达。

#### 1. 定义与初始化（强烈推荐“按字段名初始化”）
```go
type Product struct {
    ID          int64   `json:"id"`
    Name        string  `json:"name"`
    PriceCents  int64   `json:"price_cents"`
    Description string  `json:"description,omitempty"` // 为空字符串时，JSON 序列化自动省略该键
    InternalKey string  `json:"-"`                     // "-" 表示永远不参与 JSON 序列化/反序列化（保护敏感字段！）
}

// ✅ 推荐：按字段名初始化（顺序任意，漏写的字段自动取零值，后续结构体加新字段不会破坏旧代码）
p1 := Product{
    ID:         101,
    Name:       "Mechanical Keyboard",
    PriceCents: 49900,
}

// ❌ 不推荐：按位置初始化（一旦结构体新增字段或调换顺序，所有调用点全部报错或串位！）
p2 := Product{101, "Mechanical Keyboard", 49900, "", ""}
```

#### 2. 匿名结构体（一次性场景神器）
在写表格驱动单元测试或临时解析一段一次性 HTTP JSON 请求体时，不必污染包级命名空间，可直接声明匿名结构体：
```go
resp := struct {
    Status string `json:"status"`
    Code   int    `json:"code"`
}{
    Status: "ok",
    Code:   200,
}
```

#### 3. 结构体可比较性（`==` 什么时候能用，什么时候直接编译报错？）
- 如果一个结构体的**所有字段都是可比较类型**（如 `int`、`string`、`bool`、定长数组、指针等），那么两个同类型结构体可以直接用 `==` / `!=` 按字段逐一比较值是否相等！
- 一旦结构体里包含 **切片 `[]T`、映射 `map[K]V` 或函数 `func`**（这三种类型在 Go 中不可直接用 `==` 比较），该结构体也就**不可比较**，写 `a == b` 会直接编译报错（此时应自定义 `Equal` 方法或按需使用 `slices.Equal` / `maps.Equal` / 测试中用 `reflect.DeepEqual`）。

#### 4. 构造函数惯用法 `NewXxx(...)`
Go 没有 `constructor`，社区统一约定用普通包级函数 `New<StructName>(...)` 来完成参数校验、赋予非零默认值与初始化内部 `map`：
```go
// NewProduct 返回校验后的商品实例，防止调用方构造出价格为负数的脏对象
func NewProduct(id int64, name string, priceCents int64) (Product, error) {
    if name == "" || priceCents < 0 {
        return Product{}, fmt.Errorf("invalid product: name=%q price=%d", name, priceCents)
    }
    return Product{
        ID:         id,
        Name:       name,
        PriceCents: priceCents,
    }, nil
}
```

#### 5. `encoding/json` 双向序列化入门（Marshal & Unmarshal）
日常后端接口开发 100% 会用到结构体与 JSON 的互转：
```go
// 1. 序列化（Struct → JSON 字节切片 []byte）
raw, err := json.Marshal(p1) // []byte(`{"id":101,"name":"Mechanical Keyboard","price_cents":49900}`)

// 2. 反序列化（JSON 字节切片 → Struct）
// 关键注意：必须传指针 &decoded！否则 Unmarshal 改的是副本，外面的 decoded 依然是零值（下一篇 01 深入解释指针）
var decoded Product
err = json.Unmarshal(raw, &decoded)
```

---

### 3.6 完整可运行代码剖析

完整代码与单元测试位于 `docs/01-go-internals/labs/lab00-syntax-basics/`，下面展示核心演示片段：

```go
package main

import (
	"encoding/json"
	"fmt"
)

type Task struct {
	ID      int64  `json:"id"`
	Title   string `json:"title"`
	Note    string `json:"note,omitempty"` // 空字符串在 JSON 中会被自动省略
	Secret  string `json:"-"`              // 永远不会输出到 JSON
}

func makeAdder(base int) func(int) int {
	// 闭包捕获外层局部变量 sum，状态随闭包实例持久化
	sum := base
	return func(delta int) int {
		sum += delta
		return sum
	}
}

func traceDeferOrder() (finalVal int) {
	finalVal = 10
	// 注册 defer 1：参数值当场固定为 10
	defer func(snapshot int) {
		fmt.Printf("[defer-1] 注册时快照=%d，当前 finalVal=%d\n", snapshot, finalVal)
	}(finalVal)

	// 注册 defer 2（后进先出，比 defer 1 先执行！）：直接修改命名返回值
	defer func() {
		finalVal += 5
		fmt.Printf("[defer-2] 修改后 finalVal=%d\n", finalVal)
	}()

	return 100 // ① finalVal = 100 → ② defer-2 使其变 105 → ③ defer-1 打印 snapshot=10, finalVal=105 → ④ 返回 105
}

func main() {
	// 1. 闭包演示
	add := makeAdder(10)
	fmt.Println("闭包累加:", add(5), add(3)) // 15, 18

	// 2. defer 求值时机与 LIFO 演示
	got := traceDeferOrder()
	fmt.Println("traceDeferOrder 最终返回值:", got) // 105

	// 3. 数组值拷贝演示
	arr1 := [3]int{1, 2, 3}
	arr2 := arr1 // 完整拷贝一份新数组
	arr2[0] = 999
	fmt.Printf("数组值拷贝验证: arr1=%v, arr2=%v\n", arr1, arr2)

	// 4. Struct Tag 与 JSON 序列化
	t := Task{ID: 1, Title: "Learn Go Struct", Secret: "top-secret-token"}
	raw, _ := json.Marshal(t)
	fmt.Println("JSON 输出（无 note 且无 secret）:", string(raw))
}
```

**本机运行命令（Windows PowerShell）**：
```powershell
Set-Location E:\workspace\golangExpert\docs\01-go-internals\labs\lab00-syntax-basics
go run .
go test -v -run "TestFunctionsClosuresDefer|TestArraysAndStructs" ./...
```

---

## 4. 高发踩坑与反模式（红黑榜）

### 坑 1：误以为 `defer fn(time.Since(start))` 会打印整个函数的耗时
- **❌ 错误写法**：
  ```go
  func slowWork() {
      start := time.Now()
      // 致命误区：time.Since(start) 在注册这一行就立刻算完了！打印永远是 0µs！
      defer fmt.Println("耗时:", time.Since(start))
      time.Sleep(200 * time.Millisecond)
  }
  ```
- **✅ 正确写法**：
  ```go
  func slowWork() {
      start := time.Now()
      // 包在匿名闭包里，等函数退出执行 defer 时才真正调用 time.Since(start)
      defer func() {
          fmt.Println("耗时:", time.Since(start))
      }()
      time.Sleep(200 * time.Millisecond)
  }
  ```

### 坑 2：忘记写 `omitempty` 或误把零值当成“未传参”
- **❌ 误解场景**：
  - 给 `Discount int` 加了 `` `json:"discount,omitempty"` ``，结果业务上确实要返回 `0` 折/优惠 `0` 元时，JSON 里整个 `discount` 字段直接消失了！因为 `omitempty` 省略的是**一切零值**（`0`、`false`、`""`、`nil`）。
- **✅ 正确做法**：
  - 只有确实“零值无意义、可以不输出”的字段（如可选备注 `Note string`、错误详情 `Detail string`）才加 `omitempty`；需要明确区分“未传”与“传了 `0`/`false`”时，使用指针字段 `*int` / `*bool`（见下一篇 `01`）。

### 坑 3：把敏感字段暴露在 JSON 中或忘了字段大写
- **❌ 错误写法**：
  ```go
  type User struct {
      ID           int64  `json:"id"`
      PasswordHash string // 没写 json:"-"！encoding/json 会把密码哈希直接序列化返回给前端！
  }
  ```
- **✅ 正确写法**：
  ```go
  type User struct {
      ID           int64  `json:"id"`
      PasswordHash string `json:"-"` // 显式禁止序列化；更好做法是领域模型与 API DTO 分离
  }
  ```

### 坑 4：在长函数中使用裸返回 `return`，引发隐蔽 Bug
- **❌ 错误写法**：函数 50 行，签名是 `(res string, err error)`，中间做了各种赋值和提前 `return`，读代码的人根本无法一眼判断第 38 行的 `return` 到底把什么返回出去了，甚至容易因内层变量遮蔽 `err` 而编译失败或返回脏值。
- **✅ 正确写法**：除非函数极短（5 行以内），一律显式写 `return res, nil` 或 `return "", err`。

---

## 5. 架构权衡与 AI 代码审计提示

### 5.1 没有银弹：复杂构造参数选 Config Struct 还是 Functional Options？

| 方案 | 适用场景 | 代价与风险 |
| :--- | :--- | :--- |
| **Config 结构体** `NewClient(ClientConfig{...})` | 内部模块、参数较多且大多有清晰零值默认 | 调用方需额外构造 Config；难以区分“调用方没设超时”和“调用方故意设 `0`” |
| **Functional Options** `NewClient(WithTimeout(5*time.Second))` | 对外暴露的 SDK / 公共库（如 gRPC、OpenTelemetry），需要长期向后兼容扩展新选项 | 样板代码比 Config Struct 多，小模块使用属于过度设计 |

### 5.2 AI 生成代码审查哨兵
> 如果你让 AI 帮你写 Go 函数、结构体或 `defer` 清理逻辑，审代码时必须盯紧这 3 处：
> 1. **`defer` 耗时统计与错误日志参数求值**：检查 AI 是否写出了 `defer logger.Info("done", "err", err)` 这种**直接把变量作为参数传给 `defer`**的写法——执行到该行时 `err` 还是 `nil`，就算后面报错了日志里打的依然是 `err=<nil>`！必须包在闭包里：`defer func() { logger.Info("done", "err", err) }()`。
> 2. **把整个数据库 Entity Struct 直接 `json.Marshal` 返回前端**：AI 极爱偷懒复用同一个结构体，忘了给 `PasswordHash`、`Salt`、`InternalNotes` 加 `` `json:"-"` `` 或拆出独立 Response DTO，直接造成**敏感数据泄露**。
> 3. **把大数组 `[1024]byte` 或大结构体反复按值传递**：下一篇 `01` 我们将深入值拷贝开销与指针接收者决策铁律。

---

## 6. 动手实验（Hands-on）

- **实验目标**：通过 `lab00-syntax-basics` 自动化测试亲眼验证闭包独立状态、`defer` 立即求值 vs 命名返回值修改、数组值拷贝以及 Struct JSON 标签规则。
- **操作步骤**：
  1. 在 Windows PowerShell 中运行对应测试：
     ```powershell
     Set-Location E:\workspace\golangExpert\docs\01-go-internals\labs\lab00-syntax-basics
     go test -v -run "TestFunctionsClosuresDefer|TestArraysAndStructs" ./...
     ```
  2. 打开 `syntax_test.go`，阅读 `TestFunctionsClosuresDefer` 中的 `defer` 测试用例，试着预测修改 `finalVal += 5` 为 `finalVal *= 2` 后的返回值，修改代码并重跑测试验证你的推演是否正确（测完记得改回）。
- **预期输出 / 验收标准**：
  - `TestFunctionsClosuresDefer` 与 `TestArraysAndStructs` 全部 `PASS`，`go vet ./...` 零警告。

---

## 7. 思考题与自测（Check Your Understanding）

1. **求值推演题**：下面这段代码会输出什么？为什么？
   ```go
   func tricky() (n int) {
       defer func(x int) {
           n += x
       }(n + 1)
       return 10
   }
   ```
2. **结构体建模题**：为什么 `type A struct { Tags []string }` 不能用 `a1 == a2` 比较，而 `type B struct { Tags [2]string }` 可以？如果前端传了一个 PATCH 更新接口 JSON `{"name": "new"}`（没有传 `age` 字段），后端用 `Age int` 还是 `Age *int` 接收更好？
3. **函数设计题**：Go 为什么故意不支持函数默认参数（如 Python 的 `def connect(host, timeout=5)`）？你在写 Go 后端服务时会用哪两种惯用模式优雅替代？

<details>
<summary>点击展开：架构师参考分析思路（建议先独立思考 3 分钟再看）</summary>

1. **`tricky()` 的输出是 `11`**：  
   - 函数进入时命名返回值 `n` 初始化为零值 `0`；
   - 执行 `defer` 注册行时，参数 `n + 1` **立即求值**为 `0 + 1 = 1`，即闭包参数 `x` 被锁定为 `1`；
   - 执行 `return 10` 时，先把 `10` 写入命名返回值 `n`；
   - 函数退出前触发 `defer`：`n += x` 即 `10 + 1 = 11`；最终返回 `11`。
2. **可比较性与 PATCH 指针建模**：  
   - 切片 `[]string` 是包含指针/长度/容量的动态视图，Go 认为切片“按地址相等还是按元素相等”存在语义歧义，因此禁止 `==`（仅允许和 `nil` 比较），含切片的结构体随之不可比较；而定长数组 `[2]string` 是纯值类型，逐元素比较语义明确，因此可比较。
   - PATCH 部分更新接口必须用 **`Age *int`**（指针）：没传该字段时反序列化后为 `nil`（不更新数据库）；传了 `0` 时是指向 `0` 的非 `nil` 指针（明确更新为 `0`）。若用普通 `int`，无法区分“没传”和“传了 `0`”。
3. **无默认参数的设计哲学与替代方案**：  
   Go 设计者希望调用点签名单一清晰，避免出现类似 C++/Python 中十几个默认参数 + 关键字参数叠加带来的重载解析复杂度。工程中按场景二选一：① 内部模块用 **Config 结构体**（未填字段自动走零值默认）；② 公共库/框架用 **Functional Options 模式**（`NewServer(WithPort(8080), WithTimeout(3*time.Second))`）。

</details>

---

> **下一篇**：你已经掌握了 Go 的全部基础语法！接下来进入 Go 与 JS/Python 思维分水岭的第一座核心大山——[01 — 内存模型、值语义、指针与方法接收者](./01-memory-values-pointers.md)。
