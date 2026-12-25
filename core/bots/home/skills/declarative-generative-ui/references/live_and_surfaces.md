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

### 1.3 Managed RPC Feeds (`feed.read` & `$NEOWARP_BOT_CLI feed`)

Use Managed RPC Feeds whenever a Canvas or Board needs custom Python/Node/Go data aggregation (combining logs, SSH/GPU probes, JSON files, or APIs) instead of spawning detached background HTTP servers.

#### Protocol & Hard Limits (`mode: "rpc"` vs `mode: "pull"`)

- **Transport (`mode: "rpc"`)**: line-delimited NDJSON JSON-RPC 2.0 over `stdin`/`stdout` (one JSON object per `\n`-terminated line; write all diagnostic logs to `stderr`, last 64 lines captured). Never bind TCP/HTTP ports or spawn detached daemons (`nohup`/double-fork).
- **Startup handshake**: emit `{"jsonrpc":"2.0","method":"feed.ready","params":{"protocol":1}}` on `stdout` as soon as initial state is ready. Supervisor waits up to **`3s`** for `feed.ready` (or first `feed.push`) before issuing the first `feed.poll`.
- **Poll request**: `{"jsonrpc":"2.0","id":<n>,"method":"feed.poll","params":{"since_seq":<uint64>}}`
  - **Hard poll timeout**: **`2s`** per poll. Any slow I/O (SSH, HTTP, `nvidia-smi`, large directory scans) MUST run in **in-process daemon threads** (`threading.Thread(..., daemon=True)`) that refresh an in-memory snapshot; `feed.poll` must immediately return the cached snapshot (`<100ms`).
  - **Max single frame size**: **`512 KiB`** (`524288` bytes; keep serialized JSON lines under ~500 KiB).
  - **Response**: `{"jsonrpc":"2.0","id":<n>,"result":{"seq":<uint64>,"status":"live","data":{...},"metrics":{...}}}` (both `data` and `metrics` are optional; see mapping rules below).
  - **Optional push**: workers may also proactively send `{"jsonrpc":"2.0","method":"feed.push","params":{"seq":<uint64>,"status":"live","data":{...},"metrics":{...}}}`.
- **Shutdown**: handle `{"jsonrpc":"2.0","id":0,"method":"feed.shutdown","params":{}}` by replying `{"jsonrpc":"2.0","id":0,"result":{"ok":true}}` and exiting with code `0` within **`200ms`** (also exit cleanly on `stdin` EOF / `BrokenPipeError`). After `200ms`, NeoWarp forcibly terminates the entire process tree via OS Job Object / process group.
- **One-shot mode (`mode: "pull"`)**: runs the command every `interval_ms` with the same **`2s`** timeout and **`512 KiB`** output cap; prints a single JSON object (last non-empty stdout line) as either `{status, metrics, data}` or a plain JSON object (copied to both `metrics` and `data`).

#### `feed.read` Snapshot Shape & OpenUI Binding

```openui
m = Query("feed.read", {id: "s:<session>:<slug>"}, {status: "stopped", data: {}, latest: {}, labels: [], columns: {}}, 3)
is_live = m.status == "running" || m.status == "live"
```

`feed.read` returns:

```json
{
  "feed_id": "b:<board_id>:<slug>",
  "seq": 12,
  "status": "running",
  "data": { "...": "verbatim result.data from feed.poll" },
  "metrics": { "gpu_util": 98 },
  "latest": { "gpu_util": 98 },
  "labels": ["03:37:59"],
  "columns": { "gpu_util": [98] },
  "updated_at": "03:37:59",
  "error": ""
}
```

- **`m.data.*`**: receives `result.data` verbatim (supports arbitrarily nested objects/arrays for KPIs, tables, logs, tabs).
- **`m.metrics` / `m.latest`**: receives `result.metrics`; if `result.metrics` is omitted and `result.data` is a JSON object, Supervisor copies `result.data` into `metrics` and `latest`. Optional `metrics: ["k1", "k2"]` in `Query("feed.read", ...)` filters returned `metrics`/`latest`/`columns` keys.
- **Auto time-series (`m.labels` & `m.columns.<key>`)**: Supervisor appends `"HH:MM:SS"` to `labels` and records **top-level numeric keys** of `metrics` (or top-level numeric keys of `data` when `metrics` is omitted) into `columns.<key>` (ring buffer up to **`240`** points). Nested numbers such as `data.hw.gpu` are NOT auto-extracted into `m.columns` unless also emitted as top-level numeric keys in `metrics` or `data`.
- **`m.status` lifecycle values**: `"running"` | `"starting"` | `"stopped"` | `"idle_grace"` | `"wsl_stopped"` | `"error"`. **Pitfall**: for a healthy managed feed, top-level `m.status` is **`"running"`** (NOT `"live"` like `http.get_local`). Always check `m.status == "running"` (or `m.status == "running" || m.status == "live"`) for live status badges.

#### Resource Quotas & Supervisor Defaults

| Setting / Limit | Default | Hard Cap / Range | Notes |
|---|---|---|---|
| `--interval-ms` | `2000` | `250..300000` | Poll interval in milliseconds |
| `--memory-mb` | `128` | `<= 512` | Job Object memory cap; raise to `256`–`512` for heavier Python scripts |
| `--cpu-pct` | `10` | `<= 25` | Hard CPU percentage cap |
| Active child processes | `8` | `16` max | Per-worker Job Object limit; avoid deep subprocess fan-out |
| Active workers (global) | `4` | `8` max | LRU evicts ephemeral Canvas workers first; active Boards stay alive |
| Idle grace period | `15s` Canvas / `60s` Board | — | Enters `idle_grace` when last lease releases, then terminates tree |
| Frozen Board bundle | `<= 1 MiB` / file | `<= 16 MiB`, `<= 256` files | Skips `__pycache__`, `tmp`, `.git`, `node_modules`, `.venv` |

#### Collector Template (Background Precompute + Instant `feed.poll`)

Write scripts inside `$NEOWARP_SESSION_DIR` (e.g. `$NEOWARP_SESSION_DIR/my-feed/collector.py`) so sibling sessions never collide:

```python
import json, os, sys, threading

_STOP = threading.Event()
_LOCK = threading.Lock()
_LATEST = {"data": {}, "metrics": {}}

def _collect_once() -> tuple[dict, dict]:
    # Put SSH / HTTP / nvidia-smi / log scans here (never block feed.poll)
    return {"summary": "ok"}, {"gpu_util": 85.0}

def _bg_loop() -> None:
    while not _STOP.is_set():
        try:
            data, metrics = _collect_once()
            with _LOCK:
                _LATEST["data"], _LATEST["metrics"] = data, metrics
        except Exception as exc:
            sys.stderr.write(f"[collect] {exc}\n"); sys.stderr.flush()
        _STOP.wait(2.5)

def _emit(obj: dict) -> None:
    sys.stdout.write(json.dumps(obj, ensure_ascii=False, separators=(",", ":")) + "\n")
    sys.stdout.flush()

data, metrics = _collect_once()
with _LOCK:
    _LATEST["data"], _LATEST["metrics"] = data, metrics
_emit({"jsonrpc": "2.0", "method": "feed.ready", "params": {"protocol": 1}})
threading.Thread(target=_bg_loop, daemon=True).start()

seq = 0
for raw in sys.stdin:
    line = raw.strip()
    if not line:
        continue
    req = json.loads(line)
    method, rid = req.get("method"), req.get("id")
    if method == "feed.shutdown":
        _STOP.set()
        _emit({"jsonrpc": "2.0", "id": rid, "result": {"ok": True}})
        os._exit(0)
    if method == "feed.poll":
        seq += 1
        with _LOCK:
            snap = {"seq": seq, "status": "live", "data": _LATEST["data"], "metrics": _LATEST["metrics"]}
        _emit({"jsonrpc": "2.0", "id": rid, "result": snap})
_STOP.set()
os._exit(0)
```

#### `$NEOWARP_BOT_CLI feed` Commands & WSL2 Execution Rules

```sh
# Attach to Canvas (returns scoped ID s:<session-token>:<slug>; --start=true by default)
$NEOWARP_BOT_CLI feed attach --canvas mon --id mon --mode rpc \
  --env wsl:Ubuntu-24.04 --script-dir "$NEOWARP_SESSION_DIR/my-feed" \
  --interval-ms 3000 --memory-mb 256 --cpu-pct 20 \
  -- /usr/bin/python3 -B "$NEOWARP_SESSION_DIR/my-feed/collector.py"

# Inspect, test, borrow read-only, or remove
$NEOWARP_BOT_CLI feed list [--all]
$NEOWARP_BOT_CLI feed status <feed-id>
$NEOWARP_BOT_CLI feed read <feed-id>
$NEOWARP_BOT_CLI feed start <feed-id> | stop <feed-id> | restart <feed-id>
$NEOWARP_BOT_CLI feed consume --canvas compare --from s:<other-session>:<slug>
$NEOWARP_BOT_CLI feed detach --canvas mon --id mon
```

- **All `feed attach` flags**: `--canvas <id>`, `--id <slug>`, `--mode rpc|pull`, `--env <env-id>` (e.g. `local` or `wsl:<Distro>`), `--working-dir <dir>`, `--script-dir <dir>`, `--runtime-env <rt>`, `--interval-ms <n>`, `--memory-mb <n>`, `--cpu-pct <n>`, `--start=true|false`, `-- <command...>`.
- **WSL2 execution caveat**: `neowarpd` launches WSL workers via `wsl.exe -d <Distro> [--cd <working_dir>] --exec <command...>` (**non-login shell** — `.bashrc`/`.zshrc`/conda PATH are NOT sourced). Always specify the absolute interpreter path (e.g. `/usr/bin/python3 -B` or `/home/<user>/miniconda3/envs/<env>/bin/python -B`). Worker env is sealed (only `NEOWARP_FEED_ID` and `NEOWARP_SESSION_ID` are injected; host env vars do not auto-forward via `WSLENV`). Stopped WSL distros are never woken (`status: "wsl_stopped"`).

#### `board pin` Freeze, ID Rewriting & Lease Lifecycle

- **Immutable Bundle Freeze**: `$NEOWARP_BOT_CLI board pin --canvas <canvas-id> [--board <existing-board-id>] [--title <t>]` snapshots `--script-dir` (or `--working-dir` if unset) into content-addressed `<dataDir>/feed-bundles/<sha256>/`, rewrites `command`/`script_dir`/`working_dir` paths (converting Windows paths to `/mnt/<drive>/...` for WSL2), and automatically rewrites `feed.read` IDs in `openui_source` from `s:<session>:<slug>` or `<slug>` to **`b:<board_id>:<slug>`**. Unpinned Boards GC unreferenced bundles automatically.
- **Ownership & CAS**: pinned Boards live in the shared right sidebar; only the owning session may `board patch` (always pass `--expected-rev <n>`) or overwrite via `board pin --board <id>`. Legacy Boards without an owner can be updated or claimed via `$NEOWARP_BOT_CLI board claim <board-id>`.
- **Visible-Lease Activation (`activation: "visible"`)**: `feed.read` on an RPC feed **only reads cached snapshots and never auto-starts the worker**. Canvas feeds start on `feed attach --start=true`; pinned Board feeds start automatically when the Board card is visible in Desktop (including across NeoWarp restarts when the right Board sidebar is open) and hibernate when collapsed/hidden.
- **Standard 3-Step Verification (no custom Go probes needed)**:
  1. Pipe `{"jsonrpc":"2.0","id":1,"method":"feed.poll","params":{"since_seq":0}}` + `feed.shutdown` into your script locally; verify `feed.ready`, `<2s` reply, `<500 KiB` frame, and exit code `0`.
  2. Attach to Canvas and check `$NEOWARP_BOT_CLI feed read <s-feed-id>` (for a newly pinned Board while its card is hidden, temporarily run `feed start <b-feed-id>` -> `feed read <b-feed-id>` -> `feed stop <b-feed-id>` so no manual lease blocks auto-hibernation).
  3. Apply UI via `canvas patch` / `board pin` — NeoWarp's daemon already runs fail-closed OpenUI parsing and `root` validation on every write.

### 1.4 Live Monitoring Copy-Paste Recipes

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
hdr = Header("Training Monitor", m.updated_at)
root = Column([hdr, kpis, prog, alertBox, chart, logs], "md")
```

`tqdm` `\r` progress bar from a running NeoWarp terminal pane (`source: "terminal"` + `pane_id`):

```openui
panes = Query("terminal.list", {}, {panes: []}, 5)
tq = Query("stream.parse", {
  source: "terminal", pane_id: "active", format: "regex",
  pattern: "(?P<pct>\\d+)%\\|[^|]*\\|\\s*(?P<step>\\d+)/(?P<total>\\d+).*loss[=:]\\s*(?P<loss>[0-9.eE+-]+)",
  x_field: "step", progress_current: "step", progress_total: "total"
}, {labels: [], columns: {loss: []}, progress: {pct: 0}, tail: []}, 1)
root = Column([Header("tqdm Live"), Progress(@Default(tq.progress.pct, 0), 100, "Progress"), Sparkline(tq.columns.loss, "accent", 48), Code(@Join(tq.tail, "\n"), "text")], "sm")
```

JSONL (`format: "jsonl"`), CSV (`format: "csv"`), and running WSL 2 file (`distro`):

```openui
j = Query("stream.parse", {source: "file", path: "logs/metrics.jsonl", format: "jsonl", x_field: "step", fields: ["loss", "acc"]}, {labels: [], columns: {loss: [], acc: []}}, 2)
c = Query("stream.parse", {source: "file", path: "bench.csv", format: "csv", x_field: "iter", fields: ["p50_ms", "p99_ms"]}, {labels: [], columns: {p50_ms: [], p99_ms: []}}, 2)
wsl = Query("stream.parse", {source: "file", distro: "Ubuntu", path: "/home/dev/train.log", format: "kv", x_field: "step"}, {labels: [], columns: {loss: []}, tail: []}, 2)
root = Column([
  Header("Structured & WSL Streams"),
  AreaChart(j.labels, [Series("Loss", j.columns.loss), Series("Acc", j.columns.acc)], "JSONL"),
  LineChart(c.labels, [Series("p50", c.columns.p50_ms), Series("p99", c.columns.p99_ms)], "CSV (ms)"),
  Sparkline(wsl.columns.loss, "info", 40)
], "md")
```

Companion OS process stats (`process.stats`) and local Prometheus/JSON (`http.get_local`):

```openui
proc = Query("process.stats", {name: "python", include_children: true}, {cpu_pct: 0, rss_mb: 0, history: {labels: [], cpu_pct: [], rss_mb: []}}, 2)
svc = Query("http.get_local", {url: "http://127.0.0.1:8000/metrics", format: "prometheus", metrics: ["http_requests_total", "request_latency_ms"]}, {}, 2)
root = Column([Header("Host & Service Telemetry"), Row([Gauge("CPU", @Default(proc.cpu_pct, 0), 100, "%"), KPI("RSS (MB)", @Format(@Default(proc.rss_mb, 0), "number", 0))]), Sparkline(proc.history.rss_mb, "accent", 40)], "sm")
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
hdr = Header("LLM Run", m.updated_at)
root = Column([hdr, kpis, prog, lossChart, logs], "md")
'
$NEOWARP_BOT_CLI board pin --canvas <canvas-id>
```
