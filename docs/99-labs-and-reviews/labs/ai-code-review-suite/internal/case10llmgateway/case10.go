package case10llmgateway

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"
)

type Ledger struct {
	mu       sync.Mutex
	MicroUSD int64
	Failures int
}

// RecordCharge 模拟写入计费数据库：若传入的 ctx 已经取消，写库会直接报错丢账！
func (l *Ledger) RecordCharge(ctx context.Context, microUSD int64) error {
	if err := ctx.Err(); err != nil {
		l.mu.Lock()
		l.Failures++
		l.mu.Unlock()
		return err
	}
	l.mu.Lock()
	l.MicroUSD += microUSD
	l.mu.Unlock()
	return nil
}

// roundTripFunc 允许在纯内存中挂载真实流式上游（零 TCP 端口绑定，支持 io.Pipe 逐帧流控与 ctx 取消）。
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// BuggyProxySSE 还原 AI 生成 LLM Gateway 时最高发的 4 大生产缺陷：
// 1. 使用默认 64KB 缓冲的 bufio.NewScanner 读取 SSE，遇大块 Tool Call/JSON 直接报 ErrTooLong 断流；
// 2. http.Client 配了短全局 Timeout，把正在正常吐字的长流式回复硬生生腰斩；
// 3. 漏设 X-Accel-Buffering: no 与 Flush；
// 4. 客户端断连收尾时直接用已取消的 r.Context() 写账单，导致记账全部失败丢钱！
func BuggyProxySSE(w http.ResponseWriter, r *http.Request, rt http.RoundTripper, upstreamURL string, ledger *Ledger) (int, error) {
	client := &http.Client{
		Transport: rt,
		Timeout:   40 * time.Millisecond, // ❌ 坑 1：全局短 Timeout 会腰斩长流式输出！
	}
	req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, upstreamURL, nil)
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	w.Header().Set("Content-Type", "text/event-stream")
	// ❌ 坑 2：漏设 Cache-Control: no-cache 与 X-Accel-Buffering: no，Nginx 会攒成一大坨

	scanner := bufio.NewScanner(resp.Body) // ❌ 坑 3：默认上限 64KB，大帧直接 bufio.ErrTooLong 崩断！
	chunks := 0
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "data:") {
			chunks++
			_, _ = fmt.Fprintln(w, line)
		}
	}
	scanErr := scanner.Err()

	// ❌ 坑 4：直接用 r.Context() 写账单！客户端中途取消时 r.Context() 已 Done，记账必然失败！
	_ = ledger.RecordCharge(r.Context(), int64(chunks)*50)
	return chunks, scanErr
}

// FixedProxySSE 生产级修复：
// 1. 客户端不设全局短 Timeout（生产通过 Transport.ResponseHeaderTimeout 仅控首字 TTFT）；
// 2. 用 bufio.Reader 逐行读取，支持任意长度的超大 SSE 帧；
// 3. 完整设置 SSE 响应头并每帧通过 http.ResponseController.Flush() 零缓冲推送；
// 4. 收尾计费切换 context.WithoutCancel(r.Context()) + 独立短超时，使用 int64 MicroUSD 精准记账。
func FixedProxySSE(w http.ResponseWriter, r *http.Request, rt http.RoundTripper, upstreamURL string, ledger *Ledger) (int, error) {
	client := &http.Client{Transport: rt} // ✅ 绝不设全局短 Timeout，整体取消交由 r.Context()

	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, upstreamURL, nil)
	if err != nil {
		return 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)

	reader := bufio.NewReaderSize(resp.Body, 32*1024)
	chunks := 0
	var readErr error
	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 && strings.HasPrefix(line, "data:") {
			chunks++
			_, _ = io.WriteString(w, line)
			_ = rc.Flush() // ✅ 每帧立刻刷给前端，消除代理缓冲积压
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				readErr = err
			}
			break
		}
	}

	// ✅ 修复 4：剥离前端取消信号 + 独立 2 秒短超时，确保断连前的已吐字 Token 100% 精准入账！
	billCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Second)
	defer cancel()
	_ = ledger.RecordCharge(billCtx, int64(chunks)*50)

	return chunks, readErr
}

// FloatDriftDemo 直观证明为什么 AI 账单严禁用 float64 累加，必须用整数 int64 MicroUSD。
func FloatDriftDemo() (floatSum float64, microUSDSum int64) {
	for range 1000 {
		floatSum += 0.0001
		microUSDSum += 100 // 0.0001 USD = 100 MicroUSD
	}
	return floatSum, microUSDSum
}

type Summary struct {
	BuggyLargeFrameErr    error
	FixedLargeFrameChunks int
	BuggyBillingFailures  int
	BuggyBilledMicroUSD   int64
	FixedBillingFailures  int
	FixedBilledMicroUSD   int64
	FloatSumHasDrift      bool
	FixedExactMicroUSDSum int64
}

func RunDemo() Summary {
	// 1) 构造 1 条 80KB 超大 SSE 帧（模拟 LLM 返回大型 JSON Tool Call），击穿默认 64KB Scanner
	bigPayload := "data: " + strings.Repeat("a", 80*1024) + "\n"
	bigRT := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(bigPayload)),
		}, nil
	})

	lBig1 := &Ledger{}
	rec1 := httptest.NewRecorder()
	req1 := httptest.NewRequest(http.MethodGet, "/v1/chat/completions", nil)
	_, buggyFrameErr := BuggyProxySSE(rec1, req1, bigRT, "http://mockllm.local/stream", lBig1)

	lBig2 := &Ledger{}
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/v1/chat/completions", nil)
	fixedChunks, _ := FixedProxySSE(rec2, req2, bigRT, "http://mockllm.local/stream", lBig2)

	// 2) 模拟前端读完 2 帧后立刻点击“停止生成”（r.Context 取消），对比 Buggy 丢账 vs Fixed 精准入账
	streamRT := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		pr, pw := io.Pipe()
		go func() {
			defer pw.Close()
			for i := range 5 {
				select {
				case <-req.Context().Done():
					_ = pw.CloseWithError(req.Context().Err())
					return
				default:
					if _, err := fmt.Fprintf(pw, "data: token-%d\n", i); err != nil {
						return
					}
					timer := time.NewTimer(12 * time.Millisecond)
					select {
					case <-timer.C:
					case <-req.Context().Done():
						timer.Stop()
						_ = pw.CloseWithError(req.Context().Err())
						return
					}
				}
			}
		}()
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       pr,
		}, nil
	})

	lCancel1 := &Ledger{}
	ctx1, cancel1 := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel1()
	_, _ = BuggyProxySSE(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/chat", nil).WithContext(ctx1), streamRT, "http://mockllm.local/stream", lCancel1)

	lCancel2 := &Ledger{}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel2()
	_, _ = FixedProxySSE(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/chat", nil).WithContext(ctx2), streamRT, "http://mockllm.local/stream", lCancel2)

	fSum, microSum := FloatDriftDemo()

	return Summary{
		BuggyLargeFrameErr:    buggyFrameErr,
		FixedLargeFrameChunks: fixedChunks,
		BuggyBillingFailures:  lCancel1.Failures,
		BuggyBilledMicroUSD:   lCancel1.MicroUSD,
		FixedBillingFailures:  lCancel2.Failures,
		FixedBilledMicroUSD:   lCancel2.MicroUSD,
		FloatSumHasDrift:      fSum != 0.1,
		FixedExactMicroUSDSum: microSum,
	}
}
