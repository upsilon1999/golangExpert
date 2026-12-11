package case01memory

import (
	"slices"
	"testing"
)

func TestCase01MemoryAndTypedNil(t *testing.T) {
	sum := RunDemo()

	// 验证 Buggy 版本确实同时触发了“原切片元素被篡改”和“无错但 err != nil”两个致命陷阱。
	if sum.BuggyOriginalAfterAppend[2] != "audit" {
		t.Fatalf("expected buggy slice append to corrupt original[2] to 'audit', got %v", sum.BuggyOriginalAfterAppend)
	}
	if sum.BuggyErrIsNil {
		t.Fatalf("expected buggy typed-nil error to satisfy err != nil, got err == nil")
	}

	// 验证 Fixed 版本完全免疫底层数组污染，且正常路径 err == nil。
	wantFixed := []string{"vip", "prod", "secret-token"}
	if !slices.Equal(sum.FixedOriginalAfterAppend, wantFixed) {
		t.Fatalf("expected fixed original slice %v untouched, got %v", wantFixed, sum.FixedOriginalAfterAppend)
	}
	if !sum.FixedErrIsNil {
		t.Fatalf("expected fixed function to return nil error")
	}
}
