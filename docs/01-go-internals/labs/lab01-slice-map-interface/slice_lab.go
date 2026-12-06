package main

import "slices"

// PolluteOriginDemo 复现共享底层数组污染：
// sub := orig[1:3] 的 Cap=3，append(sub, 999) 直接覆写了共享底层数组的 orig[3]。
func PolluteOriginDemo() (orig []int, sub []int) {
	orig = []int{10, 20, 30, 40}
	sub = orig[1:3]
	sub = append(sub, 999)
	return orig, sub
}

// SafeSubSliceWithCapLock 使用全切片表达式 [low:high:max] 将 Cap 锁死为 2，
// 强制 append 触发扩容分家，绝不污染 orig。
func SafeSubSliceWithCapLock() (orig []int, sub []int) {
	orig = []int{10, 20, 30, 40}
	sub = orig[1:3:3]
	sub = append(sub, 999)
	return orig, sub
}

// ExtractHeaderSafe 使用 slices.Clone 安全提取头部，避免子切片长期钉死超大底层数组导致内存泄漏。
func ExtractHeaderSafe(hugePayload []byte, n int) []byte {
	if n < 0 {
		n = 0
	}
	if n > len(hugePayload) {
		n = len(hugePayload)
	}
	return slices.Clone(hugePayload[:n])
}

// AppendWithoutReturnBroken 反面教材：函数内 append 只改了局部 24 字节切片头副本，调用方看不到新元素。
func AppendWithoutReturnBroken(s []int, v int) {
	s = append(s, v)
	_ = s
}

// AppendWithReturnFixed 正确做法：必须返回新切片头。
func AppendWithReturnFixed(s []int, v int) []int {
	return append(s, v)
}
