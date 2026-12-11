package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/golangExpert/ai-code-review-suite/internal/case01memory"
	"github.com/golangExpert/ai-code-review-suite/internal/case02leak"
	"github.com/golangExpert/ai-code-review-suite/internal/case03race"
	"github.com/golangExpert/ai-code-review-suite/internal/case04http"
	"github.com/golangExpert/ai-code-review-suite/internal/case05txgorm"
	"github.com/golangExpert/ai-code-review-suite/internal/case06bigtable"
	"github.com/golangExpert/ai-code-review-suite/internal/case07security"
	"github.com/golangExpert/ai-code-review-suite/internal/case08cache"
	"github.com/golangExpert/ai-code-review-suite/internal/case09mq"
	"github.com/golangExpert/ai-code-review-suite/internal/case10llmgateway"
	"github.com/golangExpert/ai-code-review-suite/internal/case11rag"
	"github.com/golangExpert/ai-code-review-suite/internal/case12agent"
)

func main() {
	caseFlag := flag.String("case", "all", "指定要运行的审计题编号：all 或 1 ~ 12")
	flag.Parse()

	target := strings.ToLower(strings.TrimSpace(*caseFlag))
	cases := []struct {
		id    string
		title string
		run   func()
	}{
		{
			id:    "1",
			title: "Case 01 [内存与接口] Slice 共享底层数组污染 + 带类型 nil 接口陷阱",
			run: func() {
				s := case01memory.RunDemo()
				fmt.Printf("  AI Buggy : 原数组=%v (secret-token被覆盖!), 正常路径 err==nil? %v\n", s.BuggyOriginalAfterAppend, s.BuggyErrIsNil)
				fmt.Printf("  Fixed    : 原数组=%v (完好无损), 正常路径 err==nil? %v\n", s.FixedOriginalAfterAppend, s.FixedErrIsNil)
			},
		},
		{
			id:    "2",
			title: "Case 02 [资源泄漏] 无缓冲 Channel 超时协程泄漏 + 循环 time.After 陷阱",
			run: func() {
				s := case02leak.RunDemo()
				fmt.Printf("  AI Buggy : 20次超时后净泄漏 Goroutine=%d 个 (3天后静默OOMKill 137)\n", s.BuggyLeakedGoroutines)
				fmt.Printf("  Fixed    : 20次超时后净泄漏 Goroutine=%d 个 (有界缓冲+ctx撤退+复用Timer)\n", s.FixedLeakedGoroutines)
			},
		},
		{
			id:    "3",
			title: "Case 03 [并发竞态] RLock 隐蔽写状态 Data Race + 无上限 go func() 扇出",
			run: func() {
				s := case03race.RunDemo()
				fmt.Printf("  AI Buggy : 60任务无上限扇出峰值并发=%d (提示: 运行 go test -race -tags=showrace ./internal/case03race/... 现场抓 Data Race)\n", s.BuggyPeakInFlight)
				fmt.Printf("  Fixed    : Lock互斥+atomic精准命中=%d/1000, 有界信号量峰值并发=%d (<=8)\n", s.FixedHits, s.FixedPeakInFlight)
			},
		},
		{
			id:    "4",
			title: "Case 04 [HTTP/Gin] Abort 漏 return + 异步复用 Context 串号 + HTTP 连接不复用",
			run: func() {
				s := case04http.RunDemo()
				fmt.Printf("  AI Buggy : 越权执行=%v, 审计日志串号=%s(应为user-A), 10次请求新建TCP=%d条\n",
					s.BuggyUnauthorizedExecuted, s.BuggyAuditRecordedUser, s.BuggyNewTCPConns)
				fmt.Printf("  Fixed    : 越权执行=%v, 审计日志用户=%s, 10次请求复用TCP=%d条\n",
					s.FixedUnauthorizedExecuted, s.FixedAuditRecordedUser, s.FixedNewTCPConns)
			},
		},
		{
			id:    "5",
			title: "Case 05 [事务/GORM] 先查后改并发超卖 + GORM 零值更新丢失 + 事务误用外层 db",
			run: func() {
				s := case05txgorm.RunDemo()
				fmt.Printf("  AI Buggy : 余额100每次扣60并发成功=%d次(超卖!), 冻结后Active=%v/Quota=%d(零值丢失!), 回滚后余额=%d(事务逃逸!)\n",
					s.BuggyOversellSuccessCount, s.BuggyAccountActiveAfter, s.BuggyAccountQuotaAfter, s.BuggyBalanceAfterRollback)
				fmt.Printf("  Fixed    : 原子条件扣款成功=%d次, 冻结后Active=%v/Quota=%d, 事务回滚后余额=%d\n",
					s.FixedAtomicSuccessCount, s.FixedAccountActiveAfter, s.FixedAccountQuotaAfter, s.FixedBalanceAfterRollback)
			},
		},
		{
			id:    "6",
			title: "Case 06 [百万大表] 深分页 OFFSET + 盲目 COUNT(*) + N+1 + 全量导出 OOM",
			run: func() {
				s := case06bigtable.RunDemo()
				fmt.Printf("  AI Buggy : 翻第4501页扫描=%d行, SQL往返=%d次, 导出峰值常驻内存=%d行\n",
					s.BuggyRowsScanned, s.BuggyQueryCount, s.BuggyExportPeakRows)
				fmt.Printf("  Fixed    : Keyset+批量ANY扫描=%d行, SQL往返=%d次, 游标流式导出峰值=%d行(总导出%d行)\n",
					s.FixedRowsScanned, s.FixedQueryCount, s.FixedExportPeakRows, s.FixedExportTotalRows)
			},
		},
		{
			id:    "7",
			title: "Case 07 [安全红线] 密码哈希泄露 + ORDER BY SQL注入 + IDOR 越权 + JWT alg=none",
			run: func() {
				s := case07security.RunDemo()
				fmt.Printf("  AI Buggy : 泄密码哈希=%v, SQLi注入成功=%v, IDOR偷看他人账单=%v, 伪造alg=none通过=%v\n",
					s.BuggyJSONLeaksPasswordHash, s.BuggySQLiPayloadInjected, s.BuggyIDORLeakedOtherUser, s.BuggyAlgNoneAccepted)
				fmt.Printf("  Fixed    : 泄密码哈希=%v, SQLi已拦截=%v, IDOR已阻断=%v, 伪造alg=none已拒=%v\n",
					s.FixedJSONLeaksPasswordHash, s.FixedSQLiRejected, s.FixedIDORBlocked, s.FixedAlgNoneRejected)
			},
		},
		{
			id:    "8",
			title: "Case 08 [缓存与锁] 分布式锁裸 DEL 误删他人锁 + 裸 Singleflight 连坐取消",
			run: func() {
				s := case08cache.RunDemo()
				fmt.Printf("  AI Buggy : WorkerB锁是否健在=%v(被A误删!), 健康搭车请求报错=%v\n",
					s.BuggyWorkerBLockStillHeld, s.BuggyHealthyCallerErr)
				fmt.Printf("  Fixed    : WorkerB锁是否健在=%v(Lua校验保护), 健康请求成功=%q (DB回源=%d次)\n",
					s.FixedWorkerBLockStillHeld, s.FixedHealthyCallerVal, s.FixedDBHits)
			},
		},
		{
			id:    "9",
			title: "Case 09 [MQ/一致性] DB+MQ双写丢单 + 无DLQ毒丸阻塞 + 无幂等双倍扣款",
			run: func() {
				s := case09mq.RunDemo()
				fmt.Printf("  AI Buggy : 订单落库但MQ永久丢事件=%v, 毒丸卡死分区=%v, 重复投递实扣=%d(多扣100!)\n",
					s.BuggyOrderSavedButEventLost, s.BuggyBlockedOnPoison, s.BuggyDoubleCharged)
				fmt.Printf("  Fixed    : Outbox恢复后补发成功=%v, 健康订单处理=%d笔, 精准实扣=%d, 毒丸入DLQ=%d条\n",
					s.FixedOutboxDeliveredAfterUp, s.FixedHealthyProcessed, s.FixedExactCharged, s.FixedDLQCount)
			},
		},
		{
			id:    "10",
			title: "Case 10 [LLM Gateway] 64KB Scanner 崩帧 + 断连 r.Context() 丢账 + float64 漂移",
			run: func() {
				s := case10llmgateway.RunDemo()
				fmt.Printf("  AI Buggy : 80KB帧报错=%v, 断连记账失败=%d次/实收=%d MicroUSD, float64漂移=%v\n",
					s.BuggyLargeFrameErr, s.BuggyBillingFailures, s.BuggyBilledMicroUSD, s.FloatSumHasDrift)
				fmt.Printf("  Fixed    : 80KB帧读通=%d帧, WithoutCancel失败=%d次/实收=%d MicroUSD, 整数精确=%d MicroUSD\n",
					s.FixedLargeFrameChunks, s.FixedBillingFailures, s.FixedBilledMicroUSD, s.FixedExactMicroUSDSum)
			},
		},
		{
			id:    "11",
			title: "Case 11 [企业级 RAG] 按字节切中文乱码 + HNSW 操作符错配 + RRF 跨租户泄露",
			run: func() {
				s := case11rag.RunDemo()
				fmt.Printf("  AI Buggy : 非法UTF-8切片=%d个, HNSW索引匹配=%v(全表扫!), 跨租户泄露文档=%d条\n",
					s.BuggyInvalidUTF8Chunks, s.BuggyHNSWAligned, s.BuggyCrossTenantLeaks)
				fmt.Printf("  Fixed    : 非法UTF-8切片=%d个, HNSW索引匹配=%v, 跨租户泄露文档=%d条\n",
					s.FixedInvalidUTF8Chunks, s.FixedHNSWAligned, s.FixedCrossTenantLeaks)
			},
		},
		{
			id:    "12",
			title: "Case 12 [Agent 状态机] 无界死循环 + Tool Schema 越权注入 + 随机幂等键 + 僵尸 RUNNING",
			run: func() {
				s := case12agent.RunDemo()
				fmt.Printf("  AI Buggy : 空转步数=%d, 越权访问租户=%s, 重试3次实建工单=%d张, 超时后状态=%s(僵尸!)\n",
					s.BuggyStepsBurned, s.BuggyAccessedTenant, s.BuggyTicketsCreated, s.BuggyStatusAfterAbort)
				fmt.Printf("  Fixed    : 熔断步数=%d, 强锁鉴权租户=%s, 确定性幂等实建=%d张, 独立ctx终态=%s\n",
					s.FixedStepsBurned, s.FixedAccessedTenant, s.FixedTicketsCreated, s.FixedStatusAfterAbort)
			},
		},
	}

	fmt.Println("================================================================================")
	fmt.Println("  golangExpert — 12 道 AI 生成 Go 代码审计题可运行对比验证套件 (AI Buggy vs Fixed)")
	fmt.Println("================================================================================")

	ran := 0
	for _, c := range cases {
		if target != "all" && target != c.id {
			continue
		}
		fmt.Printf("\n[%s]\n", c.title)
		c.run()
		ran++
	}
	if ran == 0 {
		fmt.Fprintf(os.Stderr, "未找到编号 %q，请使用 --case=all 或 --case=1 ~ 12\n", *caseFlag)
		os.Exit(2)
	}
	fmt.Println("\n================================================================================")
	fmt.Println("  验收完毕！提示：运行 go test -race -count=1 -v ./... 可验证全部 12 组自动化断言。")
	fmt.Println("================================================================================")
}
