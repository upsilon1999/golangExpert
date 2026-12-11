package case07security

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

var (
	ErrForbiddenSortColumn = errors.New("forbidden sort column")
	ErrUnauthorized        = errors.New("unauthorized token")
	ErrInvoiceNotFound     = errors.New("invoice not found")
)

// BuggyUserResponse 还原 AI 常见泄露：忘了在密码哈希字段加 json:"-"！
type BuggyUserResponse struct {
	ID           int64  `json:"id"`
	Email        string `json:"email"`
	PasswordHash string `json:"password_hash"` // ❌ 坑 1：接口 JSON 直接把密码哈希吐给前端！
}

// FixedUserResponse 生产级修复：密码哈希标记 json:"-" 彻底禁止序列化。
type FixedUserResponse struct {
	ID           int64  `json:"id"`
	Email        string `json:"email"`
	PasswordHash string `json:"-"` // ✅ 修复 1：永远不参与 JSON 输出
}

// BuggyBuildOrderBySQL 还原 AI 拼 ORDER BY 字符串引发的 SQL 注入漏洞。
func BuggyBuildOrderBySQL(sortBy string) string {
	// ❌ 坑 2：参数化占位符 $1 不能用于列名，AI 图省事直接 fmt.Sprintf 拼接用户输入！
	return fmt.Sprintf("SELECT id, amount FROM invoices ORDER BY %s LIMIT 20", sortBy)
}

// FixedBuildOrderBySQL 生产级修复：动态排序字段必须走严格的静态 switch 白名单。
func FixedBuildOrderBySQL(sortBy string) (string, error) {
	switch sortBy {
	case "created_at_desc", "":
		return "SELECT id, amount FROM invoices WHERE user_id = $1 ORDER BY created_at DESC LIMIT 20", nil
	case "amount_desc":
		return "SELECT id, amount FROM invoices WHERE user_id = $1 ORDER BY amount DESC LIMIT 20", nil
	default:
		return "", ErrForbiddenSortColumn
	}
}

type Invoice struct {
	ID      int64
	OwnerID int64
	Amount  int64
}

type InvoiceStore struct {
	rows map[int64]Invoice
}

func NewInvoiceStore() *InvoiceStore {
	return &InvoiceStore{
		rows: map[int64]Invoice{
			101: {ID: 101, OwnerID: 1, Amount: 88000}, // 用户 1 的机密账单
			102: {ID: 102, OwnerID: 2, Amount: 1200},  // 用户 2 的普通账单
		},
	}
}

// BuggyGetInvoiceByID 还原经典 IDOR（越权遍历）漏洞：只按 URL 里的 invoiceID 查库，不绑定已验签 userID！
func (s *InvoiceStore) BuggyGetInvoiceByID(invoiceID int64) (Invoice, error) {
	inv, ok := s.rows[invoiceID]
	if !ok {
		return Invoice{}, ErrInvoiceNotFound
	}
	return inv, nil
}

// FixedGetInvoiceByID 生产级修复：SQL 查询层强制绑定已验签的 callerUserID（WHERE id = $1 AND user_id = $2）。
func (s *InvoiceStore) FixedGetInvoiceByID(callerUserID, invoiceID int64) (Invoice, error) {
	inv, ok := s.rows[invoiceID]
	if !ok || inv.OwnerID != callerUserID {
		// 返回统一 NotFound 避免暴露他人订单是否存在
		return Invoice{}, ErrInvoiceNotFound
	}
	return inv, nil
}

type jwtHeader struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
}

type jwtClaims struct {
	Sub string `json:"sub"`
	JTI string `json:"jti"`
	Typ string `json:"typ"`
}

// BuggyVerifyJWT 还原 AI 写的弱 JWT 验签：
// 未锁死 alg 白名单（接受 alg="none" 跳过签名校验），且未检查注销黑名单！
func BuggyVerifyJWT(token string, secret []byte) (jwtClaims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return jwtClaims{}, ErrUnauthorized
	}
	hb, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return jwtClaims{}, ErrUnauthorized
	}
	var hdr jwtHeader
	if err := json.Unmarshal(hb, &hdr); err != nil {
		return jwtClaims{}, ErrUnauthorized
	}
	// ❌ 坑 4：听信 Token 头部声明的 alg="none"，攻击者无需密钥直接伪造管理员 Token！
	if hdr.Alg != "none" {
		mac := hmac.New(sha256.New, secret)
		mac.Write([]byte(parts[0] + "." + parts[1]))
		expected := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
		if parts[2] != expected {
			return jwtClaims{}, ErrUnauthorized
		}
	}
	pb, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return jwtClaims{}, ErrUnauthorized
	}
	var claims jwtClaims
	if err := json.Unmarshal(pb, &claims); err != nil {
		return jwtClaims{}, ErrUnauthorized
	}
	return claims, nil
}

// FixedVerifyJWT 生产级修复：
// 1. 强锁算法白名单只允许 HS256；
// 2. 使用 hmac.Equal 常量时间比对防计时侧信道攻击；
// 3. 校验 token typ == "access" 并查注销黑名单。
func FixedVerifyJWT(token string, secret []byte, revokedJTI map[string]bool) (jwtClaims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return jwtClaims{}, ErrUnauthorized
	}
	hb, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return jwtClaims{}, ErrUnauthorized
	}
	var hdr jwtHeader
	if err := json.Unmarshal(hb, &hdr); err != nil || hdr.Alg != "HS256" {
		return jwtClaims{}, ErrUnauthorized
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return jwtClaims{}, ErrUnauthorized
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(parts[0] + "." + parts[1]))
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return jwtClaims{}, ErrUnauthorized
	}
	pb, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return jwtClaims{}, ErrUnauthorized
	}
	var claims jwtClaims
	if err := json.Unmarshal(pb, &claims); err != nil {
		return jwtClaims{}, ErrUnauthorized
	}
	if claims.Typ != "access" || revokedJTI[claims.JTI] {
		return jwtClaims{}, ErrUnauthorized
	}
	return claims, nil
}

func ForgeAlgNoneAdminToken() string {
	h := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	p := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"admin","jti":"forged-1","typ":"access"}`))
	return h + "." + p + "."
}

type Summary struct {
	BuggyJSONLeaksPasswordHash bool
	FixedJSONLeaksPasswordHash bool
	BuggySQLiPayloadInjected   bool
	FixedSQLiRejected          bool
	BuggyIDORLeakedOtherUser   bool
	FixedIDORBlocked           bool
	BuggyAlgNoneAccepted       bool
	FixedAlgNoneRejected       bool
}

func RunDemo() Summary {
	b1, _ := json.Marshal(BuggyUserResponse{ID: 1, Email: "a@b.com", PasswordHash: "$2a$10$secret"})
	b2, _ := json.Marshal(FixedUserResponse{ID: 1, Email: "a@b.com", PasswordHash: "$2a$10$secret"})

	maliciousSort := "id; DROP TABLE invoices; --"
	buggySQL := BuggyBuildOrderBySQL(maliciousSort)
	_, fixedSQLErr := FixedBuildOrderBySQL(maliciousSort)

	store := NewInvoiceStore()
	// 用户 2 尝试偷看用户 1 的 101 号账单
	invBuggy, errBuggy := store.BuggyGetInvoiceByID(101)
	_, errFixed := store.FixedGetInvoiceByID(2, 101)

	secret := []byte("super-secret-key-at-least-32-bytes-long!")
	forged := ForgeAlgNoneAdminToken()
	_, jwtBuggyErr := BuggyVerifyJWT(forged, secret)
	_, jwtFixedErr := FixedVerifyJWT(forged, secret, nil)

	return Summary{
		BuggyJSONLeaksPasswordHash: strings.Contains(string(b1), "$2a$10$secret"),
		FixedJSONLeaksPasswordHash: strings.Contains(string(b2), "$2a$10$secret"),
		BuggySQLiPayloadInjected:   strings.Contains(buggySQL, "DROP TABLE"),
		FixedSQLiRejected:          errors.Is(fixedSQLErr, ErrForbiddenSortColumn),
		BuggyIDORLeakedOtherUser:   errBuggy == nil && invBuggy.OwnerID == 1,
		FixedIDORBlocked:           errors.Is(errFixed, ErrInvoiceNotFound),
		BuggyAlgNoneAccepted:       jwtBuggyErr == nil,
		FixedAlgNoneRejected:       errors.Is(jwtFixedErr, ErrUnauthorized),
	}
}
