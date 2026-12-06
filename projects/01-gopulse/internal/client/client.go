package client

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// Config 定义 HTTP 客户端及其底层连接池调优参数。
// 之所以单独抽象结构体，是为了让调用方既能使用生产级默认调优参数，
// 也能在性能对比实验中显式关闭 Keep-Alive 或 Body 排空以观察吞吐劣化。
type Config struct {
	// Timeout 控制单次请求（含建连、发请求、读完响应体）的超时上限。
	Timeout time.Duration
	// MaxIdleConns 控制跨所有主机的最大空闲长连接总数。
	MaxIdleConns int
	// MaxIdleConnsPerHost 控制单个目标主机允许保留的最大空闲长连接数。
	// Go 标准库 http.DefaultTransport 的默认值仅为 2，高并发压测单一目标时会引发大量重复建连与 TIME_WAIT。
	MaxIdleConnsPerHost int
	// MaxConnsPerHost 限制对单个目标主机的最大并发连接总数，0 表示不设额外上限（由 Worker 并发数天然约束）。
	MaxConnsPerHost int
	// IdleConnTimeout 空闲连接在连接池中存活的最长时间。
	IdleConnTimeout time.Duration
	// DisableKeepAlives 若为 true，则强制每次请求后关闭底层 TCP 连接（仅用于对比实验）。
	DisableKeepAlives bool
	// DrainBody 控制关闭 resp.Body 前是否通过 io.Copy(io.Discard, resp.Body) 排空响应体。
	// Go net/http 要求响应体读到 EOF 才会把底层 TCP 连接归还到空闲连接池，否则会直接销毁连接。
	DrainBody bool
}

// DefaultConfig 根据目标并发度返回经过生产调优的客户端配置。
func DefaultConfig(concurrency int) Config {
	if concurrency <= 0 {
		concurrency = 1
	}
	// 让单主机空闲连接上限至少覆盖当前并发数（且保底 100），
	// 避免并发 Goroutine 复用连接时因空闲池过小而频繁重建 TCP 连接。
	maxIdlePerHost := concurrency
	if maxIdlePerHost < 100 {
		maxIdlePerHost = 100
	}
	return Config{
		Timeout:             5 * time.Second,
		MaxIdleConns:        maxIdlePerHost * 2,
		MaxIdleConnsPerHost: maxIdlePerHost,
		MaxConnsPerHost:     0,
		IdleConnTimeout:     90 * time.Second,
		DisableKeepAlives:   false,
		DrainBody:           true,
	}
}

// RequestSpec 描述一次待发送的 HTTP 请求模板（不可变值，可安全在多 Worker 间共享）。
type RequestSpec struct {
	Method  string
	URL     string
	Headers http.Header
	Body    []byte
}

// Outcome 表示单次 HTTP 请求的执行结果。
type Outcome struct {
	StatusCode int
	BytesRead  int64
	Latency    time.Duration
	Err        error
}

// Client 封装经过连接池调优的 *http.Client。
// 在 Go 中，*http.Client 和底层 *http.Transport 均是并发安全的，应当在所有 Worker 间全局复用，
// 绝不能在每次请求或每个 Goroutine 中重复创建。
type Client struct {
	httpClient *http.Client
	transport  *http.Transport
	timeout    time.Duration
	drainBody  bool
}

// New 根据配置创建可并发复用的 HTTP 客户端。
func New(cfg Config) *Client {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 5 * time.Second
	}
	if cfg.IdleConnTimeout <= 0 {
		cfg.IdleConnTimeout = 90 * time.Second
	}
	if cfg.MaxIdleConnsPerHost <= 0 {
		cfg.MaxIdleConnsPerHost = 2
	}
	if cfg.MaxIdleConns < cfg.MaxIdleConnsPerHost {
		cfg.MaxIdleConns = cfg.MaxIdleConnsPerHost
	}

	dialer := &net.Dialer{
		Timeout:   minDuration(cfg.Timeout, 5*time.Second),
		KeepAlive: 30 * time.Second,
	}

	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          cfg.MaxIdleConns,
		MaxIdleConnsPerHost:   cfg.MaxIdleConnsPerHost,
		MaxConnsPerHost:       cfg.MaxConnsPerHost,
		IdleConnTimeout:       cfg.IdleConnTimeout,
		TLSHandshakeTimeout:   minDuration(cfg.Timeout, 5*time.Second),
		ExpectContinueTimeout: 1 * time.Second,
		DisableKeepAlives:     cfg.DisableKeepAlives,
	}

	return &Client{
		// 注意：这里故意不在 http.Client.Timeout 上硬编码超时，而是在 Do() 中用 context.WithTimeout
		// 精确控制单次请求超时，使其能与父级 ctx（例如 Ctrl+C 或 -d 持续时长结束）优雅叠加取紧。
		httpClient: &http.Client{
			Transport: transport,
		},
		transport: transport,
		timeout:   cfg.Timeout,
		drainBody: cfg.DrainBody,
	}
}

// Do 执行单次 HTTP 请求并测量端到端延迟（从发起请求到读完响应体）。
func (c *Client) Do(ctx context.Context, spec RequestSpec) Outcome {
	reqCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	method := spec.Method
	if method == "" {
		method = http.MethodGet
	}

	var bodyReader io.Reader
	if len(spec.Body) > 0 {
		// 每次请求构造独立的 bytes.Reader，避免多个并发 Worker 共享同一个带读取偏移量的 Reader 引发数据竞态。
		bodyReader = bytes.NewReader(spec.Body)
	}

	req, err := http.NewRequestWithContext(reqCtx, method, spec.URL, bodyReader)
	if err != nil {
		return Outcome{Err: fmt.Errorf("create request: %w", err)}
	}

	// 复制自定义请求头；若用户指定了 Host 请求头，Go net/http 要求写入 req.Host 字段才能真正生效。
	for k, vals := range spec.Headers {
		if strings.EqualFold(k, "Host") && len(vals) > 0 {
			req.Host = vals[0]
			continue
		}
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", "GoPulse/1.0")
	}

	start := time.Now()
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return Outcome{
			Latency: time.Since(start),
			Err:     err,
		}
	}
	defer resp.Body.Close()

	var bytesRead int64
	if c.drainBody {
		// 关键生产铁律：即使不关心响应内容，也必须将 resp.Body 读到 EOF 后再 Close，
		// 否则 net/http 的 persistConn 无法确认流边界，会直接关闭 TCP 连接，导致 Keep-Alive 失效。
		n, copyErr := io.Copy(io.Discard, resp.Body)
		bytesRead = n
		if copyErr != nil {
			return Outcome{
				StatusCode: resp.StatusCode,
				BytesRead:  bytesRead,
				Latency:    time.Since(start),
				Err:        fmt.Errorf("read response body: %w", copyErr),
			}
		}
	}

	return Outcome{
		StatusCode: resp.StatusCode,
		BytesRead:  bytesRead,
		Latency:    time.Since(start),
	}
}

// CloseIdleConnections 主动关闭连接池中的空闲长连接，便于压测或巡检结束时释放底层文件描述符与读取协程。
func (c *Client) CloseIdleConnections() {
	if c.transport != nil {
		c.transport.CloseIdleConnections()
	}
}

func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}
