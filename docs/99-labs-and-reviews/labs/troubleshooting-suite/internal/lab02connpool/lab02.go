package lab02connpool

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// ErrPoolAcquireTimeout 模拟 pgxpool 在连接全部借出且归还超时后的报错。
var ErrPoolAcquireTimeout = errors.New("db pool acquire timeout: all connections exhausted")

// HTTPResult 记录 HTTP 连接池复现与修复的量化指标。
type HTTPResult struct {
	Requests     int
	NewTCPConns  int64
	ReuseRatePct float64
}

// DBPoolResult 记录数据库连接池饥饿复现与修复的量化指标。
type DBPoolResult struct {
	MaxConns        int
	TotalRequests   int
	Succeeded       int
	AcquireTimeouts int
	LeakedConns     int
}

// pipeListener 基于标准库 net.Pipe 实现零端口占用的真实 HTTP/1.1 全双工连接监听器，
// 完整走通 Go net/http 的 Keep-Alive 连接池、resp.Body 排空与 ConnState 生命周期。
type pipeListener struct {
	conns     chan net.Conn
	closed    chan struct{}
	once      sync.Once
	dialCount atomic.Int64
}

func newPipeListener() *pipeListener {
	return &pipeListener{
		conns:  make(chan net.Conn, 128),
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

func (l *pipeListener) Addr() net.Addr { return pipeAddr("mem://lab02-server") }

func (l *pipeListener) DialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	l.dialCount.Add(1)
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

// RunHTTPPoolComparison 复现 Go HTTP Client 两大经典连接池灾难：
// - Buggy：默认 Transport（MaxIdleConnsPerHost=2）+ 只读前 16 字节就关 Body（不排空 EOF），导致底层连接无法复用、疯狂新建连接；
// - Fixed：全局复用调优后的 *http.Client（调大 MaxIdleConnsPerHost），并完整排空 resp.Body 到 EOF 再 Close。
func RunHTTPPoolComparison(requests, concurrency int) (buggy HTTPResult, fixed HTTPResult, err error) {
	var newConns atomic.Int64
	// 512KB 响应体（模拟大 JSON/文件响应，超过标准库任何隐式丢弃缓冲阈值，未排空即 Close 必导致底层连接被强制废弃）
	payload := make([]byte, 512*1024)
	for i := range payload {
		payload[i] = 'a'
	}

	ln := newPipeListener()
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payload)))
			_, _ = w.Write(payload)
		}),
		ConnState: func(_ net.Conn, state http.ConnState) {
			if state == http.StateNew {
				newConns.Add(1)
			}
		},
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() { _ = srv.Serve(ln) }()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		_ = ln.Close()
	}()

	// 1. Buggy 版本：真实线上最高发的两个叠加坑——默认 MaxIdleConnsPerHost=2 + 大响应体只读 16 字节未排空即 Close
	// （外加很多新手/AI 会顺手在函数里每次 new 一个 &http.Client{}，两者都会让连接复用率归零、瞬间堆爆 TIME_WAIT）
	ln.dialCount.Store(0)
	newConns.Store(0)
	buggyClient := &http.Client{
		Timeout: 3 * time.Second,
		Transport: &http.Transport{
			DialContext: ln.DialContext,
			// ❌ 未调大 MaxIdleConnsPerHost（Go 标准库默认只有 2！）
		},
	}
	defer buggyClient.CloseIdleConnections()

	if err := runHTTPBatch(requests, concurrency, func() error {
		resp, reqErr := buggyClient.Get("http://lab02.local/data")
		if reqErr != nil {
			return reqErr
		}
		// ❌ 只读了一小段就 Close，留下 512KB 未读完，Transport 无法安全复用，被迫销毁并重连！
		var head [16]byte
		_, _ = resp.Body.Read(head[:])
		_ = resp.Body.Close()
		return nil
	}); err != nil {
		return buggy, fixed, fmt.Errorf("buggy http batch: %w", err)
	}
	buggyConns := ln.dialCount.Load()
	buggy = HTTPResult{
		Requests:     requests,
		NewTCPConns:  buggyConns,
		ReuseRatePct: calcReusePct(requests, buggyConns),
	}

	// 2. Fixed 版本：调优 Transport + 完整排空 resp.Body 到 EOF 再 Close
	ln.dialCount.Store(0)
	newConns.Store(0)
	fixedClient := &http.Client{
		Timeout: 3 * time.Second,
		Transport: &http.Transport{
			DialContext:         ln.DialContext,
			MaxIdleConns:        100,
			MaxIdleConnsPerHost: concurrency * 2, // ✅ 与并发度匹配，避免刚放回就被驱逐
			IdleConnTimeout:     60 * time.Second,
		},
	}
	defer fixedClient.CloseIdleConnections()

	if err := runHTTPBatch(requests, concurrency, func() error {
		resp, reqErr := fixedClient.Get("http://lab02.local/data")
		if reqErr != nil {
			return reqErr
		}
		// ✅ 哪怕只关心状态码，也必须排空剩余 Body 到 EOF 才能让底层连接回到空闲池复用
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return nil
	}); err != nil {
		return buggy, fixed, fmt.Errorf("fixed http batch: %w", err)
	}
	fixedConns := ln.dialCount.Load()
	fixed = HTTPResult{
		Requests:     requests,
		NewTCPConns:  fixedConns,
		ReuseRatePct: calcReusePct(requests, fixedConns),
	}

	return buggy, fixed, nil
}

func runHTTPBatch(requests, concurrency int, fn func() error) error {
	jobs := make(chan struct{}, requests)
	for i := 0; i < requests; i++ {
		jobs <- struct{}{}
	}
	close(jobs)

	var (
		wg       sync.WaitGroup
		firstErr error
		errOnce  sync.Once
	)
	for w := 0; w < concurrency; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range jobs {
				if err := fn(); err != nil {
					errOnce.Do(func() { firstErr = err })
				}
			}
		}()
	}
	wg.Wait()
	return firstErr
}

func calcReusePct(requests int, newConns int64) float64 {
	if requests <= 0 {
		return 0
	}
	reused := float64(requests) - float64(newConns)
	if reused < 0 {
		reused = 0
	}
	return reused / float64(requests) * 100
}

// MiniDBPool 模拟 pgxpool.Pool 的有界连接借还行为，用于在零外部依赖下精准复现“忘记 rows.Close() 导致池枯竭”。
type MiniDBPool struct {
	tokens chan int
	max    int
}

// NewMiniDBPool 创建一个最大容量为 maxConns 的连接池。
func NewMiniDBPool(maxConns int) *MiniDBPool {
	tokens := make(chan int, maxConns)
	for i := 1; i <= maxConns; i++ {
		tokens <- i
	}
	return &MiniDBPool{tokens: tokens, max: maxConns}
}

// Rows 模拟 pgx.Rows / sql.Rows，持有从连接池借出的连接，直到 Close() 归还。
type Rows struct {
	pool   *MiniDBPool
	connID int
	closed atomic.Bool
}

// Close 将底层连接归还给连接池（幂等）。
func (r *Rows) Close() {
	if r.closed.CompareAndSwap(false, true) {
		r.pool.tokens <- r.connID
	}
}

// Query 模拟从池中借出一条连接执行查询。
func (p *MiniDBPool) Query(ctx context.Context) (*Rows, error) {
	select {
	case id := <-p.tokens:
		return &Rows{pool: p, connID: id}, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("%w: %v", ErrPoolAcquireTimeout, ctx.Err())
	}
}

// InUse 返回当前尚未归还的连接数。
func (p *MiniDBPool) InUse() int {
	return p.max - len(p.tokens)
}

// RunDBPoolComparison 复现“提前 return 分支忘记 rows.Close()”引发连接池彻底枯竭，
// 以及紧跟 Query 之后写 `defer rows.Close()` 的修复效果。
func RunDBPoolComparison(maxConns, totalRequests int, acquireTimeout time.Duration) (buggy DBPoolResult, fixed DBPoolResult) {
	// 1. Buggy 版本：遇到空数据/早退分支时未调用 rows.Close()，每次早退永久偷走 1 条连接！
	buggyPool := NewMiniDBPool(maxConns)
	for i := 0; i < totalRequests; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), acquireTimeout)
		rows, err := buggyPool.Query(ctx)
		cancel()
		if err != nil {
			buggy.AcquireTimeouts++
			continue
		}
		if i%2 == 0 {
			// ❌ 致命坑：提前 return 忘记 rows.Close()！连接永远不会还回连接池！
			buggy.Succeeded++
			continue
		}
		rows.Close()
		buggy.Succeeded++
	}
	buggy.MaxConns = maxConns
	buggy.TotalRequests = totalRequests
	buggy.LeakedConns = buggyPool.InUse()

	// 2. Fixed 版本：Query 成功下一行立刻 `defer rows.Close()`，任何分支都 100% 归还连接
	fixedPool := NewMiniDBPool(maxConns)
	for i := 0; i < totalRequests; i++ {
		ok := func() bool {
			ctx, cancel := context.WithTimeout(context.Background(), acquireTimeout)
			defer cancel()

			rows, err := fixedPool.Query(ctx)
			if err != nil {
				return false
			}
			defer rows.Close() // ✅ 铁律：紧跟 err 检查，覆盖所有早退与 panic 路径

			if i%2 == 0 {
				return true
			}
			return true
		}()
		if ok {
			fixed.Succeeded++
		} else {
			fixed.AcquireTimeouts++
		}
	}
	fixed.MaxConns = maxConns
	fixed.TotalRequests = totalRequests
	fixed.LeakedConns = fixedPool.InUse()

	return buggy, fixed
}
