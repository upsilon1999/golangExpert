# 00a — Go 零基础语法基石：程序结构、变量常量、类型与控制流

> **所属阶段**：Stage 1A（Go 零基础完整语法与内存模型）  
> **建议学习时长**：2.5 ~ 3 小时  
> **前置阅读**：[02 — TS / Python 工程师 Go 心智速通与实战改写指南](../00-onboarding/02-ts-python-to-go-bridge.md)  
> **下一篇**：[00b — 函数、闭包、defer、数组与结构体全解](./00b-functions-closures-defer-and-structs.md)

---

## 1. 学习目标（学完本篇你能做到什么？）

- [ ] 能够从零看懂并编写合法的 Go 程序骨架，准确说出 `package`、`import`、`init()` 执行顺序以及大小写可见性/`internal/` 目录访问规则。
- [ ] 能够熟练区分 `var` 与 `:=`、块作用域遮蔽、各类零值、无类型常量（Untyped Constant）与 `iota` 枚举位掩码的用法。
- [ ] 能够准确选用 Go 全部基础数据类型并完成显式类型转换，彻底规避 `string(65)` 乱码、整数溢出、浮点精度与类型定义/别名混淆等经典坑。
- [ ] 能够灵活运用 `if` 短语句、`for` 四种形态（含 Go 1.22+ 整数 `range`）、`switch` 全形态与带标签的 `break`/`continue`，并用 `fmt` 常用格式化动词清晰打印调试信息。

---

## 2. TS / Python 心智对照（从你已知的世界切入）

> **一句话建立直觉**：Go 的基础语法刻意追求**“少关键字、零魔法、所见即所得”**——整门语言只有 **25 个关键字**（对比 JS/TS 超过 40 个、Python 35 个），没有隐式类型转换、没有“真值/假值”猜测、没有花哨语法糖，让你把脑力留给架构与并发。

| 语法维度 | TypeScript / JavaScript | Python | Go（核心心智） |
| :--- | :--- | :--- | :--- |
| **入口与模块** | 文件即模块，`export/import` | 文件即模块，`if __name__ == "__main__":` | **目录即包（Package）**；可执行程序入口必须是 `package main` + `func main()` |
| **可见性控制** | `export` / `public` / `private` | 约定 `_private`（无强制约束） | **首字母大写 = 包外导出，首字母小写 = 包内私有**；`internal/` 目录仅供父目录内部导入 |
| **变量声明** | `const` / `let` | 直接赋值 `x = 1` | `var x int = 1`（显式）或函数内 `x := 1`（短声明自动推导）；**未使用的局部变量直接编译失败** |
| **常量与枚举** | `enum` / `as const` | `Enum` 类 | `const`（支持高精度无类型常量）+ **`iota` 常量计数器**实现枚举与位掩码 |
| **类型转换** | 存在隐式转换（`"1" + 2 === "12"`） | 强类型，但 `int + float` 自动提升 | **绝对禁止隐式转换**：不同类型（哪怕 `int32` 和 `int64`）运算必须显式写出 `T(v)` |
| **条件真值** | Truthy / Falsy（`if (count)` 合法） | Truthy / Falsy（`if items:` 合法） | **`if` 条件必须是严格 `bool`**，不存在隐式真假转换 |
| **循环语句** | `for`、`while`、`do-while`、`for-of` | `for-in`、`while` | **统一只有 `for`**（三段式、条件式、死循环、`for range`） |
| **分支 `switch`** | 默认穿透，必须手动写 `break` | `match / case`（3.10+） | **默认自动 `break` 不穿透**；支持无条件 `switch` 替代冗长 `if-else if` |

---

## 3. 核心原理深度剖析

### 3.1 程序骨架、包机制与 `init()` 初始化顺序

在 Go 中，**一个文件夹就是一个包（Package）**。同一个文件夹下的所有 `.go` 文件（除测试文件外）必须声明相同的 `package` 名称，且它们共享同一个包内作用域（即使标识符首字母小写，同包不同文件也能互相访问）。

#### 1. `import` 的四种写法
```go
import (
    "fmt"                        // 1. 标准导入：通过 fmt.Println 使用
    str "strings"                // 2. 别名导入：解决两个包同名冲突时使用，通过 str.TrimSpace 调用
    _ "image/png"                // 3. 匿名导入（空白标识符 _）：只触发该包的 init() 注册副作用，不直接使用符号
    // . "math"                  // 4. 点导入：把包内导出符号直接并入当前命名空间（❌ 生产严禁，极易命名冲突且降低可读性）
)
```

#### 2. 包内可见性与 `internal/` 目录铁律
- **首字母大写**：导出（Exported），其他包可访问（如 `fmt.Println`、`User.Name`）。
- **首字母小写**：私有（Unexported），仅当前包内可见（哪怕同项目其他子目录也无法访问）。
- **`internal/` 特殊目录**：Go 编译器原生强制保护规则——放在 `a/b/internal/c` 下的包，**只能被以 `a/b` 为根目录的代码导入**，外部模块即使写了首字母大写的函数也无法导入。这是大型 Go 后端隐藏内部实现细节的标准架构武器。
- **如何导入自己项目里的本地子包？**（初学者极易困惑）：假设项目根目录 `go.mod` 第一行写着 `module example.com/myapp`，你在 `internal/auth/token.go` 里声明了 `package auth`，那么 `main.go` 中导入路径永远是 **`模块名 + 相对目录`**（绝不用 `./internal/auth` 相对路径）：
  ```go
  import "example.com/myapp/internal/auth" // 调用时使用包名 auth.Verify(...)
  ```

#### 3. 自动分号插入规则（为什么 `{` 绝对不能换行？）
Go 代码末尾不需要手写分号 `;`，因为词法分析器会在特定行尾（如标识符、字面量、`)`、`]`、`}`、`return` 等）**自动补上一个分号**。这就导致一个初学者必撞的编译错误：
```go
// ❌ 编译错误：Go 会在 if ok 后面自动插入分号，导致下一行 { 成为非法语法！
if ok
{
    fmt.Println("hi")
}

// ✅ 正确：左花括号 { 必须紧跟在行尾
if ok {
    fmt.Println("hi")
}
```

#### 4. `init()` 函数的执行顺序
每个包（甚至同一个 `.go` 文件）里可以定义零个或多个 `func init()`，它**无参数、无返回值、不能被代码手动调用**，由 Go 运行时在 `main()` 之前自动执行。

```mermaid
flowchart TD
    Start["程序启动"] --> Dep["1. 递归初始化所有被 import 的依赖包<br/>（按依赖拓扑顺序，严禁循环依赖）"]
    Dep --> ConstVar["2. 初始化当前包级常量 const 与变量 var<br/>（按声明依赖顺序求值）"]
    ConstVar --> Init["3. 按源文件字典序、从上到下执行当前包所有 init()"]
    Init --> Main["4. 所有依赖包初始化完毕后，执行 package main 的 main()"]
```

> **新手提醒**：不要滥用 `init()` 做数据库连接或网络请求！因为 `init()` 无法返回 `error` 且会让单元测试难以隔离依赖。`init()` 只适合纯内存的驱动注册（如数据库驱动、图片解码器）。

#### 5. 附：Go 全部 25 个关键字全景（背下来就覆盖了整门语言）
- **包与声明（8 个）**：`package`、`import`、`var`、`const`、`type`、`func`、`struct`、`interface`
- **集合与并发（4 个）**：`map`、`chan`、`go`、`select`（后 3 个将在 Stage 1B 精讲）
- **流程控制（13 个）**：`if`、`else`、`for`、`range`、`switch`、`case`、`default`、`fallthrough`、`break`、`continue`、`goto`、`return`、`defer`

---

### 3.2 变量、作用域、零值与常量 `iota`

#### 1. 变量声明的 4 种标准写法
```go
// 1. 显式声明并赋予零值（适合包级变量或需要明确类型的场景）
var retryCount int           // 值为 0

// 2. 显式声明并初始化（编译器可自动推导类型）
var serviceName = "gopulse"  // 推导为 string

// 3. 成组声明（语义相关变量集中管理，视觉清晰）
var (
    host    string = "127.0.0.1"
    port    int    = 8080
    enabled bool   // 零值 false
)

// 4. 短变量声明 :=（仅限函数内部使用！最常用）
timeout := 30 // 推导为 int
```

**`:=` 的“至少一个新变量”规则**：
在**同一个代码块作用域**内，如果 `:=` 左侧至少有一个是尚未声明的新变量，那么已存在的旧变量会自动退化为普通赋值（不会重新声明）：
```go
f, err := openFile("a.txt") // f 和 err 都是新变量
n, err := readFile(f)       // 合法！n 是新变量，err 复用外层同一个变量（不是遮蔽）
```
但只要进入**内层花括号**（如 `if`、`for` 内部），再写 `:=` 就会创建**遮蔽外层的全新局部变量**（详见第 4 节踩坑 1）。

#### 2. 零值（Zero Value）完整速查表
Go 中不存在“未初始化的随机垃圾内存”或 JS 里的 `undefined`。声明任何变量后，内存都会被自动清零为确定值：

| 类型类别 | 零值 | 能否直接使用？ |
| :--- | :--- | :--- |
| 数值型（`int*`、`uint*`、`float*`、`byte`、`rune`） | `0` | ✅ 直接参与运算 |
| 布尔型（`bool`） | `false` | ✅ 直接判真假 |
| 字符串（`string`） | `""`（空字符串） | ✅ `len("") == 0`，可直接拼接 |
| 定长数组（`[3]int`） | `[0, 0, 0]` | ✅ 所有元素自动归零 |
| 结构体（`struct`） | 各字段均为自身零值 | ✅ 如 `sync.Mutex{}`、`bytes.Buffer{}` 零值开箱可用 |
| 切片（`[]T`） | `nil` | ⚠️ 可读 `len`、可 `append`，但 JSON 编码为 `null` |
| 映射（`map[K]V`） | `nil` | ❌ **可读返回零值，但写入直接 `panic`！必须 `make`** |
| 指针（`*T`）、接口、函数、Channel | `nil` | ❌ 解引用 `nil` 指针或调用 `nil` 函数直接 `panic` |

#### 3. 无类型常量（Untyped Constant）与 `iota` 枚举
Go 的 `const` 比 TS/Python 更特别：**不写类型的常量被称为“无类型常量”**，它在编译期拥有超高精度（至少 256 位），并且能自动适配目标类型：
```go
const maxRetries = 5          // 无类型整型常量（Untyped Int）
var a int32 = maxRetries      // ✅ 合法！自动适配 int32
var b float64 = maxRetries    // ✅ 合法！自动适配 float64

const typedLimit int = 5      // 有类型常量（Typed Int）
// var c int32 = typedLimit   // ❌ 编译失败！有类型常量失去了自动适配能力，必须 int32(typedLimit)
```

**`iota` 常量生成器**：在每个 `const (...)` 块中，**`iota` 从 `0` 开始，每新增一行常量声明自动加 `1`**（空行和注释不递增）：
```go
// 用法 1：顺序枚举（跳过 0 防止零值与有效业务状态混淆！）
type OrderStatus int

const (
    OrderStatusUnknown OrderStatus = iota // 0（故意留给零值，代表“未设置”）
    OrderStatusPending                    // 1（沿用上一行表达式）
    OrderStatusPaid                       // 2
    OrderStatusCanceled                   // 3
)

// 用法 2：权限位掩码（Bitmask，一个整数同时存多个开关状态）
// 二进制位直觉（把 4 个二进制位想象成 4 盏独立的开关灯：1=亮/有权限，0=灭/无权限）：
//   << 是“二进制左移”：1 << 0 = 0001(1), 1 << 1 = 0010(2), 1 << 2 = 0100(4), 1 << 3 = 1000(8)
//   |  是“按位或”（合并权限）：0001 | 0010 = 0011（同时点亮读和写两盏灯）
//   &  是“按位与”（检查权限）：0011 & 0010 = 0010（检查写灯是否亮着）
//   &^ 是“按位清零”（撤销权限）：0011 &^ 0010 = 0001（只关掉写灯，不影响读灯）
type Permission uint8

const (
    PermRead   Permission = 1 << iota // 1 << 0 = 1 (二进制 0001)
    PermWrite                         // 1 << 1 = 2 (二进制 0010)
    PermDelete                        // 1 << 2 = 4 (二进制 0100)
    PermAdmin                         // 1 << 3 = 8 (二进制 1000)
)

// 用法 3：存储单位换算（用 _ 跳过 iota == 0）
const (
    _  = iota
    KB = 1 << (10 * iota) // 1 << 10 = 1024
    MB                    // 1 << 20 = 1048576
    GB                    // 1 << 30 = 1073741824
)
```

---

### 3.3 基础数据类型、显式转换与类型定义/别名

#### 1. 基础数据类型全清单

| 分类 | 类型名 | 占用字节 / 范围 | 工程选用建议 |
| :--- | :--- | :--- | :--- |
| **布尔** | `bool` | 1 字节（`true` / `false`） | 不能与 `0`/`1` 互转 |
| **有符号整数** | `int8` / `int16` / `int32` / `int64` | 1 / 2 / 4 / 8 字节 | 数据库 ID、金额（分）、时间戳一律用 **`int64`** |
| **平台整数** | `int` | 64 位机器为 8 字节（`int64`），32 位为 4 字节 | 日常计数器、切片长度/索引默认首选 **`int`** |
| **无符号整数** | `uint` / `uint8`..`uint64` / `uintptr` | 非负整数 | 仅用于位运算、协议字节流；**切忌用来做可能相减变负数的计数器**（`uint(0) - 1` 会下溢成极大正数！） |
| **浮点数** | `float32` / `float64` | 4 / 8 字节（IEEE 754） | 科学计算/比率优先 **`float64`**；**严禁用浮点数存金额**（`0.1 + 0.2 != 0.3`），金额用 `int64` 存“分” |
| **字符别名** | `byte`（`= uint8`）、`rune`（`= int32`） | 1 字节 / 4 字节 | `byte` 处理 ASCII 与二进制字节；**`rune` 表示一个 Unicode 字符（如单个汉字/Emoji）** |
| **字符串** | `string` | 不可变 UTF-8 字节序列 | 底层与 UTF-8 细节将在 `02b` 深度展开 |
| **复数** | `complex64` / `complex128` | 8 / 16 字节 | 后端业务极少使用，了解即可 |

#### 1.5 三种引号的天壤之别（JS/Python 转型者第一天必撞的墙！）
在 JS 和 Python 中，单引号 `'abc'` 和双引号 `"abc"` 都是字符串；但在 Go 中，**三种引号对应完全不同的语法含义**：

| 引号写法 | Go 中的真实类型与语义 | 常见用途 |
| :--- | :--- | :--- |
| **双引号 `"hello\n"`** | 普通字符串 `string`，**会解析转义字符**（`\n` 变成换行、`\"` 变成引号） | 95% 的日常字符串 |
| **反引号 `` `raw\nstring` ``** | 原始字符串 `string`，**原样保留所有字符与换行，不解析 `\n` 转义** | 多行 SQL、JSON 模板、正则表达式、Struct Tag |
| **单引号 `'A'` / `'中'`** | **不是字符串！** 只能放**单个字符**，类型是 `rune`（`int32` Unicode 码点） | 单个字符比对；写 `'hello'` 会直接编译报错！ |

#### 2. 显式类型转换与 `strconv`（极高发新手陷阱！）
Go 中任何不同类型之间的赋值和计算都必须显式写 `目标类型(原值)`：
```go
var total int = 10
var ratio float64 = 0.25
result := float64(total) * ratio // ✅ 必须把 int 转成 float64
```

**但是！数字转字符串绝对不能用 `string(数字)`！**
- `string(65)` 的语义是**“把 Unicode 码点 `65` 转成对应字符”**，结果是 `"A"`，而不是 `"65"`！
- 正确的数字 ↔ 字符串互转，必须使用标准库 **`strconv`**：
  - `strconv.Itoa(65)` → `"65"`（Int to ASCII）
  - `strconv.Atoi("65")` → `(65, nil)`（ASCII to Int，返回错误防止非法输入）
  - `strconv.FormatInt(n, 10)` / `strconv.ParseInt(s, 10, 64)` → 处理 `int64`
  - `strconv.FormatFloat(f, 'f', 2, 64)` / `strconv.ParseFloat(s, 64)` → 处理 `float64`

#### 3. 类型定义（Type Definition） vs 类型别名（Type Alias）
只差一个 `=` 号，但编译器把它们当成完全不同的东西：
```go
type UserID int64      // 类型定义：创造了全新的独立类型 UserID！不能直接传给接收 OrderID 的函数
type OrderID int64     // 防止把 userID 传错给 orderID 参数——编译期直接拦住低级业务 Bug！

type ByteAlias = uint8 // 类型别名（有等号 =）：完全等价于 uint8，编译后就是同一个类型（标准库 byte 就是这样定义的）
```

#### 4. 运算符差异速记
- **自增/自减**：Go 只有后缀 `i++` 和 `i--`，**没有 `++i`**，且它们是**语句（Statement）不是表达式（Expression）**——所以 `x := i++` 直接编译报错！
- **位清零运算符 `&^`（AND NOT）**：Go 独有的位运算快捷方式，常用于取消权限位：`perm = perm &^ PermWrite`（把 `PermWrite` 对应的二进制位清零，其余位保持不变）。
- **逻辑短路**：`&&` 和 `||` 与 TS/Python 一样支持短路求值（例如 `if user != nil && user.Active` 绝对安全）。

---

### 3.4 控制流全语法与 `fmt` 格式化动词

#### 1. `if` 与初始化短语句（Go 极地道写法）
`if` 条件不需要小括号 `()`，但花括号 `{}` 不可省略。最实用的是**带初始化短语句的 `if`**，能把临时变量的作用域严格锁死在 `if/else` 块内，避免污染外层命名空间：
```go
if n, err := strconv.Atoi("42"); err != nil {
    fmt.Println("解析失败:", err)
} else {
    fmt.Println("解析成功，n 只在 if/else 内部存活:", n)
}
// 此处访问 n 或 err 会编译报错，彻底杜绝脏变量泄漏到后面逻辑
```

#### 2. `for` 的 4 种完整形态
```go
// 形态 1：传统三段式
for i := 0; i < 3; i++ {
    fmt.Println(i)
}

// 形态 2：替代其他语言的 while
n := 1
for n < 10 {
    n *= 2
}

// 形态 3：无限循环（配合 break 或 return 退出）
for {
    break
}

// 形态 4：for range 遍历切片/数组/Map/字符串，以及 Go 1.22+ 整数 range
for i := range 3 { // Go 1.22+ 新特性：等价于 i := 0; i < 3; i++
    fmt.Println("tick:", i)
}

words := []string{"go", "rust"}
for idx, val := range words { // 只需要索引可写 for idx := range words；忽略索引用 _
    fmt.Println(idx, val)
}
```
> **Go 1.22 里程碑修复**：在 Go 1.21 及之前，`for _, v := range list` 在整个循环里复用同一个变量 `v` 的内存地址，导致闭包/协程中捕获 `v` 全部变成最后一个元素。**从 Go 1.22 开始（本课程要求 Go 1.23+），每次循环迭代都会为循环变量创建独立实例**，但注意修改 `val` 本身依然是修改值拷贝，不会改动原切片！

#### 3. `switch` 全形态与带标签的 `break` / `continue`
```go
// 形态 1：多值匹配 + 自动 break（无需手写 break！）
switch statusCode := 503; statusCode {
case 200, 201, 204:
    fmt.Println("成功")
case 400, 404:
    fmt.Println("客户端错误")
case 500, 502, 503:
    fmt.Println("服务端错误，可考虑重试")
default:
    fmt.Println("其他状态码:", statusCode)
}

// 形态 2：无条件 switch（比连串 if / else if 清晰十倍！）
latencyMs := 420
switch {
case latencyMs < 100:
    fmt.Println("健康")
case latencyMs < 500:
    fmt.Println("轻微变慢")
default:
    fmt.Println("触发慢接口告警")
}
```
- 如果极少数场景确实需要像 C/JS 那样穿透到下一个 `case`，显式写 `fallthrough`（无条件执行紧邻的下一个 `case`，工程中很少使用）。
- **带标签跳出多层嵌套循环**：在嵌套 `for` 里，普通 `break` 只能跳出最内层循环；给外层循环加标签 `Outer:` 后写 `break Outer` 即可一步跳出：
```go
Outer:
for row := 0; row < 3; row++ {
    for col := 0; col < 3; col++ {
        if row == 1 && col == 1 {
            break Outer // 直接结束整个外层循环！
        }
    }
}
```

#### 4. 新手最常用 `fmt` 格式化动词速查
调试和写日志天天都会用到 `fmt.Printf` / `fmt.Sprintf`，记住这 8 个动词就够用 99% 场景：

| 动词 | 含义 | 示例输出（假设 `u := User{ID: 1, Name: "Ada"}`） |
| :--- | :--- | :--- |
| `%v` | 默认值格式（万能占位符） | `{1 Ada}` |
| `%+v` | 打印结构体时**带字段名**（调试神器！） | `{ID:1 Name:Ada}` |
| `%#v` | 打印合法的 Go 语法字面量（含类型名） | `main.User{ID:1, Name:"Ada"}` |
| `%T` | 打印变量的**动态类型名** | `main.User` |
| `%d` / `%.2f` | 十进制整数 / 保留 2 位小数的浮点数 | `42` / `3.14` |
| `%s` / `%q` | 字符串 / **带双引号和转义字符的字符串**（查隐藏空格神器） | `hello` / `"hello\n"` |
| `%p` | 打印指针/切片底层地址（十六进制） | `0xc000014090` |
| `%w` | 仅用于 `fmt.Errorf`，包装错误并保留错误链（`04` 篇详讲） | 包装原 `error` |

---

### 3.5 完整可运行代码剖析

下面的完整程序零依赖、直接可跑，串联本篇全部核心语法（完整配套工程与自动化单元测试见 `docs/01-go-internals/labs/lab00-syntax-basics/`）：

```go
package main

import (
	"fmt"
	"strconv"
)

// 1. 类型定义：用不同类型隔离业务 ID，防止把 userID 传错给 orderID
type UserID int64

// 2. 使用 iota 定义权限位掩码
type Permission uint8

const (
	PermRead   Permission = 1 << iota // 1 (0001)
	PermWrite                         // 2 (0010)
	PermDelete                        // 4 (0100)
	PermAdmin                         // 8 (1000)
)

// HasPermission 判断权限集合 p 是否包含目标权限 flag
func HasPermission(p, flag Permission) bool {
	return p&flag == flag
}

func main() {
	// 3. 变量、零值与无类型常量
	var uid UserID // 零值为 0
	const defaultID = 1001
	uid = defaultID // 无类型常量自动适配 UserID

	// 4. 权限位组合（|）、检测（&）与移除（&^）
	role := PermRead | PermWrite
	fmt.Printf("用户 %d 初始权限=%04b, 可写=%v, 可删=%v\n",
		uid, role, HasPermission(role, PermWrite), HasPermission(role, PermDelete))
	role = role &^ PermWrite // 移除写权限
	fmt.Printf("移除写权限后=%04b, 可写=%v\n", role, HasPermission(role, PermWrite))

	// 5. 显式类型转换 vs strconv
	code := 65
	fmt.Printf("警惕 string(65)=%q, 正确 strconv.Itoa(65)=%q\n", string(rune(code)), strconv.Itoa(code))

	// 6. if 短语句 + 无条件 switch + Go 1.22 整数 range
	rawLatency := "320"
	if ms, err := strconv.Atoi(rawLatency); err != nil {
		fmt.Printf("解析延迟失败: %v\n", err)
	} else {
		switch {
		case ms < 100:
			fmt.Println("接口状态: 极速")
		case ms < 500:
			fmt.Printf("接口状态: 正常偏慢 (%dms)\n", ms)
		default:
			fmt.Printf("接口状态: 严重超时 (%dms)\n", ms)
		}
	}

	// 7. 带标签 break 跳出嵌套循环
	foundRow, foundCol := -1, -1
SearchLoop:
	for r := range 3 {
		for c := range 3 {
			if r*3+c == 4 {
				foundRow, foundCol = r, c
				break SearchLoop
			}
		}
	}
	fmt.Printf("命中坐标: (%d, %d)\n", foundRow, foundCol)
}
```

**本机运行命令（Windows PowerShell）**：
```powershell
Set-Location E:\workspace\golangExpert\docs\01-go-internals\labs\lab00-syntax-basics
go run .
go test -v -run TestSyntaxBasics ./...
```

---

## 4. 高发踩坑与反模式（红黑榜）

### 坑 1：内层 `if` 误用 `:=` 造成变量遮蔽（Variable Shadowing）
- **❌ 错误写法**：
  ```go
  var port int = 8080
  if useCustom {
      port, err := strconv.Atoi("9090") // 致命：:= 在 if 内新建了同名局部变量 port！
      if err != nil {
          return err
      }
      fmt.Println("内部 port:", port) // 打印 9090
  }
  fmt.Println("实际生效 port:", port) // 依然是 8080！上线后配置莫名不生效
  ```
- **✅ 正确写法**：
  ```go
  var port int = 8080
  if useCustom {
      parsed, err := strconv.Atoi("9090") // 用独立临时变量名，再显式赋值 =
      if err != nil {
          return err
      }
      port = parsed
  }
  ```

### 坑 2：用 `string(intVal)` 把数字转字符串，得到乱码字符
- **❌ 错误写法**：
  ```go
  orderNo := 10086
  s := string(orderNo) // Go vet 会报警！结果是 Unicode 字符 '✦'，绝不是 "10086"
  ```
- **✅ 正确写法**：
  ```go
  s := strconv.Itoa(orderNo) // 正确得到 "10086"
  ```

### 坑 3：用无符号整数 `uint` 做倒计时或减法，触发下溢死循环
- **❌ 错误写法**：
  ```go
  // 灾难：当 i == 0 执行 i-- 时，uint 不会变成 -1，而是瞬间回绕成 18446744073709551615！
  // i >= 0 永远为 true，变成死循环！
  for i := uint(3); i >= 0; i-- {
      fmt.Println(i)
  }
  ```
- **✅ 正确写法**：
  ```go
  // 计数器和索引永远优先用有符号 int
  for i := 3; i >= 0; i-- {
      fmt.Println(i)
  }
  ```

### 坑 4：枚举从 `iota = 0` 直接给合法业务值，导致未初始化字段“假装合法”
- **❌ 错误写法**：
  ```go
  const (
      RoleAdmin = iota // 0！如果前端漏传 role 字段，反序列化后零值是 0，普通用户瞬间变管理员！
      RoleUser         // 1
  )
  ```
- **✅ 正确写法**：
  ```go
  const (
      RoleUnknown = iota // 0：明确代表“非法/未设置”，业务校验直接拦截
      RoleUser           // 1
      RoleAdmin          // 2
  )
  ```

---

## 5. 架构权衡与 AI 代码审计提示

### 5.1 没有银弹：什么时候该自定义 `type UserID int64`，什么时候直接用 `int64`？

| 方案 | 适用场景 | 代价与风险 |
| :--- | :--- | :--- |
| **自定义类型 `type UserID int64`** | 领域核心枚举（订单状态、权限位）、容易传混的同底层类型参数（`UserID` vs `TenantID`、`Milliseconds` vs `Seconds`） | 与数据库驱动/JSON 交互时偶尔需要显式转换，增加少量样板代码 |
| **直接用原生 `int64` / `string`** | 局部临时变量、简单 DTO 透传字段 | 签名参数多了之后容易传反顺序（如 `Transfer(fromID, toID, amount)`），编译器无法察觉 |

### 5.2 AI 生成代码审查哨兵
> 如果你让 AI 帮你写基础业务校验、常量枚举或类型转换代码，它最常犯的 3 个隐蔽坑：
> 1. **把金额/折扣用 `float64` 运算**：AI 习惯照搬 JS/Python 思维写 `price := 19.9 * 3`，结果产生 `59.70000000000001` 资金对账误差！审代码时盯紧金额字段，**必须用 `int64`（单位：分）或高精度库 `shopspring/decimal`**。
> 2. **忽略 `strconv.Atoi` / `ParseInt` 的错误或用 `_` 吞掉**：AI 写示例解析 Query 参数时常偷懒写 `page, _ := strconv.Atoi(raw)`，一旦用户输入 `page=abc` 就静默变成 `0`，后续 SQL `OFFSET` 逻辑异常。**所有外部输入的转换错误必须显式处理或给明确默认值校验**。
> 3. **枚举从 `0` 开始分配高权限/高危状态**：审 AI 生成的 `const (... = iota)` 时，第一眼先看 **`0` 对应的是不是安全态或 `Unknown`**。

---

## 6. 动手实验（Hands-on）

- **实验目标**：运行并改写 `lab00-syntax-basics` 中的基础语法测试，亲手验证 `iota` 位掩码、`strconv` 转换、变量遮蔽和带标签 `break`。
- **操作步骤**：
  1. 在 Windows PowerShell 中进入实验目录并运行演示与测试：
     ```powershell
     Set-Location E:\workspace\golangExpert\docs\01-go-internals\labs\lab00-syntax-basics
     go run .
     go vet ./...
     go test -v -run TestSyntaxBasics ./...
     ```
  2. 打开 `syntax_test.go` 找到 `TestSyntaxBasics`，尝试自己新增一个子测试：使用 `iota` 定义 `RoleUnknown / RoleGuest / RoleMember / RoleAdmin`，并编写 `CanDelete(role)` 函数确保零值 `RoleUnknown` 返回 `false`。
  3. 再次运行 `go test -v -run TestSyntaxBasics ./...` 验证全部通过。
- **预期输出 / 验收标准**：
  - `go vet ./...` 零警告；
  - `TestSyntaxBasics` 下所有子测试均为 `PASS`。

---

## 7. 思考题与自测（Check Your Understanding）

1. **常量与类型题**：为什么下面第 1 行能通过编译，而第 2 行会编译报错？
   ```go
   const a = 10
   var x int32 = a      // 行 1：通过

   b := 10
   var y int32 = b      // 行 2：编译报错！
   ```
2. **安全建模题**：假设你在设计一个订单支付系统，商品价格单位是“元”（允许到小数点后两位，如 `19.99` 元），订单状态有“待支付、已支付、已取消、已退款”。你会分别用什么 Go 类型和常量定义来设计这两个字段？为什么？
3. **排雷题**：在 Go 中，`for i := 0; i < 10; i++` 里如果把 `i++` 改成 `++i` 会发生什么？如果把 `if count` 用于判断 `count != 0` 会发生什么？

<details>
<summary>点击展开：架构师参考分析思路（建议先独立思考 3 分钟再看）</summary>

1. **无类型常量 vs 有类型变量**：  
   `const a = 10` 声明的是**无类型整型常量（Untyped Int Constant）**，它在编译期没有绑定具体位宽，只要数值在 `int32` 范围内就能自动适配给 `int32`。而 `b := 10` 在运行时创建的是一个确定类型的变量，默认推导为 **`int`**（64 位机器上等同于 64 位整数）；Go 严格禁止不同类型变量之间的隐式转换，因此 `var y int32 = b` 必须显式写成 `var y int32 = int32(b)`。
2. **金额与状态的生产级建模**：  
   - 金额字段应命名为 `AmountCents int64`（单位：分，例如 `19.99` 元存为 `1999`），彻底杜绝 `float64` 二进制精度丢失导致对账不平；
   - 订单状态应定义独立类型 `type OrderStatus int`，用 `iota` 时把 `0` 留给 `OrderStatusUnknown`，从 `1` 开始分配 `Pending/Paid/Canceled/Refunded`，防止反序列化漏传字段时误落入某个合法业务状态。
3. **强规范设计回顾**：  
   两者都会直接**编译报错**。Go 没有前置 `++i` 运算符（且 `i++` 是语句不是表达式），也没有 JS/Python 的 Truthy/Falsy 隐式真值转换，`if` 条件必须是严格的 `bool` 表达式（`if count != 0`）。

</details>

---

> **下一篇**：掌握了基础变量、类型与控制流后，继续学习 [00b — 函数、闭包、defer、数组与结构体全解](./00b-functions-closures-defer-and-structs.md)，彻底打通 Go 的函数一等公民机制、`defer` 求值陷阱与结构体建模。
