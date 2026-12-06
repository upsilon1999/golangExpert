package metrics

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

func TestCollector_AggregationAndPercentiles(t *testing.T) {
	c := NewCollector(1000)

	// 记录 100 条延迟严格递增（1ms ~ 100ms）的请求，便于校验精确分位数
	for i := 1; i <= 100; i++ {
		res := &Result{
			Latency:    time.Duration(i) * time.Millisecond,
			StatusCode: 200,
			BytesRead:  512,
		}
		if i == 99 {
			res.StatusCode = 500
		}
		if i == 100 {
			res.StatusCode = 0
			res.Err = context.DeadlineExceeded
		}
		c.Record(res)
	}

	s := c.Snapshot("http://127.0.0.1:18080/work", "GET", 10, 2*time.Second, false)

	if s.TotalRequests != 100 {
		t.Fatalf("TotalRequests = %d, want 100", s.TotalRequests)
	}
	if s.SuccessRequests != 98 {
		t.Fatalf("SuccessRequests = %d, want 98", s.SuccessRequests)
	}
	if s.HTTPFailRequests != 1 {
		t.Fatalf("HTTPFailRequests = %d, want 1", s.HTTPFailRequests)
	}
	if s.TransportErrors != 1 {
		t.Fatalf("TransportErrors = %d, want 1", s.TransportErrors)
	}
	if s.StatusCodes[200] != 98 || s.StatusCodes[500] != 1 {
		t.Fatalf("unexpected status codes map: %+v", s.StatusCodes)
	}
	if s.ErrorKinds["timeout"] != 1 {
		t.Fatalf("unexpected error kinds map: %+v", s.ErrorKinds)
	}
	if s.MinLatency != 1*time.Millisecond || s.MaxLatency != 100*time.Millisecond {
		t.Fatalf("min/max mismatch: min=%v max=%v", s.MinLatency, s.MaxLatency)
	}
	if s.P50Latency != 50*time.Millisecond {
		t.Fatalf("P50 = %v, want 50ms", s.P50Latency)
	}
	if s.P95Latency != 95*time.Millisecond {
		t.Fatalf("P95 = %v, want 95ms", s.P95Latency)
	}
	if s.P99Latency != 99*time.Millisecond {
		t.Fatalf("P99 = %v, want 99ms", s.P99Latency)
	}
	if s.Sampled {
		t.Fatal("expected exact percentiles (Sampled=false) when total <= maxSamples")
	}
}

func TestCollector_BoundedReservoirSampling(t *testing.T) {
	c := NewCollector(100)
	for i := range 500 {
		c.Record(&Result{
			Latency:    time.Duration(i+1) * time.Millisecond,
			StatusCode: 200,
		})
	}

	s := c.Snapshot("http://example.local", "GET", 4, time.Second, false)
	if !s.Sampled {
		t.Fatal("expected Sampled=true when exceeding maxSamples")
	}
	if len(c.latencies) != 100 {
		t.Fatalf("expected reservoir slice capped at 100, got %d", len(c.latencies))
	}
	if s.TotalRequests != 500 {
		t.Fatalf("TotalRequests = %d, want 500", s.TotalRequests)
	}
}

func TestClassifyError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{name: "nil", err: nil, want: ""},
		{name: "canceled", err: fmt.Errorf("wrap: %w", context.Canceled), want: "canceled"},
		{name: "deadline", err: fmt.Errorf("wrap: %w", context.DeadlineExceeded), want: "timeout"},
		{name: "eof", err: io.ErrUnexpectedEOF, want: "eof"},
		{name: "dns", err: &net.DNSError{Err: "no such host", Name: "bad.local"}, want: "dns_error"},
		{name: "refused", err: errors.New("dial tcp 127.0.0.1:9999: connectex: connection refused"), want: "connection_refused"},
		{name: "port_exhausted", err: errors.New("dial tcp 127.0.0.1:18080: connectex: Only one usage of each socket address"), want: "ephemeral_port_exhausted"},
		{name: "generic", err: errors.New("weird socket failure"), want: "transport_error"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyError(tc.err); got != tc.want {
				t.Fatalf("ClassifyError() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestResultPool_ResetClearsDirtyFields(t *testing.T) {
	pool := NewResultPool(true)
	r := pool.Acquire()
	r.Latency = 123 * time.Millisecond
	r.StatusCode = 502
	r.BytesRead = 4096
	r.Err = errors.New("boom")
	r.ErrKind = "transport_error"
	pool.Release(r)

	// 并发安全地多次 Acquire/Release 验证不存在竞态或脏数据残留
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				item := pool.Acquire()
				if item.Latency != 0 || item.StatusCode != 0 || item.BytesRead != 0 || item.Err != nil || item.ErrKind != "" {
					t.Errorf("dirty Result acquired from pool: %+v", item)
					return
				}
				item.StatusCode = 200
				item.Latency = time.Millisecond
				pool.Release(item)
			}
		}()
	}
	wg.Wait()
}

var benchResultSink int

func BenchmarkResultPool_Enabled(b *testing.B) {
	pool := NewResultPool(true)
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		sum := 0
		for pb.Next() {
			r := pool.Acquire()
			r.StatusCode = 200
			r.Latency = time.Millisecond
			r.BytesRead = 1024
			sum += r.StatusCode
			pool.Release(r)
		}
		benchResultSink = sum
	})
}

func BenchmarkResultPool_Disabled(b *testing.B) {
	pool := NewResultPool(false)
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		sum := 0
		for pb.Next() {
			r := pool.Acquire()
			r.StatusCode = 200
			r.Latency = time.Millisecond
			r.BytesRead = 1024
			sum += r.StatusCode
			pool.Release(r)
		}
		benchResultSink = sum
	})
}
