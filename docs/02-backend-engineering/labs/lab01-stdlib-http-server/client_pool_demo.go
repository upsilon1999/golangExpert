package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"time"
)

// ReuseStats 统计一批 HTTP 请求中复用底层 TCP 连接的次数与新建 TCP 连接的次数。
type ReuseStats struct {
	TotalRequests int
	ReusedConns   int
	NewConns      int
}

// RunClientWithoutClose 演示最常见的新手/AI 血坑：
// 请求拿到 resp 后忘记调用 resp.Body.Close()（例如在检查状态码报错分支提前 return）。
// 后果：哪怕响应体只有几十字节，底层 persistConn 也永远收不到释放信号，
// 既无法归还连接池（每次都新建 TCP 连接），还会泄漏读/写后台 Goroutine 与文件描述符！
func RunClientWithoutClose(ctx context.Context, url string, n int) (ReuseStats, error) {
	transport := &http.Transport{
		MaxIdleConns:        10,
		MaxIdleConnsPerHost: 10,
		IdleConnTimeout:     30 * time.Second,
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{
		Transport: transport,
		Timeout:   5 * time.Second,
	}

	var stats ReuseStats
	for i := 0; i < n; i++ {
		trace := &httptrace.ClientTrace{
			GotConn: func(info httptrace.GotConnInfo) {
				if info.Reused {
					stats.ReusedConns++
				} else {
					stats.NewConns++
				}
			},
		}
		req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), http.MethodGet, url, nil)
		if err != nil {
			return stats, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return stats, err
		}

		// ❌ 反模式 1：只检查了状态码，既没读 Body 也没调用 resp.Body.Close()！
		_ = resp.StatusCode
		stats.TotalRequests++
	}
	return stats, nil
}

// RunClientWithoutDrain 演示第二类隐蔽生产血坑：
// 只读取了前 16 个字节（未把大于 256KB 的 resp.Body 读空）就直接 Close。
// 现代 Go 标准库会在 Close 时尝试最多兜底排空 256KB（maxPostCloseReadBytes），
// 一旦剩余响应体超过该上限，net/http 只能直接销毁这条 TCP 连接，导致 Keep-Alive 彻底失效！
func RunClientWithoutDrain(ctx context.Context, url string, n int) (ReuseStats, error) {
	transport := &http.Transport{
		MaxIdleConns:        10,
		MaxIdleConnsPerHost: 10,
		IdleConnTimeout:     30 * time.Second,
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{
		Transport: transport,
		Timeout:   5 * time.Second,
	}

	var stats ReuseStats
	for i := 0; i < n; i++ {
		trace := &httptrace.ClientTrace{
			GotConn: func(info httptrace.GotConnInfo) {
				if info.Reused {
					stats.ReusedConns++
				} else {
					stats.NewConns++
				}
			},
		}
		req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), http.MethodGet, url, nil)
		if err != nil {
			return stats, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return stats, err
		}

		// ❌ 反模式 2：面对较大响应体只读了前 16 字节，没有排空剩余字节就直接 Close()！
		buf := make([]byte, 16)
		_, _ = resp.Body.Read(buf)
		_ = resp.Body.Close()

		stats.TotalRequests++
	}
	return stats, nil
}

// RunClientWithDrainAndReuse 展示生产级正确写法：
// 1. 复用同一个带调优 Transport 的 *http.Client（绝不每次请求 new 一个 Client）
// 2. 无论业务需不需要读取完整响应体，关闭前都必须用 io.Copy(io.Discard, resp.Body) 排空并 Close()
// 结果：10 次请求只建立 1 条 TCP 连接，剩余 9 次 100% 复用！
func RunClientWithDrainAndReuse(ctx context.Context, url string, n int) (ReuseStats, error) {
	transport := &http.Transport{
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: 20, // 生产关键：Go 默认仅 2，高并发压同一域名时必须调大！
		IdleConnTimeout:     90 * time.Second,
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{
		Transport: transport,
		Timeout:   5 * time.Second, // 生产关键：严禁使用零超时的 http.DefaultClient！
	}

	var stats ReuseStats
	for i := 0; i < n; i++ {
		trace := &httptrace.ClientTrace{
			GotConn: func(info httptrace.GotConnInfo) {
				if info.Reused {
					stats.ReusedConns++
				} else {
					stats.NewConns++
				}
			},
		}
		req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), http.MethodGet, url, nil)
		if err != nil {
			return stats, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return stats, err
		}

		// ✅ 正确写法：先排空剩余 Body，再 Close，把健康的 TCP 连接完整归还连接池！
		if _, err := io.Copy(io.Discard, resp.Body); err != nil {
			_ = resp.Body.Close()
			return stats, fmt.Errorf("drain body: %w", err)
		}
		_ = resp.Body.Close()

		stats.TotalRequests++
	}
	return stats, nil
}
