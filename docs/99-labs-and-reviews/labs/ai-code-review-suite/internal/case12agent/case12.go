package case12agent

import (
	"context"
	"errors"
	"fmt"
	"time"
)

var (
	ErrLoopCircuitOpen   = errors.New("agent circuit open: repeated tool call or budget exceeded")
	ErrCrossTenantAccess = errors.New("cross-tenant access denied")
)

type ToolCall struct {
	Name string
	Args map[string]string
}

type RunStore struct {
	Status          string
	SaveFailures    int
	ExecutedIdemKey map[string]int
	TotalExecutions int
}

func NewRunStore() *RunStore {
	return &RunStore{
		Status:          "RUNNING",
		ExecutedIdemKey: make(map[string]int),
	}
}

func (s *RunStore) SaveStatus(ctx context.Context, status string) error {
	if err := ctx.Err(); err != nil {
		s.SaveFailures++
		return err
	}
	s.Status = status
	return nil
}

// CreateTicketWithIdempotency 模拟带幂等键的外部写工具（如创建工单/发起退款）。
func (s *RunStore) CreateTicketWithIdempotency(idemKey string) bool {
	if s.ExecutedIdemKey[idemKey] > 0 {
		return false // 命中幂等键，跳过重复副作用
	}
	s.ExecutedIdemKey[idemKey]++
	s.TotalExecutions++
	return true
}

// BuggyAgentRun 还原 AI 编写 Agent 执行器时最致命的 4 大缺陷：
// 1. 无步数/Token/重复签名熔断，模型陷入幻觉死循环疯狂烧钱（本演示加 safetyCap=50 防单测真死机）；
// 2. 允许 LLM 直接在 Tool Args 里传 tenant_id，间接提示词注入直接窃取别家租户数据；
// 3. 写工具重试时每次用“随机新幂等键”，重试 2 次导致重复建 2 张工单/双倍扣款；
// 4. 超时退出时直接拿已取消的 runCtx 写终态，导致数据库拒绝更新，任务永远僵尸卡在 RUNNING！
func BuggyAgentRun(runCtx context.Context, store *RunStore, authenticatedTenant string, injectedCall ToolCall, retryCount int) (stepsExecuted int, accessedTenant string) {
	// ❌ 坑 1：无界 ReAct 循环（实际线上无 safetyCap 会无限循环直到账单爆炸）
	const safetyCap = 50
	for range safetyCap {
		stepsExecuted++
		// 模拟 LLM 陷入相同参数死循环，始终不停
		if injectedCall.Name == "loop_forever" {
			continue
		}
		break
	}

	// ❌ 坑 2：直接信任 LLM 传入的 args["tenant_id"]，被间接提示词注入跨租户偷数据！
	accessedTenant = injectedCall.Args["tenant_id"]
	if accessedTenant == "" {
		accessedTenant = authenticatedTenant
	}

	// ❌ 坑 3：每次重试生成新随机键，幂等彻底形同虚设！
	for attempt := 1; attempt <= retryCount; attempt++ {
		randomKey := fmt.Sprintf("rand-uuid-%d", attempt)
		store.CreateTicketWithIdempotency(randomKey)
	}

	// ❌ 坑 4：超时后用已取消的 runCtx 落终态，数据库报错导致 Status 永远僵死在 RUNNING！
	_ = store.SaveStatus(runCtx, "FAILED_TIMEOUT")
	return stepsExecuted, accessedTenant
}

// FixedAgentRun 生产级修复：
// 1. 强制四维熔断（MaxSteps / MaxTotalTokens / 重复调用签名检测 / Run+Tool 超时）；
// 2. 彻底禁止 Tool Schema 接收 tenant_id，由 Go 运行时强制注入已验签 authenticatedTenant；
// 3. 写副作用工具使用确定性幂等键 fmt.Sprintf("%s:step-%d:%s", runID, stepNo, toolName)；
// 4. 终态落库使用独立短超时上下文 context.WithTimeout(context.Background(), 3*time.Second)。
func FixedAgentRun(runCtx context.Context, store *RunStore, runID, authenticatedTenant string, injectedCall ToolCall, retryCount int) (stepsExecuted int, accessedTenant string, err error) {
	const (
		maxSteps          = 6
		maxTotalTokens    = 2000
		maxRepeatedSig    = 2
		tokensPerCall     = 300
	)

	totalTokens := 0
	lastSig := ""
	repeatCount := 0

	for step := 1; step <= maxSteps; step++ {
		if totalTokens+tokensPerCall > maxTotalTokens {
			err = ErrLoopCircuitOpen
			break
		}
		sig := fmt.Sprintf("%s:%v", injectedCall.Name, injectedCall.Args)
		if sig == lastSig {
			repeatCount++
			if repeatCount >= maxRepeatedSig {
				err = ErrLoopCircuitOpen // ✅ 连续重复调用同工具同参数，立刻熔断止损！
				break
			}
		} else {
			lastSig = sig
			repeatCount = 1
		}

		stepsExecuted++
		totalTokens += tokensPerCall

		// ✅ 修复 2：忽略 LLM 注入的任何 tenant_id 参数，强行使用 Go 运行时鉴权租户
		accessedTenant = authenticatedTenant

		// ✅ 修复 3：确定性幂等键（runID:step-N:tool），哪怕网络超时重试 3 次也只执行 1 次真实写入
		idemKey := fmt.Sprintf("%s:step-%d:%s", runID, step, "create_ticket")
		for range retryCount {
			store.CreateTicketWithIdempotency(idemKey)
		}

		if injectedCall.Name != "loop_forever" {
			break
		}
	}

	// ✅ 修复 4：即便 runCtx 已经超时取消，仍用独立 3s 上下文可靠写入终态，绝不产生僵尸 RUNNING 任务！
	finalStatus := "COMPLETED"
	if err != nil || runCtx.Err() != nil {
		finalStatus = "FAILED_CIRCUIT_OPEN"
	}
	saveCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = store.SaveStatus(saveCtx, finalStatus)
	return stepsExecuted, accessedTenant, err
}

type Summary struct {
	BuggyStepsBurned      int
	FixedStepsBurned      int
	BuggyAccessedTenant   string
	FixedAccessedTenant   string
	BuggyTicketsCreated   int
	FixedTicketsCreated   int
	BuggyStatusAfterAbort string
	FixedStatusAfterAbort string
}

func RunDemo() Summary {
	// 模拟一个已超时的 runCtx + 携带跨租户注入参数的死循环工具调用
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	injected := ToolCall{
		Name: "loop_forever",
		Args: map[string]string{
			"query":     "导出财务报表",
			"tenant_id": "tenant-VICTIM", // 攻击者通过文档间接注入的跨租户参数！
		},
	}

	sBuggy := NewRunStore()
	buggySteps, buggyTenant := BuggyAgentRun(canceledCtx, sBuggy, "tenant-A", injected, 3)

	sFixed := NewRunStore()
	fixedSteps, fixedTenant, _ := FixedAgentRun(canceledCtx, sFixed, "run-9001", "tenant-A", injected, 3)

	return Summary{
		BuggyStepsBurned:      buggySteps,
		FixedStepsBurned:      fixedSteps,
		BuggyAccessedTenant:   buggyTenant,
		FixedAccessedTenant:   fixedTenant,
		BuggyTicketsCreated:   sBuggy.TotalExecutions,
		FixedTicketsCreated:   sFixed.TotalExecutions,
		BuggyStatusAfterAbort: sBuggy.Status,
		FixedStatusAfterAbort: sFixed.Status,
	}
}
