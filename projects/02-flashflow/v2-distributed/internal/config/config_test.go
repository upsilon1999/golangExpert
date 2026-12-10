package config

import "testing"

func TestLoadDefaultConfig(t *testing.T) {
	cfg, err := Load("flashflow-order-api")
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if cfg.HTTPAddr != ":8082" {
		t.Errorf("expected HTTPAddr :8082, got %s", cfg.HTTPAddr)
	}
	if cfg.InventoryRPCAddr != "127.0.0.1:9091" {
		t.Errorf("expected InventoryRPCAddr 127.0.0.1:9091, got %s", cfg.InventoryRPCAddr)
	}
	if cfg.OrderCreatedTopic != "flashflow.order.created" {
		t.Errorf("unexpected topic: %s", cfg.OrderCreatedTopic)
	}
}

func TestValidateRejectsWeakJWTSecret(t *testing.T) {
	cfg, err := Load("flashflow-order-api")
	if err != nil {
		t.Fatalf("Load() failed: %v", err)
	}
	cfg.JWTSecret = "short"
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected error for weak jwt secret, got nil")
	}
}
