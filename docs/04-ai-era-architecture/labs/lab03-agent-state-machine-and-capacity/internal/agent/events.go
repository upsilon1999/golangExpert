package agent

import (
	"context"
	"sync"
	"time"
)

// ProgressBroker 负责将异步 Agent Worker 的执行进度实时广播给 SSE 订阅端。
// 关键工程设计：
// 1. 先回放数据库已持久化的历史 Steps，再衔接实时事件流（前端断线重连零丢帧）；
// 2. 非阻塞投递（慢客户端满缓冲时丢弃实时推送而非阻塞 Worker 状态机推进）。
type ProgressBroker struct {
	mu      sync.RWMutex
	subs    map[string]map[chan ProgressEvent]struct{}
	seqByID map[string]int
}

func NewProgressBroker() *ProgressBroker {
	return &ProgressBroker{
		subs:    make(map[string]map[chan ProgressEvent]struct{}),
		seqByID: make(map[string]int),
	}
}

func (b *ProgressBroker) Publish(runID string, status RunStatus, stepNo int, typ StepType, summary string) {
	b.mu.Lock()
	b.seqByID[runID]++
	evt := ProgressEvent{
		Seq:       b.seqByID[runID],
		RunID:     runID,
		Status:    status,
		StepNo:    stepNo,
		Type:      typ,
		Summary:   summary,
		Timestamp: time.Now(),
	}
	// 复制订阅者列表后释放写锁，避免锁内执行 channel 发送
	targets := make([]chan ProgressEvent, 0, len(b.subs[runID]))
	for ch := range b.subs[runID] {
		targets = append(targets, ch)
	}
	b.mu.Unlock()

	for _, ch := range targets {
		select {
		case ch <- evt:
		default:
			// 慢客户端保护：绝不因为某个前端浏览器卡死而阻塞后台 Agent Worker！
		}
	}
}

// Subscribe 订阅指定 runID 的实时事件，返回只读通道与取消订阅函数。
// 若调用方传入 ctx，则 ctx 取消时也会自动清理订阅防 Goroutine / 内存泄漏。
func (b *ProgressBroker) Subscribe(ctx context.Context, runID string, buffer int) (<-chan ProgressEvent, func()) {
	if buffer <= 0 {
		buffer = 32
	}
	ch := make(chan ProgressEvent, buffer)

	b.mu.Lock()
	if b.subs[runID] == nil {
		b.subs[runID] = make(map[chan ProgressEvent]struct{})
	}
	b.subs[runID][ch] = struct{}{}
	b.mu.Unlock()

	var once sync.Once
	unsubscribe := func() {
		once.Do(func() {
			b.mu.Lock()
			if m, ok := b.subs[runID]; ok {
				delete(m, ch)
				if len(m) == 0 {
					delete(b.subs, runID)
				}
			}
			b.mu.Unlock()
		})
	}

	if ctx != nil {
		go func() {
			<-ctx.Done()
			unsubscribe()
		}()
	}

	return ch, unsubscribe
}

// SubscribeWithReplay 实现生产级 SSE 断线重连“先订实时 -> 再查 DB 回放历史 -> 按 StepNo 去重衔接”范式：
// 1. 先注册实时订阅，堵住“查完数据库到注册订阅之间”的事件丢帧时间窗；
// 2. 从 Store 回放 step_no > afterStepNo 的已持久化检查点；
// 3. 转发实时通道事件时自动过滤已回放过的历史步号，并监控终态或 ctx.Done() 优雅退出零泄漏。
func (b *ProgressBroker) SubscribeWithReplay(
	ctx context.Context,
	store Store,
	runID string,
	afterStepNo int,
) (<-chan ProgressEvent, error) {
	liveCh, unsub := b.Subscribe(ctx, runID, 64)

	history, err := store.ListSteps(ctx, runID)
	if err != nil {
		unsub()
		return nil, err
	}
	run, err := store.GetRun(ctx, runID)
	if err != nil {
		unsub()
		return nil, err
	}

	out := make(chan ProgressEvent, 64)
	go func() {
		defer close(out)
		defer unsub()

		maxSentStep := afterStepNo
		seq := 0
		for _, st := range history {
			if st.StepNo <= afterStepNo {
				continue
			}
			seq++
			ev := ProgressEvent{
				Seq:       seq,
				RunID:     runID,
				Status:    StatusRunning,
				StepNo:    st.StepNo,
				Type:      st.Type,
				Summary:   "replay:" + st.ToolName,
				Timestamp: st.CreatedAt,
			}
			if st.Type == StepFinalAnswer {
				ev.Status = StatusCompleted
				ev.Summary = "replay:final_answer"
			}
			select {
			case out <- ev:
				maxSentStep = st.StepNo
			case <-ctx.Done():
				return
			}
		}

		// 若历史回放时任务已进入终态，直接结束流无需继续挂起连接
		if run.Status.IsTerminal() {
			return
		}

		for {
			select {
			case <-ctx.Done():
				return
			case ev := <-liveCh:
				// 去重：已经通过 DB 历史回放发过的步骤跳过（终态通知除外）
				if ev.StepNo > 0 && ev.StepNo <= maxSentStep && !ev.Status.IsTerminal() {
					continue
				}
				if ev.StepNo > maxSentStep {
					maxSentStep = ev.StepNo
				}
				select {
				case out <- ev:
				case <-ctx.Done():
					return
				}
				if ev.Status.IsTerminal() {
					return
				}
			}
		}
	}()

	return out, nil
}

