package main

import (
	"maps"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"
)

// SafeCounterMap 用 sync.RWMutex 保护共享 Map，彻底杜绝多协程并发写导致的 fatal error。
type SafeCounterMap struct {
	mu   sync.RWMutex
	data map[string]int
}

func NewSafeCounterMap() *SafeCounterMap {
	return &SafeCounterMap{
		data: make(map[string]int),
	}
}

func (s *SafeCounterMap) Inc(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data[key]++
}

func (s *SafeCounterMap) Get(key string) (int, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.data[key]
	return v, ok
}

// SortedKeys 使用 Go 1.23+ 标准库 maps.Keys + slices.Sorted 返回稳定有序的键列表。
func (s *SafeCounterMap) SortedKeys() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Sorted(maps.Keys(s.data))
}

// TruncateRunes 安全按字符数（rune）截断含中文与 Emoji 的 UTF-8 字符串，避免按字节截断产生乱码。
func TruncateRunes(s string, maxChars int) string {
	if maxChars <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxChars {
		return s
	}
	return string([]rune(s)[:maxChars])
}

// JoinWithBuilder 使用 strings.Builder 高效拼接字符串，避免循环 + 拼接引发的 O(N^2) 拷贝。
func JoinWithBuilder(parts []string, sep string) string {
	var b strings.Builder
	for i, p := range parts {
		if i > 0 {
			b.WriteString(sep)
		}
		b.WriteString(p)
	}
	return b.String()
}
