package main

import "sync"

// Generator 将静态切片转化为支持随时取消（done）的流式只读通道。
func Generator[T any](done <-chan struct{}, items ...T) <-chan T {
	out := make(chan T)
	go func() {
		defer close(out)
		for _, item := range items {
			select {
			case <-done:
				return
			case out <- item:
			}
		}
	}()
	return out
}

// OrDone 把只读通道 c 封装成可响应 done 广播关闭的新通道，
// 让下游可以用简洁的 `for v := range OrDone(done, c)` 替代冗长的双重 select 样板代码。
func OrDone[T any](done <-chan struct{}, in <-chan T) <-chan T {
	valStream := make(chan T)
	go func() {
		defer close(valStream)
		for {
			select {
			case <-done:
				return
			case v, ok := <-in:
				if !ok {
					return
				}
				// 转发到下游时也必须监听 <-done，防止下游提前退出导致本协程永久阻塞泄漏
				select {
				case valStream <- v:
				case <-done:
					return
				}
			}
		}
	}()
	return valStream
}

// FilterStage 流水线过滤阶段：仅放行满足 predicate(v) == true 的元素。
func FilterStage[T any](done <-chan struct{}, in <-chan T, predicate func(T) bool) <-chan T {
	out := make(chan T)
	go func() {
		defer close(out)
		for v := range OrDone(done, in) {
			if !predicate(v) {
				continue
			}
			select {
			case <-done:
				return
			case out <- v:
			}
		}
	}()
	return out
}

// MapStage 流水线变换阶段：将输入流中的每个元素经 fn 转换后输出到新通道。
func MapStage[In any, Out any](done <-chan struct{}, in <-chan In, fn func(In) Out) <-chan Out {
	out := make(chan Out)
	go func() {
		defer close(out)
		for v := range OrDone(done, in) {
			transformed := fn(v)
			select {
			case <-done:
				return
			case out <- transformed:
			}
		}
	}()
	return out
}

// FanIn 扇入汇聚器：将多条并行 Worker 输出的只读通道合并为一条统一的只读通道。
func FanIn[T any](done <-chan struct{}, channels ...<-chan T) <-chan T {
	out := make(chan T)
	var wg sync.WaitGroup

	multiplex := func(c <-chan T) {
		defer wg.Done()
		for v := range OrDone(done, c) {
			select {
			case <-done:
				return
			case out <- v:
			}
		}
	}

	wg.Add(len(channels))
	for _, c := range channels {
		go multiplex(c)
	}

	// 必须另起协程等待所有搬运工退休后再关闭 out，绝对不能同步阻塞在 return out 之前！
	go func() {
		wg.Wait()
		close(out)
	}()

	return out
}
