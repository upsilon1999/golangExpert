package main

import "fmt"

// EscapeUser 用于配合 `go build -gcflags="-m" .` 直观观察 Go 编译器的逃逸分析决策。
type EscapeUser struct {
	ID   int
	Name string
}

// StackOnlySum 场景 1：纯局部值计算，返回值是值拷贝，没有外部指针引用它。
// 编译器判定：完全留在栈（Stack）上，函数返回即自动回收，零 GC 压力。
func StackOnlySum(a, b int) int {
	u := EscapeUser{ID: a + b, Name: "stack-local"}
	return u.ID
}

// ReturnPointerEscape 场景 2：返回局部变量的地址（指针逃逸）。
// 如果 u 留在栈上，函数一返回栈帧销毁，外部拿到的就是悬垂指针；
// 因此 Go 编译器在编译期自动决定 `moved to heap: u`，安全且省心，但带来一次堆分配。
func ReturnPointerEscape(name string) *EscapeUser {
	u := EscapeUser{ID: 42, Name: name}
	return &u
}

// InterfaceEscape 场景 3：动态接口装箱逃逸（如 fmt.Sprint / any）。
// fmt.Sprint 的参数类型是 ...any，底层反射可能保留或动态分发指针，
// 编译器无法在编译期证明值只活在栈里，往往触发 `escapes to heap`。
func InterfaceEscape(n int) string {
	return fmt.Sprint(n)
}

// DynamicSliceEscape 场景 4：切片返回外部或容量动态逃逸。
// 当切片的底层数组生命周期超出了函数本身（例如被返回给调用方），或者在早期 Go 版本中容量 n 编译期未知，
// 编译器会将其分配到堆上：`make([]int, n) escapes to heap`。
// （注：在 Go 1.25+ 中，仅在函数内部使用且不外泄的小动态切片，编译器可能会进一步优化到栈上，
// 因此永远不要靠死记口诀猜逃逸，必须以 `go build -gcflags="-m"` 的真实输出为准！）
func DynamicSliceEscape(n int) []int {
	buf := make([]int, n)
	if len(buf) > 0 {
		buf[0] = n
	}
	return buf
}

// FixedSmallSliceStack 场景 4 对照组：小尺寸、编译期常量长度切片且不向外返回。
// 编译器判定 `does not escape`，直接分配在栈上！
func FixedSmallSliceStack() int {
	buf := make([]int, 16)
	buf[0] = 99
	return buf[0]
}

// OversizedSliceEscape 场景 5：对象体积过大（即使长度是常量，超过栈分配阈值也会逃逸到堆）。
// 防止单个局部变量把 Goroutine 初始仅 2KB 的轻量栈瞬间撑爆。
func OversizedSliceEscape() int {
	buf := make([]byte, 128*1024) // 128 KB，超过 Go 编译器栈分配阈值（通常约 64 KB）
	buf[0] = 1
	return int(buf[0])
}

// ClosureEscape 场景 6：闭包捕获并修改局部变量。
// ClosureEscape 返回后 count 仍需被外部调用的闭包继续读写，因此 `moved to heap: count`。
func ClosureEscape() func() int {
	count := 0
	return func() int {
		count++
		return count
	}
}
