package domain

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"
)

// Tenant 是纯领域租户实体（零 GORM Tag 污染）。
type Tenant struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	RPMLimit  int       `json:"rpm_limit"`
	TPMLimit  int       `json:"tpm_limit"`
	IsActive  bool      `json:"is_active"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// APIKey 是纯领域 API Key 实体。
// 安全红线：数据库和领域模型永不保存明文 Secret，只保存 SHA-256 哈希与脱敏前缀。
type APIKey struct {
	ID         int64      `json:"id"`
	TenantID   string     `json:"tenant_id"`
	Name       string     `json:"name"`
	KeyPrefix  string     `json:"key_prefix"`
	KeyHash    string     `json:"-"` // 严禁序列化输出到 JSON 响应
	IsActive   bool       `json:"is_active"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
}

// AuthIdentity 是鉴权通过后注入请求上下文的租户与密钥身份快照。
type AuthIdentity struct {
	Tenant Tenant
	APIKey APIKey
}

// TenantQuotaPatch 用于显式部分更新租户配额或启停状态。
// 使用指针字段（*int / *bool）彻底区分“未传该字段（nil）”与“显式设置为零值（0 / false）”，
// 根治 Go 结构体传给 ORM 时的零值更新丢失大坑！
type TenantQuotaPatch struct {
	RPMLimit *int  `json:"rpm_limit,omitempty"`
	TPMLimit *int  `json:"tpm_limit,omitempty"`
	IsActive *bool `json:"is_active,omitempty"`
}

// HashAPIKey 计算明文 API Key 的 SHA-256 十六进制摘要（64 字符）。
func HashAPIKey(rawKey string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(rawKey)))
	return hex.EncodeToString(sum[:])
}

// KeyDisplayPrefix 生成用于管理界面识别的脱敏前缀（例如 "ag-demo-key..."）。
func KeyDisplayPrefix(rawKey string) string {
	k := strings.TrimSpace(rawKey)
	if len(k) <= 12 {
		return k
	}
	return k[:12] + "..."
}

// GenerateAPIKey 使用密码学安全随机数（crypto/rand）生成新 API Key（前缀 "ag-"）。
// 返回值：明文 Key（仅在创建瞬间向调用方展示一次）、脱敏前缀、SHA-256 哈希。
func GenerateAPIKey() (rawKey, prefix, hash string, err error) {
	buf := make([]byte, 24)
	if _, err = rand.Read(buf); err != nil {
		return "", "", "", err
	}
	rawKey = "ag-" + hex.EncodeToString(buf)
	return rawKey, KeyDisplayPrefix(rawKey), HashAPIKey(rawKey), nil
}
