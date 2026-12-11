package queue

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/golangExpert/aethergate/internal/domain"
	"github.com/google/uuid"
)

// MemoryQueue 是与 RedisStreamQueue 语义完全一致的并发安全内存作业队列：
//   - 支持 critical/default/low 优先级出队；
//   - 支持 UniqueKey 防重 TTL；
//   - 支持失败重试与死信留痕；
//   - 支撑零 Docker memory 模式与 -race 全量单元测试。
type MemoryQueue struct {
	mu      sync.Mutex
	notify  chan struct{}
	queues  map[domain.TaskPriority][]domain.TaskEnvelope
	unique  map[string]time.Time
	dlq     []domain.TaskEnvelope
	inflight map[domain.TaskPriority]int64
	log     *slog.Logger
}

var _ domain.TaskQueue = (*MemoryQueue)(nil)

func NewMemoryQueue(log *slog.Logger) *MemoryQueue {
	if log == nil {
		log = slog.Default()
	}
	return &MemoryQueue{
		notify: make(chan struct{}, 1),
		queues: map[domain.TaskPriority][]domain.TaskEnvelope{
			domain.PriorityCritical: nil,
			domain.PriorityDefault:  nil,
			domain.PriorityLow:      nil,
		},
		unique:   make(map[string]time.Time),
		inflight: make(map[domain.TaskPriority]int64),
		log:      log,
	}
}

func (q *MemoryQueue) Enqueue(_ context.Context, env domain.TaskEnvelope, uniqueTTL time.Duration) (bool, error) {
	if env.ID == "" {
		env.ID = "task-" + uuid.NewString()[:12]
	}
	if env.Priority == "" {
		env.Priority = domain.PriorityDefault
	}
	if env.MaxRetries <= 0 {
		env.MaxRetries = 3
	}
	if env.EnqueuedAt.IsZero() {
		env.EnqueuedAt = time.Now().UTC()
	}

	q.mu.Lock()
	now := time.Now()
	if env.UniqueKey != "" && uniqueTTL > 0 {
		if exp, ok := q.unique[env.UniqueKey]; ok && now.Before(exp) {
			q.mu.Unlock()
			return false, nil
		}
		q.unique[env.UniqueKey] = now.Add(uniqueTTL)
	}
	q.queues[env.Priority] = append(q.queues[env.Priority], env)
	q.mu.Unlock()

	select {
	case q.notify <- struct{}{}:
	default:
	}
	return true, nil
}

func (q *MemoryQueue) Stats(_ context.Context) (domain.QueueStats, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return domain.QueueStats{
		Backend: "memory",
		PendingByPrio: map[string]int64{
			string(domain.PriorityCritical): int64(len(q.queues[domain.PriorityCritical])),
			string(domain.PriorityDefault):  int64(len(q.queues[domain.PriorityDefault])),
			string(domain.PriorityLow):      int64(len(q.queues[domain.PriorityLow])),
		},
		PELByPrio: map[string]int64{
			string(domain.PriorityCritical): q.inflight[domain.PriorityCritical],
			string(domain.PriorityDefault):  q.inflight[domain.PriorityDefault],
			string(domain.PriorityLow):      q.inflight[domain.PriorityLow],
		},
		DLQDepth: int64(len(q.dlq)),
	}, nil
}

func (q *MemoryQueue) DLQItems() []domain.TaskEnvelope {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]domain.TaskEnvelope, len(q.dlq))
	copy(out, q.dlq)
	return out
}

func (q *MemoryQueue) popLocked() (domain.TaskEnvelope, bool) {
	for _, prio := range []domain.TaskPriority{domain.PriorityCritical, domain.PriorityDefault, domain.PriorityLow} {
		list := q.queues[prio]
		if len(list) > 0 {
			env := list[0]
			q.queues[prio] = list[1:]
			q.inflight[prio]++
			return env, true
		}
	}
	return domain.TaskEnvelope{}, false
}

// RunConsumer 启动多协程消费内存队列，直到 ctx 取消并等待在途任务完成。
func (q *MemoryQueue) RunConsumer(ctx context.Context, concurrency int, handler domain.TaskHandler) error {
	if concurrency <= 0 {
		concurrency = 2
	}
	var wg sync.WaitGroup
	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				q.mu.Lock()
				env, ok := q.popLocked()
				q.mu.Unlock()

				if !ok {
					select {
					case <-ctx.Done():
						return
					case <-q.notify:
						continue
					case <-time.After(50 * time.Millisecond):
						continue
					}
				}

				err := handler(ctx, env)

				q.mu.Lock()
				q.inflight[env.Priority]--
				if err == nil {
					if env.UniqueKey != "" {
						delete(q.unique, env.UniqueKey)
					}
					q.mu.Unlock()
					continue
				}
				if ctx.Err() != nil {
					q.mu.Unlock()
					return
				}
				env.Attempt++
				if env.Attempt < env.MaxRetries {
					q.queues[env.Priority] = append(q.queues[env.Priority], env)
					q.mu.Unlock()
					select {
					case q.notify <- struct{}{}:
					default:
					}
					continue
				}
				if env.UniqueKey != "" {
					delete(q.unique, env.UniqueKey)
				}
				q.dlq = append(q.dlq, env)
				q.mu.Unlock()
				q.log.Warn("memory queue task moved to DLQ", "task_id", env.ID, "type", env.Type, "err", err)
			}
		}()
	}

	<-ctx.Done()
	wg.Wait()
	return nil
}

// =============================================================================
// MemoryProgressNotifier：零 Docker 内存模式与单测用实时进度通知总线
// =============================================================================

type MemoryProgressNotifier struct {
	mu   sync.RWMutex
	subs map[string]map[chan domain.AgentProgressNotice]struct{}
}

var _ domain.ProgressNotifier = (*MemoryProgressNotifier)(nil)

func NewMemoryProgressNotifier() *MemoryProgressNotifier {
	return &MemoryProgressNotifier{
		subs: make(map[string]map[chan domain.AgentProgressNotice]struct{}),
	}
}

func (n *MemoryProgressNotifier) Publish(_ context.Context, notice domain.AgentProgressNotice) error {
	n.mu.RLock()
	defer n.mu.RUnlock()
	for ch := range n.subs[notice.RunID] {
		select {
		case ch <- notice:
		default:
		}
	}
	return nil
}

func (n *MemoryProgressNotifier) Subscribe(_ context.Context, runID string) (<-chan domain.AgentProgressNotice, func()) {
	ch := make(chan domain.AgentProgressNotice, 32)
	n.mu.Lock()
	if n.subs[runID] == nil {
		n.subs[runID] = make(map[chan domain.AgentProgressNotice]struct{})
	}
	n.subs[runID][ch] = struct{}{}
	n.mu.Unlock()

	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			n.mu.Lock()
			if set, ok := n.subs[runID]; ok {
				delete(set, ch)
				if len(set) == 0 {
					delete(n.subs, runID)
				}
			}
			n.mu.Unlock()
			close(ch)
		})
	}
	return ch, cleanup
}
