package rag

import (
	"context"
	"fmt"
	"math"
	"strings"
)

// Embedder 定义文本向量化抽象接口。
// 生产中可对接 OpenAI text-embedding-3-small (1536维)、BGE-M3 (1024维) 或本地 Ollama；
// 在本 Mini-Lab 中我们提供零外部依赖的 8 维语义坐标 Embedder，让你一眼看懂向量几何直觉！
type Embedder interface {
	Dim() int
	Embed(ctx context.Context, text string) ([]float32, error)
}

// DemoSemanticEmbedder 是一个可解释的 8 维概念空间向量化器（无需 API Key，100% 确定性输出）。
// 8 个坐标轴分别代表：
//   [0] 并发与取消止损   [1] 流式SSE与代理网关  [2] 数据库与索引调优
//   [3] 向量与RAG检索    [4] 限流与Token计费    [5] 异步队列与可靠性
//   [6] 安全鉴权与多租户 [7] 故障排查与可观测性
// 注意：它刻意不对“随机错误码/型号编号”（如 ERR_PGV_4092）赋予强语义特征——
// 这恰好真实还原了生产 Embedding 模型对生僻型号/错误码召回差的天然盲区！
type DemoSemanticEmbedder struct {
	axes [][]string
}

func NewDemoSemanticEmbedder() *DemoSemanticEmbedder {
	return &DemoSemanticEmbedder{
		axes: [][]string{
			// 轴 0: 并发、断连、取消、止损
			{"context", "cancel", "goroutine", "断连", "断开", "取消", "止损", "停止", "白烧钱", "浪费钱", "并发", "背压", "阻塞"},
			// 轴 1: SSE、流式、网关、代理、降级
			{"sse", "stream", "flusher", "event-stream", "流式", "网关", "gateway", "代理", "路由", "fallback", "降级", "备用", "缓冲", "nginx"},
			// 轴 2: PostgreSQL、索引、锁、事务、连接池
			{"postgres", "postgresql", "sql", "b-tree", "hnsw", "gin", "索引", "事务", "锁", "慢查询", "表", "连接池"},
			// 轴 3: RAG、Embedding、向量、切片、混合检索、RRF
			{"rag", "embedding", "pgvector", "vector", "向量", "余弦", "相似度", "切片", "chunk", "召回", "混合", "检索", "rrf", "知识库", "语义"},
			// 轴 4: 限流、RPM、TPM、Token、计费、成本
			{"rpm", "tpm", "token", "限流", "配额", "预扣", "回补", "计费", "账单", "费用", "成本", "lua", "redis", "429"},
			// 轴 5: 异步队列、Worker、重试、死信
			{"asynq", "queue", "streams", "kafka", "redpanda", "异步", "队列", "worker", "重试", "死信", "削峰"},
			// 轴 6: 多租户、权限、隔离、API Key
			{"tenant", "租户", "隔离", "权限", "鉴权", "rbac", "jwt", "api key", "过滤"},
			// 轴 7: 监控、链路追踪、排障、日志
			{"trace", "jaeger", "prometheus", "otel", "pprof", "延迟", "ttft", "排障", "监控", "可观测"},
		},
	}
}

func (e *DemoSemanticEmbedder) Dim() int { return len(e.axes) }

func (e *DemoSemanticEmbedder) Embed(_ context.Context, text string) ([]float32, error) {
	lower := strings.ToLower(text)
	vec := make([]float32, len(e.axes))
	var sum float32

	for axisIdx, keywords := range e.axes {
		var score float32
		for _, kw := range keywords {
			if strings.Contains(lower, kw) {
				// 命中多个同义词累加权重，体现语义浓度。
				score += 1.0
			}
		}
		vec[axisIdx] = score
		sum += score
	}

	// 若文本完全未命中任何概念词（例如纯生僻错误码查询 "ERR_PGV_4092"），给出极弱均匀基线避免除零，
	// 直观展示纯向量模型面对 OOV（词表外专有代码）时的茫然无措。
	if sum == 0 {
		for i := range vec {
			vec[i] = 0.1
		}
	}
	return NormalizeL2(vec), nil
}

// NormalizeL2 将向量归一化为单位向量（模长 ||v|| = 1）。
func NormalizeL2(v []float32) []float32 {
	var normSq float64
	for _, x := range v {
		normSq += float64(x) * float64(x)
	}
	if normSq == 0 {
		cp := make([]float32, len(v))
		copy(cp, v)
		return cp
	}
	invNorm := 1.0 / math.Sqrt(normSq)
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = float32(float64(x) * invNorm)
	}
	return out
}

// DotProduct 计算两向量的点积（Inner Product）：Σ(a[i] * b[i])。
func DotProduct(a, b []float32) float64 {
	n := min(len(a), len(b))
	var sum float64
	for i := 0; i < n; i++ {
		sum += float64(a[i]) * float64(b[i])
	}
	return sum
}

// CosineSimilarity 计算余弦相似度：cos(θ) = (A·B) / (||A|| * ||B||)，范围 [-1, 1]，越大越相似。
func CosineSimilarity(a, b []float32) float64 {
	n := min(len(a), len(b))
	var dot, normA, normB float64
	for i := 0; i < n; i++ {
		fa, fb := float64(a[i]), float64(b[i])
		dot += fa * fb
		normA += fa * fa
		normB += fb * fb
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}

// CosineDistance 严格对齐 pgvector 的 <=> 运算符定义：1 - CosineSimilarity，范围 [0, 2]，越小越相似！
func CosineDistance(a, b []float32) float64 {
	return 1.0 - CosineSimilarity(a, b)
}

// L2Distance 严格对齐 pgvector 的 <-> 运算符定义：欧氏直线距离 sqrt(Σ(a[i]-b[i])^2)。
func L2Distance(a, b []float32) float64 {
	n := min(len(a), len(b))
	var sumSq float64
	for i := 0; i < n; i++ {
		d := float64(a[i]) - float64(b[i])
		sumSq += d * d
	}
	return math.Sqrt(sumSq)
}

// FormatPGVector 将 Go []float32 格式化为 pgvector 文本字面量 "[0.123456,0.654321,...]"。
func FormatPGVector(v []float32) string {
	var b strings.Builder
	b.Grow(len(v)*10 + 2)
	b.WriteByte('[')
	for i, x := range v {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, "%.6f", x)
	}
	b.WriteByte(']')
	return b.String()
}
