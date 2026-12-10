package migrations

import "embed"

// FS 内嵌所有版本化 SQL 迁移文件，避免二进制部署时因工作目录不同找不到 SQL 文件。
//
//go:embed *.sql
var FS embed.FS
