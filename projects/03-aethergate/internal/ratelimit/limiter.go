package ratelimit

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/golangExpert/aethergate/internal/domain"
)

type memBucket struct {
	rpmUsed int
	tpmUsed int
}

// MemoryLimiter 是并发安全的内存版 RPM + TPM 两阶段限流器（语义与 Redis Lua 版本完全一致），
// 用于离线单元测试及 `AETHERGATE_STORE_MODE=memory` 快速演练模式。
type MemoryLimiter struct {
	mu      sync.Mutex
	buckets map[string]*memBucket
	nowFn   func() time.Time
}

var _ domain.QuotaLimiter = (*MemoryLimiter)(nil)

func NewMemoryLimiter() *MemoryLimiter {
	return &MemoryLimiter{
		buckets: make(map[string]*memBucket),
		nowFn:   time.Now,
	}
}

func (l *MemoryLimiter) SetClock(fn func() time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.nowFn = fn
}

func (l *MemoryLimiter) Reserve(_ context.Context, tenantID string, estimatedTokens int, policy domain.QuotaPolicy) (domain.QuotaDecision, error) {
	if estimatedTokens < 1 {
		estimatedTokens = 1
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.nowFn()
	minuteBucket := now.Unix() / 60
	key := fmt.Sprintf("%s:%d", tenantID, minuteBucket)
	b, ok := l.buckets[key]
	if !ok {
		b = &memBucket{}
		l.buckets[key] = b
		// 顺手清理过期分钟槽，防长驻内存泄漏
		if len(l.buckets) > 256 {
			l.gcLocked(minuteBucket - 2)
		}
	}

	retryAfter := int(60 - (now.Unix() % 60))
	if retryAfter <= 0 {
		retryAfter = 1
	}

	if policy.RPM > 0 && b.rpmUsed+1 > policy.RPM {
		return domain.QuotaDecision{
			Allowed:       false,
			Reason:        "rpm_exceeded",
			RemainingRPM:  max(0, policy.RPM-b.rpmUsed),
			RemainingTPM:  max(0, policy.TPM-b.tpmUsed),
			RetryAfterSec: retryAfter,
		}, nil
	}
	if policy.TPM > 0 && b.tpmUsed+estimatedTokens > policy.TPM {
		return domain.QuotaDecision{
			Allowed:       false,
			Reason:        "tpm_exceeded",
			RemainingRPM:  max(0, policy.RPM-b.rpmUsed),
			RemainingTPM:  max(0, policy.TPM-b.tpmUsed),
			RetryAfterSec: retryAfter,
		}, nil
	}

	b.rpmUsed++
	b.tpmUsed += estimatedTokens

	remRPM := 0
	if policy.RPM > 0 {
		remRPM = max(0, policy.RPM-b.rpmUsed)
	}
	remTPM := 0
	if policy.TPM > 0 {
		remTPM = max(0, policy.TPM-b.tpmUsed)
	}

	return domain.QuotaDecision{
		Allowed:      true,
		RemainingRPM: remRPM,
		RemainingTPM: remTPM,
		Reservation: domain.QuotaReservation{
			TenantID:       tenantID,
			WindowBucket:   minuteBucket,
			ReservedTokens: estimatedTokens,
		},
	}, nil
}

func (l *MemoryLimiter) Reconcile(_ context.Context, res domain.QuotaReservation, actualTokens int) error {
	if res.TenantID == "" {
		return nil
	}
	if actualTokens < 0 {
		actualTokens = 0
	}
	diff := actualTokens - res.ReservedTokens
	if diff == 0 {
		return nil
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	key := fmt.Sprintf("%s:%d", res.TenantID, res.WindowBucket)
	if b, ok := l.buckets[key]; ok {
		b.tpmUsed += diff
		if b.tpmUsed < 0 {
			b.tpmUsed = 0
		}
	}
	return nil
}

func (l *MemoryLimiter) gcLocked(minKeepBucket int64) {
	for k := range l.buckets {
		var bkt int64
		// key 格式为 "<tenantID>:<bucket>"，从末尾冒号解析 bucket
		for i := len(k) - 1; i >= 0; i-- {
			if k[i] == ':' {
				_, _ = fmt.Sscanf(k[i+1:], "%d", &bkt)
				if bkt > 0 && bkt < minKeepBucket {
					delete(l.buckets, k)
				}
				break
			}
		}
	}
}
