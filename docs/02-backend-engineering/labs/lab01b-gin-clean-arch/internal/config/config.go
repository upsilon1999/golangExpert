package config

import (
	"fmt"
	"os"
	"strings"
	"time"
)

// Config 遵循 12-Factor App 原则：所有环境差异化参数通过环境变量注入，
// 并在程序启动入口完成强类型解析与 Fail-Fast（快速失败）校验，绝不把配置散落在业务代码里。
type Config struct {
	AppEnv          string        // dev / prod
	HTTPAddr        string        // 监听地址，如 :8080
	LogLevel        string        // debug / info / warn / error
	ShutdownTimeout time.Duration // 优雅停机最大等待时间
}

// LoadFromEnv 从环境变量加载配置并立即校验合法性。
func LoadFromEnv() (Config, error) {
	cfg := Config{
		AppEnv:          envOrDefault("APP_ENV", "dev"),
		HTTPAddr:        envOrDefault("HTTP_ADDR", ":8080"),
		LogLevel:        strings.ToLower(envOrDefault("LOG_LEVEL", "info")),
		ShutdownTimeout: 10 * time.Second,
	}

	if rawTimeout := os.Getenv("SHUTDOWN_TIMEOUT"); rawTimeout != "" {
		d, err := time.ParseDuration(rawTimeout)
		if err != nil {
			return Config{}, fmt.Errorf("invalid SHUTDOWN_TIMEOUT %q: %w", rawTimeout, err)
		}
		cfg.ShutdownTimeout = d
	}

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Validate 在进程接收第一个请求之前就暴露错误配置，杜绝服务带病上线。
func (c Config) Validate() error {
	switch c.AppEnv {
	case "dev", "prod":
	default:
		return fmt.Errorf("APP_ENV must be 'dev' or 'prod', got %q", c.AppEnv)
	}
	if strings.TrimSpace(c.HTTPAddr) == "" {
		return fmt.Errorf("HTTP_ADDR must not be empty")
	}
	if c.ShutdownTimeout <= 0 {
		return fmt.Errorf("SHUTDOWN_TIMEOUT must be > 0, got %s", c.ShutdownTimeout)
	}
	return nil
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
