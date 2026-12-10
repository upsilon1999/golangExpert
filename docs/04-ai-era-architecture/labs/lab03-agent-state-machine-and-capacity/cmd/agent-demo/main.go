package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/golangExpert/lab03-agent-state-machine-and-capacity/internal/agent"
)

func main() {
	fmt.Println("===================================================================")
	fmt.Println(" Mini-Lab 3A — 持久化 Agent 异步状态机、断点恢复、幂等副作用与四维熔断")
	fmt.Println("===================================================================")

	runScenario1NormalWithSSE()
	runScenario2CrashAndResume()
	runScenario3CircuitBreakers()
	runScenario4SlowToolGracefulDegrade()
}

func runScenario1NormalWithSSE() {
	fmt.Println("\n[场景 1] 正常多步 ReAct 协同（查知识库 -> 算费用 -> 幂等建工单 -> 总结回答）+ SSE 事件流")
	ctx := context.Background()
	store := agent.NewMemoryStore()
	ledger := agent.NewSideEffectTicketLedger()
	tools := agent.NewToolRegistry()
	agent.RegisterDemoTools(tools, ledger)
	broker := agent.NewProgressBroker()

	run := &agent.AgentRun{
		ID:       "run-demo-01",
		TenantID: "tenant-acme",
		Goal:     "请排查 ERR_PGV_4092 的修复方法，核算 50 万输入 + 10 万输出 Token 的回刷成本，并建一张跟进工单",
	}
	_ = store.CreateRun(ctx, run)

	subCtx, subCancel := context.WithCancel(ctx)
	defer subCancel()
	evCh, unsub := broker.Subscribe(subCtx, run.ID, 32)
	defer unsub()

	claimed, _ := store.ClaimNextRun(ctx, "worker-01", 10*time.Second)
	eng := &agent.Engine{
		WorkerID: "worker-01",
		Store:    store,
		LLM:      agent.NewMockScriptedLLM(agent.ScenarioNormalMultiStep),
		Tools:    tools,
		Broker:   broker,
		Policy:   agent.DefaultBudgetPolicy(),
	}
	if err := eng.ProcessRun(ctx, claimed); err != nil {
		fmt.Printf("  执行异常: %v\n", err)
		return
	}

	// 打印模拟 SSE 推流事件
	for len(evCh) > 0 {
		ev := <-evCh
		fmt.Printf("  [SSE #%d] status=%-12s step=%d | %s\n", ev.Seq, ev.Status, ev.StepNo, ev.Summary)
	}
	finalRun, _ := store.GetRun(ctx, run.ID)
	fmt.Printf("  -> 终态=%s, 总步数=%d, 累计Token=%d (in=%d, out=%d), 外部工单数=%d\n",
		finalRun.Status, finalRun.CurrentStep, finalRun.TotalTokens(),
		finalRun.TotalPromptTokens, finalRun.TotalCompletionTokens, ledger.CreatedCount())
	fmt.Printf("  -> 最终回答:\n%s\n", finalRun.FinalAnswer)
}

func runScenario2CrashAndResume() {
	fmt.Println("\n[场景 2] 生产级高危演练：Worker A 跑完 Step 2 突发 OOMKill -> Worker B 在 Step 3 写完工单但未落库前再崩 -> Worker C 断点续跑零重复建单！")
	ctx := context.Background()
	store := agent.NewMemoryStore()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	store.SetClock(func() time.Time { return now })

	ledger := agent.NewSideEffectTicketLedger()
	tools := agent.NewToolRegistry()
	agent.RegisterDemoTools(tools, ledger)

	run := &agent.AgentRun{
		ID:       "run-crash-02",
		TenantID: "tenant-acme",
		Goal:     "排查 ERR_PGV_4092 并创建工单",
	}
	_ = store.CreateRun(ctx, run)

	// Worker A：执行 Step 1 & Step 2 后崩溃
	claimedA, _ := store.ClaimNextRun(ctx, "worker-A", 5*time.Second)
	engA := &agent.Engine{
		WorkerID:                  "worker-A",
		Store:                     store,
		LLM:                       agent.NewMockScriptedLLM(agent.ScenarioNormalMultiStep),
		Tools:                     tools,
		Policy:                    agent.DefaultBudgetPolicy(),
		FaultInjectCrashAfterStep: 2,
	}
	errA := engA.ProcessRun(ctx, claimedA)
	fmt.Printf("  [Worker A] 结果: %v（此时已持久化 Step 1 & Step 2）\n", errA)

	// 模拟租约过期，Worker B 接管但在 Step 3 调用 create_ticket 成功后、写回检查点前瞬间崩溃
	now = now.Add(6 * time.Second)
	claimedB, _ := store.ClaimNextRun(ctx, "worker-B", 5*time.Second)
	engB := &agent.Engine{
		WorkerID:                             "worker-B",
		Store:                                store,
		LLM:                                  agent.NewMockScriptedLLM(agent.ScenarioNormalMultiStep),
		Tools:                                tools,
		Policy:                               agent.DefaultBudgetPolicy(),
		FaultInjectCrashBeforeCheckpointStep: 3,
	}
	errB := engB.ProcessRun(ctx, claimedB)
	fmt.Printf("  [Worker B] 从 Step %d 续跑，在 Step 3 建单后落库前崩溃: %v（外部已建工单=%d）\n",
		claimedB.CurrentStep, errB, ledger.CreatedCount())

	// 模拟租约再次过期，Worker C 接管并携带完全相同的确定性 idempotencyKey 重试 Step 3
	now = now.Add(6 * time.Second)
	claimedC, _ := store.ClaimNextRun(ctx, "worker-C", 5*time.Second)
	engC := &agent.Engine{
		WorkerID: "worker-C",
		Store:    store,
		LLM:      agent.NewMockScriptedLLM(agent.ScenarioNormalMultiStep),
		Tools:    tools,
		Policy:   agent.DefaultBudgetPolicy(),
	}
	errC := engC.ProcessRun(ctx, claimedC)
	finalRun, _ := store.GetRun(ctx, run.ID)
	fmt.Printf("  [Worker C] 接管续跑完成 err=%v, 终态=%s\n", errC, finalRun.Status)
	fmt.Printf("  -> 铁证核查：search_kb 调用=%d次(零重跑!), calc_token_cost 调用=%d次(零重跑!), create_ticket 调用=%d次, 外部系统真实新建工单数=%d(幂等键防重成功!)\n",
		tools.CallCount("search_kb"), tools.CallCount("calc_token_cost"),
		tools.CallCount("create_ticket"), ledger.CreatedCount())
}

func runScenario3CircuitBreakers() {
	fmt.Println("\n[场景 3] 四维硬熔断防烧钱演练（死循环拦截 + MaxSteps 拦截 + Token 预算拦截）")
	ctx := context.Background()

	cases := []struct {
		label    string
		scenario agent.MockScenario
		policy   agent.BudgetPolicy
	}{
		{
			label:    "A. 模型抽风重复调用同一工具",
			scenario: agent.ScenarioInfiniteLoop,
			policy:   agent.DefaultBudgetPolicy(),
		},
		{
			label:    "B. 模型不断换关键词无限探索 (MaxSteps=3)",
			scenario: agent.ScenarioMaxStepsOnly,
			policy: agent.BudgetPolicy{
				MaxSteps:               3,
				MaxTotalTokens:         10000,
				RunTimeout:             10 * time.Second,
				DefaultToolTimeout:     2 * time.Second,
				MaxToolOutputBytes:     1024,
				MaxConsecutiveSameCall: 5,
			},
		},
		{
			label:    "C. 上下文二次膨胀触发 Token 预算硬熔断 (MaxTotalTokens=5000)",
			scenario: agent.ScenarioTokenExplosion,
			policy: agent.BudgetPolicy{
				MaxSteps:               10,
				MaxTotalTokens:         5000,
				RunTimeout:             10 * time.Second,
				DefaultToolTimeout:     2 * time.Second,
				MaxToolOutputBytes:     1024,
				MaxConsecutiveSameCall: 5,
			},
		},
	}

	for i, c := range cases {
		store := agent.NewMemoryStore()
		tools := agent.NewToolRegistry()
		agent.RegisterDemoTools(tools, agent.NewSideEffectTicketLedger())
		run := &agent.AgentRun{ID: fmt.Sprintf("run-cb-%d", i+1), Goal: c.label}
		_ = store.CreateRun(ctx, run)
		claimed, _ := store.ClaimNextRun(ctx, "worker-cb", 5*time.Second)

		eng := &agent.Engine{
			WorkerID: "worker-cb",
			Store:    store,
			LLM:      agent.NewMockScriptedLLM(c.scenario),
			Tools:    tools,
			Policy:   c.policy,
		}
		err := eng.ProcessRun(ctx, claimed)
		got, _ := store.GetRun(ctx, run.ID)
		fmt.Printf("  [%s] -> 终态=%s, 已跑步数=%d, 累计Token=%d, 拦截原因=%v\n",
			c.label, got.Status, got.CurrentStep, got.TotalTokens(), err)
	}
}

func runScenario4SlowToolGracefulDegrade() {
	fmt.Println("\n[场景 4] 单工具超时隔离（150ms 截断 2s 慢接口）-> 将超时作为 Error Observation 交由模型优雅降级")
	ctx := context.Background()
	store := agent.NewMemoryStore()
	tools := agent.NewToolRegistry()
	agent.RegisterDemoTools(tools, agent.NewSideEffectTicketLedger())

	run := &agent.AgentRun{ID: "run-slow-04", Goal: "检查外部系统实时健康状态"}
	_ = store.CreateRun(ctx, run)
	claimed, _ := store.ClaimNextRun(ctx, "worker-slow", 5*time.Second)

	start := time.Now()
	eng := &agent.Engine{
		WorkerID: "worker-slow",
		Store:    store,
		LLM:      agent.NewMockScriptedLLM(agent.ScenarioSlowTool),
		Tools:    tools,
		Policy:   agent.DefaultBudgetPolicy(),
	}
	err := eng.ProcessRun(ctx, claimed)
	got, _ := store.GetRun(ctx, run.ID)
	if err != nil && !errors.Is(err, agent.ErrRunTimeout) {
		fmt.Printf("  异常: %v\n", err)
		return
	}
	fmt.Printf("  -> 总耗时=%dms（绝未死等 2000ms!）, 终态=%s\n  -> 降级回答: %s\n",
		time.Since(start).Milliseconds(), got.Status, got.FinalAnswer)
}
