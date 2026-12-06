package metrics

import (
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// defaultMaxLatencySamples 控制单次压测在内存中保留的延迟样本上限。
	// 当总请求数 <= 200,000 时计算 100% 精确分位数；超过上限后自动切换为蓄水池采样（Reservoir Sampling），
	// 将样本切片内存严格封顶在 ~1.6MB，避免长时压测把压测机自身打到 OOM。
	defaultMaxLatencySamples = 200_000
)

// Result 表示单次压测请求的采集记录。
// 通过 ResultPool（底层 sync.Pool）在 Worker 与 Aggregator 之间流转复用，
// 降低高 QPS 下每秒数万次指针对象堆分配带来的 GC 扫描压力。
type Result struct {
	Latency    time.Duration
	StatusCode int
	BytesRead  int64
	Err        error
	ErrKind    string
}

// Reset 清空全部字段为零值。
// 使用 sync.Pool 的铁律：归还对象前必须彻底 Reset，否则下次 Acquire 会读到上一次请求的脏数据（尤其 Err 指针还会阻止旧错误对象被 GC 回收）。
func (r *Result) Reset() {
	r.Latency = 0
	r.StatusCode = 0
	r.BytesRead = 0
	r.Err = nil
	r.ErrKind = ""
}

// ResultPool 封装 Result 对象复用池。
// 支持通过 usePool=false 关闭复用，以便在 Benchmark 与 pprof 对比实验中直观验证 sync.Pool 的收益与代价。
type ResultPool struct {
	usePool bool
	pool    sync.Pool
}

// NewResultPool 创建 Result 对象池。
func NewResultPool(usePool bool) *ResultPool {
	return &ResultPool{
		usePool: usePool,
		pool: sync.Pool{
			New: func() any {
				return &Result{}
			},
		},
	}
}

// Acquire 获取一个干净的 *Result。
func (p *ResultPool) Acquire() *Result {
	if p == nil || !p.usePool {
		return &Result{}
	}
	res := p.pool.Get().(*Result)
	res.Reset()
	return res
}

// Release 归还 *Result。
// 所有权转移契约：调用 Release(r) 后，调用方绝不可再读取或写入 r 的任何字段，否则将引发严重的数据竞态！
func (p *ResultPool) Release(r *Result) {
	if p == nil || !p.usePool || r == nil {
		return
	}
	r.Reset()
	p.pool.Put(r)
}

// Bucket 表示延迟分布直方图的一个统计区间。
type Bucket struct {
	Label string `json:"label"`
	Count int64  `json:"count"`
}

var histogramBounds = []struct {
	label string
	upper time.Duration
}{
	{label: "< 10ms", upper: 10 * time.Millisecond},
	{label: "10ms - 50ms", upper: 50 * time.Millisecond},
	{label: "50ms - 100ms", upper: 100 * time.Millisecond},
	{label: "100ms - 500ms", upper: 500 * time.Millisecond},
	{label: "500ms - 1s", upper: 1 * time.Second},
	{label: ">= 1s", upper: 0}, // 0 表示无穷大兜底桶
}

// Summary 是压测统计的只读快照，可用于终端表格展示或 JSON 序列化。
type Summary struct {
	TargetURL        string           `json:"target_url"`
	Method           string           `json:"method"`
	Concurrency      int              `json:"concurrency"`
	Interrupted      bool             `json:"interrupted"`
	Duration         time.Duration    `json:"duration_ns"`
	DurationSec      float64          `json:"duration_sec"`
	TotalRequests    int64            `json:"total_requests"`
	SuccessRequests  int64            `json:"success_requests"`
	HTTPFailRequests int64            `json:"http_fail_requests"`
	TransportErrors  int64            `json:"transport_errors"`
	SuccessRatePct   float64          `json:"success_rate_pct"`
	RPS              float64          `json:"rps"`
	TotalBytes       int64            `json:"total_bytes"`
	ThroughputKBps   float64          `json:"throughput_kbps"`
	MinLatency       time.Duration    `json:"min_latency_ns"`
	MeanLatency      time.Duration    `json:"mean_latency_ns"`
	P50Latency       time.Duration    `json:"p50_latency_ns"`
	P90Latency       time.Duration    `json:"p90_latency_ns"`
	P95Latency       time.Duration    `json:"p95_latency_ns"`
	P99Latency       time.Duration    `json:"p99_latency_ns"`
	MaxLatency       time.Duration    `json:"max_latency_ns"`
	Sampled          bool             `json:"latency_sampled"`
	StatusCodes      map[int]int64    `json:"status_codes"`
	ErrorKinds       map[string]int64 `json:"error_kinds"`
	Histogram        []Bucket         `json:"histogram"`
}

// Collector 负责并发安全地聚合所有压测请求结果并计算延迟分位数与错误分布。
type Collector struct {
	mu               sync.Mutex
	maxSamples       int
	totalRequests    int64
	successRequests  int64
	httpFailRequests int64
	transportErrors  int64
	totalBytes       int64
	totalLatencyNS   int64
	minLatency       time.Duration
	maxLatency       time.Duration
	latencies        []time.Duration
	sampled          bool
	statusCodes      map[int]int64
	errorKinds       map[string]int64
	histogramCounts  []int64
	rng              *rand.Rand
}

// NewCollector 创建一个统计聚合器。maxSamples <= 0 时使用默认 200,000 上限。
func NewCollector(maxSamples int) *Collector {
	if maxSamples <= 0 {
		maxSamples = defaultMaxLatencySamples
	}
	return &Collector{
		maxSamples:      maxSamples,
		latencies:       make([]time.Duration, 0, min(maxSamples, 4096)),
		statusCodes:     make(map[int]int64, 8),
		errorKinds:      make(map[string]int64, 8),
		histogramCounts: make([]int64, len(histogramBounds)),
		// 使用固定种子的局部 RNG 实现可复现蓄水池采样，避免全局锁竞争。
		rng: rand.New(rand.NewPCG(42, 1024)),
	}
}

// Record 记录单条请求结果。
func (c *Collector) Record(r *Result) {
	if r == nil {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.totalRequests++
	c.totalBytes += r.BytesRead

	if r.Err != nil {
		c.transportErrors++
		kind := r.ErrKind
		if kind == "" {
			kind = ClassifyError(r.Err)
		}
		c.errorKinds[kind]++
	} else {
		c.statusCodes[r.StatusCode]++
		if r.StatusCode >= 200 && r.StatusCode < 400 {
			c.successRequests++
		} else {
			c.httpFailRequests++
		}
	}

	lat := r.Latency
	if lat < 0 {
		lat = 0
	}
	c.totalLatencyNS += int64(lat)
	if c.totalRequests == 1 || lat < c.minLatency {
		c.minLatency = lat
	}
	if lat > c.maxLatency {
		c.maxLatency = lat
	}

	c.recordHistogramLocked(lat)
	c.recordSampleLocked(lat)
}

func (c *Collector) recordHistogramLocked(lat time.Duration) {
	for i, b := range histogramBounds {
		if b.upper == 0 || lat < b.upper {
			c.histogramCounts[i]++
			return
		}
	}
}

func (c *Collector) recordSampleLocked(lat time.Duration) {
	if len(c.latencies) < c.maxSamples {
		c.latencies = append(c.latencies, lat)
		return
	}
	// Algorithm R 蓄水池采样：保证每个样本被保留的概率严格相等，同时锁死最大内存占用。
	c.sampled = true
	idx := c.rng.Int64N(c.totalRequests)
	if idx < int64(c.maxSamples) {
		c.latencies[idx] = lat
	}
}

// Snapshot 生成当前时刻的统计摘要（深拷贝内部 map 与切片，不与写入路径发生竞态）。
func (c *Collector) Snapshot(targetURL, method string, concurrency int, elapsed time.Duration, interrupted bool) Summary {
	c.mu.Lock()
	total := c.totalRequests
	success := c.successRequests
	httpFail := c.httpFailRequests
	transportErr := c.transportErrors
	totalBytes := c.totalBytes
	totalLatNS := c.totalLatencyNS
	minLat := c.minLatency
	maxLat := c.maxLatency
	sampled := c.sampled

	latCopy := make([]time.Duration, len(c.latencies))
	copy(latCopy, c.latencies)

	statusCopy := make(map[int]int64, len(c.statusCodes))
	for k, v := range c.statusCodes {
		statusCopy[k] = v
	}
	errCopy := make(map[string]int64, len(c.errorKinds))
	for k, v := range c.errorKinds {
		errCopy[k] = v
	}
	hist := make([]Bucket, len(histogramBounds))
	for i, b := range histogramBounds {
		hist[i] = Bucket{
			Label: b.label,
			Count: c.histogramCounts[i],
		}
	}
	c.mu.Unlock()

	if elapsed <= 0 {
		elapsed = time.Nanosecond
	}
	elapsedSec := elapsed.Seconds()

	s := Summary{
		TargetURL:        targetURL,
		Method:           method,
		Concurrency:      concurrency,
		Interrupted:      interrupted,
		Duration:         elapsed,
		DurationSec:      elapsedSec,
		TotalRequests:    total,
		SuccessRequests:  success,
		HTTPFailRequests: httpFail,
		TransportErrors:  transportErr,
		TotalBytes:       totalBytes,
		RPS:              float64(total) / elapsedSec,
		ThroughputKBps:   (float64(totalBytes) / 1024.0) / elapsedSec,
		MinLatency:       minLat,
		MaxLatency:       maxLat,
		Sampled:          sampled,
		StatusCodes:      statusCopy,
		ErrorKinds:       errCopy,
		Histogram:        hist,
	}

	if total > 0 {
		s.SuccessRatePct = float64(success) * 100.0 / float64(total)
		s.MeanLatency = time.Duration(totalLatNS / total)
	}

	if len(latCopy) > 0 {
		slices.Sort(latCopy)
		s.P50Latency = percentile(latCopy, 0.50)
		s.P90Latency = percentile(latCopy, 0.90)
		s.P95Latency = percentile(latCopy, 0.95)
		s.P99Latency = percentile(latCopy, 0.99)
	}

	return s
}

// percentile 使用最近秩法（Nearest-Rank）从已排序切片中计算分位数。
// 例如 100 个样本时，P99 取第 99 个样本（下标 98），代表 99% 的请求延迟不超过该值。
func percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	if p <= 0 {
		return sorted[0]
	}
	if p >= 1 {
		return sorted[len(sorted)-1]
	}
	idx := int(float64(len(sorted)-1) * p)
	return sorted[idx]
}

// ClassifyError 使用 Go 标准 errors.Is / errors.As 将底层网络错误归类为可读标签。
func ClassifyError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return "eof"
	}

	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return "dns_error"
	}

	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "timeout"
	}

	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "connection refused"):
		return "connection_refused"
	case strings.Contains(msg, "connection reset"):
		return "connection_reset"
	case strings.Contains(msg, "too many open files"):
		return "too_many_open_files"
	case strings.Contains(msg, "only one usage of each socket address"),
		strings.Contains(msg, "cannot assign requested address"):
		return "ephemeral_port_exhausted"
	default:
		return "transport_error"
	}
}
