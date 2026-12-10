package main

import (
	"fmt"

	"github.com/golangExpert/lab03-agent-state-machine-and-capacity/internal/audit"
	"github.com/golangExpert/lab03-agent-state-machine-and-capacity/internal/capacity"
)

func main() {
	fmt.Println("===================================================================")
	fmt.Println(" Mini-Lab 3B — 架构师容量估算验算器 + Go AST AI 代码红线静态扫描器")
	fmt.Println("===================================================================")

	runCapacityWalkthrough()
	runASTGuardrailDemo()
}

func runCapacityWalkthrough() {
	fmt.Println("\n[模块 1] Back-of-the-Envelope 容量估算与 10 倍增长瓶颈预警（AetherGate 平台）")

	scales := []struct {
		name         string
		dau          int64
		chunks       int64
		pgRAMBudget  float64
	}{
		{name: "阶段 A：初期 1 万 DAU / 50 万 RAG 切片 (32GB PG)", dau: 10_000, chunks: 500_000, pgRAMBudget: 32},
		{name: "阶段 B：成长期 10 万 DAU / 500 万 RAG 切片 (32GB PG)", dau: 100_000, chunks: 5_000_000, pgRAMBudget: 32},
		{name: "阶段 C：规模化 100 万 DAU / 2000 万 RAG 切片 (64GB PG)", dau: 1_000_000, chunks: 20_000_000, pgRAMBudget: 64},
	}

	for _, sc := range scales {
		traffic := capacity.EstimateTraffic(capacity.TrafficInput{
			DAU:                   sc.dau,
			RequestsPerUserPerDay: 20,
			PeakFactor:            4,
			AvgResponseKB:         16,
		})
		rag := capacity.EstimateRAGStorage(capacity.RAGStorageInput{
			ChunkCount:         sc.chunks,
			VectorDim:          1536,
			AvgChunkTextBytes:  1500,
			HNSWOverheadFactor: 1.8,
			FTSAndBTreeBytes:   800,
		})
		llm := capacity.EstimateLLMCost(capacity.LLMCostInput{
			DailyAIRequests:     traffic.DailyRequests,
			AvgInputTokens:      2500,
			AvgOutputTokens:     500,
			InputPricePer1MUSD:  0.50,
			OutputPricePer1MUSD: 1.50,
			AvgStreamSeconds:    12,
			PeakFactor:          4,
		})

		fmt.Printf("\n  >>> %s\n", sc.name)
		fmt.Printf("      流量: 日请求=%.0f | AvgQPS=%.1f | PeakQPS=%.1f | 峰值出向带宽=%.1f Mbps\n",
			traffic.DailyRequests, traffic.AvgQPS, traffic.PeakQPS, traffic.PeakBandwidthMbps)
		fmt.Printf("      RAG : 原始向量=%.2f GiB | HNSW 常驻内存≈%.2f GiB | 总落盘≈%.2f GiB | 建议 PG 主机内存>=%.0f GB\n",
			rag.RawVectorGB, rag.HNSWIndexRAMGB, rag.TotalDBDiskGB, rag.RecommendedPGHostMemoryGB)
		fmt.Printf("      AI  : 月度 Token 账单≈$%.0f | 峰值 SSE 长连接(Little's Law)=%.0f 条 (Go 侧仅占 ~%.1f MB)\n",
			llm.MonthlyBillUSD, llm.PeakConcurrentSSEConns, llm.EstimatedGoSSEMemoryMB)

		for _, w := range capacity.EvaluateBottlenecks(traffic, rag, llm, sc.pgRAMBudget) {
			fmt.Printf("      %s\n", w)
		}
	}
}

func runASTGuardrailDemo() {
	fmt.Println("\n[模块 2] 把人工 Code Review 升级为 CI 自动化护栏：Go AST 扫描 AI 生成的典型“带病代码”")

	aiBadSnippet := `package ai_generated

import (
	"context"
	"net/http"
	"time"
)

type AgentWorker struct {
	ctx context.Context // 坑 1：把 Context 塞进结构体
}

func (w *AgentWorker) FanOut(urls []string, notify <-chan struct{}) {
	for _, u := range urls {
		go func(url string) { // 坑 2：无背压循环起无限 Goroutine
			_, _ = http.Get(url) // 坑 3：使用无超时的 http.DefaultClient
		}(u)
	}
	for {
		select {
		case <-notify:
		case <-time.After(5 * time.Second): // 坑 4：循环内 time.After 泄漏 Timer
			return
		}
	}
}

func Serve() {
	_ = http.ListenAndServe(":8083", nil) // 坑 5：无超时无优雅停机裸启服务
}
`
	findings, err := audit.ScanSource("ai_generated.go", aiBadSnippet)
	if err != nil {
		fmt.Printf("  AST 解析失败: %v\n", err)
		return
	}
	fmt.Printf("  共拦截到 %d 条 AI 高危架构违规项：\n", len(findings))
	for i, f := range findings {
		fmt.Printf("  %d. %s\n", i+1, f.String())
	}
}
