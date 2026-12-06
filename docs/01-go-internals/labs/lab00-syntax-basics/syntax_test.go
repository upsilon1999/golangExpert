package main

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"unsafe"
)

func TestSyntaxBasics(t *testing.T) {
	t.Run("iota 权限位组合与清零", func(t *testing.T) {
		role := PermRead | PermWrite
		if !HasPermission(role, PermRead) || !HasPermission(role, PermWrite) {
			t.Fatalf("期望同时拥有读写权限，实际 %04b", role)
		}
		if HasPermission(role, PermDelete) {
			t.Fatalf("不应拥有删除权限，实际 %04b", role)
		}

		role = RevokePermission(role, PermWrite)
		if HasPermission(role, PermWrite) || !HasPermission(role, PermRead) {
			t.Fatalf("撤销写权限后应仅保留读权限，实际 %04b", role)
		}
	})

	t.Run("类型转换 string(rune) 与 strconv.Itoa 差异", func(t *testing.T) {
		if got := string(rune(65)); got != "A" {
			t.Fatalf("期望 rune 65 转为 A，实际 %q", got)
		}
		if got := strconv.Itoa(65); got != "65" {
			t.Fatalf("期望 strconv.Itoa(65) 为 \"65\"，实际 %q", got)
		}
	})

	t.Run("for range 值拷贝陷阱与 Go 1.22 循环变量隔离", func(t *testing.T) {
		nums := []int{1, 2, 3}
		// 1. 直接修改 range 的值副本不会影响原切片
		for _, v := range nums {
			v *= 10
			_ = v
		}
		if nums[0] != 1 || nums[2] != 3 {
			t.Fatalf("修改值副本不应改变原切片，实际 %v", nums)
		}

		// 2. 通过索引修改才会改变原切片
		for i := range nums {
			nums[i] *= 10
		}
		if nums[0] != 10 || nums[2] != 30 {
			t.Fatalf("通过索引修改应生效，实际 %v", nums)
		}

		// 3. Go 1.22+ 每次迭代的循环变量独立，闭包捕获各不相同
		fns := make([]func() int, 0, 3)
		for i := range 3 {
			fns = append(fns, func() int { return i })
		}
		if fns[0]() != 0 || fns[1]() != 1 || fns[2]() != 2 {
			t.Fatalf("期望闭包依次返回 0,1,2，实际 %d,%d,%d", fns[0](), fns[1](), fns[2]())
		}
	})

	t.Run("带标签 break 直接跳出外层嵌套循环", func(t *testing.T) {
		steps := 0
	Outer:
		for r := range 4 {
			for c := range 4 {
				steps++
				if r == 1 && c == 1 {
					break Outer
				}
			}
		}
		// 第 0 行 4 次 + 第 1 行 (0, 1) 共 2 次 = 6 次
		if steps != 6 {
			t.Fatalf("期望执行 6 步后跳出外层循环，实际 %d", steps)
		}
	})
}

func TestFunctionsClosuresDefer(t *testing.T) {
	t.Run("可变参数与切片展开", func(t *testing.T) {
		if got := SumAll(1, 2, 3, 4); got != 10 {
			t.Fatalf("期望 10，实际 %d", got)
		}
		batch := []int{10, 20, 30}
		if got := SumAll(batch...); got != 60 {
			t.Fatalf("期望 60，实际 %d", got)
		}
	})

	t.Run("闭包各自维护独立捕获状态", func(t *testing.T) {
		c1 := NewCounter(0)
		c2 := NewCounter(100)
		if c1(5) != 5 || c1(3) != 8 {
			t.Fatalf("c1 累加状态异常")
		}
		if c2(1) != 101 {
			t.Fatalf("c2 不应受 c1 影响")
		}
	})

	t.Run("defer 参数立即求值与修改命名返回值", func(t *testing.T) {
		finalVal, snap := DeferEagerVsClosure()
		if snap != 10 {
			t.Fatalf("期望注册时立即求值快照为 10，实际 %d", snap)
		}
		if finalVal != 105 {
			t.Fatalf("期望命名返回值被 defer 修改为 105，实际 %d", finalVal)
		}
	})
}

func TestArraysAndStructs(t *testing.T) {
	t.Run("定长数组赋值发生完整值拷贝", func(t *testing.T) {
		a := [3]int{1, 2, 3}
		b := a
		b[0] = 99
		if a[0] != 1 {
			t.Fatalf("修改数组副本 b 不应影响原数组 a，实际 a=%v", a)
		}
	})

	t.Run("结构体值比较与 JSON 标签过滤", func(t *testing.T) {
		t1 := TaskDTO{ID: 1, Title: "Go", Secret: "s1"}
		t2 := TaskDTO{ID: 1, Title: "Go", Secret: "s1"}
		if t1 != t2 {
			t.Fatalf("全部字段可比较的结构体应支持 == 比较")
		}

		raw, err := json.Marshal(t1)
		if err != nil {
			t.Fatalf("json.Marshal 失败: %v", err)
		}
		jsonStr := string(raw)
		if strings.Contains(jsonStr, "note") {
			t.Fatalf("空 Note 带 omitempty 应被省略，实际: %s", jsonStr)
		}
		if strings.Contains(jsonStr, "Secret") || strings.Contains(jsonStr, "s1") {
			t.Fatalf("带 json:\"-\" 的敏感字段绝不应出现在 JSON 中，实际: %s", jsonStr)
		}

		// 验证 json.Unmarshal 必须传指针才能写回结构体
		var decoded TaskDTO
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("json.Unmarshal 失败: %v", err)
		}
		if decoded.ID != 1 || decoded.Title != "Go" || decoded.Secret != "" {
			t.Fatalf("Unmarshal 结果不符合预期: %+v", decoded)
		}
	})
}

func TestMemoryPointersAndReceivers(t *testing.T) {
	t.Run("Struct 内存对齐字节大小实测（64 位平台）", func(t *testing.T) {
		if unsafe.Sizeof(uintptr(0)) != 8 {
			t.Skip("仅在 64 位平台验证 24B vs 16B 对齐")
		}
		badSize := unsafe.Sizeof(BadLayout{})
		goodSize := unsafe.Sizeof(GoodLayout{})
		if badSize != 24 || goodSize != 16 {
			t.Fatalf("期望 BadLayout=24B, GoodLayout=16B，实际 %dB vs %dB", badSize, goodSize)
		}
	})

	t.Run("值接收者无效 vs 指针接收者生效与 nil 安全", func(t *testing.T) {
		w := Wallet{Owner: "Alice", BalanceCents: 1000}
		w.DepositBroken(500)
		if w.BalanceCents != 1000 {
			t.Fatalf("值接收者不应修改原余额，实际 %d", w.BalanceCents)
		}

		w.Deposit(500)
		if w.BalanceCents != 1500 {
			t.Fatalf("指针接收者应修改原余额为 1500，实际 %d", w.BalanceCents)
		}

		// 验证 nil 指针防御不会 panic
		var nilWallet *Wallet
		nilWallet.Deposit(100)

		// 验证函数内重绑指针形参不影响调用方原指针
		ptr := &w
		RebindPointerOnly(ptr)
		if ptr.Owner != "Alice" || ptr.BalanceCents != 1500 {
			t.Fatalf("函数内重绑指针形参不应影响调用方原对象，实际 %+v", ptr)
		}
	})
}
