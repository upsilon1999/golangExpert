package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/http/pprof"
	"os/signal"
	"runtime"
	"syscall"
	"time"
)

func main() {
	mode := flag.String("mode", "demo", "运行模式：demo（一键对比演示）或 server（启动本地业务服务 + 独立 pprof 调试端口）")
	addr := flag.String("addr", "127.0.0.1:18080", "业务 HTTP 服务监听地址（仅 server 模式有效）")
	pprofAddr := flag.String("pprof-addr", "127.0.0.1:6060", "独立内部 pprof 调试监听地址（仅 server 模式有效）")
	flag.Parse()

	switch *mode {
	case "demo":
		runQuickDemo()
	case "server":
		runServer(*addr, *pprofAddr)
	default:
		log.Fatalf("不支持的 -mode=%q，请使用 demo 或 server", *mode)
	}
}

func runQuickDemo() {
	fmt.Println("==========================================================")
	fmt.Println("  Lab 04：性能瓶颈复现、内存分配对比与 Goroutine 泄漏演示")
	fmt.Println("==========================================================")

	logs := SampleLogs(500)
	const rounds = 20

	// 1. 对比 AnalyzeSlow vs AnalyzeFast 耗时与堆内存分配（连跑 20 轮，使毫秒/微秒耗时更清晰）
	runtime.GC()
	var mBeforeSlow, mAfterSlow runtime.MemStats
	runtime.ReadMemStats(&mBeforeSlow)
	t0 := time.Now()
	var slowReport Report
	for i := 0; i < rounds; i++ {
		slowReport = AnalyzeSlow(logs)
	}
	slowCost := time.Since(t0)
	runtime.ReadMemStats(&mAfterSlow)
	slowAllocKB := (mAfterSlow.TotalAlloc - mBeforeSlow.TotalAlloc) / 1024

	runtime.GC()
	var mBeforeFast, mAfterFast runtime.MemStats
	runtime.ReadMemStats(&mBeforeFast)
	t1 := time.Now()
	var fastReport Report
	for i := 0; i < rounds; i++ {
		fastReport = AnalyzeFast(logs)
	}
	fastCost := time.Since(t1)
	runtime.ReadMemStats(&mAfterFast)
	fastAllocKB := (mAfterFast.TotalAlloc - mBeforeFast.TotalAlloc) / 1024

	fmt.Printf("\n[1] 500 行日志 × %d 轮分析对比（业务结果完全一致=%v）：\n",
		rounds,
		slowReport.TotalLines == fastReport.TotalLines &&
			slowReport.ErrorCount == fastReport.ErrorCount &&
			slowReport.Summary == fastReport.Summary)
	fmt.Printf("  ❌ AnalyzeSlow：总耗时 = %v，累计堆分配 ≈ %d KB\n", slowCost, slowAllocKB)
	fmt.Printf("  ✅ AnalyzeFast：总耗时 = %v，累计堆分配 ≈ %d KB\n", fastCost, fastAllocKB)

	// 2. 对比 Goroutine 泄漏 vs Context 零泄漏修复
	fmt.Println("\n[2] Goroutine 泄漏对比（各模拟 20 次审计超时）：")
	baseG := runtime.NumGoroutine()
	for i := 0; i < 20; i++ {
		_ = TriggerAuditLeak(15*time.Millisecond, 1*time.Millisecond)
	}
	time.Sleep(40 * time.Millisecond) // 等待所有子协程睡醒并撞上无缓冲通道死卡
	afterLeakG := runtime.NumGoroutine()
	fmt.Printf("  ❌ TriggerAuditLeak 调用 20 次后：基准协程=%d -> 当前协程=%d（泄漏了 +%d 个僵尸协程！）\n",
		baseG, afterLeakG, afterLeakG-baseG)

	ctx := context.Background()
	beforeSafeG := runtime.NumGoroutine()
	for i := 0; i < 20; i++ {
		_ = TriggerAuditSafe(ctx, 15*time.Millisecond, 1*time.Millisecond)
	}
	time.Sleep(40 * time.Millisecond)
	afterSafeG := runtime.NumGoroutine()
	fmt.Printf("  ✅ TriggerAuditSafe 调用 20 次后：调用前协程=%d -> 调用后协程=%d（净增 %+d，零新增泄漏！）\n",
		beforeSafeG, afterSafeG, afterSafeG-beforeSafeG)

	// 3. 避免 escape_demo.go 中的函数被视作未使用，同时演示逃逸函数可正常运行
	_ = StackOnlySum(1, 2)
	_ = ReturnPointerEscape("alice")
	_ = InterfaceEscape(123)
	_ = DynamicSliceEscape(10)
	_ = FixedSmallSliceStack()
	_ = OversizedSliceEscape()
	inc := ClosureEscape()
	_ = inc()

	fmt.Println("\n[下一步动手实验命令（PowerShell）]")
	fmt.Println("  1) 查看逃逸分析：    go build -gcflags=\"-m\" .")
	fmt.Println("  2) 跑基准测试对比：  go test -bench=BenchmarkAnalyze -benchmem -count=3 .")
	fmt.Println("  3) 生成 CPU/内存样本：go test -bench=BenchmarkAnalyzeSlow -benchmem -cpuprofile=cpu.prof -memprofile=mem.prof .")
	fmt.Println("  4) 启动在线压测服务：go run . -mode=server")
}

func runServer(addr, pprofAddr string) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// 业务服务：仅监听业务 API，绝不暴露 /debug/pprof
	appSrv := &http.Server{
		Addr:              addr,
		Handler:           NewAppHandler(),
		ReadHeaderTimeout: 5 * time.Second,
	}

	// 独立内部调试服务：显式注册 pprof 路由，仅绑定 127.0.0.1（防止外网访问泄露堆栈与内存）
	pprofMux := http.NewServeMux()
	pprofMux.HandleFunc("/debug/pprof/", pprof.Index)
	pprofMux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	pprofMux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	pprofMux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	pprofMux.HandleFunc("/debug/pprof/trace", pprof.Trace)

	pprofSrv := &http.Server{
		Addr:              pprofAddr,
		Handler:           pprofMux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	go func() {
		log.Printf("[pprof] 内部调试端口已启动: http://%s/debug/pprof/", pprofAddr)
		if err := pprofSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("[pprof] 启动失败: %v", err)
		}
	}()

	go func() {
		log.Printf("[app] 业务服务已启动: http://%s", addr)
		log.Printf("[app] 慢接口（埋雷版）: http://%s/api/v1/report/slow?lines=300", addr)
		log.Printf("[app] 快接口（优化版）: http://%s/api/v1/report/fast?lines=300", addr)
		log.Printf("[app] 运行时状态接口: http://%s/api/v1/stats", addr)
		log.Printf("[app] 按 Ctrl+C 优雅停止服务")
		if err := appSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("[app] 启动失败: %v", err)
		}
	}()

	<-ctx.Done()
	log.Println("收到退出信号，正在优雅关闭服务...")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = appSrv.Shutdown(shutdownCtx)
	_ = pprofSrv.Shutdown(shutdownCtx)
	log.Println("服务已安全退出。")
}
