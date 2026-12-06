package report

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"example.com/gopulse/internal/metrics"
	"example.com/gopulse/internal/monitor"
)

// RenderLoadSummaryJSON 将压测汇总渲染为格式化 JSON，便于脚本自动化解析或接入 CI 门禁。
func RenderLoadSummaryJSON(w io.Writer, s metrics.Summary) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(s)
}

// RenderLoadSummaryText 将压测汇总渲染为人类易读的终端报告。
func RenderLoadSummaryText(w io.Writer, s metrics.Summary) error {
	var b strings.Builder

	b.WriteString("\n==================== GoPulse 压测报告 ====================\n")
	if s.Interrupted {
		b.WriteString("[!] 注意：检测到中断信号（Ctrl+C / SIGTERM），以下为已完成部分的阶段报告\n")
	}
	fmt.Fprintf(&b, "目标地址        : %s %s\n", s.Method, s.TargetURL)
	fmt.Fprintf(&b, "并发度          : %d workers\n", s.Concurrency)
	fmt.Fprintf(&b, "总耗时          : %s\n", formatDuration(s.Duration))
	fmt.Fprintf(&b, "总请求数        : %d\n", s.TotalRequests)
	fmt.Fprintf(&b, "成功 (2xx/3xx)  : %d (%.2f%%)\n", s.SuccessRequests, s.SuccessRatePct)
	fmt.Fprintf(&b, "HTTP 错误(>=400): %d\n", s.HTTPFailRequests)
	fmt.Fprintf(&b, "网络/超时错误   : %d\n", s.TransportErrors)
	fmt.Fprintf(&b, "吞吐量 (RPS)    : %.2f req/s\n", s.RPS)
	fmt.Fprintf(&b, "读取流量        : %s (%.2f KB/s)\n", formatBytes(s.TotalBytes), s.ThroughputKBps)

	b.WriteString("\n--- 延迟分位数 (Latency Percentiles) ---\n")
	if s.Sampled {
		b.WriteString("(注：总样本超过上限，分位数基于有界蓄水池采样计算)\n")
	}
	fmt.Fprintf(&b, "  Min  : %-12s  Mean : %-12s  Max : %s\n",
		formatDuration(s.MinLatency), formatDuration(s.MeanLatency), formatDuration(s.MaxLatency))
	fmt.Fprintf(&b, "  P50  : %-12s  P90  : %-12s  P95 : %-12s  P99 : %s\n",
		formatDuration(s.P50Latency), formatDuration(s.P90Latency), formatDuration(s.P95Latency), formatDuration(s.P99Latency))

	if len(s.Histogram) > 0 && s.TotalRequests > 0 {
		b.WriteString("\n--- 延迟分布直方图 (Latency Distribution) ---\n")
		maxCount := int64(1)
		for _, bucket := range s.Histogram {
			if bucket.Count > maxCount {
				maxCount = bucket.Count
			}
		}
		const barWidth = 28
		for _, bucket := range s.Histogram {
			barLen := int(float64(bucket.Count) / float64(maxCount) * barWidth)
			if bucket.Count > 0 && barLen == 0 {
				barLen = 1
			}
			pct := float64(bucket.Count) * 100.0 / float64(s.TotalRequests)
			fmt.Fprintf(&b, "  %-13s | %-28s %6d (%5.1f%%)\n",
				bucket.Label, strings.Repeat("#", barLen), bucket.Count, pct)
		}
	}

	if len(s.StatusCodes) > 0 {
		b.WriteString("\n--- HTTP 状态码分布 ---\n")
		codes := make([]int, 0, len(s.StatusCodes))
		for code := range s.StatusCodes {
			codes = append(codes, code)
		}
		slices.Sort(codes)
		for _, code := range codes {
			fmt.Fprintf(&b, "  [%d] : %d\n", code, s.StatusCodes[code])
		}
	}

	if len(s.ErrorKinds) > 0 {
		b.WriteString("\n--- 网络/传输错误分布 ---\n")
		kinds := make([]string, 0, len(s.ErrorKinds))
		for k := range s.ErrorKinds {
			kinds = append(kinds, k)
		}
		slices.Sort(kinds)
		for _, k := range kinds {
			fmt.Fprintf(&b, "  %-20s : %d\n", k, s.ErrorKinds[k])
		}
	}

	b.WriteString("==========================================================\n")
	_, err := io.WriteString(w, b.String())
	return err
}

// RenderMonitorEventJSON 将单次巡检事件输出为单行 JSON（NDJSON），方便流式日志采集。
func RenderMonitorEventJSON(w io.Writer, ev monitor.Event) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc.Encode(ev)
}

// RenderMonitorEventText 将单次巡检事件格式化为清晰的一行终端日志。
func RenderMonitorEventText(w io.Writer, ev monitor.Event) error {
	ts := ev.Timestamp.Format("15:04:05")
	statusText := "OK"
	if !ev.Healthy {
		statusText = "FAIL"
	}

	var extra string
	switch {
	case ev.AlertTriggered:
		extra = fmt.Sprintf("  <<< [ALERT] 连续失败 %d 次，触发告警！", ev.ConsecutiveFailures)
	case ev.Recovered:
		extra = "  <<< [RECOVERED] 服务已恢复健康！"
	case !ev.Healthy && ev.Error != "":
		extra = fmt.Sprintf("  (连续失败=%d, 原因=%s)", ev.ConsecutiveFailures, ev.Error)
	}

	_, err := fmt.Fprintf(w, "[%s] #%03d %-4s state=%-8s status=%-3d latency=%-10s%s\n",
		ts, ev.Sequence, statusText, ev.State, ev.StatusCode, formatDuration(ev.Latency), extra)
	return err
}

// RenderMonitorSummaryJSON 将巡检最终汇总渲染为 JSON。
func RenderMonitorSummaryJSON(w io.Writer, s monitor.Summary) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(s)
}

// RenderMonitorSummaryText 将巡检最终汇总渲染为可读表格。
func RenderMonitorSummaryText(w io.Writer, s monitor.Summary) error {
	var b strings.Builder
	b.WriteString("\n=================== GoPulse 巡检摘要 ===================\n")
	if s.Interrupted {
		b.WriteString("[!] 巡检已响应中断信号优雅退出\n")
	}
	fmt.Fprintf(&b, "目标地址      : %s\n", s.TargetURL)
	fmt.Fprintf(&b, "运行时长      : %s\n", formatDuration(s.Duration))
	fmt.Fprintf(&b, "总探活次数    : %d (健康=%d, 异常=%d)\n", s.TotalProbes, s.HealthyProbes, s.UnhealthyProbes)
	fmt.Fprintf(&b, "窗口可用率    : %.2f%%\n", s.AvailabilityPct)
	fmt.Fprintf(&b, "触发告警次数  : %d\n", s.AlertsTriggered)
	fmt.Fprintf(&b, "自动恢复次数  : %d\n", s.Recoveries)
	fmt.Fprintf(&b, "结束时状态    : %s\n", s.FinalState)
	b.WriteString("========================================================\n")
	_, err := io.WriteString(w, b.String())
	return err
}

func formatDuration(d time.Duration) string {
	switch {
	case d < time.Microsecond:
		return fmt.Sprintf("%dns", d.Nanoseconds())
	case d < time.Millisecond:
		return fmt.Sprintf("%.2fµs", float64(d.Nanoseconds())/1000.0)
	case d < time.Second:
		return fmt.Sprintf("%.2fms", float64(d.Nanoseconds())/1e6)
	default:
		return fmt.Sprintf("%.2fs", d.Seconds())
	}
}

func formatBytes(n int64) string {
	const (
		kb = 1024.0
		mb = 1024.0 * kb
		gb = 1024.0 * mb
	)
	f := float64(n)
	switch {
	case f >= gb:
		return fmt.Sprintf("%.2f GB", f/gb)
	case f >= mb:
		return fmt.Sprintf("%.2f MB", f/mb)
	case f >= kb:
		return fmt.Sprintf("%.2f KB", f/kb)
	default:
		return fmt.Sprintf("%d B", n)
	}
}
