package auth

import (
	"fmt"

	"golang.org/x/crypto/bcrypt"

	"example.com/flashflow-v1/internal/domain"
)

const (
	minPasswordBytes = 8
	// bcrypt 算法底层只会处理前 72 字节；超过 72 字节若不显式拦截会被静默截断，造成安全隐患。
	maxPasswordBytes = 72
)

// HashPassword 使用 bcrypt（自动随机盐 + 自适应慢哈希）对明文密码加密。
func HashPassword(plain string) (string, error) {
	if len(plain) < minPasswordBytes || len(plain) > maxPasswordBytes {
		return "", fmt.Errorf("%w: password length must be between %d and %d bytes", domain.ErrInvalidInput, minPasswordBytes, maxPasswordBytes)
	}
	hashed, err := bcrypt.GenerateFromPassword([]byte(plain), bcrypt.DefaultCost)
	if err != nil {
		return "", fmt.Errorf("bcrypt generate: %w", err)
	}
	return string(hashed), nil
}

// VerifyPassword 使用 bcrypt 内置常量时间比对校验密码，防止时序侧信道攻击。
func VerifyPassword(hashed, plain string) bool {
	if len(plain) == 0 || len(plain) > maxPasswordBytes {
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(hashed), []byte(plain)) == nil
}
