package gateway

import (
	"context"
	"sync"
	"sync/atomic"
)

// AsyncBillingLedger 演示流式代理后的“非阻塞异步计费账本”模式：
// 1. 绝不在 SSE 主协程中同步写 PostgreSQL（避免 DB 抖动拖垮实时吐字与连接池）；
// 2. 通过有界缓冲 Channel 解耦写入，并按 RequestID 幂等去重；
// 3. 进程优雅停机时，Close() 等待内存队列全部刷盘完毕再退出，不丢账单！
type AsyncBillingLedger struct {
	ch       chan BillingRecord
	wg       sync.WaitGroup
	closeMu  sync.RWMutex
	closed   bool
	mu       sync.Mutex
	records  []BillingRecord
	seenReq  map[string]struct{}
	dropped  atomic.Int64
}

// NewAsyncBillingLedger 启动后台落账 Worker。
func NewAsyncBillingLedger(bufferSize int) *AsyncBillingLedger {
	if bufferSize <= 0 {
		bufferSize = 256
	}
	l := &AsyncBillingLedger{
		ch:      make(chan BillingRecord, bufferSize),
		seenReq: make(map[string]struct{}),
	}
	l.wg.Add(1)
	go l.consumeLoop()
	return l
}

func (l *AsyncBillingLedger) consumeLoop() {
	defer l.wg.Done()
	for rec := range l.ch {
		l.mu.Lock()
		// 生产级幂等去重：等价于 PostgreSQL 的 UNIQUE(request_id) ON CONFLICT DO NOTHING。
		if _, dup := l.seenReq[rec.RequestID]; !dup {
			l.seenReq[rec.RequestID] = struct{}{}
			l.records = append(l.records, rec)
		}
		l.mu.Unlock()
	}
}

// Enqueue 非阻塞投递一条计费事件。
// 使用 RLock 防止与 Close() 并发触发 "send on closed channel" panic；
// 若队列已满，宁可告警计数并降级写本地 WAL，也绝不能无限阻塞 SSE 协程。
func (l *AsyncBillingLedger) Enqueue(rec BillingRecord) bool {
	l.closeMu.RLock()
	defer l.closeMu.RUnlock()
	if l.closed {
		l.dropped.Add(1)
		return false
	}
	select {
	case l.ch <- rec:
		return true
	default:
		l.dropped.Add(1)
		return false
	}
}

// Close 关闭入队通道并等待后台 Worker 将缓冲区内全部账单处理完毕（优雅停机必备）。
func (l *AsyncBillingLedger) Close(ctx context.Context) error {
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

// Records 返回当前已落账的拷贝快照，方便测试与 Demo 审计。
func (l *AsyncBillingLedger) Records() []BillingRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	cp := make([]BillingRecord, len(l.records))
	copy(cp, l.records)
	return cp
}

// DroppedCount 返回因缓冲满而丢弃的事件数（生产中应作为 P0 告警指标）。
func (l *AsyncBillingLedger) DroppedCount() int64 {
	return l.dropped.Load()
}
