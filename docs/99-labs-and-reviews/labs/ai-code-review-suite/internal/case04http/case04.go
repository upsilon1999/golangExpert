package case04http

import (
	"context"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// FakeGinContext 轻量模拟 Gin 的请求上下文对象池复用机制（sync.Pool），
// 让零外部依赖的纯标准库也能 100% 复现“c.Abort() 漏 return”和“异步协程复用 *gin.Context 串数据”。
type FakeGinContext struct {
	UserID  string
	Status  int
	Aborted bool
	Next    func()
}

func (c *FakeGinContext) AbortWithStatus(code int) {
	c.Status = code
	c.Aborted = true
}

func (c *FakeGinContext) Reset(userID string) {
	c.UserID = userID
	c.Status = 200
	c.Aborted = false
}

// BuggyAuthMiddleware 还原 AI 写的典型 Gin 鉴权中间件：
// 调用了 c.AbortWithStatus(401) 却忘了立刻 return，导致后面的 c.Next() 照常执行业务！
func BuggyAuthMiddleware(c *FakeGinContext, token string) {
	if token != "valid-token" {
		c.AbortWithStatus(http.StatusUnauthorized)
		// ❌ 坑 1：漏写 return！继续往下跑了敏感业务逻辑！
	}
	if c.Next != nil {
		c.Next()
	}
}

// FixedAuthMiddleware 生产级修复：Abort 后必须紧跟 return。
func FixedAuthMiddleware(c *FakeGinContext, token string) {
	if token != "valid-token" {
		c.AbortWithStatus(http.StatusUnauthorized)
		return // ✅ 修复 1：立刻中断当前中间件执行链
	}
	if c.Next != nil {
		c.Next()
	}
}

// BuggyAsyncAuditHandler 还原 AI 把 *gin.Context 直接丢进 goroutine 的串号事故：
// 主请求返回后框架立即 Reset 复用同一个 Context 指向下一个用户，异步协程读到别人的 UserID！
func BuggyAsyncAuditHandler(c *FakeGinContext, started chan<- struct{}, proceed <-chan struct{}, recorded chan<- string) {
	go func() {
		started <- struct{}{}
		<-proceed
		// ❌ 坑 2：主请求早已结束并把 c 归还对象池复用给 user-B，这里记录的却是 user-B！
		recorded <- c.UserID
	}()
}

// FixedAsyncAuditHandler 生产级修复：在主请求返回前先值拷贝出不可变快照，再交给异步协程。
func FixedAsyncAuditHandler(c *FakeGinContext, started chan<- struct{}, proceed <-chan struct{}, recorded chan<- string) {
	userIDSnapshot := c.UserID // ✅ 修复 2：同步阶段拷贝纯值快照，绝不把 *gin.Context 传给子协程
	go func() {
		started <- struct{}{}
		<-proceed
		recorded <- userIDSnapshot
	}()
}

// pipeListener 基于内存全双工 net.Pipe() 实现标准 net.Listener，
// 跑真实 Go net/http.Server 与 http.Transport Keep-Alive 状态机，同时零端口占用、零防火墙拦截。
type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{
		conns:  make(chan net.Conn, 64),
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

func (l *pipeListener) Addr() net.Addr { return dummyAddr("pipe-in-memory") }

func (l *pipeListener) DialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	c1, c2 := net.Pipe()
	select {
	case l.conns <- c2:
		return c1, nil
	case <-l.closed:
		_ = c1.Close()
		_ = c2.Close()
		return nil, net.ErrClosed
	case <-ctx.Done():
		_ = c1.Close()
		_ = c2.Close()
		return nil, ctx.Err()
	}
}

type dummyAddr string

func (d dummyAddr) Network() string { return "pipe" }
func (d dummyAddr) String() string  { return string(d) }

type DialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// BuggyHTTPFetch 每次请求都新建 *http.Client 且不排空 resp.Body，导致无法复用 TCP 长连接。
func BuggyHTTPFetch(url string, dial DialFunc, rounds int) int {
	for range rounds {
		// ❌ 坑 3：每次新建 Client 且无超时，更未排空 resp.Body，导致每条连接都无法回池复用！
		client := &http.Client{
			Transport: &http.Transport{DialContext: dial},
		}
		resp, err := client.Get(url)
		if err != nil {
			continue
		}
		// 仅读 1 字节就关闭，底层连接被迫直接销毁重建
		var one [1]byte
		_, _ = resp.Body.Read(one[:])
		_ = resp.Body.Close()
	}
	return rounds
}

// FixedHTTPFetch 生产级修复：全局复用调优后的 Transport + 显式排空并关闭 resp.Body。
func FixedHTTPFetch(url string, dial DialFunc, rounds int) int {
	tr := &http.Transport{
		DialContext:           dial,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       60 * time.Second,
		ResponseHeaderTimeout: 3 * time.Second,
	}
	client := &http.Client{
		Transport: tr,
		Timeout:   5 * time.Second,
	}
	defer tr.CloseIdleConnections()

	for range rounds {
		resp, err := client.Get(url)
		if err != nil {
			continue
		}
		// ✅ 修复 3：先排空剩余 Body 再关闭，让 Keep-Alive 连接 100% 回归连接池复用
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	return rounds
}

type Summary struct {
	BuggyUnauthorizedExecuted bool
	FixedUnauthorizedExecuted bool
	BuggyAuditRecordedUser    string
	FixedAuditRecordedUser    string
	BuggyNewTCPConns          int64
	FixedNewTCPConns          int64
}

func RunDemo() Summary {
	// 1) 验证 Abort 漏 return
	buggyExec := false
	c1 := &FakeGinContext{UserID: "hacker", Next: func() { buggyExec = true }}
	BuggyAuthMiddleware(c1, "bad-token")

	fixedExec := false
	c2 := &FakeGinContext{UserID: "hacker", Next: func() { fixedExec = true }}
	FixedAuthMiddleware(c2, "bad-token")

	// 2) 验证异步协程复用 Context 串号（用通道严格同步时序，零 Data Race、零 Sleep）
	pooledCtx := &FakeGinContext{}
	pooledCtx.Reset("user-A")
	started1, proceed1, rec1 := make(chan struct{}), make(chan struct{}), make(chan string, 1)
	BuggyAsyncAuditHandler(pooledCtx, started1, proceed1, rec1)
	<-started1
	// 模拟请求 A 结束，Gin 把 Context 归还池子并复用给请求 B（严格发生在 <-proceed1 之前，无竞态）
	pooledCtx.Reset("user-B")
	close(proceed1)
	buggyUser := <-rec1

	pooledCtx2 := &FakeGinContext{}
	pooledCtx2.Reset("user-A")
	started2, proceed2, rec2 := make(chan struct{}), make(chan struct{}), make(chan string, 1)
	FixedAsyncAuditHandler(pooledCtx2, started2, proceed2, rec2)
	<-started2
	pooledCtx2.Reset("user-B")
	close(proceed2)
	fixedUser := <-rec2

	// 3) 验证 HTTP 连接复用对比（通过内存 Pipe 跑真实 Go HTTP/1.1 Server 与 Transport）
	ln := newPipeListener()
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(make([]byte, 4096))
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	var newConnCount atomic.Int64
	countingDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		newConnCount.Add(1)
		return ln.DialContext(ctx, network, addr)
	}

	BuggyHTTPFetch("http://risk-svc.local/audit", countingDial, 10)
	buggyConns := newConnCount.Load()

	newConnCount.Store(0)
	FixedHTTPFetch("http://risk-svc.local/audit", countingDial, 10)
	fixedConns := newConnCount.Load()

	return Summary{
		BuggyUnauthorizedExecuted: buggyExec,
		FixedUnauthorizedExecuted: fixedExec,
		BuggyAuditRecordedUser:    buggyUser,
		FixedAuditRecordedUser:    fixedUser,
		BuggyNewTCPConns:          buggyConns,
		FixedNewTCPConns:          fixedConns,
	}
}
