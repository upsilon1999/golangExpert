package telemetry

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"
)

type grafanaDashboard struct {
	UID           string         `json:"uid"`
	Title         string         `json:"title"`
	SchemaVersion int            `json:"schemaVersion"`
	Panels        []grafanaPanel `json:"panels"`
}

type grafanaPanel struct {
	ID         int             `json:"id"`
	Title      string          `json:"title"`
	Type       string          `json:"type"`
	Datasource *grafanaDSRef   `json:"datasource"`
	GridPos    grafanaGridPos  `json:"gridPos"`
	Targets    []grafanaTarget `json:"targets"`
}

type grafanaDSRef struct {
	Type string `json:"type"`
	UID  string `json:"uid"`
}

type grafanaGridPos struct {
	H int `json:"h"`
	W int `json:"w"`
	X int `json:"x"`
	Y int `json:"y"`
}

type grafanaTarget struct {
	RefID      string        `json:"refId"`
	Expr       string        `json:"expr"`
	Datasource *grafanaDSRef `json:"datasource"`
}

// TestNewMetricsAndGrafanaDashboardContract 验证两项核心工程契约：
// 1. NewMetrics() 注册的全部 19 个指标均可无冲突采集且遵循命名规范；
// 2. 预置 Grafana 仪表盘 JSON 合法、Datasource UID 与其他看板一致，且其所有 PromQL
//    引用的 aethergate_* 指标与真实代码 100% 精确对齐（零拼写偏差、零遗漏指标）。
func TestNewMetricsAndGrafanaDashboardContract(t *testing.T) {
	m := NewMetrics()

	// 为 Vec 指标注入最小样例打点，使 Registry.Gather() 返回全部 19 个指标家族。
	m.HTTPRequestsTotal.WithLabelValues("GET", "/healthz", "200").Inc()
	m.HTTPRequestDuration.WithLabelValues("GET", "/healthz").Observe(0.01)
	m.LLMTTFTSeconds.WithLabelValues("primary", "gpt-4o-mini").Observe(0.12)
	m.LLMTokensTotal.WithLabelValues("tenant-demo", "gpt-4o-mini", "primary", "prompt").Add(10)
	m.LLMCostMicroUSD.WithLabelValues("tenant-demo", "gpt-4o-mini", "primary").Add(150)
	m.LLMFallbacksTotal.WithLabelValues("primary", "backup", "status_429").Inc()
	m.LLMClientCancels.WithLabelValues("tenant-demo", "primary").Inc()
	m.RateLimitRejects.WithLabelValues("tenant-tight", "rpm_exceeded").Inc()
	m.ActiveStreams.Set(1)
	m.BillingQueueDepth.Set(2)
	m.BillingFlushedTotal.Inc()
	m.BillingDroppedTotal.Add(0)
	m.RAGIngestTotal.WithLabelValues("ready").Inc()
	m.RAGChunksCreated.Add(3)
	m.RAGSearchDuration.Observe(0.02)
	m.AgentRunsTotal.WithLabelValues("COMPLETED").Inc()
	m.AgentStepsTotal.WithLabelValues("tool_call").Inc()
	m.AgentToolDuration.WithLabelValues("calculator").Observe(0.005)
	m.WorkerTasksProcessed.WithLabelValues("rag_ingest", "ok").Inc()

	families, err := m.Registry.Gather()
	if err != nil {
		t.Fatalf("Registry.Gather() failed: %v", err)
	}

	registered := make(map[string]bool, len(families))
	for _, fam := range families {
		registered[fam.GetName()] = true
	}
	if len(registered) != 19 {
		t.Fatalf("expected 19 registered AetherGate metrics, got %d", len(registered))
	}

	// 定位仓库中的 infra/grafana/provisioning/dashboards/json/aethergate-ai-gateway.json
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("failed to locate current test file path")
	}
	repoRoot := filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", "..", "..", ".."))
	dashPath := filepath.Join(repoRoot, "infra", "grafana", "provisioning", "dashboards", "json", "aethergate-ai-gateway.json")

	raw, err := os.ReadFile(dashPath)
	if err != nil {
		t.Fatalf("failed to read Grafana dashboard %s: %v", dashPath, err)
	}

	var dash grafanaDashboard
	if err := json.Unmarshal(raw, &dash); err != nil {
		t.Fatalf("invalid Grafana dashboard JSON: %v", err)
	}

	if dash.UID != "gx-aethergate-ai-gateway" {
		t.Errorf("unexpected dashboard uid: got %q, want %q", dash.UID, "gx-aethergate-ai-gateway")
	}
	if dash.SchemaVersion != 39 {
		t.Errorf("dashboard schemaVersion should match sibling dashboards (39), got %d", dash.SchemaVersion)
	}

	metricPattern := regexp.MustCompile(`\baethergate_[a-z0-9_]+\b`)
	referenced := make(map[string]bool)
	seenPanelIDs := make(map[int]bool)

	for _, p := range dash.Panels {
		if seenPanelIDs[p.ID] {
			t.Errorf("duplicate panel id %d (%s)", p.ID, p.Title)
		}
		seenPanelIDs[p.ID] = true

		if p.GridPos.X < 0 || p.GridPos.W <= 0 || p.GridPos.X+p.GridPos.W > 24 || p.GridPos.H <= 0 {
			t.Errorf("panel %d (%s) has invalid gridPos: %+v", p.ID, p.Title, p.GridPos)
		}
		if p.Type == "row" {
			continue
		}
		if p.Datasource == nil || p.Datasource.UID != "gx-prometheus" || p.Datasource.Type != "prometheus" {
			t.Errorf("panel %d (%s) datasource mismatch: got %+v, want prometheus/gx-prometheus", p.ID, p.Title, p.Datasource)
		}
		if len(p.Targets) == 0 {
			t.Errorf("panel %d (%s) has no PromQL targets", p.ID, p.Title)
		}

		for _, target := range p.Targets {
			if target.Datasource == nil || target.Datasource.UID != "gx-prometheus" {
				t.Errorf("panel %d target %s datasource UID must be gx-prometheus", p.ID, target.RefID)
			}
			for _, match := range metricPattern.FindAllString(target.Expr, -1) {
				// Histogram 在 PromQL 中通过 _bucket / _sum / _count 暴露，还原基础指标名进行精确比对
				baseName := match
				for _, suffix := range []string{"_bucket", "_sum", "_count"} {
					if strings.HasSuffix(baseName, suffix) {
						baseName = strings.TrimSuffix(baseName, suffix)
						break
					}
				}
				if !registered[baseName] {
					t.Errorf("panel %d (%s) references unknown metric %q (base %q) in expr: %s", p.ID, p.Title, match, baseName, target.Expr)
				}
				referenced[baseName] = true
			}
		}
	}

	var missing []string
	for name := range registered {
		if !referenced[name] {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("registered metrics missing from Grafana dashboard: %v", missing)
	}

	// 同步核验 infra/prometheus/prometheus.yml 已配置 server (:8083) 与 worker (:8086) 双进程抓取目标
	promPath := filepath.Join(repoRoot, "infra", "prometheus", "prometheus.yml")
	promRaw, err := os.ReadFile(promPath)
	if err != nil {
		t.Fatalf("failed to read %s: %v", promPath, err)
	}
	promCfg := string(promRaw)
	for _, want := range []string{
		`job_name: "aethergate-server"`,
		`host.docker.internal:8083`,
		`job_name: "aethergate-worker"`,
		`host.docker.internal:8086`,
		`project: "aethergate"`,
	} {
		if !strings.Contains(promCfg, want) {
			t.Errorf("prometheus.yml missing required AetherGate scrape config snippet: %s", want)
		}
	}
}
