package home

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Rycen7822/NeoWarp/core/openuilang"
)

func compiledBuiltinWarehouseTemplates() []WarehouseTemplate {
	return []WarehouseTemplate{
		{
			ID:          "live-train-monitor",
			Name:        "Live Training Monitor",
			Description: "Real-time ML/LLM training dashboard with loss, LR, progress ETA, alerts, and log tail.",
			Tags:        []string{"live", "monitor", "ml", "training"},
			DataDescription: "stream.parse log or terminal stream extracting step, total, loss, lr " +
				"plus optional alert_pattern",
			OpenUISource: builtinLiveTrainMonitorSource,
			Scope:        "builtin",
		},
		{
			ID:              "live-log-watch",
			Name:            "Live Log Watch",
			Description:     "Generic script and service log watcher combining stream alerts with OS process telemetry.",
			Tags:            []string{"live", "monitor", "logs", "process"},
			DataDescription: "stream.parse file or terminal pane plus process.stats by process name or PID",
			OpenUISource:    builtinLiveLogWatchSource,
			Scope:           "builtin",
		},
		{
			ID:              "service-metrics",
			Name:            "Service Metrics",
			Description:     "Loopback HTTP /metrics probe paired with host CPU gauge and memory trend charts.",
			Tags:            []string{"live", "monitor", "service", "metrics"},
			DataDescription: "http.get_local loopback JSON/Prometheus endpoint plus process.stats telemetry",
			OpenUISource:    builtinServiceMetricsSource,
			Scope:           "builtin",
		},
		{
			ID:              "architecture-explorer",
			Name:            "Architecture Explorer",
			Description:     "Interactive layered architecture diagram with click-to-inspect drill-down panel.",
			Tags:            []string{"architecture", "diagram", "interactive"},
			DataDescription: "Declarative DiagramNode/DiagramEdge/DiagramGroup topology with $selected drill-down",
			OpenUISource:    builtinArchitectureExplorerSource,
			Scope:           "builtin",
		},
		{
			ID:              "release-gate",
			Name:            "Release Gate",
			Description:     "Release readiness review with environment toggle, KPIs, verification table, and pipeline steps.",
			Tags:            []string{"release", "checklist", "review"},
			DataDescription: "Release verification metrics, check statuses, pipeline steps, and approval actions",
			OpenUISource:    builtinReleaseGateSource,
			Scope:           "builtin",
		},
	}
}

// BuiltinWarehouseTemplates returns the active built-in OpenUI starter catalog with disk overlays applied.
func BuiltinWarehouseTemplates() []WarehouseTemplate {
	base := compiledBuiltinWarehouseTemplates()
	homeOverlayMu.RLock()
	overlays := homeOverlay.warehouseBuiltins
	out := make([]WarehouseTemplate, 0, len(base)+len(overlays))
	seen := make(map[string]struct{}, len(base))
	for _, tpl := range base {
		seen[tpl.ID] = struct{}{}
		if ov, ok := overlays[tpl.ID]; ok {
			out = append(out, cloneWarehouseTemplate(ov))
		} else {
			out = append(out, cloneWarehouseTemplate(tpl))
		}
	}
	if len(overlays) > 0 {
		extra := make([]string, 0, len(overlays))
		for id := range overlays {
			if _, ok := seen[id]; !ok {
				extra = append(extra, id)
			}
		}
		sort.Strings(extra)
		for _, id := range extra {
			out = append(out, cloneWarehouseTemplate(overlays[id]))
		}
	}
	homeOverlayMu.RUnlock()
	return out
}

func loadWarehouseOverlays(dataDir string) (map[string]WarehouseTemplate, error) {
	overlayDir := filepath.Join(dataDir, "plugins", "warehouse")
	entries, err := os.ReadDir(overlayDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("bots/home: read warehouse overlay dir %s: %w", overlayDir, err)
	}

	merged := make(map[string]WarehouseTemplate)
	for _, tpl := range compiledBuiltinWarehouseTemplates() {
		merged[tpl.ID] = cloneWarehouseTemplate(tpl)
	}
	active := make(map[string]WarehouseTemplate)
	var errs []error

	for _, entry := range entries {
		if entry.IsDir() || !strings.EqualFold(filepath.Ext(entry.Name()), ".json") {
			continue
		}
		fullPath := filepath.Join(overlayDir, entry.Name())
		info, lerr := os.Lstat(fullPath)
		if lerr != nil || info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		raw, rerr := os.ReadFile(fullPath)
		if rerr != nil {
			errs = append(errs, fmt.Errorf("bots/home: read warehouse overlay %s: %w", entry.Name(), rerr))
			continue
		}
		items, perr := parseWarehouseOverlayDoc(raw)
		if perr != nil {
			errs = append(errs, fmt.Errorf("bots/home: parse warehouse overlay %s: %w", entry.Name(), perr))
			continue
		}
		for idx, rawItem := range items {
			tpl, aerr := applyWarehouseOverlayItem(merged, rawItem)
			if aerr != nil {
				errs = append(errs, fmt.Errorf("bots/home: warehouse overlay %s[%d]: %w", entry.Name(), idx, aerr))
				continue
			}
			merged[tpl.ID] = cloneWarehouseTemplate(tpl)
			active[tpl.ID] = cloneWarehouseTemplate(tpl)
		}
	}

	if len(active) == 0 {
		return nil, errors.Join(errs...)
	}
	return active, errors.Join(errs...)
}

func parseWarehouseOverlayDoc(data []byte) ([]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF}))
	if len(trimmed) == 0 {
		return nil, nil
	}
	switch trimmed[0] {
	case '[':
		var list []json.RawMessage
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, err
		}
		return list, nil
	case '{':
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			return nil, err
		}
		if rawList, ok := obj["templates"]; ok {
			var list []json.RawMessage
			if err := json.Unmarshal(rawList, &list); err != nil {
				return nil, err
			}
			return list, nil
		}
		return []json.RawMessage{trimmed}, nil
	default:
		return nil, errors.New("warehouse overlay root must be JSON object or array")
	}
}

func applyWarehouseOverlayItem(merged map[string]WarehouseTemplate, raw json.RawMessage) (WarehouseTemplate, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return WarehouseTemplate{}, fmt.Errorf("%w: entry must be a JSON object", ErrInvalidWarehouseTemplate)
	}
	var peek struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(trimmed, &peek); err != nil {
		return WarehouseTemplate{}, err
	}
	id := strings.TrimSpace(peek.ID)
	if id == "" || len(id) > maxSurfaceIDLen || ValidateSlug(id) != nil {
		return WarehouseTemplate{}, fmt.Errorf("%w: invalid template id %q", ErrInvalidWarehouseTemplate, id)
	}
	var tpl WarehouseTemplate
	if existing, ok := merged[id]; ok {
		tpl = cloneWarehouseTemplate(existing)
	}
	if err := json.Unmarshal(trimmed, &tpl); err != nil {
		return WarehouseTemplate{}, err
	}
	tpl.ID = id
	tpl.Name = strings.TrimSpace(tpl.Name)
	if tpl.Name == "" {
		return WarehouseTemplate{}, fmt.Errorf("%w: name is required", ErrInvalidWarehouseTemplate)
	}
	if !openuilang.HasRoot(tpl.OpenUISource) {
		return WarehouseTemplate{}, fmt.Errorf("%w: openui_source must define a valid root", ErrInvalidWarehouseTemplate)
	}
	tpl.Description = strings.TrimSpace(tpl.Description)
	tpl.DataDescription = strings.TrimSpace(tpl.DataDescription)
	tpl.Tags = normalizeWarehouseTags(tpl.Tags)
	tpl.Scope = "builtin"
	return tpl, nil
}

var builtinLiveTrainMonitorSource = strings.Join([]string{
	`m = Query("stream.parse", {`,
	`  source: "file",`,
	`  path: "runs/train.log",`,
	`  format: "regex",`,
	`  pattern: "step\\s+(?P<step>\\d+)/(?P<total>\\d+).*loss[=:]\\s*(?P<loss>[0-9.eE+-]+).*lr[=:]\\s*(?P<lr>[0-9.eE+-]+)",`,
	`  x_field: "step",`,
	`  progress_current: "step",`,
	`  progress_total: "total",`,
	`  alert_pattern: "(?i)(OOM|CUDA error|NaN|Traceback|ERROR)"`,
	`}, {`,
	`  labels: [],`,
	`  columns: {loss: [], lr: []},`,
	`  latest: {loss: 0, lr: 0},`,
	`  progress: {pct: 0, eta_seconds: 0},`,
	`  alerts: [],`,
	`  alert_count: 0,`,
	`  tail: [],`,
	`  updated_at: "waiting"`,
	`}, 1)`,
	`kpis = Row([`,
	`  KPI("Loss", @Format(@Default(m.latest.loss, 0), "number", 4)),`,
	`  KPI("LR", @Default(m.latest.lr, "-")),`,
	`  KPI("ETA", @Duration(@Default(m.progress.eta_seconds, 0), "short")),`,
	`  KPI("Alerts", @Default(m.alert_count, 0))`,
	`])`,
	`prog = Progress(@Default(m.progress.pct, 0), 100, "Training progress")`,
	`alertBox = m.alert_count > 0 ? Alert("Training Alerts", @Join(m.alerts, "\n", "text"), "warning") : Text("No active alerts", "muted")`,
	`lossChart = LineChart(m.labels, [Series("Loss", m.columns.loss)], "Loss Curve")`,
	`lrChart = LineChart(m.labels, [Series("LR", m.columns.lr)], "Learning Rate")`,
	`logs = Code(@Join(m.tail, "\n"), "text")`,
	`hdr = Header("Training Monitor", m.updated_at)`,
	`root = Column([hdr, kpis, prog, alertBox, lossChart, lrChart, logs], "md")`,
}, "\n")

var builtinLiveLogWatchSource = strings.Join([]string{
	`m = Query("stream.parse", {`,
	`  source: "file",`,
	`  path: "logs/app.log",`,
	`  format: "kv",`,
	`  alert_pattern: "(?i)(ERROR|WARN|FATAL|panic|Traceback)",`,
	`  tail_lines: 25`,
	`}, {`,
	`  status: "waiting",`,
	`  updated_at: "waiting",`,
	`  lines_seen: 0,`,
	`  labels: [],`,
	`  columns: {latency_ms: []},`,
	`  alerts: [],`,
	`  alert_count: 0,`,
	`  tail: []`,
	`}, 2)`,
	`proc = Query("process.stats", {`,
	`  name: "app",`,
	`  include_children: true`,
	`}, {`,
	`  status: "waiting",`,
	`  cpu_pct: 0,`,
	`  rss_mb: 0,`,
	`  history: {labels: [], cpu_pct: [], rss_mb: []}`,
	`}, 2)`,
	`kpis = Row([`,
	`  KPI("Status", @Default(m.status, "waiting")),`,
	`  KPI("Lines", @Default(m.lines_seen, 0)),`,
	`  KPI("Alerts", @Default(m.alert_count, 0)),`,
	`  KPI("CPU %", @Format(@Default(proc.cpu_pct, 0), "number", 1)),`,
	`  KPI("RSS (MB)", @Format(@Default(proc.rss_mb, 0), "number", 0))`,
	`])`,
	`cpuSpark = Sparkline(proc.history.cpu_pct, "accent", 44)`,
	`alertBox = m.alert_count > 0 ? Alert("Log Alerts", @Join(m.alerts, "\n", "text"), "warning") : Text("No warnings or errors", "muted")`,
	`tail = Code(@Join(m.tail, "\n"), "text")`,
	`hdr = Header("Live Log Watch", m.updated_at)`,
	`root = Column([hdr, kpis, cpuSpark, alertBox, tail], "md")`,
}, "\n")

var builtinServiceMetricsSource = strings.Join([]string{
	`svc = Query("http.get_local", {`,
	`  url: "http://127.0.0.1:8000/metrics",`,
	`  format: "prometheus",`,
	`  metrics: ["http_requests_total", "request_latency_ms", "http_errors_total"]`,
	`}, {`,
	`  status: "waiting",`,
	`  updated_at: "waiting",`,
	`  labels: [],`,
	`  columns: {request_latency_ms: [], http_requests_total: []},`,
	`  latest: {http_requests_total: 0, request_latency_ms: 0, http_errors_total: 0}`,
	`}, 2)`,
	`proc = Query("process.stats", {`,
	`  name: "server",`,
	`  include_children: true`,
	`}, {`,
	`  status: "waiting",`,
	`  cpu_pct: 0,`,
	`  rss_mb: 0,`,
	`  history: {labels: [], cpu_pct: [], rss_mb: []}`,
	`}, 2)`,
	`summary = Row([`,
	`  Gauge("CPU", @Default(proc.cpu_pct, 0), 100, "%"),`,
	`  KPI("RSS (MB)", @Format(@Default(proc.rss_mb, 0), "number", 0)),`,
	`  KPI("Requests", @Format(@Default(svc.latest.http_requests_total, 0), "compact", 1)),`,
	`  KPI("Errors", @Default(svc.latest.http_errors_total, 0))`,
	`])`,
	`latencyChart = LineChart(svc.labels, [Series("Latency (ms)", svc.columns.request_latency_ms)], "Request Latency")`,
	`memoryChart = LineChart(proc.history.labels, [Series("RSS (MB)", proc.history.rss_mb)], "Process Memory")`,
	`hdr = Header("Service Metrics", svc.updated_at)`,
	`root = Column([hdr, summary, latencyChart, memoryChart], "md")`,
}, "\n")

var builtinArchitectureExplorerSource = strings.Join([]string{
	`$selected = "api"`,
	`graph = Diagram("System Architecture", [`,
	`  DiagramNode("client", "Client UI", "Desktop / Web", "edge", "accent", "rounded", Action([@Set($selected, "client")])),`,
	`  DiagramNode("api", "API Gateway", "RPC / HTTP", "service", "info", "box", Action([@Set($selected, "api")])),`,
	`  DiagramNode("worker", "Worker Pool", "Async Jobs", "service", "warning", "box", Action([@Set($selected, "worker")])),`,
	`  DiagramNode("store", "Primary Store", "WAL / Atomic JSON", "data", "success", "database", Action([@Set($selected, "store")]))`,
	`], [`,
	`  DiagramEdge("client", "api", "RPC"),`,
	`  DiagramEdge("api", "worker", "Queue"),`,
	`  DiagramEdge("api", "store", "Read/Write"),`,
	`  DiagramEdge("worker", "store", "Persist", "dashed")`,
	`], "LR", [`,
	`  DiagramGroup("edge", "Edge"),`,
	`  DiagramGroup("service", "Core Services"),`,
	`  DiagramGroup("data", "Storage")`,
	`])`,
	`detailText = $selected == "client"`,
	`  ? "Client UI: renders native components, captures gestures, and dispatches commands."`,
	`  : ($selected == "api"`,
	`    ? "API Gateway: validates parameters, enforces permissions, and routes calls."`,
	`    : ($selected == "worker"`,
	`      ? "Worker Pool: executes bounded background jobs with cancellation and backoff."`,
	`      : "Primary Store: atomic disk persistence with optimistic concurrency."))`,
	`detail = Callout("Selected: " + $selected, detailText, "info")`,
	`actions = Row([`,
	`  Button("Inspect in Chat", Action([@ToAssistant("Explain the " + $selected + " layer in detail")]), "primary"),`,
	`  Button("Reset Focus", Action([@Set($selected, "api")]), "secondary")`,
	`])`,
	`hdr = Header("Architecture Explorer", "Click any node to drill down")`,
	`root = Column([hdr, graph, detail, actions], "md")`,
}, "\n")

var builtinReleaseGateSource = strings.Join([]string{
	`$env = "staging"`,
	`envPicker = SegmentedControl([SelectItem("staging", "Staging"), SelectItem("prod", "Production")], $env)`,
	`kpis = Row([`,
	`  KPI("Checks Passed", "12 / 12"),`,
	`  KPI("Open Blockers", 0),`,
	`  KPI("Coverage", "94.2%"),`,
	`  KPI("Target", $env)`,
	`])`,
	`checksTable = Table([`,
	`  Col("Check", ["Unit Tests", "Integration", "Lint & Vet", "Security Scan"], "text"),`,
	`  Col("Status", ["Pass", "Pass", "Pass", "Pass"], "badge"),`,
	`  Col("Duration", ["18s", "42s", "6s", "11s"], "text")`,
	`], false)`,
	`pipeline = Steps([`,
	`  StepItem("Build & Vet", "done", "6s", "Cross-platform vet clean"),`,
	`  StepItem("Test Suite", "done", "60s", "All suites green"),`,
	`  StepItem("Sign-Off", "active", "-", "Awaiting release approval")`,
	`])`,
	`actions = Row([`,
	`  Button("Approve Release", Action([@ToAssistant("Proceed with release to " + $env)]), "primary"),`,
	`  Button("Inspect Diff", Action([@OpenDiff("")]), "secondary")`,
	`])`,
	`hdr = Header("Release Gate", "Release readiness overview")`,
	`root = Column([hdr, envPicker, kpis, checksTable, pipeline, actions], "md")`,
}, "\n")
