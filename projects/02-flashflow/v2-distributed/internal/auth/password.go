package auth

import (
	"fmt"

	"golang.org/x/crypto/bcrypt"

	"example.com/flashflow-v2/internal/domain"
)

const (
	minPasswordBytes = 8
	maxPasswordBytes = 72
)

// HashPassword 使用 bcrypt（随机盐 + 慢哈希）加密明文密码。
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

// VerifyPassword 常量时间校验密码。
func VerifyPassword(hashed, plain string) bool {
	if len(plain) == 0 || len(plain) > maxPasswordBytes {
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(hashed), []byte(plain)) == nil
}
