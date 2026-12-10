package billing

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/golangExpert/aethergate/internal/domain"
	"github.com/golangExpert/aethergate/internal/telemetry"
)

// AsyncLedger 是生产级“非阻塞异步计费账本”：
//  1. 绝不在 SSE 主协程中同步写 PostgreSQL（避免 DB 抖动拖垮实时流与耗尽连接池）；
//  2. 使用有界 Channel + 微批聚合（batchSize 或 flushInterval 触发）显著降低 DB 写入放大；
//  3. Enqueue/Close 通过 sync.RWMutex 协调，彻底杜绝并发关闭时的 "send on closed channel" panic；
//  4. 优雅停机调用 Close(ctx) 时，完整排空缓冲区所有未落盘账单后再返回！
type AsyncLedger struct {
	repo          domain.UsageRepository
	metrics       *telemetry.Metrics
	log           *slog.Logger
	batchSize     int
	flushInterval time.Duration

	ch      chan domain.UsageRecord
	wg      sync.WaitGroup
	closeMu sync.RWMutex
	closed  bool

	flushed atomic.Int64
	dropped atomic.Int64
}

var _ domain.BillingRecorder = (*AsyncLedger)(nil)

func NewAsyncLedger(
	repo domain.UsageRepository,
	metrics *telemetry.Metrics,
	log *slog.Logger,
	bufferSize, batchSize int,
	flushInterval time.Duration,
) *AsyncLedger {
	if bufferSize <= 0 {
		bufferSize = 1024
	}
	if batchSize <= 0 {
		batchSize = 32
	}
	if flushInterval <= 0 {
		flushInterval = 500 * time.Millisecond
	}
	if log == nil {
		log = slog.Default()
	}

	l := &AsyncLedger{
		repo:          repo,
		metrics:       metrics,
		log:           log,
		batchSize:     batchSize,
		flushInterval: flushInterval,
		ch:            make(chan domain.UsageRecord, bufferSize),
	}
	l.wg.Add(1)
	go l.runLoop()
	return l
}

// Enqueue 非阻塞投递一条计费记录。队列满时宁可记录 P0 丢弃告警指标，也绝不阻塞 SSE 协程。
func (l *AsyncLedger) Enqueue(rec domain.UsageRecord) bool {
	l.closeMu.RLock()
	defer l.closeMu.RUnlock()
	if l.closed {
		l.dropped.Add(1)
		if l.metrics != nil {
			l.metrics.BillingDroppedTotal.Inc()
		}
		return false
	}

	select {
	case l.ch <- rec:
		if l.metrics != nil {
			l.metrics.BillingQueueDepth.Set(float64(len(l.ch)))
		}
		return true
	default:
		l.dropped.Add(1)
		if l.metrics != nil {
			l.metrics.BillingDroppedTotal.Inc()
		}
		l.log.Error("billing queue full, dropping usage record", "request_id", rec.RequestID, "tenant_id", rec.TenantID)
		return false
	}
}

func (l *AsyncLedger) runLoop() {
	defer l.wg.Done()

	ticker := time.NewTicker(l.flushInterval)
	defer ticker.Stop()

	batch := make([]domain.UsageRecord, 0, l.batchSize)

	flush := func() {
		if len(batch) == 0 {
			return
		}
		l.persistWithRetry(batch)
		batch = batch[:0]
		if l.metrics != nil {
			l.metrics.BillingQueueDepth.Set(float64(len(l.ch)))
		}
	}

	for {
		select {
		case rec, ok := <-l.ch:
			if !ok {
				// 通道关闭：把最后一批残留记录全部刷盘后安全退出
				flush()
				return
			}
			batch = append(batch, rec)
			if len(batch) >= l.batchSize {
				flush()
			}
		case <-ticker.C:
			flush()
		}
	}
}

func (l *AsyncLedger) persistWithRetry(records []domain.UsageRecord) {
	if l.repo == nil || len(records) == 0 {
		return
	}
	backoff := 50 * time.Millisecond
	for attempt := 1; attempt <= 3; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		err := l.repo.InsertUsageBatch(ctx, records)
		cancel()
		if err == nil {
			l.flushed.Add(int64(len(records)))
			if l.metrics != nil {
				l.metrics.BillingFlushedTotal.Add(float64(len(records)))
			}
			return
		}
		l.log.Warn("persist billing batch failed, retrying",
			"attempt", attempt,
			"batch_size", len(records),
			"err", err,
		)
		time.Sleep(backoff)
		backoff *= 2
	}
	l.dropped.Add(int64(len(records)))
	if l.metrics != nil {
		l.metrics.BillingDroppedTotal.Add(float64(len(records)))
	}
	l.log.Error("billing batch permanently failed after retries", "batch_size", len(records))
}

// Close 关闭入队通道并等待后台协程将内存缓冲区内所有账单刷盘完毕。
// 优雅停机铁律：必须在 httpSrv.Shutdown() 完成之后再调用 Close()！
func (l *AsyncLedger) Close(ctx context.Context) error {
	l.closeMu.Lock()
	if !l.closed {
		l.closed = true
		close(l.ch)
	}
	l.closeMu.Unlock()

	done := make(chan struct{})
	go func() {
		l.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *AsyncLedger) FlushedCount() int64 { return l.flushed.Load() }
func (l *AsyncLedger) DroppedCount() int64 { return l.dropped.Load() }
