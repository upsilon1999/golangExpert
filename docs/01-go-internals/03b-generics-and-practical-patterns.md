# 03b — Go 泛型（Generics）机制与工程克制使用准则

> **所属阶段**：Stage 1A（核心容器、抽象机制与错误处理）  
> **建议学习时长**：1.5 ~ 2 小时  
> **前置阅读**：[03a — 结构体组合、隐式 Interface 与著名的 nil 接口陷阱](./03a-composition-and-interfaces.md)  
> **下一篇**：[04 — 错误处理哲学：`error` 链、`Is`/`As` 与 `panic`/`recover` 红线](./04-error-handling-philosophy.md)

---

## 1. 学习目标（学完本篇你能做到什么？）

- [ ] 能够清晰编写 Go 1.18+ 泛型函数与泛型结构体，熟练使用中括号类型参数 `[T any]` 与自动类型推导。
- [ ] 能够准确区分并运用常见**类型约束（Type Constraints）**：`any`、`comparable`、`cmp.Ordered`、联合约束 `int | float64` 以及**底层类型近似符 `~T`**。
- [ ] 能够站在架构师视角划清 **泛型（Generics） vs 接口（Interface）** 的选型边界，坚决抵制用 Go 玩 TypeScript 风格“类型体操”的反模式。

---

## 2. TS / Python 心智对照（从你已知的世界切入）

> **一句话建立直觉**：TypeScript 的泛型是图灵完备的“编译期类型体操大师”（条件类型、映射类型、`infer`），但在运行期会被完全擦除；而 **Go 的泛型极其克制务实——它故意砍掉了复杂元编程，只用来消除“对不同具体类型反复复制粘贴同一套容器/集合算法”的样板代码，且在运行期保留真实类型！**

| 泛型维度 | TypeScript | Python (`typing.Generic`) | Go（Go 1.18+ 核心心智） |
| :--- | :--- | :--- | :--- |
| **语法括号** | 尖括号 `<T>` | 中括号 `[T]`（3.12+） | **中括号 `[T Constraint]`**（避免与 `<`/`>` 比较运算符歧义） |
| **运行时保留** | 编译后完全擦除 | 运行期默认不强制校验 | **编译期严格校验 + 运行期真实具体类型**，零隐式装箱开销 |
| **类型约束** | `T extends Foo` | `bound=Foo` | **用 Interface 表达约束**（可同时约束方法集与底层类型集合） |
| **方法上的独立类型参数** | 支持 `class A { fn<U>(x: U) }` | 支持 | **刻意不支持！** 结构体方法不能再新增独立类型参数，只能使用结构体自身声明的类型参数 |

---

## 3. 核心原理深度剖析

### 3.1 为什么 Go 坚持了 12 年才在 1.18 引入泛型？

在没有泛型的年代，如果你想写一个“从切片中过滤符合条件的元素”的工具函数，只有两种痛苦选择：
1. **疯狂复制粘贴**：写 `FilterInt`、`FilterString`、`FilterUser`、`FilterOrder`……
2. **退回 `any`（`interface{}`）**：彻底丢失编译期类型安全，调用方满地写危险的类型断言 `item.(User)`，还伴随着大量**装箱（Boxing，把具体值包装进通用接口容器产生的额外堆内存分配）**开销。

泛型让你可以用**一份强类型、零断言的代码**同时服务所有类型！

---

### 3.2 泛型函数、泛型结构体与类型约束全解

#### 1. 泛型函数与自动类型推导
```go
// [T any] 是类型参数列表：T 是类型占位符，any 是约束（表示任意类型都可以）
func Filter[T any](items []T, keep func(T) bool) []T {
    out := make([]T, 0)
    for _, item := range items {
        if keep(item) {
            out = append(out, item)
        }
    }
    return out
}

// 调用方式 1：显式指定类型参数
evens := Filter[int]([]int{1, 2, 3, 4}, func(n int) bool { return n%2 == 0 })

// 调用方式 2（推荐）：编译器根据实参自动推导 T 为 int，无需手写 [int]！
evens2 := Filter([]int{1, 2, 3, 4}, func(n int) bool { return n%2 == 0 })
```

#### 2. 四大核心类型约束（Constraint）
在 Go 中，**类型约束本质上就是扩展后的 `interface`**。记住下面 4 种就覆盖了 99% 的工程需求：

| 约束写法 | 含义与允许的操作 | 典型用途 |
| :--- | :--- | :--- |
| **`any`** | 任意类型（不能做 `==` 或 `<` 比较） | 通用容器 `Stack[T]`、`Filter`、`MapSlice`、`Ptr[T]` |
| **`comparable`** | 所有支持 `==` 和 `!=` 的类型（Go 内置约束） | Map 的 Key、切片去重 `Unique[T comparable]`、`Contains` |
| **`cmp.Ordered`**（标准库 `cmp`） | 支持 `<`、`<=`、`>`、`>=` 排序比较的类型（整数、浮点、字符串） | `Max`、`Min`、排序算法 |
| **联合约束与 `~T` 近似约束** | `~int \| ~int64 \| ~float64`：**波浪号 `~` 表示“该类型以及所有以它为底层类型的自定义类型”**！ | 既支持 `int64`，也支持 `type UserID int64`、`type Cents int64`！ |

#### ⚠️ 必懂细节：波浪号 `~`（Underlying Type Approximation）为什么极其重要？
假设你写了一个求最大值的约束：
```go
// ❌ 漏写了波浪号 ~
type StrictNumber interface {
    int | int64 | float64
}

// ✅ 加上波浪号 ~（生产写数字约束时几乎总是应该加 ~！）
type Number interface {
    ~int | ~int64 | ~float64
}

type Cents int64 // 自定义业务金额类型（底层类型是 int64）
```
- 如果函数约束是 `StrictNumber`，传入 `Cents(100)` 会直接**编译失败**，因为 `Cents` 不是裸 `int64`！
- 如果函数约束是 `Number`（带 `~int64`），`Cents(100)` **完美通过**！这也是标准库 `cmp.Ordered` 内部全部使用 `~int | ~int8 | ... | ~string` 的原因。

#### 3. 泛型结构体（通用数据结构 / 响应包装器）
```go
// PageResult 统一后端分页响应结构体，一次定义，所有业务列表直接复用！
type PageResult[T any] struct {
    Items      []T   `json:"items"`
    Total      int64 `json:"total"`
    HasMore    bool  `json:"has_more"`
}

// 泛型结构体的方法可以直接使用类型参数 T
func (p PageResult[T]) IsEmpty() bool {
    return len(p.Items) == 0
}
```

> **Go 泛型的硬限制**：结构体方法上**不能再新增新的类型参数**（例如不能写 `func (p PageResult[T]) Map[U any](...)`）。遇到需要将 `T` 映射为新类型 `U` 的转换操作（如 `MapSlice[T, U any]`），直接写成**包级泛型函数**即可！

---

### 3.3 架构师选型决策图：什么时候用泛型？什么时候用 Interface？

这是 Go 社区最重要的一条工程共识——**“先写具体代码，发现真正需要跨多种类型重复相同逻辑时再提炼泛型；不要为了炫技提前写泛型！”**

```mermaid
flowchart TD
    Q1{"你的代码是在写通用容器 /<br/>切片-Map-Channel 集合工具吗？<br/>（只关心类型本身，不关心具体业务行为）"}
    Q1 -- "是（如 Filter / Stack / PageResult / LRU Cache）" --> UseGen["✅ 使用泛型 Generics<br/>零断言、编译期强类型"]
    Q1 -- "否" --> Q2{"需要按不同实现执行不同行为吗？<br/>（如 MySQL vs Redis、真实发邮件 vs Mock）"}
    Q2 -- "是（依赖反转 / 多态行为）" --> UseIface["✅ 使用隐式小接口 Interface<br/>解耦外部 I/O 与实现"]
    Q2 -- "否（单一确定业务模型）" --> UseConcrete["✅ 直接写具体类型 Struct / 函数<br/>拒绝过度抽象！"]
```

---

### 3.4 完整可运行代码剖析

完整代码与测试位于 `docs/01-go-internals/labs/lab01-slice-map-interface/`（`generics_error_lab.go`）：

```go
package main

import "cmp"

// Filter 通用强类型切片过滤函数
func Filter[T any](items []T, keep func(T) bool) []T {
	out := make([]T, 0)
	for _, item := range items {
		if keep(item) {
			out = append(out, item)
		}
	}
	return out
}

// MapSlice 将 []T 强类型映射为 []U（因方法不能新增类型参数 U，故采用包级泛型函数）
func MapSlice[T, U any](items []T, transform func(T) U) []U {
	out := make([]U, 0, len(items))
	for _, item := range items {
		out = append(out, transform(item))
	}
	return out
}

// Unique 基于 comparable 约束与零内存 struct{} 集合实现通用保序去重
func Unique[T comparable](items []T) []T {
	seen := make(map[T]struct{}, len(items))
	out := make([]T, 0, len(items))
	for _, item := range items {
		if _, ok := seen[item]; ok {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	return out
}

// SumNumbers 使用 ~ 近似约束，同时支持原生数字类型和自定义业务数字类型（如 type Cents int64）
type Number interface {
	~int | ~int64 | ~float64
}

func SumNumbers[T Number](nums []T) T {
	var total T
	for _, n := range nums {
		total += n
	}
	return total
}

// MaxOf 使用标准库 cmp.Ordered 约束求切片最大值
func MaxOf[T cmp.Ordered](items []T) (T, bool) {
	var zero T
	if len(items) == 0 {
		return zero, false
	}
	best := items[0]
	for _, v := range items[1:] {
		if v > best {
			best = v
		}
	}
	return best, true
}
```

**本机运行命令（Windows PowerShell）**：
```powershell
Set-Location E:\workspace\golangExpert\docs\01-go-internals\labs\lab01-slice-map-interface
go test -v -run TestGenericsPatterns ./...
```

---

## 4. 高发踩坑与反模式（红黑榜）

### 坑 1：把简单行为接口强行写成泛型，增加无谓心智负担
- **❌ 过度设计写法**：
  ```go
  // 毫无意义！io.Reader 本身就已经是多态接口，套一层泛型只会让签名变丑且不能放进异构切片
  func ReadAllData[R io.Reader](r R) ([]byte, error) { ... }
  ```
- **✅ Go 地道写法**：
  ```go
  func ReadAllData(r io.Reader) ([]byte, error) { ... }
  ```

### 坑 2：写自定义数字约束忘了加 `~`，导致 `type Cents int64` 传不进去
- **❌ 错误写法**：`type IntLike interface { int | int64 }`
- **✅ 正确写法**：`type IntLike interface { ~int | ~int64 }`（或直接使用标准库 `cmp.Ordered`）。

### 坑 3：重复造标准库已有的泛型轮子
- 从 Go 1.21 开始，标准库已经内置了高质量泛型包 **`slices`**（`Contains`、`Clone`、`SortFunc`、`Compact`）、**`maps`**（`Clone`、`Equal`、`Keys`）、**`cmp`**（`Ordered`、`Compare`、`Or`），以及内置函数 `min()`、`max()`、`clear()`！写工具函数前先查这三个标准包，不要重复手搓。

---

## 5. 架构权衡与 AI 代码审计提示

### 5.1 没有银弹：泛型的收益与代价

| 维度 | 收益 | 代价与风险 |
| :--- | :--- | :--- |
| **通用集合 / 容器 / 分页 DTO** | 彻底消除 `any` 类型断言风险与重复代码，调用方代码极度干净 | 几乎无负面代价，强烈推荐 |
| **复杂多层业务 Service 泛型化** | 表面减少了几十行代码 | 报错信息变得晦涩、新人难以一眼追踪调用链、极难应对后续不同业务的差异化需求 |

### 5.2 AI 生成代码审查哨兵
> 如果让 AI 从 TypeScript 迁移代码或封装通用 CRUD 层，审代码时盯紧这 2 类典型 AI 病：
> 1. **强行写 `GenericRepository[T any, ID comparable]` 把所有业务 SQL 塞进一个大泛型基类**：前期看着酷，一旦某个表需要复杂 `JOIN`、行锁或特殊索引提示，这个泛型基类就会迅速腐烂成难以维护的怪物！
> 2. **把明显该用普通 `io.Reader` / `Notifier` 接口的参数写成了 `[T Notifier]` 泛型参数**：看到只约束单个方法集、不涉及返回同一具体类型 `T` 的泛型函数，果断简化回普通 Interface 参数。

---

## 6. 动手实验（Hands-on）

- **实验目标**：运行 `lab01-slice-map-interface` 中的泛型测试，验证 `Filter`、`MapSlice`、`Unique`、`SumNumbers`（含自定义 `type Cents int64`）与 `MaxOf`。
- **操作步骤**：
  1. 在 Windows PowerShell 中运行：
     ```powershell
     Set-Location E:\workspace\golangExpert\docs\01-go-internals\labs\lab01-slice-map-interface
     go test -v -run TestGenericsPatterns ./...
     ```
  2. 尝试在 `generics_error_lab.go` 中临时去掉 `Number` 约束里 `~int64` 前面的波浪号 `~`，再运行 `go test`，亲眼看看编译器对 `Cents` 类型报出的精确错误（验证后记得恢复 `~`）。
- **预期输出 / 验收标准**：
  - 恢复 `~` 后 `TestGenericsPatterns` 全部 `PASS`，`go vet ./...` 零警告。

---

## 7. 思考题与自测（Check Your Understanding）

1. **选型辨析题**：以下两个需求，哪个该用 **Interface**，哪个该用 **Generics**？为什么？
   - 需求 A：写一个通用的内存 LRU 缓存，既能存 `string -> User`，也能存 `int64 -> Product`，读取时无需类型断言。
   - 需求 B：写一个支付网关调用模块，支持对接微信支付、支付宝和单测 Mock 支付，且可能把不同渠道放进同一个 `[]PaymentGateway` 切片里轮询。
2. **语法理解题**：为什么在 Go 里 `func Ptr[T any](v T) *T { return &v }` 是一个极受欢迎的 1 行实用泛型小函数？（提示：想想 `00b` 篇里 JSON PATCH 结构体里的 `*int` / `*string` 字段！）

<details>
<summary>点击展开：架构师参考分析思路（建议先独立思考 3 分钟再看）</summary>

1. **Generics vs Interface 黄金分界**：  
   - **需求 A 用 Generics**（`type LRUCache[K comparable, V any]`）：缓存只关心键可比较、存取同类型值 `V`，不关心 `User` 或 `Product` 有什么业务方法；泛型能省去一切 `any` 强转，彻底类型安全。  
   - **需求 B 用 Interface**（`type PaymentGateway interface { Pay(...) error }`）：核心是“不同渠道执行不同支付行为”，而且**只有 Interface 支持把不同具体类型（如微信支付 + 支付宝）混装进同一个异构切片 `[]PaymentGateway`**，泛型切片 `[]T` 要求所有元素必须是同一种具体类型。
2. **`Ptr[T](v)` 解决字面量不可取址痛点**：  
   在 Go 里不能直接写 `&"hello"` 或 `&42`（字面量不可取址），以前给 PATCH 请求结构体赋值必须先写临时变量 `age := 18; req.Age = &age`。有了 1 行泛型函数 `Ptr(18)`，直接就能写出 `UpdateReq{Age: Ptr(18), Name: Ptr("Ada")}`，既简洁又完全类型安全！

</details>

---

> **下一篇**：Stage 1A 最后一块关键拼图——彻底掌握 Go 极具特色的工程错误处理哲学：[04 — 错误处理哲学：`error` 链、`Is`/`As` 与 `panic`/`recover` 红线](./04-error-handling-philosophy.md)。
