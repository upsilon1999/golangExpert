package config

import (
	"testing"
	"time"
)

func TestConfigValidateFailFast(t *testing.T) {
	validBase := func() Config {
		return Config{
			AppEnv:        "development",
			HTTPAddr:      ":8081",
			DatabaseURL:   "postgres://postgres:postgres@localhost:5432/flashflow?sslmode=disable",
			JWTSecret:     "flashflow-v1-local-dev-secret-change-me-32bytes!",
			AccessTTL:     15 * time.Minute,
			RefreshTTL:    24 * time.Hour,
			DBMaxConns:    15,
			DBMinConns:    2,
			AllowLabModes: true,
		}
	}

	if err := validBase().Validate(); err != nil {
		t.Fatalf("expected valid dev config, got %v", err)
	}

	// 1. 密钥过短（< 32 字节）必须 Fail-Fast 报错
	shortSecret := validBase()
	shortSecret.JWTSecret = "too-short"
	if err := shortSecret.Validate(); err == nil {
		t.Fatalf("expected error for short JWT_SECRET")
	}

	// 2. 生产环境禁止使用默认开发密钥
	prodDefaultSecret := validBase()
	prodDefaultSecret.AppEnv = "production"
	prodDefaultSecret.AllowLabModes = false
	if err := prodDefaultSecret.Validate(); err == nil {
		t.Fatalf("expected error when production uses default dev secret")
	}

	// 3. 生产环境禁止开启 ALLOW_LAB_MODES=true（防止线上被人切到 unsafe 超卖模式！）
	prodLabEnabled := validBase()
	prodLabEnabled.AppEnv = "production"
	prodLabEnabled.JWTSecret = "prod-super-strong-random-secret-key-at-least-32-bytes!"
	prodLabEnabled.AllowLabModes = true
	if err := prodLabEnabled.Validate(); err == nil {
		t.Fatalf("expected error when production enables ALLOW_LAB_MODES")
	}

	// 4. 合法生产配置校验通过
	prodValid := prodLabEnabled
	prodValid.AllowLabModes = false
	if err := prodValid.Validate(); err != nil {
		t.Fatalf("expected valid production config, got %v", err)
	}
}
