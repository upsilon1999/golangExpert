package config

import (
	"testing"
)

func TestLoadServerConfigDefaultAndRealProviderSwitch(t *testing.T) {
	// 1. 默认配置：监听 :8083，挂载 mock-primary (Priority 1) + mock-backup (Priority 2)
	cfg, err := LoadServerConfig()
	if err != nil {
		t.Fatalf("default LoadServerConfig failed: %v", err)
	}
	if cfg.ListenAddr != ":8083" {
		t.Fatalf("expected default addr :8083, got %s", cfg.ListenAddr)
	}
	if len(cfg.Providers) != 2 || cfg.Providers[0].Name != "mock-primary" || cfg.Providers[1].Name != "mock-backup" {
		t.Fatalf("unexpected default providers: %+v", cfg.Providers)
	}

	// 2. 通过环境变量无缝切换真实 OpenAI/DeepSeek + 备用 Ollama
	t.Setenv("AETHERGATE_OPENAI_BASE_URL", "https://api.deepseek.com")
	t.Setenv("AETHERGATE_OPENAI_API_KEY", "sk-test-123")
	t.Setenv("AETHERGATE_OPENAI_MODEL", "deepseek-chat")
	t.Setenv("AETHERGATE_BACKUP_BASE_URL", "http://127.0.0.1:11434")
	t.Setenv("AETHERGATE_BACKUP_MODEL", "qwen2.5:7b")

	realCfg, err := LoadServerConfig()
	if err != nil {
		t.Fatalf("real provider LoadServerConfig failed: %v", err)
	}
	if len(realCfg.Providers) != 2 || realCfg.Providers[0].BaseURL != "https://api.deepseek.com" || realCfg.Providers[1].ModelOverride != "qwen2.5:7b" {
		t.Fatalf("unexpected real providers: %+v", realCfg.Providers)
	}

	// 3. 通过 JSON 路由表自定义多上游权重配置
	t.Setenv("AETHERGATE_PROVIDERS_JSON", `[{"name":"custom-a","base_url":"http://127.0.0.1:9001","priority":1,"weight":70},{"name":"custom-b","base_url":"http://127.0.0.1:9002","priority":1,"weight":30}]`)
	jsonCfg, err := LoadServerConfig()
	if err != nil {
		t.Fatalf("json providers LoadServerConfig failed: %v", err)
	}
	if len(jsonCfg.Providers) != 2 || jsonCfg.Providers[0].Weight != 70 || jsonCfg.Providers[1].Weight != 30 {
		t.Fatalf("unexpected json providers: %+v", jsonCfg.Providers)
	}
}
