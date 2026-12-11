package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"net/http/pprof"
	"os"
	"time"

	"github.com/golangExpert/troubleshooting-suite/internal/lab01goroutine"
	"github.com/golangExpert/troubleshooting-suite/internal/lab02connpool"
	"github.com/golangExpert/troubleshooting-suite/internal/lab03slowapi"
	"github.com/golangExpert/troubleshooting-suite/internal/lab04deadlock"
	"github.com/golangExpert/troubleshooting-suite/internal/lab05avalanche"
	"github.com/golangExpert/troubleshooting-suite/internal/lab06mqlag"
	"github.com/golangExpert/troubleshooting-suite/internal/lab07sseleak"
)

func main() {
	labFlag := flag.String("lab", "all", "要运行的故障实验编号: 1|2|3|4|5|6|7|all")
	pprofHold := flag.Duration("pprof-hold", 0, "可选：在 127.0.0.1:6060 挂载独立 pprof 端口并保持泄露协程存活指定时长（如 30s）方便手工 pprof 抓包")
	flag.Parse()

	if *pprofHold > 0 {
		runInteractivePprofLab(*pprofHold)
		return
	}

	runOne := func(id string) {
		switch id {
		case "1":
			runLab1()
		case "2":
			runLab2()
		case "3":
			runLab3()
		case "4":
			runLab4()
		case "5":
			runLab5()
		case "6":
			runLab6()
		case "7":
			runLab7()
		default:
			fmt.Fprintf(os.Stderr, "未知实验编号 %q，请传入 1~7 或 all\n", id)
			os.Exit(2)
		}
	}

	if *labFlag == "all" {
		for _, id := range []string{"1", "2", "3", "4", "5", "6", "7"} {
			runOne(id)
		}
		fmt.Println("\n======================================================================")
		fmt.Println("全部 7 大高仿真线上故障复现与修复验证已执行完毕！")
		fmt.Println("======================================================================")
		return
	}
	runOne(*labFlag)
}

func runInteractivePprofLab(hold time.Duration) {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)

	srv := &http.Server{
		Addr:              "127.0.0.1:6060",
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() { _ = srv.ListenAndServe() }()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}()

	releaseCh := make(chan struct{})
	defer close(releaseCh)

	for i := 0; i < 60; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Millisecond)
		_, _ = lab01goroutine.FetchBuggy(ctx, 10*time.Millisecond, releaseCh)
		cancel()
	}

	fmt.Printf("[pprof 实战模式] 已故意制造 60 个泄漏 Goroutine，pprof 监听在 http://127.0.0.1:6060/debug/pprof/（持续 %v）\n", hold)
	fmt.Println("请在另一个 PowerShell 窗口执行：")
	fmt.Println(`  curl.exe "http://127.0.0.1:6060/debug/pprof/goroutine?debug=1"`)
	fmt.Println("观察调用栈中大量卡在 lab01goroutine.FetchBuggy 的 [select] 协程！")
	time.Sleep(hold)
}

func runLab1() {
	fmt.Println("\n==================== [Lab 1] Goroutine 泄漏复现与零泄漏修复 ====================")
	buggy, fixed := lab01goroutine.RunComparison(40, 2*time.Millisecond, 15*time.Millisecond)
	fmt.Printf("Buggy（无缓冲 chan + 无视 ctx）：超时=%d | 协程数 %d -> %d（净泄漏 +%d 个僵尸协程！）\n",
		buggy.TimeoutErrors, buggy.BeforeGoroutines, buggy.AfterGoroutines, buggy.LeakedDelta)
	fmt.Printf("Fixed（缓冲 chan(1) + select ctx）：超时=%d | 协程数 %d -> %d（净变化 %+d，零泄漏 ✅）\n",
		fixed.TimeoutErrors, fixed.BeforeGoroutines, fixed.AfterGoroutines, fixed.LeakedDelta)
}

func runLab2() {
	fmt.Println("\n==================== [Lab 2] 连接池枯竭（HTTP Body + DB Pool） ====================")
	bHTTP, fHTTP, err := lab02connpool.RunHTTPPoolComparison(80, 12)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Lab 2 HTTP 失败: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("HTTP Pool | Buggy（未排空 Body + 默认空闲池=2）：%d 请求新建 %d 条 TCP（复用率 %.1f%%）\n",
		bHTTP.Requests, bHTTP.NewTCPConns, bHTTP.ReuseRatePct)
	fmt.Printf("HTTP Pool | Fixed（io.Discard 排空 + 调大空闲池）：%d 请求仅建 %d 条 TCP（复用率 %.1f%% ✅）\n",
		fHTTP.Requests, fHTTP.NewTCPConns, fHTTP.ReuseRatePct)

	bDB, fDB := lab02connpool.RunDBPoolComparison(5, 30, 2*time.Millisecond)
	fmt.Printf("DB Pool   | Buggy（早退忘 rows.Close）：成功 %d / 超时 %d / 永久泄漏 %d/%d 条连接！\n",
		bDB.Succeeded, bDB.AcquireTimeouts, bDB.LeakedConns, bDB.MaxConns)
	fmt.Printf("DB Pool   | Fixed（紧跟 defer rows.Close）：成功 %d / 超时 %d / 泄漏 %d/%d ✅\n",
		fDB.Succeeded, fDB.AcquireTimeouts, fDB.LeakedConns, fDB.MaxConns)
}

func runLab3() {
	fmt.Println("\n==================== [Lab 3] 百万级大表慢接口专项诊断 ====================")
	db := lab03slowapi.NewMockOrderDB(120000)
	_, _, bM := db.ListOrdersBuggy(42, "paid", 10000, 20)
	cursor := db.FindCursorAtOffset(42, "paid", 10000)
	_, _, fM, err := db.ListOrdersFixed(42, "paid", cursor, 20)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Lab 3 失败: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Buggy（%s）：\n  SQL 次数=%d | 扫描行数=%d | 读取 8KB 页=%d | Heap Fetches=%d | 耗时=%v\n",
		bM.PlanType, bM.SQLQueries, bM.RowsScanned, bM.PagesRead, bM.HeapFetches, bM.Elapsed)
	fmt.Printf("Fixed（%s）：\n  SQL 次数=%d | 扫描行数=%d | 读取 8KB 页=%d | Heap Fetches=%d | 耗时=%v（I/O 降 %.0f 倍 ✅）\n",
		fM.PlanType, fM.SQLQueries, fM.RowsScanned, fM.PagesRead, fM.HeapFetches, fM.Elapsed,
		float64(bM.PagesRead)/float64(fM.PagesRead))

	fmt.Println("模拟 pg_stat_statements 按 total_exec_time DESC Top 3：")
	for i, s := range db.Stats.TopByTotalTime(3) {
		fmt.Printf("  #%d calls=%-3d total_ms=%-7.2f mean_ms=%-6.2f pages=%-6d | %s\n",
			i+1, s.Calls, s.TotalExecMs, s.MeanExecMs, s.PagesRead, s.QueryTemplate)
	}
}

func runLab4() {
	fmt.Println("\n==================== [Lab 4] 慢 SQL 与交叉行锁死锁（SQLSTATE 40P01） ====================")
	buggy, fixed := lab04deadlock.RunComparison(20)
	fmt.Printf("Buggy（按入参乱序锁行）：成功=%d/%d | 触发 40P01 死锁=%d 次 | 资金守恒=%v\n",
		buggy.Succeeded, buggy.TotalTransfers, buggy.Deadlocks, buggy.InitialSum == buggy.FinalSum)
	fmt.Printf("Fixed（全局 id ASC 固定锁序）：成功=%d/%d | 触发 40P01 死锁=%d 次 | 资金守恒=%v ✅\n",
		fixed.Succeeded, fixed.TotalTransfers, fixed.Deadlocks, fixed.InitialSum == fixed.FinalSum)
}

func runLab5() {
	fmt.Println("\n==================== [Lab 5] 缓存雪崩与热点击穿惊群 ====================")
	bS, fS := lab05avalanche.RunHotKeyStampedeComparison(200)
	fmt.Printf("热点击穿（200 并发）| Buggy DB 回源=%d 次！| Fixed SafeSingleflight DB 回源=%d 次（首请求取消不连坐，其余 %d 成功 ✅）\n",
		bS.DBHits, fS.DBHits, fS.Succeeded)
	bA, fA := lab05avalanche.RunTTLAvalancheComparison(500, 60*time.Second, 30*time.Second)
	fmt.Printf("整点雪崩（500 Key） | Buggy：%d 个 Key 在同 1 秒全部死亡 | Fixed（+Jitter）：分散到 %d 个不同秒桶 ✅\n",
		bA.ExpiredAtBaseT, fA.DistinctBuckets)
}

func runLab6() {
	fmt.Println("\n==================== [Lab 6] MQ 消费堆积（毒丸阻塞）与重复消费双扣 ====================")
	buggy, fixed, dlq := lab06mqlag.RunComparison()
	fmt.Printf("Buggy（无限重试毒丸 + 无幂等）：Offset=%d | Lag=%d 条积压！| 双倍扣款=%d 笔（实扣 %d 分）\n",
		buggy.CommittedOffset, buggy.RemainingLag, buggy.DoubleChargeCount, buggy.TotalChargedCents)
	fmt.Printf("Fixed（毒丸转 DLQ + 幂等去重）：Offset=%d | Lag=%d | DLQ=%d（原 Offset=%d）| 双倍扣款=%d（19 笔精确扣 %d 分 ✅）\n",
		fixed.CommittedOffset, fixed.RemainingLag, fixed.DLQCount, dlq[0].OriginalOffset, fixed.DoubleChargeCount, fixed.TotalChargedCents)
}

func runLab7() {
	fmt.Println("\n==================== [Lab 7] SSE 流式断连泄漏与丢账止损 ====================")
	buggy, fixed, err := lab07sseleak.RunComparison()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Lab 7 失败: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Buggy（Background ctx + r.Context 记账）：前端收 %d Token 后离开，上游白烧 %d/30 Token！记账失败=%d 次！\n",
		buggy.ClientReceivedTokens, buggy.UpstreamBurnedTokens, buggy.BillingWriteFailures)
	fmt.Printf("Fixed（透传 r.Context + WithoutCancel 记账）：前端收 %d Token 后离开，上游秒掐断（仅烧 %d/30），成功入账 %d MicroUSD ✅\n",
		fixed.ClientReceivedTokens, fixed.UpstreamBurnedTokens, fixed.BilledMicroUSD)
}
