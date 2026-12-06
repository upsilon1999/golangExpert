package main

import (
	"fmt"
	"sort"
	"sync"
)

// Job 表示投递进 Worker Pool 的单个任务单元。
type Job[T any] struct {
	ID      int
	Payload T
}

// Result 封装单个任务的执行结果与错误，借助 JobID 与原始任务一一对应。
type Result[R any] struct {
	JobID    int
	WorkerID int
	Value    R
	Err      error
}

// BatchSummary 是整批任务完成后的汇总统计结果。
type BatchSummary[R any] struct {
	Results      []Result[R] // 按 JobID 升序排列的全部任务结果
	SuccessCount int
	FailureCount int
	Errors       []error
}

// RunWorkerPool 启动固定并发度的 Worker Pool，具备四大工程特性：
//  1. 严格限制最大并发数（最多同时只有 workerCount 个任务在运行）；
//  2. 天然承接上游有界 jobs 通道带来的阻塞背压（Backpressure）；
//  3. 隔离单个任务的 panic，避免整条 Worker Pool 乃至整个进程崩溃；
//  4. 支持通过关闭 done 通道即时取消，绝不发生 Goroutine 泄漏。
func RunWorkerPool[T any, R any](
	done <-chan struct{},
	jobs <-chan Job[T],
	workerCount int,
	fn func(Job[T]) (R, error),
) <-chan Result[R] {
	if workerCount <= 0 {
		workerCount = 1
	}

	results := make(chan Result[R], workerCount)
	var wg sync.WaitGroup

	for w := 1; w <= workerCount; w++ {
		wg.Add(1)
		workerID := w
		go func() {
			defer wg.Done()
			for {
				// 1. 优先非阻塞检查是否已取消（避免多路就绪时 select 随机抽中 jobs）
				select {
				case <-done:
					return
				default:
				}

				// 2. 拉取任务或响应取消
				select {
				case <-done:
					return
				case job, ok := <-jobs:
					if !ok {
						// jobs 已被上游关闭且全部读完，正常退休
						return
					}

					// 3. 带 panic 保护地执行任务逻辑
					val, err := safeExecute(fn, job)
					res := Result[R]{
						JobID:    job.ID,
						WorkerID: workerID,
						Value:    val,
						Err:      err,
					}

					// 4. 关键防泄漏：发送结果时同样监听 <-done！
					select {
					case results <- res:
					case <-done:
						return
					}
				}
			}
		}()
	}

	// 独立协调协程：确认全部 Worker 安全退出后，唯一一次关闭 results
	go func() {
		wg.Wait()
		close(results)
	}()

	return results
}

// ExecuteBatch 是面向调用方的高层封装：
// 它自动创建有界缓冲队列（queueSize 实现背压），并在独立生产者协程中投递任务（防止环路死锁），
// 最终收集全部结果与错误并按 JobID 排序返回。
func ExecuteBatch[T any, R any](
	done <-chan struct{},
	payloads []T,
	workerCount int,
	queueSize int,
	fn func(Job[T]) (R, error),
) BatchSummary[R] {
	if queueSize < 0 {
		queueSize = 0
	}

	jobs := make(chan Job[T], queueSize)
	resultsCh := RunWorkerPool(done, jobs, workerCount, fn)

	// 关键：投递任务必须在独立 Goroutine 中进行，避免“同协程先塞满 jobs 再读 results”引发环路死锁！
	go func() {
		defer close(jobs)
		for idx, payload := range payloads {
			job := Job[T]{
				ID:      idx + 1,
				Payload: payload,
			}
			select {
			case <-done:
				return
			case jobs <- job:
			}
		}
	}()

	summary := BatchSummary[R]{
		Results: make([]Result[R], 0, len(payloads)),
	}
	for res := range resultsCh {
		summary.Results = append(summary.Results, res)
		if res.Err != nil {
			summary.FailureCount++
			summary.Errors = append(summary.Errors, res.Err)
		} else {
			summary.SuccessCount++
		}
	}

	// 按 JobID 升序整理，方便展示与断言
	sort.Slice(summary.Results, func(i, j int) bool {
		return summary.Results[i].JobID < summary.Results[j].JobID
	})
	return summary
}

func safeExecute[T any, R any](fn func(Job[T]) (R, error), job Job[T]) (val R, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("job #%d panicked: %v", job.ID, r)
		}
	}()
	return fn(job)
}
