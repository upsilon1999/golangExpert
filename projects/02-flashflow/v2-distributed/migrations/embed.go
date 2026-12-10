package migrations

import "embed"

// FS 嵌入 V2 SQL 迁移脚本，供四个服务启动时幂等初始化数据库表结构。
//
//go:embed *.sql
var FS embed.FS
