package case01memory

import (
	"fmt"
	"slices"
)

// ValidationError 是 AI 定义的自定义校验错误类型。
type ValidationError struct {
	Field string
	Msg   string
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("validation failed on %s: %s", e.Field, e.Msg)
}

// BuggyExtractPrefixAndValidate 还原 AI 常写的两个经典 Go Stage 1 陷阱：
// 1. 直接返回子切片 src[:n] 后由调用方 append，导致静默覆盖原数组后续元素（底层数组共享污染）；
// 2. 声明 var verr *ValidationError，无错时直接 return verr，触发“带类型的 nil 接口”陷阱（err != nil 恒为 true）。
func BuggyExtractPrefixAndValidate(tags []string, limit int) ([]string, error) {
	var verr *ValidationError // 注意：具体类型为 *ValidationError，值为 nil
	if limit <= 0 || limit > len(tags) {
		verr = &ValidationError{Field: "limit", Msg: "out of range"}
		return nil, verr
	}
	// ❌ 坑 1：tags[:limit] 的 cap 仍等于 len(tags)，调用方 append 时会直接覆盖 tags[limit]！
	prefix := tags[:limit]
	// ❌ 坑 2：将 (*ValidationError)(nil) 装入 error 接口，iface = (*ValidationError, nil) != nil！
	return prefix, verr
}

// FixedExtractPrefixAndValidate 生产级修复：
// 1. 使用 slices.Clone（或全切片表达式 tags[:limit:limit]）彻底切断底层数组共享；
// 2. 正常路径永远显式 return nil，避免任何带类型 nil 指针装入 error 接口。
func FixedExtractPrefixAndValidate(tags []string, limit int) ([]string, error) {
	if limit <= 0 || limit > len(tags) {
		return nil, &ValidationError{Field: "limit", Msg: "out of range"}
	}
	// ✅ 修复 1：slices.Clone 分配独立底层数组（若仅防 append 污染也可使用 tags[:limit:limit]）。
	prefix := slices.Clone(tags[:limit])
	// ✅ 修复 2：无错路径显式返回无类型 nil，保证调用方 err == nil 成立。
	return prefix, nil
}

// Summary 返回一次可观测的对比演示结果，供 CLI 打印。
type Summary struct {
	BuggyOriginalAfterAppend []string
	BuggyErrIsNil            bool
	FixedOriginalAfterAppend []string
	FixedErrIsNil            bool
}

// RunDemo 执行一次直观对比：原切片 ["vip", "prod", "secret-token"] 取前 2 个并追加 "audit"。
func RunDemo() Summary {
	origBuggy := []string{"vip", "prod", "secret-token"}
	prefixBuggy, errBuggy := BuggyExtractPrefixAndValidate(origBuggy, 2)
	_ = append(prefixBuggy, "audit")

	origFixed := []string{"vip", "prod", "secret-token"}
	prefixFixed, errFixed := FixedExtractPrefixAndValidate(origFixed, 2)
	_ = append(prefixFixed, "audit")

	return Summary{
		BuggyOriginalAfterAppend: origBuggy,
		BuggyErrIsNil:            errBuggy == nil,
		FixedOriginalAfterAppend: origFixed,
		FixedErrIsNil:            errFixed == nil,
	}
}
