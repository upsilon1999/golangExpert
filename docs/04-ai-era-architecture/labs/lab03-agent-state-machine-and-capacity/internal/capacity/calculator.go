package capacity

import (
	"fmt"
	"math"
)

const (
	SecondsPerDay  = 86_400.0
	DaysPerMonth   = 30.0
	BytesPerGB     = 1024.0 * 1024.0 * 1024.0
	BytesPerMB     = 1024.0 * 1024.0
	Float32Bytes   = 4.0
	GoConnMemBytes = 32.0 * 1024.0 // 每条 SSE 活跃连接约 32KB（Goroutine 栈 + HTTP/TCP 读写缓冲 + 业务状态）
)

// TrafficInput 描述常规 Web/API 服务的流量估算输入参数。
type TrafficInput struct {
	DAU                   int64   // 日活用户数
	RequestsPerUserPerDay float64 // 人均每日请求数
	PeakFactor            float64 // 峰谷倍数（常规 2B/2C 业务取 3~5，秒杀大促取 10~20）
	AvgResponseKB         float64 // 单次响应平均大小（KB）
}

// TrafficEstimate 是推算出的 QPS 与网络出向带宽指标。
type TrafficEstimate struct {
	DailyRequests     float64
	AvgQPS            float64
	PeakQPS           float64
	PeakBandwidthMbps float64
}

func EstimateTraffic(in TrafficInput) TrafficEstimate {
	daily := float64(in.DAU) * in.RequestsPerUserPerDay
	avgQPS := daily / SecondsPerDay
	peakQPS := avgQPS * in.PeakFactor
	// 带宽单位换算：KB/s * 8 bits/byte / 1000 ≈ Mbps
	peakMbps := (peakQPS * in.AvgResponseKB * 8.0) / 1000.0
	return TrafficEstimate{
		DailyRequests:     daily,
		AvgQPS:            avgQPS,
		PeakQPS:           peakQPS,
		PeakBandwidthMbps: peakMbps,
	}
}

// RAGStorageInput 描述 PostgreSQL + pgvector 知识库容量估算参数。
type RAGStorageInput struct {
	ChunkCount         int64   // 知识库总切片数（如 5,000,000）
	VectorDim          int     // 向量维度（如 1536）
	AvgChunkTextBytes  int     // 单条切片正文 + 元数据平均字节数（如 1500）
	HNSWOverheadFactor float64 // HNSW 图索引相比原始向量的膨胀系数（生产经验值 1.6 ~ 2.0）
	FTSAndBTreeBytes   int     // 单条切片 GIN tsvector + B-Tree 索引额外空间（如 800）
}

// RAGStorageEstimate 是推算出的磁盘与内存预算。
type RAGStorageEstimate struct {
	RawVectorGB               float64
	HNSWIndexRAMGB            float64 // 为保证 HNSW 毫秒级查询，索引最好能常驻 OS Page Cache / shared_buffers
	TotalDBDiskGB             float64
	RecommendedPGHostMemoryGB float64 // 留 1.5x 安全余量，防止 HNSW 颠簸读盘
}

func EstimateRAGStorage(in RAGStorageInput) RAGStorageEstimate {
	if in.HNSWOverheadFactor <= 0 {
		in.HNSWOverheadFactor = 1.8
	}
	rawVecBytes := float64(in.ChunkCount) * float64(in.VectorDim) * Float32Bytes
	hnswBytes := rawVecBytes * in.HNSWOverheadFactor
	textAndIdxBytes := float64(in.ChunkCount) * float64(in.AvgChunkTextBytes+in.FTSAndBTreeBytes)
	totalDiskBytes := rawVecBytes + hnswBytes + textAndIdxBytes

	rawGB := rawVecBytes / BytesPerGB
	hnswGB := hnswBytes / BytesPerGB
	diskGB := totalDiskBytes / BytesPerGB
	recMemGB := math.Ceil(hnswGB*1.5 + 4.0) // HNSW 常驻 + 4GB OS/PG 基础开销

	return RAGStorageEstimate{
		RawVectorGB:               rawGB,
		HNSWIndexRAMGB:            hnswGB,
		TotalDBDiskGB:             diskGB,
		RecommendedPGHostMemoryGB: recMemGB,
	}
}

// LLMCostInput 描述 AI 网关月度 Token 账单与并发长连接内存估算参数。
type LLMCostInput struct {
	DailyAIRequests     float64 // 每日 AI 对话/Agent 步骤总调用次数
	AvgInputTokens      float64 // 单次调用平均输入 Token（含 System Prompt + RAG 上下文 + 历史）
	AvgOutputTokens     float64 // 单次调用平均输出 Token
	InputPricePer1MUSD  float64 // 输入单价（美元 / 100 万 Token）
	OutputPricePer1MUSD float64 // 输出单价（美元 / 100 万 Token）
	AvgStreamSeconds    float64 // 单次 SSE 流式连接平均保持时长（秒）
	PeakFactor          float64 // 峰谷倍数
}

// LLMCostEstimate 是 AI 后端最容易被传统工程师忽略的“账单 + 长连接并发”容量指标。
type LLMCostEstimate struct {
	MonthlyInputTokens      float64
	MonthlyOutputTokens     float64
	MonthlyBillUSD          float64
	PeakAIQPS               float64
	PeakConcurrentSSEConns  float64 // 利特尔法则（Little's Law）：L = λ * W
	EstimatedGoSSEMemoryMB  float64
}

func EstimateLLMCost(in LLMCostInput) LLMCostEstimate {
	monthlyReqs := in.DailyAIRequests * DaysPerMonth
	monthlyIn := monthlyReqs * in.AvgInputTokens
	monthlyOut := monthlyReqs * in.AvgOutputTokens
	bill := (monthlyIn/1_000_000.0)*in.InputPricePer1MUSD +
		(monthlyOut/1_000_000.0)*in.OutputPricePer1MUSD

	avgQPS := in.DailyAIRequests / SecondsPerDay
	peakQPS := avgQPS * in.PeakFactor
	// 利特尔法则（Little's Law）：峰值同时在线长连接数 = 峰值到达速率(PeakQPS) * 平均连接驻留时间(秒)
	peakConns := peakQPS * in.AvgStreamSeconds
	sseMemMB := (peakConns * GoConnMemBytes) / BytesPerMB

	return LLMCostEstimate{
		MonthlyInputTokens:     monthlyIn,
		MonthlyOutputTokens:    monthlyOut,
		MonthlyBillUSD:         bill,
		PeakAIQPS:              peakQPS,
		PeakConcurrentSSEConns: peakConns,
		EstimatedGoSSEMemoryMB: sseMemMB,
	}
}

// EvaluateBottlenecks 站在架构师视角，自动判断当前规模下“哪个瓶颈会最先引爆”。
func EvaluateBottlenecks(traffic TrafficEstimate, rag RAGStorageEstimate, llm LLMCostEstimate, pgRAMBudgetGB float64) []string {
	warnings := make([]string, 0)
	if rag.HNSWIndexRAMGB > pgRAMBudgetGB*0.75 {
		warnings = append(warnings, fmt.Sprintf(
			"[内存红灯] pgvector HNSW 索引需 %.1f GB 内存，超出单机 PG %.1f GB 预算的 75%%：查询将退化为随机读盘！建议：开启 halfvec(float16) 减半内存、按 tenant 分区，或评估拆分独立向量库。",
			rag.HNSWIndexRAMGB, pgRAMBudgetGB,
		))
	}
	if llm.PeakConcurrentSSEConns > 10_000 {
		warnings = append(warnings, fmt.Sprintf(
			"[连接红灯] 峰值并发 SSE 长连接达 %.0f 条（Little's Law）：单机需调高 Linux ulimit/ephemeral ports 并做网关多副本水平扩容。",
			llm.PeakConcurrentSSEConns,
		))
	}
	if llm.MonthlyBillUSD > 50_000 {
		warnings = append(warnings, fmt.Sprintf(
			"[成本红灯] 月度 LLM Token 账单高达 $%.0f：必须落地“语义缓存 + 大小模型分级路由 + Prompt 压缩 + 租户 TPM 硬限流”，否则毛利将被击穿！",
			llm.MonthlyBillUSD,
		))
	}
	if traffic.PeakQPS > 3_000 {
		warnings = append(warnings, fmt.Sprintf(
			"[数据库写红灯] 峰值 QPS 达 %.0f：严禁同步直写 PostgreSQL 计费/审计日志，必须走内存异步批写或 Redis/Redpanda 异步削峰。",
			traffic.PeakQPS,
		))
	}
	if len(warnings) == 0 {
		warnings = append(warnings, "[健康绿灯] 当前容量在单机 PostgreSQL + 2 副本 Go 网关舒适区内，禁止过早微服务化！")
	}
	return warnings
}
