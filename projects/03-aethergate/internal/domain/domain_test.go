package domain

import "testing"

func TestCalculateAndFormatMicroUSD(t *testing.T) {
	// 1,000 prompt tokens @ $0.15/1M (150,000 MicroUSD/1M) = 150 MicroUSD
	// 2,000 completion tokens @ $0.60/1M (600,000 MicroUSD/1M) = 1,200 MicroUSD
	cost := CalculateCostMicroUSD(1000, 2000, 150_000, 600_000)
	if cost != 1350 {
		t.Fatalf("expected 1350 MicroUSD, got %d", cost)
	}
	if formatted := FormatMicroUSD(cost); formatted != "0.001350" {
		t.Fatalf("expected 0.001350, got %s", formatted)
	}

	// 验证微小 Token 向上取整（绝不归零漏计）
	tiny := CalculateCostMicroUSD(1, 0, 150_000, 0)
	if tiny != 1 {
		t.Fatalf("expected ceil to 1 MicroUSD for tiny prompt, got %d", tiny)
	}
	if formatted := FormatMicroUSD(1_250_005); formatted != "1.250005" {
		t.Fatalf("expected 1.250005, got %s", formatted)
	}
}

func TestEstimateTokensAndAPIKeyHashing(t *testing.T) {
	if EstimateTokens("") != 0 {
		t.Fatalf("empty string must estimate 0 tokens")
	}
	cn := EstimateTokens("你好架构师")
	if cn < 5 {
		t.Fatalf("expected conservative CJK token estimate >=5, got %d", cn)
	}
	en := EstimateTokens("hello world from golang gateway")
	if en < 6 {
		t.Fatalf("expected english token estimate >=6, got %d", en)
	}

	raw, prefix, hash, err := GenerateAPIKey()
	if err != nil {
		t.Fatalf("GenerateAPIKey failed: %v", err)
	}
	if len(hash) != 64 || hash != HashAPIKey(raw) || prefix != KeyDisplayPrefix(raw) {
		t.Fatalf("key hash/prefix invariant violated: raw=%s prefix=%s hash=%s", raw, prefix, hash)
	}
}
