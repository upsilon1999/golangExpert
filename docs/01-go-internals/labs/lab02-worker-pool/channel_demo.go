package main

import (
	"fmt"
	"time"
)

// DemoUnbufferedHandshake 演示无缓冲 Channel 的“接力棒面对面握手”同步特性：
// 发送方必须等到接收方真正接走数据后，才能继续往下执行。
func DemoUnbufferedHandshake() []string {
	ch := make(chan string) // 无缓冲（容量=0）
	ack := make(chan struct{})
	events := make([]string, 0, 4)

	go func() {
		// 发送方尝试交接数据：在主协程执行 <-ch 之前会一直阻塞在此
		ch <- "接力棒-A"
		// 只有当主协程接走数据后，才会解除阻塞并通知 ack
		close(ack)
	}()

	// 稍微延迟一点，让发送方先进入等待状态
	time.Sleep(20 * time.Millisecond)
	events = append(events, "receiver: 准备接棒")
	msg := <-ch
	events = append(events, fmt.Sprintf("receiver: 收到 %s", msg))
	<-ack
	events = append(events, "sender: 握手确认已完成")
	return events
}

// DemoBufferedQueue 演示有缓冲 Channel 的队列特性，以及“关闭后仍可把残留数据读完”的规则。
func DemoBufferedQueue() (drained []int, closedVal int, closedOK bool) {
	ch := make(chan int, 3) // 容量 3：连续写入 3 个元素完全不会阻塞
	ch <- 10
	ch <- 20
	ch <- 30
	close(ch) // 遵循“谁写谁关”：写完立刻关闭，告知下游不会再有新数据

	// for range 会自动按 FIFO 顺序读完缓冲里残留的 10, 20, 30，然后自动退出循环
	for v := range ch {
		drained = append(drained, v)
	}

	// 已关闭且读空的通道再次读取：绝不阻塞，直接返回类型零值与 ok=false
	closedVal, closedOK = <-ch
	return drained, closedVal, closedOK
}

// WaitWithTimeout 演示 select + time.NewTimer 实现精准超时控制。
// 注意：上游传入的 resCh 建议带容量 1 的缓冲，避免超时后发送协程因无人读取而泄漏。
func WaitWithTimeout[T any](resCh <-chan T, timeout time.Duration) (T, error) {
	var zero T
	timer := time.NewTimer(timeout)
	defer timer.Stop() // 若 resCh 提前返回，立即释放底层定时器

	select {
	case v, ok := <-resCh:
		if !ok {
			return zero, fmt.Errorf("result channel closed before delivering value")
		}
		return v, nil
	case <-timer.C:
		return zero, fmt.Errorf("operation timed out after %v", timeout)
	}
}

// TryEnqueue 演示 select + default 实现非阻塞入队（高并发接口常见的快速失败/降级保护）。
// 当队列已满时立即返回 false，而不是阻塞调用方。
func TryEnqueue[T any](ch chan<- T, item T) bool {
	select {
	case ch <- item:
		return true
	default:
		return false
	}
}

// MergeTwoChannelsUntilClosed 演示 select 高级技巧：
// 当任意一个输入通道关闭时，将其变量置为 nil 以动态禁用该 case 分支，避免 CPU 空转死循环！
func MergeTwoChannelsUntilClosed[T any](chA, chB <-chan T) []T {
	merged := make([]T, 0)
	for chA != nil || chB != nil {
		select {
		case v, ok := <-chA:
			if !ok {
				chA = nil // 置 nil 后，后续 select 自动忽略此分支
				continue
			}
			merged = append(merged, v)
		case v, ok := <-chB:
			if !ok {
				chB = nil
				continue
			}
			merged = append(merged, v)
		}
	}
	return merged
}

// TriggerClassicDeadlock 故意触发最经典的单协程无缓冲 Channel 死锁，供初学者亲眼观察运行时报错。
// 仅在显式设置环境变量 DEMO_DEADLOCK=1 时调用。
func TriggerClassicDeadlock() {
	fmt.Println("即将触发经典无缓冲 Channel 死锁（请观察下方 Go 运行时报错与行号）...")
	ch := make(chan int)
	ch <- 42 // 💥 主协程在此等待接收者，但整个进程没有第二个 Goroutine -> fatal error: all goroutines are asleep - deadlock!
	fmt.Println(<-ch)
}
