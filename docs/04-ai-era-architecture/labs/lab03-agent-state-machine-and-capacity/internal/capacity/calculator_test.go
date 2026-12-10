package capacity

import (
	"math"
	"strings"
	"testing"
)

func almostEqual(a, b, tol float64) bool {
	return math.Abs(a-b) <= tol
}

func TestUnit_AetherGate100kDAUEstimation(t *testing.T) {
	// 与 05-architect-mindset-and-ai-code-governance.md 中“10 万 DAU AI 知识库平台”手算案例 100% 对齐
	traffic := EstimateTraffic(TrafficInput{
		DAU:                   100_000,
		RequestsPerUserPerDay: 20,
		PeakFactor:            4,
		AvgResponseKB:         16,
	})
	// 每日 2,000,000 请求，AvgQPS ≈ 23.15，PeakQPS ≈ 92.59
	if !almostEqual(traffic.DailyRequests, 2_000_000, 1) {
		t.Fatalf("unexpected daily requests: %.1f", traffic.DailyRequests)
	}
	if !almostEqual(traffic.AvgQPS, 23.15, 0.1) {
		t.Fatalf("unexpected avg QPS: %.2f", traffic.AvgQPS)
	}
	if !almostEqual(traffic.PeakQPS, 92.59, 0.2) {
		t.Fatalf("unexpected peak QPS: %.2f", traffic.PeakQPS)
	}

	rag := EstimateRAGStorage(RAGStorageInput{
		ChunkCount:         5_000_000,
		VectorDim:          1536,
		AvgChunkTextBytes:  1500,
		HNSWOverheadFactor: 1.8,
		FTSAndBTreeBytes:   800,
	})
	// 5M * 1536 * 4B = 30.72e9 bytes ≈ 28.61 GiB；HNSW 1.8x ≈ 51.50 GiB
	if !almostEqual(rag.RawVectorGB, 28.61, 0.2) {
		t.Fatalf("unexpected raw vector GB: %.2f", rag.RawVectorGB)
	}
	if !almostEqual(rag.HNSWIndexRAMGB, 51.50, 0.3) {
		t.Fatalf("unexpected HNSW RAM GB: %.2f", rag.HNSWIndexRAMGB)
	}

	llm := EstimateLLMCost(LLMCostInput{
		DailyAIRequests:     2_000_000,
		AvgInputTokens:      2500,
		AvgOutputTokens:     500,
		InputPricePer1MUSD:  0.50,
		OutputPricePer1MUSD: 1.50,
		AvgStreamSeconds:    12,
		PeakFactor:          4,
	})
	// 月请求 60M -> 月输入 150B tokens ($75,000) + 月输出 30B tokens ($45,000) = $120,000/月
	if !almostEqual(llm.MonthlyBillUSD, 120_000, 10) {
		t.Fatalf("unexpected monthly bill USD: %.2f", llm.MonthlyBillUSD)
	}
	// Little's Law: PeakQPS 92.59 * 12s ≈ 1111 并发 SSE 长连接 -> 仅 ~35 MB Go 内存！
	if !almostEqual(llm.PeakConcurrentSSEConns, 1111.1, 5) {
		t.Fatalf("unexpected peak concurrent SSE conns: %.1f", llm.PeakConcurrentSSEConns)
	}

	// 若单机 PG 只有 32GB 内存，EvaluateBottlenecks 必须立即拉响“内存红灯”与“成本红灯”！
	warnings := EvaluateBottlenecks(traffic, rag, llm, 32)
	joined := strings.Join(warnings, "\n")
	if !strings.Contains(joined, "[内存红灯]") {
		t.Fatalf("expected memory bottleneck warning, got: %s", joined)
	}
	if !strings.Contains(joined, "[成本红灯]") {
		t.Fatalf("expected cost bottleneck warning, got: %s", joined)
	}
}
