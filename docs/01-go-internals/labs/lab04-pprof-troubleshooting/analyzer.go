package main

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Report 是日志聚合分析接口返回的汇总报告。
type Report struct {
	TotalLines   int            `json:"total_lines"`
	ErrorCount   int            `json:"error_count"`
	SlowCount    int            `json:"slow_count"`
	MaxLatencyMS int            `json:"max_latency_ms"`
	ServiceCount map[string]int `json:"service_count"`
	Summary      string         `json:"summary"`
}

// SampleLogs 生成 n 条确定性的模拟日志，确保优化前后的对比测试可 100% 复现。
func SampleLogs(n int) []string {
	services := []string{"order", "payment", "inventory", "gateway", "auth"}
	levels := []string{"INFO", "INFO", "WARN", "ERROR", "INFO"}
	msgs := []string{"ok", "ok", "slow_query", "upstream_timeout", "cache_hit"}

	logs := make([]string, n)
	for i := 0; i < n; i++ {
		svc := services[i%len(services)]
		lvl := levels[i%len(levels)]
		msg := msgs[i%len(msgs)]
		latency := 15 + (i*37)%320
		if lvl == "ERROR" {
			latency += 180
		}
		logs[i] = fmt.Sprintf(
			"2026-12-06T13:00:%02dZ level=%s service=%s user_id=u%04d latency_ms=%d msg=%s",
			i%60, lvl, svc, 1000+(i%500), latency, msg,
		)
	}
	return logs
}

// AnalyzeSlow 是一个“看似能跑、业务逻辑完全正确，但埋入 2 个典型性能雷”的慢速实现：
//
//	雷 1（CPU 热点）：在每一行日志的循环里重复调用 regexp.MustCompile 编译正则表达式；
//	雷 2（高频堆分配/GC 压力）：未预分配切片与 Map、用 fmt.Sprintf 反复装箱逃逸、用 += 反复拷贝拼接大字符串。
func AnalyzeSlow(logs []string) Report {
	serviceCount := map[string]int{} // 未指定初始容量
	var errorLines []string          // 未预分配容量，触发多次切片扩容与拷贝

	total := 0
	errorCount := 0
	slowCount := 0
	maxLatency := 0

	for _, line := range logs {
		// ❌ 雷 1：把 regexp.MustCompile 写在热循环内！每次循环都要重新解析语法树、构建状态机，吃光 CPU 且疯狂分配内存。
		re := regexp.MustCompile(`level=(\w+)\s+service=(\w+)\s+user_id=(\w+)\s+latency_ms=(\d+)\s+msg=(.+)$`)
		matches := re.FindStringSubmatch(line)
		if len(matches) != 6 {
			continue
		}

		total++
		level := matches[1]
		service := matches[2]
		userID := matches[3]
		latency, _ := strconv.Atoi(matches[4])
		msg := matches[5]

		serviceCount[service]++
		if latency > maxLatency {
			maxLatency = latency
		}
		if latency >= 200 {
			slowCount++
		}
		if level == "ERROR" {
			errorCount++
			// ❌ 雷 2a：fmt.Sprintf 接收 ...any 参数，导致参数装箱逃逸到堆上
			errorLines = append(errorLines, fmt.Sprintf("[%s] user=%s latency=%dms msg=%s", service, userID, latency, msg))
		}
	}

	// ❌ 雷 2b：在循环中用 += 拼接字符串！Go 中 string 不可变，每次 += 都会重新分配整块新内存并拷贝旧内容（O(N^2) 内存分配）。
	summary := ""
	for i, item := range errorLines {
		if i >= 20 {
			break
		}
		summary += item + "\n"
	}

	return Report{
		TotalLines:   total,
		ErrorCount:   errorCount,
		SlowCount:    slowCount,
		MaxLatencyMS: maxLatency,
		ServiceCount: serviceCount,
		Summary:      summary,
	}
}

// AnalyzeFast 是排查 pprof 后完成优化的高性能实现（输出结果与 AnalyzeSlow 100% 字节一致）：
//
//	优化 1（干掉 CPU 热点）：用零正则的 strings.Cut 扫描（ParseLogLine）替代循环内正则编译；
//	优化 2（消灭多余堆分配）：预分配 map 容量、用 strings.Builder + Grow 替代 += 和 fmt.Sprintf。
func AnalyzeFast(logs []string) Report {
	serviceCount := make(map[string]int, 8)
	var sb strings.Builder
	// 提前估算前 20 条错误摘要的缓冲区大小，避免 strings.Builder 多次扩容
	sb.Grow(1024)

	total := 0
	errorCount := 0
	slowCount := 0
	maxLatency := 0
	summaryLines := 0

	for _, line := range logs {
		entry, ok := ParseLogLine(line)
		if !ok {
			continue
		}

		total++
		serviceCount[entry.Service]++
		if entry.LatencyMS > maxLatency {
			maxLatency = entry.LatencyMS
		}
		if entry.LatencyMS >= 200 {
			slowCount++
		}
		if entry.Level == "ERROR" {
			errorCount++
			if summaryLines < 20 {
				// 零 fmt.Sprintf 装箱：直接向 Builder 写入字节，几乎零额外堆分配
				sb.WriteByte('[')
				sb.WriteString(entry.Service)
				sb.WriteString("] user=")
				sb.WriteString(entry.UserID)
				sb.WriteString(" latency=")
				sb.WriteString(strconv.Itoa(entry.LatencyMS))
				sb.WriteString("ms msg=")
				sb.WriteString(entry.Message)
				sb.WriteByte('\n')
				summaryLines++
			}
		}
	}

	return Report{
		TotalLines:   total,
		ErrorCount:   errorCount,
		SlowCount:    slowCount,
		MaxLatencyMS: maxLatency,
		ServiceCount: serviceCount,
		Summary:      sb.String(),
	}
}

// TriggerAuditLeak 故意埋入 雷 3（Goroutine 泄漏）：
// 启动子协程执行耗时审计并向“无缓冲 Channel”发送结果，但调用方在 timeout 到期后直接返回、再也不读该 Channel。
// 结果：每次超时都会永久留下 1 个死卡在 `ch <- ...` 处的僵尸 Goroutine，直到进程 OOM！
func TriggerAuditLeak(workDuration, timeout time.Duration) string {
	ch := make(chan string) // ❌ 无缓冲通道：无人接收就永远阻塞！

	go func() {
		time.Sleep(workDuration)
		ch <- "audit_ok" // ❌ 当调用方已超时离开，这一行将永久卡死，协程永远无法回收！
	}()

	select {
	case res := <-ch:
		return res
	case <-time.After(timeout):
		return "audit_timeout"
	}
}

// TriggerAuditSafe 是修复后的零泄漏版本：
// 1. 使用容量为 1 的有缓冲 Channel，确保即使调用方已离开，子协程也能把结果放进缓冲区后顺利退出；
// 2. 结合 context.Context + time.NewTimer（配合 defer timer.Stop()），当上游取消或超时时立刻中止等待，零僵尸协程。
func TriggerAuditSafe(ctx context.Context, workDuration, timeout time.Duration) string {
	auditCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// ✅ 容量为 1 的有缓冲通道：即使无人读取，发送方写入 1 次也不会永久阻塞
	ch := make(chan string, 1)

	go func() {
		timer := time.NewTimer(workDuration)
		defer timer.Stop()

		select {
		case <-timer.C:
			ch <- "audit_ok"
		case <-auditCtx.Done():
			// ✅ 上游已取消或超时，子协程立刻停止等待并优雅退出
			return
		}
	}()

	select {
	case res := <-ch:
		return res
	case <-auditCtx.Done():
		return "audit_timeout"
	}
}

// SortedServiceKeys 辅助函数：用于确定性打印报表。
func SortedServiceKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
