# Mini-Lab 1：Slice 共享污染、并发 Map、UTF-8、nil 接口陷阱、泛型与错误链实验

本实验配套 Stage 1A（下）五篇核心文档：
- [02a — Slice 底层三元组、扩容机制与共享内存陷阱](../../02a-slice-internals.md)
- [02b — Map 哈希机制、String 不可变底层与 UTF-8 编码深度剖析](../../02b-map-string-utf8-internals.md)
- [03a — 结构体组合、隐式 Interface 与著名的 nil 接口陷阱](../../03a-composition-and-interfaces.md)
- [03b — Go 泛型机制与工程克制使用准则](../../03b-generics-and-practical-patterns.md)
- [04 — 错误处理哲学：`error` 链、`Is`/`As` 与 `panic`/`recover` 红线](../../04-error-handling-philosophy.md)

## 运行方式（Windows PowerShell）

```powershell
Set-Location E:\workspace\golangExpert\docs\01-go-internals\labs\lab01-slice-map-interface

# 1. 运行交互式控制台演示（直观看到共享切片污染、nil 接口陷阱、分层错误链等现象）
go run .

# 2. 静态检查
go vet ./...

# 3. 全量自动化单元测试（含并发安全竞态检测 -race）
go test -v -race ./...
```

## 可选体验：亲眼见证并发写裸 Map 引发的 Fatal Crash

> 注意：裸 Map 并发写会直接触发运行时不可恢复的 `fatal error: concurrent map writes`（`recover()` 也拦不住），仅作为单次观察实验，切勿在测试中启用。

```powershell
$env:DEMO_UNSAFE_MAP="1"; go run .
# 观察完崩溃日志后清理当前终端临时环境变量：
Remove-Item Env:DEMO_UNSAFE_MAP
```
