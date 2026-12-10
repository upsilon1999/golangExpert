package gateway

import (
	"math/rand/v2"
	"sort"
	"sync"
	"time"

	"github.com/golangExpert/aethergate/internal/domain"
)

type providerRuntime struct {
	cfg           domain.ProviderConfig
	cooldownUntil time.Time
	lastError     string
}

// WeightedRouter 实现多上游 Provider 路由器：
//  1. 按 Priority 升序分组（Priority=1 主通道组优先，Priority=2 备胎降级组次之）；
//  2. 同组内按 Weight 权重加权随机排布，均衡分发流量；
//  3. 当某个上游触发 429/5xx/TTFT 超时时，MarkFailure 将其置入 Cooldown 冷却期，
//     避免后续并发请求继续撞墙；
//  4. 若所有候选上游恰好全部处于冷却期，仍会按优先级返回全部候选（半开兜底探测），
//     防止网关永久死锁拒绝服务。
type WeightedRouter struct {
	mu        sync.RWMutex
	providers []*providerRuntime
	nowFn     func() time.Time
}

func NewWeightedRouter(configs []domain.ProviderConfig) *WeightedRouter {
	list := make([]*providerRuntime, 0, len(configs))
	for _, c := range configs {
		if c.Priority <= 0 {
			c.Priority = 1
		}
		if c.Weight <= 0 {
			c.Weight = 100
		}
		if c.TTFTTimeout <= 0 {
			c.TTFTTimeout = 10 * time.Second
		}
		if c.Cooldown <= 0 {
			c.Cooldown = 15 * time.Second
		}
		list = append(list, &providerRuntime{cfg: c})
	}
	return &WeightedRouter{
		providers: list,
		nowFn:     time.Now,
	}
}

func (r *WeightedRouter) SetClock(fn func() time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nowFn = fn
}

// Candidates 返回支持指定逻辑模型的有序候选上游列表（已按优先级分层 + 同层加权排布）。
func (r *WeightedRouter) Candidates(model string) []domain.ProviderConfig {
	r.mu.RLock()
	defer r.mu.RUnlock()

	now := r.nowFn()
	var healthy, cooling []domain.ProviderConfig
	for _, p := range r.providers {
		if !p.cfg.SupportsModel(model) {
			continue
		}
		if now.Before(p.cooldownUntil) {
			cooling = append(cooling, p.cfg)
		} else {
			healthy = append(healthy, p.cfg)
		}
	}

	// 优先返回健康候选；若全部在冷却期，放行冷却节点做半开探测，避免全站饿死
	ordered := orderByPriorityAndWeight(healthy)
	if len(cooling) > 0 {
		ordered = append(ordered, orderByPriorityAndWeight(cooling)...)
	}
	return ordered
}

// MarkFailure 将指定上游置入冷却期，防止短时间内重复打到故障上游。
func (r *WeightedRouter) MarkFailure(providerName, reason string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	now := r.nowFn()
	for _, p := range r.providers {
		if p.cfg.Name == providerName {
			p.cooldownUntil = now.Add(p.cfg.Cooldown)
			p.lastError = reason
			return
		}
	}
}

// MarkSuccess 清除上游冷却与最近错误记录。
func (r *WeightedRouter) MarkSuccess(providerName string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	for _, p := range r.providers {
		if p.cfg.Name == providerName {
			p.cooldownUntil = time.Time{}
			p.lastError = ""
			return
		}
	}
}

// ResetCooldowns 立即重置所有上游的冷却状态（便于运维恢复与实验复现）。
func (r *WeightedRouter) ResetCooldowns() {
	r.mu.Lock()
	defer r.mu.Unlock()

	for _, p := range r.providers {
		p.cooldownUntil = time.Time{}
		p.lastError = ""
	}
}

// Statuses 返回所有上游当前健康与冷却状态快照（供管理 API 观测）。
func (r *WeightedRouter) Statuses() []domain.ProviderStatus {
	r.mu.RLock()
	defer r.mu.RUnlock()

	now := r.nowFn()
	out := make([]domain.ProviderStatus, 0, len(r.providers))
	for _, p := range r.providers {
		healthy := !now.Before(p.cooldownUntil)
		var cdPtr *time.Time
		if !healthy {
			t := p.cooldownUntil
			cdPtr = &t
		}
		out = append(out, domain.ProviderStatus{
			Name:          p.cfg.Name,
			BaseURL:       p.cfg.BaseURL,
			Priority:      p.cfg.Priority,
			Weight:        p.cfg.Weight,
			Healthy:       healthy,
			CooldownUntil: cdPtr,
			LastError:     p.lastError,
		})
	}
	return out
}

// orderByPriorityAndWeight 先按 Priority 升序分组，再在每组内按 Weight 做无放回加权采样排序。
func orderByPriorityAndWeight(list []domain.ProviderConfig) []domain.ProviderConfig {
	if len(list) <= 1 {
		cp := make([]domain.ProviderConfig, len(list))
		copy(cp, list)
		return cp
	}

	groups := make(map[int][]domain.ProviderConfig)
	var priorities []int
	for _, item := range list {
		if _, ok := groups[item.Priority]; !ok {
			priorities = append(priorities, item.Priority)
		}
		groups[item.Priority] = append(groups[item.Priority], item)
	}
	sort.Ints(priorities)

	out := make([]domain.ProviderConfig, 0, len(list))
	for _, prio := range priorities {
		pool := groups[prio]
		for len(pool) > 0 {
			totalWeight := 0
			for _, p := range pool {
				w := p.Weight
				if w <= 0 {
					w = 1
				}
				totalWeight += w
			}
			pick := rand.IntN(totalWeight)
			chosenIdx := 0
			acc := 0
			for i, p := range pool {
				w := p.Weight
				if w <= 0 {
					w = 1
				}
				acc += w
				if pick < acc {
					chosenIdx = i
					break
				}
			}
			out = append(out, pool[chosenIdx])
			pool = append(pool[:chosenIdx], pool[chosenIdx+1:]...)
		}
	}
	return out
}
