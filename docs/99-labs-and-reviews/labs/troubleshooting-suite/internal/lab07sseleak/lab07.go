package lab07sseleak

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// BillingLedger 模拟网关异步计费账本（一律使用整数 MicroUSD，严禁 float64）。
type BillingLedger struct {
	mu       sync.Mutex
	records  []int64 // 每次落盘记录的微美元费用
	failures int     // 因传入已取消 ctx 导致记账失败的次数
}

func (b *BillingLedger) Record(ctx context.Context, microUSD int64) error {
	if ctx.Err() != nil {
		b.mu.Lock()
		b.failures++
		b.mu.Unlock()
		return ctx.Err()
	}
	b.mu.Lock()
	b.records = append(b.records, microUSD)
	b.mu.Unlock()
	return nil
}

func (b *BillingLedger) Summary() (billedMicroUSD int64, recordCount int, failedWrites int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, r := range b.records {
		billedMicroUSD += r
	}
	return billedMicroUSD, len(b.records), b.failures
}

// Result 记录 Lab 7 客户端中途断开 SSE 后，上游止损与异步计费的量化对比结果。
type Result struct {
	ClientReceivedTokens int
	UpstreamBurnedTokens int64
	UpstreamAbortedEarly bool
	BilledMicroUSD       int64
	BillingWriteFailures int
}

// pipeListener 提供基于 net.Pipe 的零端口 HTTP/1.1 真实全双工通信，确保在任何网络受限环境也可稳定跑通 SSE 流式代理。
type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{
		conns:  make(chan net.Conn, 32),
		closed: make(chan struct{}),
	}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return pipeAddr("mem://lab07-sse") }

func (l *pipeListener) DialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	clientConn, serverConn := net.Pipe()
	select {
	case l.conns <- serverConn:
		return clientConn, nil
	case <-l.closed:
		_ = clientConn.Close()
		_ = serverConn.Close()
		return nil, net.ErrClosed
	case <-ctx.Done():
		_ = clientConn.Close()
		_ = serverConn.Close()
		return nil, ctx.Err()
	}
}

type pipeAddr string

func (a pipeAddr) Network() string { return "pipe" }
func (a pipeAddr) String() string  { return string(a) }

func startPipeHTTPServer(handler http.Handler) (*pipeListener, func()) {
	ln := newPipeListener()
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() { _ = srv.Serve(ln) }()
	cleanup := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		_ = ln.Close()
	}
	return ln, cleanup
}

// startMockUpstreamLLM 启动模拟上游 LLM 流式服务，总共输出 totalTokens 个 SSE Token。
func startMockUpstreamLLM(totalTokens int, tokenInterval time.Duration, burned *atomic.Int64, aborted *atomic.Bool, doneCh chan struct{}) (*pipeListener, func()) {
	return startPipeHTTPServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(doneCh)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		rc := http.NewResponseController(w)

		for i := 1; i <= totalTokens; i++ {
			timer := time.NewTimer(tokenInterval)
			select {
			case <-r.Context().Done():
				timer.Stop()
				aborted.Store(true)
				return
			case <-timer.C:
			}
			burned.Add(1)
			if _, err := fmt.Fprintf(w, "data: token-%d\n\n", i); err != nil {
				aborted.Store(true)
				return
			}
			if err := rc.Flush(); err != nil {
				aborted.Store(true)
				return
			}
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		_ = rc.Flush()
	}))
}

// RunComparison 复现：客户端在只收到 3 个 Token 后立刻关闭浏览器页面（取消连接），对比：
// - Buggy 网关：用 context.Background() 调上游（前端关页面后上游照样把剩下 27 个 Token 全烧完！）且流结束后用已取消的 r.Context() 写账单导致丢账；
// - Fixed 网关：把 r.Context() 透传到上游请求（毫秒级掐断上游止损）+ 每帧 ResponseController.Flush + 用 context.WithoutCancel(ctx) 完成已吐出 Token 的 MicroUSD 记账！
func RunComparison() (buggy Result, fixed Result, err error) {
	const (
		totalTokens        = 30
		clientDisconnectAt = 3
		tokenInterval      = 8 * time.Millisecond
		microUSDPerToken   = int64(50) // 1 Token = 50 MicroUSD
	)

	// ==================== 1. Buggy 网关 ====================
	var buggyBurned atomic.Int64
	var buggyAborted atomic.Bool
	buggyUpstreamDone := make(chan struct{})
	buggyUpstreamLn, stopBuggyUp := startMockUpstreamLLM(totalTokens, tokenInterval, &buggyBurned, &buggyAborted, buggyUpstreamDone)
	defer stopBuggyUp()

	buggyUpClient := &http.Client{
		Transport: &http.Transport{DialContext: buggyUpstreamLn.DialContext},
	}
	defer buggyUpClient.CloseIdleConnections()

	buggyLedger := &BillingLedger{}
	buggyGatewayDone := make(chan struct{})
	buggyGatewayLn, stopBuggyGW := startPipeHTTPServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(buggyGatewayDone)
		// ❌ 致命坑 1：使用 context.Background() 调上游，彻底切断了客户端断连的取消信号！
		upReq, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://upstream.local/v1/chat", nil)
		upResp, reqErr := buggyUpClient.Do(upReq)
		if reqErr != nil {
			http.Error(w, reqErr.Error(), http.StatusBadGateway)
			return
		}
		defer upResp.Body.Close()

		w.Header().Set("Content-Type", "text/event-stream")
		rc := http.NewResponseController(w)
		reader := bufio.NewReader(upResp.Body)

		var emitted int64
		for {
			line, readErr := reader.ReadString('\n')
			if strings.HasPrefix(line, "data: token-") {
				emitted++
			}
			if line != "" {
				// ❌ 即使写回客户端已经失败，依然忽略错误继续傻傻读完上游剩下的全部 Token！
				_, _ = w.Write([]byte(line))
				_ = rc.Flush()
			}
			if readErr != nil {
				break
			}
		}

		// ❌ 致命坑 2：直接用已经被客户端取消的 r.Context() 去写计费账本，账单直接写入失败丢钱！
		_ = buggyLedger.Record(r.Context(), emitted*microUSDPerToken)
	}))
	defer stopBuggyGW()

	buggyClientTokens, err := runEarlyDisconnectClient(buggyGatewayLn, clientDisconnectAt)
	if err != nil {
		return buggy, fixed, fmt.Errorf("buggy client: %w", err)
	}
	<-buggyUpstreamDone
	<-buggyGatewayDone
	bMicro, _, bFails := buggyLedger.Summary()
	buggy = Result{
		ClientReceivedTokens: buggyClientTokens,
		UpstreamBurnedTokens: buggyBurned.Load(),
		UpstreamAbortedEarly: buggyAborted.Load(),
		BilledMicroUSD:       bMicro,
		BillingWriteFailures: bFails,
	}

	// ==================== 2. Fixed 网关 ====================
	var fixedBurned atomic.Int64
	var fixedAborted atomic.Bool
	fixedUpstreamDone := make(chan struct{})
	fixedUpstreamLn, stopFixedUp := startMockUpstreamLLM(totalTokens, tokenInterval, &fixedBurned, &fixedAborted, fixedUpstreamDone)
	defer stopFixedUp()

	// ✅ 流式代理专用 http.Client：绝不设短全局 Timeout，仅靠 Transport.ResponseHeaderTimeout 控首字等待！
	streamClient := &http.Client{
		Transport: &http.Transport{
			DialContext:           fixedUpstreamLn.DialContext,
			ResponseHeaderTimeout: 5 * time.Second,
			MaxIdleConnsPerHost:   64,
		},
	}
	defer streamClient.CloseIdleConnections()

	fixedLedger := &BillingLedger{}
	fixedGatewayDone := make(chan struct{})
	fixedGatewayLn, stopFixedGW := startPipeHTTPServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(fixedGatewayDone)

		// ✅ 1. 强制绑定客户端 r.Context() 到上游请求：客户端断连毫秒级取消上游 HTTP 流！
		upReq, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, "http://upstream.local/v1/chat", nil)
		upResp, reqErr := streamClient.Do(upReq)
		if reqErr != nil {
			return
		}
		defer upResp.Body.Close()

		// ✅ 2. 配齐 SSE 标准头与防 Nginx/代理缓冲头
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Accel-Buffering", "no")

		rc := http.NewResponseController(w)
		reader := bufio.NewReader(upResp.Body) // ✅ 用 bufio.Reader 避免默认 bufio.Scanner 64KB 截断崩

		var emitted int64
		for {
			line, readErr := reader.ReadString('\n')
			if strings.HasPrefix(line, "data: token-") {
				emitted++
			}
			if line != "" {
				// ✅ 3. 单帧写超时防慢客户端积压内存，写完立刻 Flush；写失败立刻退出关闭上游！
				_ = rc.SetWriteDeadline(time.Now().Add(2 * time.Second))
				if _, wErr := w.Write([]byte(line)); wErr != nil {
					break
				}
				if fErr := rc.Flush(); fErr != nil {
					break
				}
			}
			if readErr != nil {
				break
			}
		}

		// ✅ 4. 客户端断连后，用 context.WithoutCancel + 独立短超时安全落盘已消耗 Token 整数账单！
		billCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Second)
		defer cancel()
		_ = fixedLedger.Record(billCtx, emitted*microUSDPerToken)
	}))
	defer stopFixedGW()

	fixedClientTokens, err := runEarlyDisconnectClient(fixedGatewayLn, clientDisconnectAt)
	if err != nil {
		return buggy, fixed, fmt.Errorf("fixed client: %w", err)
	}
	<-fixedUpstreamDone
	<-fixedGatewayDone
	fMicro, _, fFails := fixedLedger.Summary()
	fixed = Result{
		ClientReceivedTokens: fixedClientTokens,
		UpstreamBurnedTokens: fixedBurned.Load(),
		UpstreamAbortedEarly: fixedAborted.Load(),
		BilledMicroUSD:       fMicro,
		BillingWriteFailures: fFails,
	}

	return buggy, fixed, nil
}

// runEarlyDisconnectClient 模拟前端用户在收到 stopAfterTokens 个 SSE 块后立刻点击“停止生成/关闭标签页”。
func runEarlyDisconnectClient(gatewayLn *pipeListener, stopAfterTokens int) (int, error) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	client := &http.Client{
		Transport: &http.Transport{DialContext: gatewayLn.DialContext},
	}
	defer client.CloseIdleConnections()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://gateway.local/v1/chat/completions", nil)
	if err != nil {
		return 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	reader := bufio.NewReader(resp.Body)
	received := 0
	for {
		line, readErr := reader.ReadString('\n')
		if strings.HasPrefix(line, "data: token-") {
			received++
			if received >= stopAfterTokens {
				// 立刻触发取消并关闭连接，模拟浏览器关闭 SSE
				cancel()
				_ = resp.Body.Close()
				return received, nil
			}
		}
		if readErr != nil {
			return received, nil
		}
	}
}
