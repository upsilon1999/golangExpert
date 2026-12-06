package domain

import "time"

// Product 是纯领域实体（Pure Domain Entity）：
// 严禁在这里贴 Gin 的 binding Tag 或 GORM 的 gorm Tag！
// 领域模型只受业务规则驱动，绝不被外部 Web 框架或数据库 ORM 绑架。
type Product struct {
	ID        string
	SKU       string
	Name      string
	PriceCent int64
	Stock     int32
	CreatedAt time.Time
}
