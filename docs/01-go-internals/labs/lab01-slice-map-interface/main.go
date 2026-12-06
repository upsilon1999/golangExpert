package main

import (
	"errors"
	"fmt"
	"os"
	"sync"
)

func main() {
	fmt.Println("=== 1. [02a] Slice 共享底层数组污染 vs 全切片表达式隔离 ===")
	badOrig, badSub := PolluteOriginDemo()
	fmt.Printf("污染复现: orig=%v（索引3被悄悄改成999！）, sub=%v\n", badOrig, badSub)
	goodOrig, goodSub := SafeSubSliceWithCapLock()
	fmt.Printf("修复结果: orig=%v（完好无损！）, sub=%v\n\n", goodOrig, goodSub)

	fmt.Println("=== 2. [02b] 并发安全 Map 与 UTF-8 中文/Emoji 截断 ===")
	if os.Getenv("DEMO_UNSAFE_MAP") == "1" {
		fmt.Println("已开启 DEMO_UNSAFE_MAP=1：即将演示裸 Map 并发写触发不可恢复的 fatal error...")
		unsafeMap := make(map[int]int)
		var wg sync.WaitGroup
		for g := range 4 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := range 2000 {
					unsafeMap[id*10000+i] = i
				}
			}(g)
		}
		wg.Wait()
	}
	counter := NewSafeCounterMap()
	counter.Inc("orders")
	counter.Inc("users")
	counter.Inc("orders")
	fmt.Printf("SafeCounterMap 有序键: %v\n", counter.SortedKeys())
	fmt.Printf("UTF-8 安全截断 \"架构师🚀Go\" 前4字符: %q\n\n", TruncateRunes("架构师🚀Go", 4))

	fmt.Println("=== 3. [03a] 著名的 Typed nil 接口陷阱 ===")
	badErr := BrokenValidate("Alice")
	goodErr := SafeValidate("Alice")
	fmt.Printf("BrokenValidate(\"Alice\") == nil ? %v （陷阱：type=*ValidationError, data=nil！）\n", badErr == nil)
	fmt.Printf("SafeValidate(\"Alice\")   == nil ? %v （正确：裸 nil，type=nil, data=nil）\n\n", goodErr == nil)

	fmt.Println("=== 4. [03b & 04] 泛型汇总与分层错误链穿透 ===")
	prices := []Cents{1990, 2990, 5020}
	fmt.Printf("自定义金额类型 Cents 泛型求和: %d 分\n", SumNumbers(prices))

	err := SimulateLayeredCheckout("MISSING", 10)
	var appErr *AppError
	fmt.Printf("分层错误原文: %v\n", err)
	fmt.Printf("errors.Is(err, ErrNotFound) = %v\n", errors.Is(err, ErrNotFound))
	if errors.As(err, &appErr) {
		fmt.Printf("errors.As 提取到 AppError: Code=%s, HTTPStatus=%d, Message=%s\n",
			appErr.Code, appErr.HTTPStatus, appErr.Message)
	}
}
