package gateway

import (
	"testing"
	"time"

	"github.com/golangExpert/aethergate/internal/domain"
)

func TestWeightedRouterPriorityCooldownAndRecovery(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	r := NewWeightedRouter([]domain.ProviderConfig{
		{Name: "p2-backup", Priority: 2, Weight: 100, Cooldown: 10 * time.Second},
		{Name: "p1-primary", Priority: 1, Weight: 100, Cooldown: 10 * time.Second},
	})
	r.SetClock(func() time.Time { return now })

	// 初始状态下 Priority 1 必须排在 Priority 2 前面
	cands := r.Candidates("gpt-4o-mini")
	if len(cands) != 2 || cands[0].Name != "p1-primary" || cands[1].Name != "p2-backup" {
		t.Fatalf("unexpected initial order: %+v", cands)
	}

	// p1 故障进入冷却 -> p2 跃升第一候选，p1 退到末尾兜底
	r.MarkFailure("p1-primary", "http_429")
	candsAfter := r.Candidates("gpt-4o-mini")
	if candsAfter[0].Name != "p2-backup" {
		t.Fatalf("expected p2-backup first during p1 cooldown, got %s", candsAfter[0].Name)
	}

	// 全部进入冷却时，仍应返回候选做半开探测（不饿死）
	r.MarkFailure("p2-backup", "http_503")
	allCooling := r.Candidates("gpt-4o-mini")
	if len(allCooling) != 2 || allCooling[0].Name != "p1-primary" {
		t.Fatalf("expected half-open fallback order when all cooling, got %+v", allCooling)
	}

	// 11 秒后冷却期满自动恢复健康
	now = now.Add(11 * time.Second)
	statuses := r.Statuses()
	for _, st := range statuses {
		if !st.Healthy {
			t.Fatalf("expected %s recovered after cooldown expiry", st.Name)
		}
	}
}
