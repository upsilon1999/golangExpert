package migrations

import "embed"

// FS 嵌入本目录下的所有 SQL 迁移脚本，既可交给 golang-migrate CLI 执行，
// 也可在 Go 测试和实验程序中自动幂等建表，免去 Windows 环境安装阻塞。
//
//go:embed *.sql
var FS embed.FS
