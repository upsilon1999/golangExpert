package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/golangExpert/lab02-outbox-and-grpc/internal/seckill"
	"github.com/redis/go-redis/v9"
)

func main() {
	addr := flag.String("redis", "localhost:6379", "本机 Docker Redis 地址")
	flag.Parse()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	rdb := redis.NewClient(&redis.Options{Addr: *addr})
	defer func() { _ = rdb.Close() }()

	if err := rdb.Ping(ctx).Err(); err != nil {
		log.Fatalf("连接 Redis (%s) 失败：%v\n请先在 infra/ 目录执行：docker compose --profile core up -d", *addr, err)
	}

	engine := seckill.NewRedisSeckillEngine(rdb)

	fmt.Println("=== 实验 1：反面教材 — 非原子 GET + DECRBY 在 80 并发下的必然超卖 ===")
	const initStock = 10
	if err := engine.InitStock(ctx, "DEMO-NAIVE", initStock); err != nil {
		log.Fatal(err)
	}
	var naiveOK atomic.Int64
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 80; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			ok, err := engine.DeductNaive(ctx, "DEMO-NAIVE", 1)
			if err == nil && ok {
				naiveOK.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	leftNaive, _ := rdb.Get(ctx, seckill.StockKey("DEMO-NAIVE")).Int()
	fmt.Printf("初始库存=%d | 80并发抢购 -> 成功下单=%d, Redis剩余库存=%d (库存扣成负数=严重超卖!)\n\n",
		initStock, naiveOK.Load(), leftNaive)

	fmt.Println("=== 实验 2：生产正解 — Redis + Lua 四合一原子预扣（防超卖 + 一人一单） ===")
	if err := engine.InitStock(ctx, "DEMO-LUA", initStock); err != nil {
		log.Fatal(err)
	}
	var luaOK, luaDup, luaOut atomic.Int64
	start2 := make(chan struct{})
	for u := 0; u < 50; u++ {
		userID := fmt.Sprintf("user-%02d", u)
		for click := 0; click < 3; click++ { // 50 个用户每人连点 3 次 = 150 并发
			wg.Add(1)
			go func(uid string) {
				defer wg.Done()
				<-start2
				code, err := engine.DeductAtomic(ctx, "DEMO-LUA", uid, 1)
				if err != nil {
					return
				}
				switch code {
				case seckill.CodeSuccess:
					luaOK.Add(1)
				case seckill.CodeDuplicateUser:
					luaDup.Add(1)
				case seckill.CodeInsufficient:
					luaOut.Add(1)
				}
			}(userID)
		}
	}
	close(start2)
	wg.Wait()
	leftLua, _ := rdb.Get(ctx, seckill.StockKey("DEMO-LUA")).Int()
	fmt.Printf("初始库存=%d | 150并发抢购 -> 成功=%d, 同用户防重拦截=%d, 无货拦截=%d, Redis剩余库存=%d (零超卖!)\n\n",
		initStock, luaOK.Load(), luaDup.Load(), luaOut.Load(), leftLua)

	fmt.Println("=== 实验 3：Redis 分布式锁 — 唯一 Token 防误删 + Watchdog 自动续期 ===")
	const lockKey = "lab02:lock:payment:ORD-888"
	_ = rdb.Del(ctx, lockKey).Err()

	// 3A: 故意不开 Watchdog，模拟 Worker A 业务耗时 > TTL（200ms），被 Worker B 抢占后 A 绝不能误删 B 的锁
	lockA, err := seckill.AcquireRedisLock(ctx, rdb, lockKey, 200*time.Millisecond, false)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("[Worker A] 抢锁成功 (TTL=200ms, token=%s...)\n", lockA.Token()[:8])
	time.Sleep(260 * time.Millisecond)

	lockB, err := seckill.AcquireRedisLock(ctx, rdb, lockKey, 2*time.Second, false)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("[Worker B] 在 A 过期后合法抢锁成功 (token=%s...)\n", lockB.Token()[:8])

	if err := lockA.Unlock(ctx); errors.Is(err, seckill.ErrLockNotOwned) {
		fmt.Println("[Worker A] 迟到解锁被 Lua 精准拦截：ErrLockNotOwned（成功保住 Worker B 的锁！）")
	} else {
		log.Fatalf("expected ErrLockNotOwned, got %v", err)
	}
	_ = lockB.Unlock(ctx)

	// 3B: 开启 Watchdog，锁 TTL=180ms 但业务耗时 450ms，看门狗自动续期保活！
	lockWatch, err := seckill.AcquireRedisLock(ctx, rdb, lockKey, 180*time.Millisecond, true)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("[Worker C] 开启 Watchdog 抢锁成功 (TTL=180ms)，模拟长业务耗时 450ms...")
	time.Sleep(450 * time.Millisecond)
	if _, err := seckill.AcquireRedisLock(ctx, rdb, lockKey, 500*time.Millisecond, false); errors.Is(err, seckill.ErrLockNotAcquired) {
		fmt.Println("[Worker D] 在 450ms 时尝试抢锁 -> 被拒绝（证明 Watchdog 持续续期生效！）")
	}
	if err := lockWatch.Unlock(ctx); err != nil {
		log.Fatalf("Worker C unlock failed: %v", err)
	}
	fmt.Println("[Worker C] 业务完成并优雅停止 Watchdog + 原子解锁成功！")
}
