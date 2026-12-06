# Mini-Lab 0：Go 零基础语法基石与内存/指针验证实验室

本实验配套 Stage 1A（上）三篇核心文档：
- [00a — 程序结构、变量常量、类型与控制流](../../00a-syntax-basics-types-and-control-flow.md)
- [00b — 函数、闭包、defer、数组与结构体全解](../../00b-functions-closures-defer-and-structs.md)
- [01 — 内存模型、值语义、指针、结构体对齐与方法接收者](../../01-memory-values-pointers.md)

## 运行方式（Windows PowerShell）

```powershell
Set-Location E:\workspace\golangExpert\docs\01-go-internals\labs\lab00-syntax-basics

# 1. 运行完整控制台演示（观察 iota 位掩码、defer 求值、内存对齐字节数、接收者差异）
go run .

# 2. 运行静态代码检查
go vet ./...

# 3. 运行全量自动化单元测试（附带竞态检测）
go test -v -race ./...
```

## 实验覆盖清单

| 测试组 | 对应文档 | 验证的核心知识点与踩坑 |
| :--- | :--- | :--- |
| `TestSyntaxBasics` | `00a` | `iota` 权限位掩码（`\|`/`&`/`&^`）、无类型常量、`strconv.Itoa` vs `string(rune)`、`for range` 值拷贝与 Go 1.22 循环变量隔离、带标签 `break` |
| `TestFunctionsClosuresDefer` | `00b` | 多返回值、可变参数切片展开、闭包独立状态捕获、`defer` 参数立即求值 vs 闭包延迟求值、`defer` 修改命名返回值 |
| `TestArraysAndStructs` | `00b` | 定长数组值拷贝、结构体可比较性 `==`、Struct Tag（`omitempty` 与 `json:"-"` 隐藏敏感字段） |
| `TestMemoryPointersAndReceivers` | `01` | 值传参 vs 指针传参、重新赋值指针形参不改变调用方指针、Struct 内存对齐 `24B → 16B`、值接收者失效 vs 指针接收者生效 |
