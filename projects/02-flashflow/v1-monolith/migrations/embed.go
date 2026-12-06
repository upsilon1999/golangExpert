package migrations

import "embed"

// FS 将 SQL 迁移文件在编译期嵌入二进制中，
// 让学员在本地启动 FlashFlow V1 时无需额外配置外部迁移 CLI 路径即可自动建表。
//
//go:embed *.sql
var FS embed.FS
