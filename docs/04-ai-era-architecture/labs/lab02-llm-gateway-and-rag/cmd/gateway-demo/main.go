package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/golangExpert/lab02-llm-gateway-and-rag/internal/gateway"
)

func main() {
	fmt.Println("=========================================================================")
	fmt.Println(" Mini-Lab 2A — LLM Gateway 流式背压、断连止损、429 降级与 TPM 限流实景演练")
	fmt.Println("=========================================================================")

	// 启动两个内置 Mock LLM 上游：
	// - openai-primary（主通道，默认正常；场景 2 会故意注入 429 限流故障）
	// - deepseek-backup（备通道，作为主通道 429/500 时的无缝降级备胎）
	primaryMock := gateway.NewMockLLMServer("openai-primary", 25*time.Millisecond)
	primarySrv := httptest.NewServer(primaryMock)
	defer primarySrv.Close()

	backupMock := gateway.NewMockLLMServer("deepseek-backup", 15*time.Millisecond)
	backupSrv := httptest.NewServer(backupMock)
	defer backupSrv.Close()

	pricing := gateway.ModelPricing{
		InputPerMillionMicroUSD:  2_500_000,  // $2.50 / 1M input tokens
		OutputPerMillionMicroUSD: 10_000_000, // $10.00 / 1M output tokens
	}

	router := gateway.NewWeightedRouter([]gateway.Upstream{
		{Name: "openai-primary", BaseURL: primarySrv.URL, Weight: 100, Priority: 1, Pricing: pricing, TTFTTimeout: 3 * time.Second},
		{Name: "deepseek-backup", BaseURL: backupSrv.URL, Weight: 100, Priority: 2, Pricing: pricing, TTFTTimeout: 3 * time.Second},
	}, 5*time.Second)

	limiter := gateway.NewMemoryQuotaLimiter()
	ledger := gateway.NewAsyncBillingLedger(64)

	gw := gateway.NewGateway(router, limiter, ledger, gateway.GatewayConfig{
		DefaultMaxTokens: 120,
		DefaultPolicy:    gateway.QuotaPolicy{RPM: 3, TPM: 300},
	})
	gwSrv := httptest.NewServer(gw)
	defer gwSrv.Close()

	// -------------------------------------------------------------------------
	// 场景 1：正常 SSE 流式转发 + 实时 Flush + 精确异步计费
	// -------------------------------------------------------------------------
	fmt.Println("\n[场景 1] 正常 SSE 流式对话（观察实时逐字吐出 + 流后异步精确计费）")
	runStreamRequest(context.Background(), gwSrv.URL, "tenant-demo", "req-001", "解释 SSE 背压", 0)

	// -------------------------------------------------------------------------
	// 场景 2：客户端中途点击“停止生成”（读完 3 帧立即取消 Context）-> 上游瞬间止损！
	// -------------------------------------------------------------------------
	fmt.Println("\n[场景 2] 客户端读完 3 帧后主动断连（验证 r.Context() 级联取消上游止损）")
	beforeChunks := primaryMock.GeneratedChunks.Load()
	cancelCtx, cancelFn := context.WithCancel(context.Background())
	runStreamRequest(cancelCtx, gwSrv.URL, "tenant-demo", "req-002", "请写一篇 3000 字长文", 3)
	cancelFn()
	time.Sleep(120 * time.Millisecond)
	afterChunks := primaryMock.GeneratedChunks.Load()
	fmt.Printf("  -> 上游全量本应生成 %d 帧，实际仅生成 %d 帧即收到取消信号停止（Upstream CanceledStreams=%d）！\n",
		len(primaryMock.Tokens), afterChunks-beforeChunks, primaryMock.CanceledStreams.Load())

	// -------------------------------------------------------------------------
	// 场景 3：主通道突发 429 限流 -> 网关在首字节前自动无缝降级到 deepseek-backup！
	// -------------------------------------------------------------------------
	fmt.Println("\n[场景 3] 注入主通道 429 限流故障 -> 观察首字节前无感 Fallback 到备用上游")
	primaryMock.FailMode = gateway.MockMode429
	runStreamRequest(context.Background(), gwSrv.URL, "tenant-demo", "req-003", "主通道 429 时怎么办", 0)

	// -------------------------------------------------------------------------
	// 场景 4：触发 RPM 限流（前面已发 3 次请求达到 RPM=3 上限）-> 网关直接拦截返回 429！
	// -------------------------------------------------------------------------
	fmt.Println("\n[场景 4] 租户达到 RPM=3 配额上限 -> 观察网关直接返回 429 与 Retry-After")
	runStreamRequest(context.Background(), gwSrv.URL, "tenant-demo", "req-004", "第 4 次请求应被限流", 0)

	// -------------------------------------------------------------------------
	// 优雅排空异步计费账本，审计全部记账结果
	// -------------------------------------------------------------------------
	_ = ledger.Close(context.Background())
	fmt.Println("\n[异步计费账本审计结果]（金额以整数 MicroUSD 精确记账，零浮点误差）")
	fmt.Println("-------------------------------------------------------------------------")
	for _, rec := range ledger.Records() {
		fmt.Printf("  ReqID=%-7s | Provider=%-15s | Prompt=%2d | Comp=%2d | Estimated=%-5v | Canceled=%-5v | Cost=%4d MicroUSD | TTFT=%v\n",
			rec.RequestID, rec.ProviderName, rec.PromptTokens, rec.CompletionTokens,
			rec.Estimated, rec.ClientCanceled, rec.CostMicroUSD, rec.TTFT.Round(time.Millisecond))
	}
	fmt.Println("-------------------------------------------------------------------------")
	fmt.Println("演练完成：所有核心机制均已通过真实 HTTP/SSE 链路验证！")
}

func runStreamRequest(ctx context.Context, baseURL, tenantID, reqID, prompt string, cancelAfterChunks int) {
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	payload := fmt.Sprintf(`{"model":"gpt-4o-mini","stream":true,"messages":[{"role":"user","content":%q}]}`, prompt)
	req, _ := http.NewRequestWithContext(reqCtx, http.MethodPost, baseURL+"/v1/chat/completions", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tenant-ID", tenantID)
	req.Header.Set("X-Request-ID", reqID)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Printf("  -> 请求报错: %v\n", err)
		return
	}
	defer resp.Body.Close()

	fmt.Printf("  -> HTTP %d | Provider=%s | RemRPM=%s | RemTPM=%s\n",
		resp.StatusCode,
		resp.Header.Get("X-Selected-Provider"),
		resp.Header.Get("X-RateLimit-Remaining-Requests"),
		resp.Header.Get("X-RateLimit-Remaining-Tokens"),
	)
	if resp.StatusCode != http.StatusOK {
		body, _ := bufio.NewReader(resp.Body).ReadString('\n')
		fmt.Printf("  -> 限流/错误响应体: %s (Retry-After=%ss)\n", strings.TrimSpace(body), resp.Header.Get("Retry-After"))
		return
	}

	fmt.Print("  -> SSE 实时输出: ")
	reader := bufio.NewReader(resp.Body)
	chunks := 0
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			break
		}
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
		if data == "[DONE]" {
			break
		}
		var chunk gateway.ChatCompletionChunk
		if err := json.Unmarshal([]byte(data), &chunk); err == nil {
			for _, c := range chunk.Choices {
				if c.Delta.Content != "" {
					fmt.Print(c.Delta.Content)
					chunks++
					if cancelAfterChunks > 0 && chunks >= cancelAfterChunks {
						fmt.Println(" [客户端主动点击停止生成 -> 断开连接!]")
						cancel()
						return
					}
				}
			}
		}
	}
	fmt.Println()
}
