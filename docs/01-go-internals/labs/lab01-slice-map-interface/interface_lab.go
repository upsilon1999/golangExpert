package main

import "fmt"

// ==================== 结构体嵌入组合 ====================

type AuditMeta struct {
	CreatedBy string
}

func (a AuditMeta) AuditTag() string {
	return "created_by=" + a.CreatedBy
}

type OrderRecord struct {
	AuditMeta
	ID int64
}

// ==================== 著名的 Typed nil 接口陷阱 ====================

type ValidationError struct {
	Field string
}

func (e *ValidationError) Error() string {
	return "invalid field: " + e.Field
}

// BrokenValidate 反面教材：返回具体类型 *ValidationError 的 nil 指针，
// 装入 error 接口后变成 (type=*ValidationError, data=nil)，导致调用方 err != nil 为 true！
func BrokenValidate(name string) error {
	var err *ValidationError
	if name == "" {
		err = &ValidationError{Field: "name"}
	}
	return err
}

// SafeValidate 正确做法：无错误时永远显式返回裸 nil（type=nil, data=nil）。
func SafeValidate(name string) error {
	if name == "" {
		return &ValidationError{Field: "name"}
	}
	return nil
}

// ==================== 消费方定义小接口 + 编译期校验 + Mock ====================

type Notifier interface {
	Notify(to, msg string) error
}

type OrderService struct {
	notifier Notifier
}

func NewOrderService(n Notifier) *OrderService {
	return &OrderService{notifier: n}
}

func (s *OrderService) CompleteOrder(userEmail string, orderID int64) error {
	if s.notifier == nil {
		return fmt.Errorf("notifier is not configured")
	}
	return s.notifier.Notify(userEmail, fmt.Sprintf("Order #%d completed", orderID))
}

type MockNotifier struct {
	Sent []string
}

// 编译期接口实现校验：零内存分配，确保 *MockNotifier 始终满足 Notifier 接口
var _ Notifier = (*MockNotifier)(nil)

func (m *MockNotifier) Notify(to, msg string) error {
	m.Sent = append(m.Sent, to+":"+msg)
	return nil
}

// DescribeAny 演示安全的 Type Switch 类型分支判断
func DescribeAny(v any) string {
	switch val := v.(type) {
	case nil:
		return "nil"
	case int:
		return fmt.Sprintf("int(%d)", val)
	case string:
		return fmt.Sprintf("string(%s)", val)
	default:
		return fmt.Sprintf("other(%T)", val)
	}
}
