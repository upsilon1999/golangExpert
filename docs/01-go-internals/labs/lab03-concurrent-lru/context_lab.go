package main

import (
	"context"
	"errors"
	"time"
)

// traceIDKey 使用未导出的空结构体类型作为 context.WithValue 的键，
// 从编译器层面 100% 杜绝与其他包的字符串 Key 碰撞冲突。
type traceIDKey struct{}

// WithTraceID 将请求级追踪 ID 挂载到 Context 上。
func WithTraceID(ctx context.Context, traceID string) context.Context {
	return context.WithValue(ctx, traceIDKey{}, traceID)
}

// TraceIDFromContext 从 Context 安全提取 TraceID。
func TraceIDFromContext(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(traceIDKey{}).(string)
	return id, ok
}

// SleepWithContext 是生产级的“可中断睡眠”工具函数：
// 在等待期间同时监听 <-ctx.Done()，一旦上游取消或超时，立刻醒来退出，绝不傻等。
func SleepWithContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// ContextTreeReport 汇总树形取消规则的验证结果。
type ContextTreeReport struct {
	Child1CanceledAfterOwnCancel bool
	ParentStillAlive             bool
	SiblingStillAlive            bool
	SiblingCanceledAfterParent   bool
	TighterDeadlineInherited     bool
}

// DemoContextTreeCancellation 验证 Context 树的 3 条核心传播铁律：
//  1. 子节点取消绝不影响父节点与兄弟节点；
//  2. 父节点取消瞬间级联取消全部子孙节点；
//  3. 子节点设定的宽松超时绝不能突破父节点更紧的截止时间。
func DemoContextTreeCancellation() ContextTreeReport {
	parentCtx, cancelParent := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancelParent()

	child1Ctx, cancelChild1 := context.WithCancel(parentCtx)
	child2Ctx, cancelChild2 := context.WithTimeout(parentCtx, 10*time.Second) // 试图设 10s，但父节点只剩 200ms！
	defer cancelChild2()

	// 验证“超时取紧”规则：child2 的实际 Deadline 必须 <= parent 的 Deadline
	pDeadline, _ := parentCtx.Deadline()
	c2Deadline, _ := child2Ctx.Deadline()
	tighterInherited := !c2Deadline.After(pDeadline)

	// 1. 先单独取消 child1：验证父与兄弟丝毫不受影响
	cancelChild1()
	child1Canceled := errors.Is(child1Ctx.Err(), context.Canceled)
	parentAlive := parentCtx.Err() == nil
	siblingAlive := child2Ctx.Err() == nil

	// 2. 再取消 parent：验证兄弟节点 child2 立刻级联取消
	cancelParent()
	siblingCanceledAfterParent := errors.Is(child2Ctx.Err(), context.Canceled)

	return ContextTreeReport{
		Child1CanceledAfterOwnCancel: child1Canceled,
		ParentStillAlive:             parentAlive,
		SiblingStillAlive:            siblingAlive,
		SiblingCanceledAfterParent:   siblingCanceledAfterParent,
		TighterDeadlineInherited:     tighterInherited,
	}
}

var ErrClientDisconnected = errors.New("client closed browser tab")

// DemoCancelCause 演示 Go 1.20+ WithCancelCause：在保留 context.Canceled 兼容性的同时透传真实业务原因。
func DemoCancelCause() (err error, cause error) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)

	cancel(ErrClientDisconnected)
	return ctx.Err(), context.Cause(ctx)
}

// DemoWithoutCancelAudit 演示 Go 1.21+ context.WithoutCancel：
// 当上游 HTTP 请求 reqCtx 已经结束取消后，后台异步审计任务依然能读到 TraceID，
// 且能安全运行完毕（并自带独立超时保护，避免无限挂起）。
func DemoWithoutCancelAudit(reqCtx context.Context, cancelReq func()) (auditTraceID string, auditErr error) {
	// 1. 派生脱钩 Context：继承 TraceID 等 Value，但切断上游取消传播；再加 500ms 独立兜底超时
	detachedCtx, cancelAudit := context.WithTimeout(context.WithoutCancel(reqCtx), 500*time.Millisecond)

	done := make(chan struct{})
	go func() {
		defer close(done)
		defer cancelAudit()

		// 故意等 25ms，确保此时上游 reqCtx 已经被取消了！
		if err := SleepWithContext(detachedCtx, 25*time.Millisecond); err != nil {
			auditErr = err
			return
		}
		auditTraceID, _ = TraceIDFromContext(detachedCtx)
	}()

	// 模拟 HTTP 响应已发出，上游请求上下文立刻取消
	cancelReq()
	<-done
	return auditTraceID, auditErr
}
