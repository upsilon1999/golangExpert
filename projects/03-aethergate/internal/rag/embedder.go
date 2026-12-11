package rag

import (
	"context"
	"fmt"
	"hash/fnv"
	"strings"

	"github.com/golangExpert/aethergate/internal/gateway"
)

// DefaultEmbeddingDim 与数据库 migrations/002_rag_and_agent.sql 中 vector(384) 及 mockllm 保持 100% 一致。
const DefaultEmbeddingDim = 384

// Embedder 抽象文本向量化引擎（支持上游 HTTP OpenAI/MockLLM/Ollama 或本地确定性测试实现）。
type Embedder interface {
	Embed(ctx context.Context, texts []string) ([][]float32, error)
	Dimension() int
}

// GatewayEmbedder 通过 AetherGate 的多上游路由器（支持自动 Fallback 与切换真实厂商）批量获取 Embedding。
type GatewayEmbedder struct {
	client    *gateway.UpstreamClient
	model     string
	dim       int
	batchSize int
}

// NewGatewayEmbedder 创建对接上游 /v1/embeddings 的生产向量客户端。
func NewGatewayEmbedder(client *gateway.UpstreamClient, model string, dim int) *GatewayEmbedder {
	if strings.TrimSpace(model) == "" {
		model = "text-embedding-3-small"
	}
	if dim <= 0 {
		dim = DefaultEmbeddingDim
	}
	return &GatewayEmbedder{
		client:    client,
		model:     model,
		dim:       dim,
		batchSize: 16,
	}
}

func (e *GatewayEmbedder) Dimension() int { return e.dim }

func (e *GatewayEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	out := make([][]float32, 0, len(texts))
	for start := 0; start < len(texts); start += e.batchSize {
		end := start + e.batchSize
		if end > len(texts) {
			end = len(texts)
		}
		vecs, _, err := e.client.CreateEmbeddings(ctx, e.model, texts[start:end], e.dim)
		if err != nil {
			return nil, fmt.Errorf("gateway embed batch [%d:%d]: %w", start, end, err)
		}
		for _, v := range vecs {
			out = append(out, NormalizeVector(v, e.dim))
		}
	}
	return out, nil
}

// LocalDeterministicEmbedder 零网络依赖的本地确定性向量器（算法与 mockllm 完全对齐），
// 专用于离线单元测试与 -race 竞态检测，保证沙盒环境与 CI 100% 稳定可复现。
type LocalDeterministicEmbedder struct {
	dim int
}

func NewLocalDeterministicEmbedder(dim int) *LocalDeterministicEmbedder {
	if dim <= 0 {
		dim = DefaultEmbeddingDim
	}
	return &LocalDeterministicEmbedder{dim: dim}
}

func (e *LocalDeterministicEmbedder) Dimension() int { return e.dim }

func (e *LocalDeterministicEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for idx, text := range texts {
		out[idx] = deterministicVector(text, e.dim)
	}
	return out, nil
}

func deterministicVector(text string, dim int) []float32 {
	vec := make([]float32, dim)
	normalized := strings.ToLower(strings.TrimSpace(text))
	if normalized == "" {
		vec[0] = 1
		return vec
	}

	runes := []rune(normalized)
	for i := 0; i < len(runes); i++ {
		h := fnv.New32a()
		_, _ = h.Write([]byte(string(runes[i])))
		vec[int(h.Sum32())%dim] += 1.0

		if i+1 < len(runes) {
			h2 := fnv.New32a()
			_, _ = h2.Write([]byte(string(runes[i : i+2])))
			vec[int(h2.Sum32())%dim] += 1.5
		}
	}
	return NormalizeVector(vec, dim)
}
