package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"
	"unicode/utf8"
)

func TestSliceInternals(t *testing.T) {
	t.Run("复现共享底层数组污染与全切片表达式隔离修复", func(t *testing.T) {
		badOrig, badSub := PolluteOriginDemo()
		if badOrig[3] != 999 {
			t.Fatalf("期望复现 orig[3] 被污染为 999，实际 %v", badOrig)
		}
		if !slices.Equal(badSub, []int{20, 30, 999}) {
			t.Fatalf("期望 badSub=[20 30 999]，实际 %v", badSub)
		}

		goodOrig, goodSub := SafeSubSliceWithCapLock()
		if !slices.Equal(goodOrig, []int{10, 20, 30, 40}) {
			t.Fatalf("使用 [1:3:3] 后 orig 不应被污染，实际 %v", goodOrig)
		}
		if !slices.Equal(goodSub, []int{20, 30, 999}) {
			t.Fatalf("期望 goodSub=[20 30 999]，实际 %v", goodSub)
		}
	})

	t.Run("ExtractHeaderSafe 独立克隆避免共享底层大数组", func(t *testing.T) {
		huge := []byte("HEADER-1234567890-PAYLOAD")
		hdr := ExtractHeaderSafe(huge, 6)
		hdr[0] = 'X'
		if huge[0] != 'H' {
			t.Fatalf("修改克隆头部不应影响原缓冲区 huge，实际 huge[0]=%q", huge[0])
		}
	})

	t.Run("函数内 append 不返回 vs 返回新切片头", func(t *testing.T) {
		s := make([]int, 0, 4)
		s = append(s, 1, 2)
		AppendWithoutReturnBroken(s, 3)
		if len(s) != 2 {
			t.Fatalf("未返回新切片头时调用方 len 应仍为 2，实际 %d", len(s))
		}
		s = AppendWithReturnFixed(s, 3)
		if !slices.Equal(s, []int{1, 2, 3}) {
			t.Fatalf("返回新切片头后期望 [1 2 3]，实际 %v", s)
		}
	})

	t.Run("nil 切片与空切片的 JSON 序列化差异", func(t *testing.T) {
		var nilSlice []string
		emptySlice := make([]string, 0)

		nilJSON, _ := json.Marshal(nilSlice)
		emptyJSON, _ := json.Marshal(emptySlice)
		if string(nilJSON) != "null" {
			t.Fatalf("期望 nil 切片编码为 null，实际 %s", nilJSON)
		}
		if string(emptyJSON) != "[]" {
			t.Fatalf("期望空切片编码为 []，实际 %s", emptyJSON)
		}
	})
}

func TestMapAndStringInternals(t *testing.T) {
	t.Run("SafeCounterMap 在多协程并发读写下通过 -race 检测", func(t *testing.T) {
		cm := NewSafeCounterMap()
		var wg sync.WaitGroup
		const workers = 10
		const loops = 200

		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range loops {
					cm.Inc("hits")
					_, _ = cm.Get("hits")
				}
			}()
		}
		wg.Wait()

		got, ok := cm.Get("hits")
		if !ok || got != workers*loops {
			t.Fatalf("期望 hits=%d，实际 %d (ok=%v)", workers*loops, got, ok)
		}
	})

	t.Run("Map 键有序提取与 comma-ok 区分零值", func(t *testing.T) {
		cm := NewSafeCounterMap()
		cm.Inc("zebra")
		cm.Inc("alpha")
		cm.Inc("middle")

		if keys := cm.SortedKeys(); !slices.Equal(keys, []string{"alpha", "middle", "zebra"}) {
			t.Fatalf("期望有序键 [alpha middle zebra]，实际 %v", keys)
		}
		if _, ok := cm.Get("missing"); ok {
			t.Fatalf("不存在的键应返回 ok=false")
		}
	})

	t.Run("UTF-8 字节长度 vs rune 字符数与安全截断", func(t *testing.T) {
		s := "你好Go🚀"
		// 2 汉字(6B) + 2 英文(2B) + 1 Emoji(4B) = 12 字节，5 个字符
		if len(s) != 12 {
			t.Fatalf("期望 UTF-8 字节长度为 12，实际 %d", len(s))
		}
		if utf8.RuneCountInString(s) != 5 {
			t.Fatalf("期望 Unicode 字符数为 5，实际 %d", utf8.RuneCountInString(s))
		}
		if got := TruncateRunes(s, 3); got != "你好G" {
			t.Fatalf("期望安全截断为 \"你好G\"，实际 %q", got)
		}
		if got := JoinWithBuilder([]string{"go", "is", "fast"}, "-"); got != "go-is-fast" {
			t.Fatalf("JoinWithBuilder 结果错误: %q", got)
		}
	})
}

func TestCompositionAndInterfaces(t *testing.T) {
	t.Run("结构体嵌入组合字段与方法提升", func(t *testing.T) {
		rec := OrderRecord{
			AuditMeta: AuditMeta{CreatedBy: "ops"},
			ID:        42,
		}
		if rec.CreatedBy != "ops" || rec.AuditTag() != "created_by=ops" {
			t.Fatalf("嵌入字段或方法提升异常: %+v", rec)
		}
	})

	t.Run("复现并修复著名的 Typed nil 接口陷阱", func(t *testing.T) {
		if err := BrokenValidate("Alice"); err == nil {
			t.Fatalf("期望复现 BrokenValidate 返回非 nil 接口（type!=nil, data==nil）")
		}
		if err := SafeValidate("Alice"); err != nil {
			t.Fatalf("SafeValidate 传入合法参数应返回真正 nil，实际 %v", err)
		}
		if err := SafeValidate(""); err == nil {
			t.Fatalf("SafeValidate 传入空字符串应返回校验错误")
		}
	})

	t.Run("消费方定义小接口实现零网络离线 Mock 测试", func(t *testing.T) {
		mock := &MockNotifier{}
		svc := NewOrderService(mock)
		if err := svc.CompleteOrder("alice@example.com", 1001); err != nil {
			t.Fatalf("CompleteOrder 不应失败: %v", err)
		}
		if len(mock.Sent) != 1 || mock.Sent[0] != "alice@example.com:Order #1001 completed" {
			t.Fatalf("Mock 记录的通知内容不符: %v", mock.Sent)
		}
	})

	t.Run("Type Switch 安全分支判断", func(t *testing.T) {
		if DescribeAny(nil) != "nil" || DescribeAny(7) != "int(7)" || DescribeAny("ok") != "string(ok)" {
			t.Fatalf("DescribeAny 返回结果异常")
		}
	})
}

func TestGenericsPatterns(t *testing.T) {
	t.Run("Filter / MapSlice / Unique / SumNumbers(~) / MaxOf / Ptr", func(t *testing.T) {
		evens := Filter([]int{1, 2, 3, 4, 5, 6}, func(n int) bool { return n%2 == 0 })
		if !slices.Equal(evens, []int{2, 4, 6}) {
			t.Fatalf("Filter 结果错误: %v", evens)
		}

		lengths := MapSlice([]string{"go", "rust"}, func(s string) int { return len(s) })
		if !slices.Equal(lengths, []int{2, 4}) {
			t.Fatalf("MapSlice 结果错误: %v", lengths)
		}

		uniq := Unique([]string{"a", "b", "a", "c", "b"})
		if !slices.Equal(uniq, []string{"a", "b", "c"}) {
			t.Fatalf("Unique 结果错误: %v", uniq)
		}

		// 验证 ~int64 底层类型近似约束支持自定义 Cents 类型
		if total := SumNumbers([]Cents{100, 250, 50}); total != 400 {
			t.Fatalf("SumNumbers(Cents) 期望 400，实际 %d", total)
		}

		maxVal, ok := MaxOf([]int{3, 9, 2})
		if !ok || maxVal != 9 {
			t.Fatalf("MaxOf 期望 9，实际 %d (ok=%v)", maxVal, ok)
		}

		p := Ptr(42)
		if p == nil || *p != 42 {
			t.Fatalf("Ptr(42) 返回异常")
		}
	})
}

func TestErrorHandlingPhilosophy(t *testing.T) {
	t.Run("多层 %w 错误链穿透 errors.Is 与 errors.As", func(t *testing.T) {
		err := SimulateLayeredCheckout("MISSING", 10)
		if err == nil {
			t.Fatalf("期望返回错误")
		}
		// 1. 直接 == 比较必然失败（因为外层被包装了）
		if err == ErrNotFound {
			t.Fatalf("包装后的错误不应直接 == ErrNotFound")
		}
		// 2. errors.Is 穿过 Service -> AppError.Unwrap -> repoErr 命中 ErrNotFound
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("errors.Is 应穿透多层链匹配 ErrNotFound，实际 err=%v", err)
		}
		// 3. errors.As 提取结构化 *AppError
		var appErr *AppError
		if !errors.As(err, &appErr) {
			t.Fatalf("errors.As 应成功提取 *AppError")
		}
		if appErr.Code != "SKU_NOT_FOUND" || appErr.HTTPStatus != http.StatusNotFound {
			t.Fatalf("提取到的 AppError 字段不符合预期: %+v", appErr)
		}
	})

	t.Run("errors.Join 合并多校验错误并保持 errors.Is 可检索", func(t *testing.T) {
		err := ValidateSignup("A", "not-an-email")
		if !errors.Is(err, ErrShortName) || !errors.Is(err, ErrInvalidEmail) {
			t.Fatalf("期望同时命中 ErrShortName 与 ErrInvalidEmail，实际: %v", err)
		}
	})

	t.Run("SafeExecute 通过 defer + recover 拦截 panic 并转为普通 error", func(t *testing.T) {
		err := SafeExecute(func() {
			panic("unexpected nil slice access")
		})
		if err == nil {
			t.Fatalf("期望捕获 panic 并转为非 nil error")
		}

		if err := SafeExecute(func() {}); err != nil {
			t.Fatalf("正常函数执行不应返回 error，实际: %v", err)
		}
	})
}
