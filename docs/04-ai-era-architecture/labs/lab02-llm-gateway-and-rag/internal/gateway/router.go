package gateway

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"
)

// Upstream 定义一个上游 LLM Provider 节点（如 OpenAI 主通道、DeepSeek 备通道、本地 Ollama）。
type Upstream struct {
	Name        string
	BaseURL     string
	APIKey      string
	Weight      int // 权重（例如主节点 70、次节点 30；0 表示仅作纯 Fallback 备胎）
	Priority    int // 优先级组：数字越小优先级越高（例如 1=主通道，2=降级备通道）
	Pricing     ModelPricing
	TTFTTimeout time.Duration // 首字响应超时阈值（超过此时间未返回响应头即触发 Fallback）
}

// WeightedRouter 实现“优先级分层 + 同层加权负载均衡 + 故障冷却（Cooldown）+ Fallback 候选链”。
type WeightedRouter struct {
	mu           sync.Mutex
	upstreams    []Upstream
	cooldownTill map[string]time.Time
	cooldownDur  time.Duration
	rng          *rand.Rand
}

// NewWeightedRouter 创建路由器。cooldownDur 为某上游连续失败后的临时避让时长。
func NewWeightedRouter(upstreams []Upstream, cooldownDur time.Duration) *WeightedRouter {
	if cooldownDur <= 0 {
		cooldownDur = 15 * time.Second
	}
	cp := make([]Upstream, len(upstreams))
	copy(cp, upstreams)
	return &WeightedRouter{
		upstreams:    cp,
		cooldownTill: make(map[string]time.Time),
		cooldownDur:  cooldownDur,
		rng:          rand.New(rand.NewPCG(42, 1024)),
	}
}

// MarkUnhealthy 当上游返回 429/5xx 或连接超时时，将其标记为短暂冷却，避免后续流量继续撞墙。
func (r *WeightedRouter) MarkUnhealthy(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cooldownTill[name] = time.Now().Add(r.cooldownDur)
}

// MarkHealthy 当上游调用成功时，立即清除其冷却状态。
func (r *WeightedRouter) MarkHealthy(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.cooldownTill, name)
}

// PlanCandidates 为本次请求生成有序的尝试链路（主选上游在前，降级上游在后）。
// 设计原则：
// 1. 优先挑选未处于冷却期的节点；
// 2. 在健康节点中按 Priority 分组，同组内按 Weight 加权随机选出首个节点，其余同组节点作为次选；
// 3. 处于冷却期的节点排到末尾兜底（Fail-Open，防止全员冷却时直接无节点可试）。
func (r *WeightedRouter) PlanCandidates() ([]Upstream, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if len(r.upstreams) == 0 {
		return nil, errors.New("router: no upstream configured")
	}

	now := time.Now()
	var healthy, cooling []Upstream
	for _, u := range r.upstreams {
		if until, ok := r.cooldownTill[u.Name]; ok && now.Before(until) {
			cooling = append(cooling, u)
		} else {
			healthy = append(healthy, u)
		}
	}

	ordered := orderByPriorityAndWeight(healthy, r.rng)
	ordered = append(ordered, orderByPriorityAndWeight(cooling, r.rng)...)
	return ordered, nil
}

func orderByPriorityAndWeight(nodes []Upstream, rng *rand.Rand) []Upstream {
	if len(nodes) <= 1 {
		cp := make([]Upstream, len(nodes))
		copy(cp, nodes)
		return cp
	}

	// 收集所有出现过的优先级并升序排列。
	groups := make(map[int][]Upstream)
	var priorities []int
	for _, n := range nodes {
		if _, exists := groups[n.Priority]; !exists {
			priorities = append(priorities, n.Priority)
		}
		groups[n.Priority] = append(groups[n.Priority], n)
	}
	// 简单插入排序（优先级层级通常 <= 5）
	for i := 1; i < len(priorities); i++ {
		for j := i; j > 0 && priorities[j] < priorities[j-1]; j-- {
			priorities[j], priorities[j-1] = priorities[j-1], priorities[j]
		}
	}

	result := make([]Upstream, 0, len(nodes))
	for _, p := range priorities {
		pool := make([]Upstream, len(groups[p]))
		copy(pool, groups[p])
		// 无放回加权抽样（Weighted Sampling Without Replacement）
		for len(pool) > 0 {
			idx := pickWeightedIndex(pool, rng)
			result = append(result, pool[idx])
			pool = append(pool[:idx], pool[idx+1:]...)
		}
	}
	return result
}

func pickWeightedIndex(pool []Upstream, rng *rand.Rand) int {
	total := 0
	for _, u := range pool {
		w := u.Weight
		if w <= 0 {
			w = 1
		}
		total += w
	}
	target := rng.IntN(total)
	acc := 0
	for i, u := range pool {
		w := u.Weight
		if w <= 0 {
			w = 1
		}
		acc += w
		if target < acc {
			return i
		}
	}
	return 0
}

// IsRetryableStatus 判断上游 HTTP 状态码是否允许在首字节前触发 Fallback 切换。
// 核心红线：
// - 429 (限流)、500/502/503/504 (服务端故障) -> 允许切换备用通道！
// - 400 (请求体非法)、401/403 (API Key 无效)、404 (模型不存在) -> 严禁盲目重试，直接返回客户端！
func IsRetryableStatus(statusCode int) bool {
	switch statusCode {
	case 408, 429, 500, 502, 503, 504:
		return true
	default:
		return false
	}
}

// UpstreamError 包装上游失败信息，便于日志与 Fallback 诊断。
type UpstreamError struct {
	Provider   string
	StatusCode int
	Body       string
	Err        error
}

func (e *UpstreamError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("upstream %s failed (status=%d): %v", e.Provider, e.StatusCode, e.Err)
	}
	return fmt.Sprintf("upstream %s returned HTTP %d: %s", e.Provider, e.StatusCode, e.Body)
}

func (e *UpstreamError) Unwrap() error { return e.Err }
