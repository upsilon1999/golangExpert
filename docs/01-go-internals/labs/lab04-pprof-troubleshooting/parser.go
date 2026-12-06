package main

import (
	"strconv"
	"strings"
)

// LogEntry 表示一条结构化解析后的服务端访问日志。
type LogEntry struct {
	Timestamp string
	Level     string
	Service   string
	UserID    string
	LatencyMS int
	Message   string
}

// ParseLogLine 以零正则、低分配的方式解析格式如下的日志行：
// 2026-12-06T13:00:00Z level=ERROR service=order user_id=u1024 latency_ms=235 msg=timeout
//
// 该函数专门设计为对任意损坏输入、空字符串、非法 UTF-8 字节序列都不会 panic，
// 用于演示表格驱动测试（Table-Driven Test）与模糊测试（Fuzzing）。
func ParseLogLine(line string) (LogEntry, bool) {
	line = strings.TrimSpace(line)
	if line == "" {
		return LogEntry{}, false
	}

	var entry LogEntry
	// 先切出最前面的时间戳段（用 strings.Cut 避免分配切片）
	ts, rest, ok := strings.Cut(line, " ")
	if !ok || ts == "" {
		return LogEntry{}, false
	}
	entry.Timestamp = ts

	// 逐段扫描 key=value 字段，全程零正则、零额外 slice 分配
	for rest != "" {
		rest = strings.TrimLeft(rest, " \t")
		if rest == "" {
			break
		}

		// 处理末尾可能带空格的 msg= 字段（若遇到 msg= 则把剩余部分全部归为 Message）
		if strings.HasPrefix(rest, "msg=") {
			entry.Message = rest[len("msg="):]
			break
		}

		token, next, found := strings.Cut(rest, " ")
		if !found {
			next = ""
		}
		rest = next

		k, v, hasEq := strings.Cut(token, "=")
		if !hasEq {
			continue
		}

		switch k {
		case "level":
			entry.Level = v
		case "service":
			entry.Service = v
		case "user_id":
			entry.UserID = v
		case "latency_ms":
			ms, err := strconv.Atoi(v)
			if err != nil || ms < 0 {
				return LogEntry{}, false
			}
			entry.LatencyMS = ms
		}
	}

	if entry.Level == "" || entry.Service == "" {
		return LogEntry{}, false
	}
	return entry, true
}
