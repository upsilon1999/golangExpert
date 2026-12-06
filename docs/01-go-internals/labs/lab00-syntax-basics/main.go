package main

import (
	"encoding/json"
	"fmt"
	"strconv"
	"unsafe"
)

// ==================== 00a：类型定义与 iota 权限位掩码 ====================

type UserID int64

type Permission uint8

const (
	PermRead   Permission = 1 << iota // 0001 (1)
	PermWrite                         // 0010 (2)
	PermDelete                        // 0100 (4)
	PermAdmin                         // 1000 (8)
)

func HasPermission(p, flag Permission) bool {
	return p&flag == flag
}

func RevokePermission(p, flag Permission) Permission {
	return p &^ flag
}

// ==================== 00b：函数、闭包、defer 与结构体 ====================

func SumAll(nums ...int) int {
	total := 0
	for _, n := range nums {
		total += n
	}
	return total
}

func NewCounter(start int) func(int) int {
	total := start
	return func(delta int) int {
		total += delta
		return total
	}
}

// DeferEagerVsClosure 同时演示 defer 的两个关键规则：
// 1. 直接传参的 snapshot 在 defer 注册时立刻求值（锁定为 10）
// 2. 闭包直接访问命名返回值 finalVal，在 return 写入 100 后再加 5 变成 105
func DeferEagerVsClosure() (finalVal int, eagerSnapshot int) {
	finalVal = 10

	defer func(snap int) {
		eagerSnapshot = snap
	}(finalVal)

	defer func() {
		finalVal += 5
	}()

	return 100, 0
}

type TaskDTO struct {
	ID     int64  `json:"id"`
	Title  string `json:"title"`
	Note   string `json:"note,omitempty"`
	Secret string `json:"-"`
}

// ==================== 01：内存对齐、指针与方法接收者 ====================

type BadLayout struct {
	Paid    bool
	OrderID int64
	Active  bool
}

type GoodLayout struct {
	OrderID int64
	Paid    bool
	Active  bool
}

type Wallet struct {
	Owner        string
	BalanceCents int64
}

// DepositBroken 演示值接收者坑：只改了副本，原结构体不变
func (w Wallet) DepositBroken(cents int64) {
	w.BalanceCents += cents
}

// Deposit 正确做法：指针接收者修改原对象，并防御 nil 指针
func (w *Wallet) Deposit(cents int64) {
	if w == nil {
		return
	}
	w.BalanceCents += cents
}

// RebindPointerOnly 演示 Go 传指针本质仍是拷贝地址值：
// 在函数内把形参 p 指向新对象，不会改变调用方持有的原指针
func RebindPointerOnly(p *Wallet) {
	p = &Wallet{Owner: "Replaced", BalanceCents: 999999}
	_ = p
}

func main() {
	fmt.Println("=== 1. [00a] iota 权限位掩码与 strconv ===")
	const defaultUID = 1001
	var uid UserID = defaultUID
	role := PermRead | PermWrite
	fmt.Printf("uid=%d 初始权限=%04b 可写=%v\n", uid, role, HasPermission(role, PermWrite))
	role = RevokePermission(role, PermWrite)
	fmt.Printf("移除写权限后=%04b 可写=%v\n", role, HasPermission(role, PermWrite))
	fmt.Printf("string(rune(65))=%q vs strconv.Itoa(65)=%q\n\n", string(rune(65)), strconv.Itoa(65))

	fmt.Println("=== 2. [00b] 闭包、defer 求值与 Struct JSON ===")
	c := NewCounter(10)
	fmt.Printf("闭包累加: %d -> %d\n", c(5), c(3))
	finalVal, snap := DeferEagerVsClosure()
	fmt.Printf("defer 实测: finalVal=%d (命名返回值被 defer 修改), eagerSnapshot=%d (注册时立即锁定)\n", finalVal, snap)
	rawJSON, _ := json.Marshal(TaskDTO{ID: 1, Title: "Learn Go", Secret: "never-leak"})
	fmt.Printf("Struct JSON（忽略空 Note 与 Secret）: %s\n\n", string(rawJSON))

	fmt.Println("=== 3. [01] Struct 内存对齐与值/指针接收者 ===")
	fmt.Printf("BadLayout  sizeof=%d bytes (offsets: Paid=%d, OrderID=%d, Active=%d)\n",
		unsafe.Sizeof(BadLayout{}),
		unsafe.Offsetof(BadLayout{}.Paid),
		unsafe.Offsetof(BadLayout{}.OrderID),
		unsafe.Offsetof(BadLayout{}.Active),
	)
	fmt.Printf("GoodLayout sizeof=%d bytes (offsets: OrderID=%d, Paid=%d, Active=%d)\n",
		unsafe.Sizeof(GoodLayout{}),
		unsafe.Offsetof(GoodLayout{}.OrderID),
		unsafe.Offsetof(GoodLayout{}.Paid),
		unsafe.Offsetof(GoodLayout{}.Active),
	)

	w := Wallet{Owner: "Alice", BalanceCents: 1000}
	w.DepositBroken(500)
	fmt.Printf("值接收者 DepositBroken 后余额: %d (未生效)\n", w.BalanceCents)
	w.Deposit(500)
	fmt.Printf("指针接收者 Deposit 后余额:     %d (已生效)\n", w.BalanceCents)
}
