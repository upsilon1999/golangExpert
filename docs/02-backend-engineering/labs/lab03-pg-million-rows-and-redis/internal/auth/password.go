package auth

import (
	"errors"
	"fmt"

	"golang.org/x/crypto/bcrypt"
)

// HashPassword 使用 bcrypt 慢哈希算法（自带随机 16 字节 Salt）对用户明文密码做不可逆摘要。
// 为什么严禁使用 SHA-256 / MD5 存密码？
// 因为 SHA-256 为速度而生（单张 GPU 每秒可暴力计算数百亿次），而 bcrypt 故意通过 cost 因子
// 拖慢每次计算（cost=10 约 60~100ms），彻底瓦解离线彩虹表与暴力撞库攻击。
func HashPassword(plain string, cost int) (string, error) {
	if len(plain) < 8 {
		return "", errors.New("password must be at least 8 characters")
	}
	// bcrypt 底层会截断超过 72 字节的输入，提前显式拒绝避免静默截断造成认知偏差。
	if len(plain) > 72 {
		return "", errors.New("password exceeds bcrypt 72-byte limit")
	}
	if cost == 0 {
		cost = bcrypt.DefaultCost
	}
	hashed, err := bcrypt.GenerateFromPassword([]byte(plain), cost)
	if err != nil {
		return "", fmt.Errorf("bcrypt generate hash: %w", err)
	}
	return string(hashed), nil
}

// VerifyPassword 使用常量时间比较校验明文密码与 bcrypt 哈希是否匹配。
func VerifyPassword(hashed, plain string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hashed), []byte(plain)) == nil
}
