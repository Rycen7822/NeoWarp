# OpenUI Reference: Live Monitoring Queries & Warehouse / Canvas / Board

## 1. Live Monitoring Queries (Read-Only Telemetry)

Syntax: `m = Query(toolName, argsObject, fallbackValue, refreshSeconds?)`

Queries execute off the UI thread with zero LLM re-invocation and allowlist read-only live tools (`stream.parse`, `process.stats`, `http.get_local`, `terminal.list`, `sqlite.query_ro`, `glob.metrics`, `gpu.stats`, and `feed.read`). Arbitrary inline shell commands inside OpenUI documents are forbidden. Polling obeys Settings (**ADE & Plugins → Bots → Live Monitoring**: min refresh default `1s`, max points `240`, idle slowdown `30s`, auto-pause on inactive tabs / collapsed Boards / finished commands, loopback HTTP toggle).

Workflow: inspect 5–20 sample lines of the user's log or terminal output first, verify extraction fields, then bind `m.labels` / `m.columns.<field>` / `m.latest.<field>` / `m.progress.pct` / `m.alerts` / `m.tail` to native widgets.

### 1.1 `stream.parse` (Files, Running WSL 2 & Terminal Panes)

- Arguments:
  - `source` (required): `"file"` or `"terminal"`.
  - `path` (when `source: "file"`): local path (rejects `\\wsl$` / `\\wsl.localhost` UNC; use `distro` instead).
  - `distro` (optional with `source: "file"`): running WSL 2 distro name for Linux `/...` path (never wakes stopped distros).
  - `pane_id` (when `source: "terminal"`): `"active"` or explicit pane ID from `terminal.list`.
  - `format` (default `"kv"`): `"regex"` | `"kv"` | `"jsonl"` | `"csv"`.
  - `pattern` (when `format: "regex"`): Go RE2 regex (<= 1024B) with named groups `(?P<loss>[0-9.eE+-]+)` (escape backslashes as `\\` inside OpenUI double-quoted strings).
  - `fields` (optional `[]string`): allowlist of extracted fields to retain in `series` and `columns`.
  - `x_field` (optional): X-axis key for `labels` (auto-detects `step`/`epoch`/`iter` or monotonic index).
  - `alert_pattern` (optional): Go RE2 regex (<= 512B) capturing warning/error/OOM/NaN lines into `alerts`.
  - `progress_current` / `progress_total` (optional): numerator field name + denominator field name or fixed number to auto-compute `progress.pct`, `progress.rate_per_sec`, and `progress.eta_seconds`.
  - `max_points` (optional, default from Settings `240`, cap `1000`): bounded ring buffer with automatic downsampling.
  - `tail_lines` (optional, default `20`, range `0..100`): recent ANSI-stripped lines returned in `tail`.
  - `reset` (optional `bool`, default `false`): force reset parser cursor and buffered series.
- Preprocessing: automatically strips ANSI CSI/OSC/SGR escapes, splits `\r` carriage-return frames (`tqdm`, `rich`, `ffmpeg`), and coerces numeric/unit tokens (`"1.2e-4"`, `"91.4%"`, `"18.4GB"`).
- Return payload: `{status: "live"|"idle"|"finished", source_label, updated_at, bytes_read, lines_seen, matched_points, latest: {<field>: val}, labels: [...], columns: {<field>: [...]}, series: [{...}], stats: {<field>: {min, max, avg, delta, rate_per_sec}}, progress: {current, total, pct, rate_per_sec, eta_seconds}, alerts: [{line, text}], alert_count, tail: [...]}`.

### 1.2 Companion Live Tools & Managed RPC Feeds

- `process.stats`: args `{pid?: int, name?: string, include_children?: bool}` -> `{status: "live"|"exited", pid, name, cpu_pct, rss_mb, private_mb, uptime_seconds, children, history: {labels, cpu_pct, rss_mb}}`.
- `sqlite.query_ro`: args `{path: "runs/metrics.db", query: "SELECT step, loss FROM runs ORDER BY step", max_rows?: 50}` -> read-only SQLite query (`mode=ro`, `SELECT`/`WITH`/`PRAGMA table_info` only, <= 200 rows, zero child processes).
- `glob.metrics`: args `{dir: "runs", pattern?: "*.json", max_files?: 20, fields?: ["loss", "acc"]}` -> aggregates latest JSON/JSONL files in a local directory into `{items, labels, columns, latest}`.
- `gpu.stats`: args `{distro?: "Ubuntu"}` -> runs bounded `nvidia-smi` (local or running WSL 2 distro; never wakes stopped WSL distros) returning `{gpu_count, gpus, latest, labels, columns}`.
- `http.get_local`: args `{url: "http://127.0.0.1:8000/metrics", format?: "json"|"prometheus", metrics?: []string}` -> for **existing external services** (vLLM, Prometheus, TensorBoard). **NEVER spawn `nohup` / background HTTP servers** just to feed a Canvas or Board; use Managed RPC Feeds below instead.
- `terminal.list`: args `{}` -> `{panes: [{pane_id, title, cwd, running, active}]}`.
- `feed.read`: args `{id: "<feed-id>", metrics?: []string}` -> reads NeoWarp-managed zero-port stdio JSON-RPC (`mode: "rpc"`) or one-shot pull (`mode: "pull"`) collectors supervised by `neowarpd` with automatic lifecycle cleanup (Canvas feeds are ephemeral and stop when closed; Pinned Board feeds freeze scripts into immutable bundles and auto-hibernate when collapsed).

#### Managed RPC Feed Workflow (Zero-Port, Session-Isolated)

1. Write custom collector scripts inside `$NEOWARP_SESSION_DIR` (never collide with sibling sessions in the same bot) using minimal stdio NDJSON JSON-RPC 2.0 (no HTTP server, no port):

```python
import json, sys, time
print(json.dumps({"jsonrpc": "2.0", "method": "feed.ready", "params": {"protocol": 1}}), flush=True)
seq = 0
for line in sys.stdin:
    req = json.loads(line)
    if req.get("method") == "feed.shutdown":
        print(json.dumps({"jsonrpc": "2.0", "id": req.get("id"), "result": {"ok": True}}), flush=True)
        break
    if req.get("method") == "feed.poll":
        seq += 1
        print(json.dumps({"jsonrpc": "2.0", "id": req.get("id"), "result": {"seq": seq, "status": "live", "metrics": {"loss": 0.12}}}), flush=True)
```

2. Attach to your session Canvas, optionally consume another session's feed read-only, and pin to Board (which automatically clones & freezes scripts into an immutable content-addressed bundle):

```sh
$NEOWARP_BOT_CLI feed attach --canvas mon --id mon --mode rpc --interval-ms 2000 -- python3 "$NEOWARP_SESSION_DIR/monitor.py"
$NEOWARP_BOT_CLI feed list --all
$NEOWARP_BOT_CLI feed consume --canvas compare --from s:<other-session>:mon
$NEOWARP_BOT_CLI board pin --canvas compare
```

3. Pinned Boards live in the shared right sidebar; only the owning session may `board patch` them (always pass `--expected-rev <n>`). Other sessions can read them or clone into a new Canvas/Board.

### 1.3 Live Monitoring Copy-Paste Recipes

PyTorch / HuggingFace training log (`format: "regex"`, alerts, progress, tail):

```openui
m = Query("stream.parse", {
  source: "file", path: "runs/train.log", format: "regex",
  pattern: "step\\s+(?P<step>\\d+)/(?P<total>\\d+).*loss[=:]\\s*(?P<loss>[0-9.eE+-]+).*lr[=:]\\s*(?P<lr>[0-9.eE+-]+)",
  x_field: "step", progress_current: "step", progress_total: "total",
  alert_pattern: "(?i)(OOM|CUDA error|NaN|Traceback|ERROR)"
}, {labels: [], columns: {loss: []}, latest: {loss: 0, lr: 0}, progress: {pct: 0, eta_seconds: 0}, alerts: [], alert_count: 0, tail: [], updated_at: "waiting"}, 1)
kpis = Row([KPI("Loss", @Format(@Default(m.latest.loss, 0), "number", 4)), KPI("LR", @Default(m.latest.lr, "-")), KPI("Alerts", @Default(m.alert_count, 0))])
prog = Progress(@Default(m.progress.pct, 0), 100, "Training progress")
alertBox = m.alert_count > 0 ? Alert("Stream Alerts", @Join(m.alerts, "\n", "text"), "warning") : Text("No alerts", "muted")
chart = LineChart(m.labels, [Series("Loss", m.columns.loss)], "Loss Curve")
logs = Code(@Join(m.tail, "\n"), "text")
root = Card("Training Monitor", [kpis, prog, alertBox, chart, logs], m.updated_at)
```

`tqdm` `\r` progress bar from a running NeoWarp terminal pane (`source: "terminal"` + `pane_id`):

```openui
panes = Query("terminal.list", {}, {panes: []}, 5)
tq = Query("stream.parse", {
  source: "terminal", pane_id: "active", format: "regex",
  pattern: "(?P<pct>\\d+)%\\|[^|]*\\|\\s*(?P<step>\\d+)/(?P<total>\\d+).*loss[=:]\\s*(?P<loss>[0-9.eE+-]+)",
  x_field: "step", progress_current: "step", progress_total: "total"
}, {labels: [], columns: {loss: []}, progress: {pct: 0}, tail: []}, 1)
root = Card("tqdm Live", [Progress(@Default(tq.progress.pct, 0), 100, "Progress"), Sparkline(tq.columns.loss, "accent", 48), Code(@Join(tq.tail, "\n"), "text")])
```

JSONL (`format: "jsonl"`), CSV (`format: "csv"`), and running WSL 2 file (`distro`):

```openui
j = Query("stream.parse", {source: "file", path: "logs/metrics.jsonl", format: "jsonl", x_field: "step", fields: ["loss", "acc"]}, {labels: [], columns: {loss: [], acc: []}}, 2)
c = Query("stream.parse", {source: "file", path: "bench.csv", format: "csv", x_field: "iter", fields: ["p50_ms", "p99_ms"]}, {labels: [], columns: {p50_ms: [], p99_ms: []}}, 2)
wsl = Query("stream.parse", {source: "file", distro: "Ubuntu", path: "/home/dev/train.log", format: "kv", x_field: "step"}, {labels: [], columns: {loss: []}, tail: []}, 2)
root = Card("Structured & WSL Streams", [
  AreaChart(j.labels, [Series("Loss", j.columns.loss), Series("Acc", j.columns.acc)], "JSONL"),
  LineChart(c.labels, [Series("p50", c.columns.p50_ms), Series("p99", c.columns.p99_ms)], "CSV (ms)"),
  Sparkline(wsl.columns.loss, "info", 40)
])
```

Companion OS process stats (`process.stats`) and local Prometheus/JSON (`http.get_local`):

```openui
proc = Query("process.stats", {name: "python", include_children: true}, {cpu_pct: 0, rss_mb: 0, history: {labels: [], cpu_pct: [], rss_mb: []}}, 2)
svc = Query("http.get_local", {url: "http://127.0.0.1:8000/metrics", format: "prometheus", metrics: ["http_requests_total", "request_latency_ms"]}, {}, 2)
root = Card("Host & Service Telemetry", [Row([Gauge("CPU", @Default(proc.cpu_pct, 0), 100, "%"), KPI("RSS (MB)", @Format(@Default(proc.rss_mb, 0), "number", 0))]), Sparkline(proc.history.rss_mb, "accent", 40)])
```

## 2. Warehouse, Canvas & Board (Iterative Editing & MergePatch)

Use the disk-backed 3-surface workflow via `$NEOWARP_BOT_CLI` whenever building complex dashboards or iterating on an existing UI so you never rewrite untouched OpenUI source:

- **Warehouse** (built-in starters: `live-train-monitor`, `live-log-watch`, `service-metrics`, `architecture-explorer`, `release-gate` + global & Bot saved templates):
  - `$NEOWARP_BOT_CLI warehouse list [--query <q>] [--tag <t>]` (metadata only: `id`, `name`, `description`, `tags`)
  - `$NEOWARP_BOT_CLI warehouse get <id>` (full `openui_source` + `statement_names`)
  - `$NEOWARP_BOT_CLI warehouse save --id <slug> --name <name> --description <desc> [--tags a,b] [--source <src> | --source-file <f> | --from-canvas <cid> | --from-board <bid>]`
  - `$NEOWARP_BOT_CLI warehouse delete <id>`
- **Canvas** (disk-backed live workbench in `<botHome>/canvases.json` with 10-step Undo & instant Desktop sync):
  - `$NEOWARP_BOT_CLI canvas list [--bot <id>]` (compact metadata + `statement_names`)
  - `$NEOWARP_BOT_CLI canvas get <id>` (full record + `statement_names`)
  - `$NEOWARP_BOT_CLI canvas create --title <t> [--id <slug>] [--from-warehouse <tpl-id>] [--source <s> | --source-file <f>] [--patch <p> | --patch-file <f>] [--open=true]`
  - `$NEOWARP_BOT_CLI canvas patch <id> (--patch <p> | --patch-file <f>) [--title <t>] [--expected-rev <n>] [--open=true]`
  - `$NEOWARP_BOT_CLI canvas undo <id>` / `$NEOWARP_BOT_CLI canvas delete <id>`
- **Board** (global collapsible Right Sidebar visible across Terminal, Bot Chat, Editor, and Diff tabs):
  - `$NEOWARP_BOT_CLI board list` / `$NEOWARP_BOT_CLI board get <id>`
  - `$NEOWARP_BOT_CLI board pin --canvas <canvas-id> [--board <existing-board-id>] [--title <t>]` (also accepts `--source`/`--source-file` or `--from-warehouse`)
  - `$NEOWARP_BOT_CLI board patch <id> (--patch <p> | --patch-file <f>) [--expected-rev <n>]` / `$NEOWARP_BOT_CLI board unpin <id>`

### Incremental `MergePatch` Rules

- Send ONLY changed top-level statements (`stmtName = NewExpr(...)`); untouched statements remain intact.
- Delete a statement with `stmtName = null` (and update `root`/parent arrays that referenced it; unreachable non-state/non-query statements are automatically garbage-collected when `root` exists).
- `$state` values, form inputs, and live `Query(...)` / `Mutation(...)` buffers are preserved in place across Canvas patches because Desktop reuses the same runtime for a matching `canvas_id`.
- Fail-closed safety: empty/unparseable patches or patches that remove `root` fail with `InvalidParams` and leave the persisted Canvas/Board untouched.
- Inline fallback: fenced ```` ```openui-patch target=<canvas-id> ```` applies `canvas.patch` on fence close; Canvas Quote Annotate injects `> [canvas:<id> rev=<n>] <component>` with the exact target ID and revision.

```sh
$NEOWARP_BOT_CLI warehouse list --tag live
$NEOWARP_BOT_CLI canvas create --title "LLM Run" --from-warehouse live-train-monitor \
  --patch 'm = Query("stream.parse", {source: "file", path: "runs/train.log", format: "kv", x_field: "step"}, {labels: [], columns: {loss: []}, latest: {}, tail: []}, 1)'
$NEOWARP_BOT_CLI canvas patch <canvas-id> --patch '
lrChart = null
lossChart = AreaChart(m.labels, [Series("Loss", m.columns.loss)], "Smoothed Loss")
root = Card("LLM Run", [kpis, prog, lossChart, logs])
'
$NEOWARP_BOT_CLI board pin --canvas <canvas-id>
```
