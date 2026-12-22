package home

import "strings"

// OpenUIReferenceFileName is the managed on-demand OpenUI handbook written to
// each Bot's home folder so the main system prompt stays compact.
const OpenUIReferenceFileName = "OPENUI_REFERENCE.md"

// OpenUIReferenceDoc returns the on-demand OpenUI handbook covering charts,
// diagrams, SVG, LaTeX, live Query tools, Warehouse/Canvas/Board, and @Functions.
func OpenUIReferenceDoc() string {
	lines := []string{
		"# NeoWarp OpenUI Reference Handbook",
		"",
		"Read this file on demand when building rich interactive dashboards, analytical charts, " +
			"architecture diagrams, custom vector graphics, or stateful forms in fenced ` ```openui ` blocks.",
		"",
		"## 1. Grammar, State & Actions",
		"- Assign `name = Component(arg1, arg2, ...)` with final `root = ...`.",
		"- Every component also accepts a named props object `Component({prop: value, ...})` " +
			"(and containers accept `Component(children, {prop: value, ...})`), " +
			"so optional props never need positional placeholders. Kebab/snake SVG keys (e.g. `stroke-width`, `text-anchor`) " +
			"auto-map to camelCase.",
		"- Reactive state: `$var = initialValue`; mutate via `Action([@Set($var, expr)])` or `@Reset($var)`. " +
			"Bindable props marked `$prop?` accept `$var` or inline `$var = default`.",
		"- Built-in actions (`Action([...])`): `@ToAssistant(message, context?)`, `@OpenFile(path, line?)`, " +
			"`@OpenDiff(path?)`, `@ReplyItem(itemId, answer)`, `@OpenUrl(\"https://...\")`, " +
			"`@CopyToClipboard(text)`, `@Set($var, value)`, `@Reset($var)`.",
		"- Persist state across reloads with a trailing `]]>openui:context` JSON block when needed.",
		"",
		"## 2. Native Vector Charts",
		"Zero-WebView vector charts with live pointer hover and clickable legend series toggles:",
		"- Generic switcher: `Chart(title, type, labels?, series?)`",
		"  Allowed `type` enum: `bar`, `line`, `area`, `pie`, `donut`, `horizontal_bar`, " +
			"`scatter`, `radar`, `radial`, `funnel`, `waterfall`, `heatmap`, `gantt` (supports `$type`).",
		"- Polar & proportional:",
		"  - `PieChart(labels, values?, title?, variant?)` (`variant`: `\"pie\"` | `\"donut\"`; accepts numbers, `[Series(...)]`, or `[Slice(...)]`)",
		"  - `RadarChart(labels, series, title?)`",
		"  - `RadialChart(labels, values?, title?)`",
		"  - `Gauge(label, value, max?, unit?, tone?, min?)`",
		"  - `SingleStackedBarChart(items, title?, values?)` (pass `[Slice(...)]` as `items`, or `labels`, `title?`, `values?`)",
		"  - `ChecksRing(items, size?, label?)` (`items`: `[{state, count}]`, worst-status-first compact status ring)",
		"- Trend, comparison & analytical:",
		"  - `BarChart(labels, series, title?)`, `LineChart(labels, series, title?)`",
		"  - `AreaChart(labels, series, title?, stacked?, forecastFrom?)` (`stacked`: `\"stacked\"` | `\"percent\"`)",
		"  - `HorizontalBarChart(labels, series, title?)`",
		"  - `Sparkline(values, tone?, height?, width?)`",
		"  - `WaterfallChart(labels, values?, title?, totals?)` (`totals`: optional bool array marking subtotal/total bars)",
		"  - `FunnelChart(labels, values?, title?)`",
		"  - `Heatmap(rowLabels, colLabels, cells, title?)` (`cells`: 2D number matrix `[row][col]`)",
		"  - `Gantt(items, title?)` (`items`: `[{label, start, end, progress?}]`)",
		"  - `DistributionChart(items, title?)` (`items`: `[{label, min, q1, median, q3, max}]`)",
		"  - `DumbbellChart(items, title?)` (`items`: `[{label, start, end}]`)",
		"  - `IntervalsChart(items, title?)` (`items`: `[{label, value, low, high}]`)",
		"  - `StatusTimeline(rows, title?)` (`rows`: `[{label, cells: [{label?, state}]}]` or flat `[{label, state, value?}]`)",
		"  - `Leaderboard(items, title?, unit?)` (`items`: `[{label, value, delta?}]`, ranked horizontal bars + delta)",
		"- Data helpers: `Series(name, values, lows?, highs?, colorToken?)` (`null` values create line gaps; " +
			"`lows`/`highs` draw confidence bands), `Slice(label, value, colorToken?)`.",
		"",
		"## 3. Interactive Architecture Diagrams (Preferred for Topology & Flows)",
		"- `Diagram(title, nodes, edges?, direction?, groups?)` and alias `FlowGraph(title, nodes, edges?, direction?, groups?)`",
		"  - `direction`: `\"TB\"` (top-down) or `\"LR\"` (left-right); interactive toggle + inline Ctrl+wheel zoom/drag + Lightbox.",
		"- `DiagramNode(id, label, subtitle?, group?, tone?, shape?, action?, badge?)`",
		"  - `shape`: `box` | `rounded` | `pill` | `database` | `diamond`",
		"  - `tone`: `neutral` | `accent` | `info` | `success` | `warning` | `error`",
		"  - `action`: `Action([@Set($selected, \"id\")])`, `@OpenFile`, or `@ToAssistant`; `badge`: short top-right tag (e.g. `\"v2\"`).",
		"- `DiagramEdge(from, to, label?, style?)` (`style`: `solid` | `dashed`).",
		"- `DiagramGroup(id, label, tone?)` clusters related nodes into bordered containers.",
		"",
		"## 4. Custom Vector SVG & Safety Rules",
		"- Declarative primitives (max 256 per `Svg`; accept positional args OR `{prop: value}` objects):",
		"  - `Svg(children, viewBox?, title?, height?)`",
		"  - `G(children, transform?, fill?, stroke?, opacity?)`",
		"  - `Rect(x, y, width, height, rx?, fill?, stroke?, strokeWidth?, opacity?)`",
		"  - `Circle(cx, cy, r, fill?, stroke?, strokeWidth?, opacity?)`",
		"  - `Ellipse(cx, cy, rx, ry, fill?, stroke?, strokeWidth?, opacity?)`",
		"  - `Line(x1, y1, x2, y2, stroke?, strokeWidth?, strokeDasharray?, markerEnd?, opacity?)`",
		"  - `Path(d, fill?, stroke?, strokeWidth?, strokeDasharray?, markerEnd?, opacity?)`",
		"  - `Polyline(points, fill?, stroke?, strokeWidth?, markerEnd?, opacity?)`",
		"  - `Polygon(points, fill?, stroke?, strokeWidth?, opacity?)`",
		"  - `SvgText(x, y, text, fontSize?, fill?, textAnchor?, fontWeight?)`",
		"- Semantic color tokens for `fill`/`stroke`: `fg`, `muted`, `bg`, `card`, `border`, `accent`, " +
			"`success`, `warning`, `error`, `info`, `purple`, `ramp-1..ramp-9`, `none`, or `#hex`.",
		"- Use `markerEnd=\"arrow\"` for built-in theme-matched arrowheads colored to match `stroke`.",
		"- Raw ` ```svg ` fenced blocks are sanitized natively: NEVER emit `<script>`, `<iframe>`, " +
			"`<object>`, `<embed>`, `<foreignObject>`, `<image>`, `<animate*>`, `on*` attributes, or external URLs.",
		"",
		"## 5. Native LaTeX Mathematics",
		"- Inline `$x_i^2$` or `\\(...\\)` and display `$$...$$` or `\\[...\\]` render natively in all Markdown (including GFM tables).",
		"- Inside OpenUI, use `Math(tex, inline?)` for reactive formulas bound to `$var`.",
		"- Supports Greek letters, `\\frac`/`\\binom`, `\\sqrt[n]{}`, big ops (`\\sum`, `\\prod`, `\\int`, `\\lim`), " +
			"`\\left...\\right` delimiters, accents (`\\hat`, `\\vec`, `\\overline`, `\\widetilde`, `\\cancel`, `\\boxed`), " +
			"and environments (`matrix`, `pmatrix`, `bmatrix`, `vmatrix`, `cases`, `aligned`, `gather`).",
		"",
		"## 6. Layout, Controls, Display Widgets, Tables & Provenance",
		"- Layout & containers:",
		"  - `Stack(children, direction?, gap?)` (`direction`: `row|column`; `gap`: number or `xs|sm|md|lg`)",
		"  - `Row(children, gap?)`, `Column(children, gap?)`, `Grid(children, columns?, gap?)`",
		"  - `Box(children?, padding?, bg?, border?, radius?, direction?, gap?)` (`bg`: `card|surface|subtle|muted|header`; `direction`: `row|column`)",
		"  - `Spacer(size?)`, `Card(title, children?, subtitle?)`, `Header(title, subtitle?)`, `Divider(label?)`",
		"  - `Tabs(items, $value?)`, `TabItem(value, label, children?)`",
		"  - `Collapsible(title, children?, $open?)`, `Details(summary, children?, $open?)`",
		"  - `Accordion(items)` + `AccordionItem(title, children?, $open?)`",
		"  - `Modal(title, children?, $open?, size?)`, `Popover(trigger, children?, $open?)`, `Carousel(items, itemWidth?)`",
		"  - `Wireframe(title, children?, variant?)`, `Screen(title, children?, url?)`, `Phone(title, children?)`",
		"- Interactive controls & forms (`rules?`: `{required?, email?, url?, numeric?, minLength?, maxLength?, min?, max?, pattern?}`; " +
			"option `items` accept `[SelectItem(value, label, description?)]`, `[{value, label, description?}]`, or `string[]`):",
		"  - `Button(label, action?, variant?, share?)` (`variant`: `primary|secondary|danger`), `Buttons(children)`",
		"  - `Form(name, children)`, `FormControl(label, child)`",
		"  - `Input(name, placeholder?, $value?, rules?)`, `TextArea(name, placeholder?, $value?, rules?)`",
		"  - `Select(name, items, $value?)`, `SelectItem(value, label, description?)`",
		"  - `Checkbox(name, label?, $checked?)`, `Toggle(name, label?, $checked?)`",
		"  - `Slider(name, min, max, step?, $value?, unit?, label?)`, `RangeSlider(name, min, max, step?, $low?, $high?, unit?, label?)`",
		"  - `NumberInput(name, min?, max?, step?, $value?, placeholder?, label?)`, `Stepper(name, min?, max?, step?, $value?, label?)`",
		"  - `DatePicker(name, $value?, min?, max?, label?)`, `DateRangePicker(name, $start?, $end?, label?)`",
		"  - `Rating(name, max?, $value?, label?)`, `ColorPicker(name, $value?, label?)`",
		"  - `Combobox(name, items, $value?, placeholder?, label?)`, `SegmentedControl(items, $value?, name?)`",
		"  - `RadioGroup(name, items, $value?, allowDeselect?, label?)`, `Choice(name, items, $value?, allowDeselect?, note?, label?)`",
		"  - `Chips(name, items, $value?, multi?, label?)`, `OptionCards(name, items, $value?, multi?, label?)`",
		"  - `CheckBoxGroup(name, items, $value?, label?)`, `SwitchGroup(name, items, $value?, label?)`",
		"  - `Pressable(children, action?, selected?, label?)`",
		"  - `Icon(name, size?, tone?)` (aliases: `alert`/`warn`/`warning`, `ok`/`success`, `fail`/`x`, `bot`, `code`), " +
			"`IconButton(icon, label, action?, variant?)` (`variant`: `primary|secondary|danger|ghost`)",
		"- Text, BI, narrative & display:",
		"  - `Text(text, variant?)` (`variant`: `body|heading|muted|code`), `TextContent(text)`, `Heading(text, level?)`, `Markdown(content)`",
		"  - `Badge(text, tone?)` (`tone`: `neutral|muted|accent|info|success|warning|error|gray|green|red`), " +
			"`Tag(text, color?)` (`color`: `gray|green|red|accent|warning`)",
		"  - `Alert(title, message?, tone?)` (`tone`: `info|success|warning|error`), " +
			"`Callout(title, message?, tone?, $visible?)` (`tone`: `neutral|info|success|warning|error`)",
		"  - `KPI(label, value, delta?, previous?, goodWhen?, format?, history?, unit?)` and alias " +
			"`Stat(label, value, delta?, previous?, goodWhen?, format?, history?, unit?)` " +
			"(`goodWhen`: `up|down|neutral`; `format`: `number|currency|percent|compact`)",
		"  - `Goal(label, value, target, unit?, tone?, history?)`, `Metric(label, value)`",
		"  - `Breakdown(items, unit?, max?, title?)` (`items`: `[{label, value}]` or `[Slice(...)]`, max 6), `FilterBar(filters)`",
		"  - `Steps(items, direction?)` (`direction`: `column|row`) + " +
			"`StepItem(title, status?, duration?, detail?)` (`status`: `done|active|error|pending`)",
		"  - `Timeline(items)` + `TimelineItem(title, timestamp?, detail?, tone?)`",
		"  - `KeyValue(items)` (`items`: `[{key|label, value}]`), `Progress(value, max?, label?, tone?)` (auto-segmented for integer `max` in `2..40`)",
		"  - `Quote(text, cite?)`, `Tree(nodes, $selected?)` (`nodes`: `[{id, label?, children?}]`), `List(items)` (strings or components)",
		"  - `Avatar(name, src?, size?)`, `RelativeTime(timestamp)`, `EmptyState(title, message?, action?)`",
		"  - `Skeleton(variant?, lines?)`, `Spinner(label?)`, `Image(src, alt?, aspectRatio?, fit?)` (external URLs gated behind shield)",
		"  - `FollowUpBlock(items)` (strings or `[{label, prompt?}]`), `Timer($seconds, label?, autoStart?)`, `Flashcard(front, back, hint?)`",
		"  - `Code(code, language?)`, `Diff(path, patch)`",
		"- Provenance & tables:",
		"  - `SourceNote(source, dateRange?, asOf?, basis?, url?, filters?)` (`basis=\"own-knowledge\"` when estimated rather than tool output)",
		"  - `Table(columns, searchable?, pageSize?, groupBy?, showTotals?, freezeFirst?, title?)` + " +
			"`Col(label, data, kind?, sortable?, total?, format?, unit?)` " +
			"(`kind`: `text|number|bar|delta|sparkline|progress|badge|link`; `total`: `sum|avg`; click-to-sort, search, pagination, Auto-Chart)",
		"  - `EditableTable(name, columns, rows)` (`columns`: `string[]`; `rows`: `[{col: val}]` or `[[v1, v2]]`)",
		"",
		"## 7. Standard Library @Functions (60 Pure Built-ins)",
		"- List (19): `@Append(arr, item)`, `@Prepend(arr, item)`, `@Concat(a, b, ...)`, `@Remove(arr, keyOrItem, target?)`, " +
			"`@RemoveAt(arr, idx)`, `@Update(arr, key, target, setKey, setVal)`, `@Toggle(arr, item)`, `@Includes(arrOrStr, item)`, " +
			"`@Find(arr, key, target)`, `@IndexOf(arr, item)`, `@Take(arr, n)`, `@Slice(arrOrStr, start, end?)`, `@Unique(arr, key?)`, " +
			"`@Reverse(arr)`, `@Range(start, end, step?)`, `@Pick(arr, seed?)`, `@Shuffle(arr, seed?)`, `@Flatten(arr)`, `@Chunk(arr, size)`",
		"- Math / Finance / Units (9): `@Pow(base, exp)`, `@Sqrt(n)`, `@Random(min, max, asInt?)`, `@Clamp(n, min, max)`, " +
			"`@Percent(part, total)`, `@Lerp(a, b, t)`, `@Allocate(total, weights, decimals?)` (cent-exact largest remainder), " +
			"`@Payment(principal, rate, periods)` (amortized loan), `@Convert(val, fromUnit, toUnit)` (length/mass/volume/speed/area/temp)",
		"- Text / Format (12): `@Format(val, kind?, decimals?, currency?)` (`number|currency|percent|compact`), " +
			"`@Join(arr, sep?, field?)`, `@Plural(n, singular, plural?)`, `@Pad(val, length, padChar?)`, `@Upper(s)`, `@Lower(s)`, " +
			"`@Trim(s)`, `@Capitalize(s)`, `@Split(s, sep?)`, `@Replace(s, find, repl)`, `@Duration(seconds, style?)` (`short|clock`), " +
			"`@Default(val, fallback)`",
		"- Date / Range (9): `@Now()`, `@Today()`, `@FormatDate(date, style?)`, `@AddDays(date, days)`, `@AddMonths(date, months)`, " +
			"`@DaysBetween(a, b)`, `@MonthsBetween(a, b)`, `@StartOf(date, unit)` (`week|month|year`), " +
			"`@DateRange(spec, offset?)` (`7d|30d|90d|ytd|YYYY-MM-DD..YYYY-MM-DD`)",
		"- Analytics / Color (11): `@GroupBy(rows, groupKey, valueKey?, agg?)`, `@Pivot(rows, rowKey, colKey, valueKey?, agg?)`, " +
			"`@Top(rows, key, n, dir?)` (`desc|asc`), `@Between(rows, key, min, max)`, `@Bucket(rows, dateKey, unit, valueKey?, agg?)` (`day|week|month`), " +
			"`@Cumulative(rows, key)`, `@MovingAvg(rows, key, window)`, `@Change(cur, prev)`, `@Histogram(nums, bins)`, " +
			"`@Stats(nums)` (`{count,min,max,mean,median,stdev}`), `@MixColor(fromHex, toHex, t)`",
		"",
		"## 8. Live Monitoring Queries (Read-Only Telemetry)",
		"",
		"Syntax: `m = Query(toolName, argsObject, fallbackValue, refreshSeconds?)`. Queries run off the UI thread with " +
			"zero LLM re-invocation and strictly allowlist 4 read-only tools (arbitrary shell execution is forbidden). " +
			"Polling obeys Settings (`ADE & Plugins -> Bots -> Live Monitoring`: min refresh default `1s`, max points `240`, " +
			"idle slowdown `30s`, auto-pause on inactive tabs/collapsed Boards/finished commands, loopback HTTP toggle).",
		"",
		"Workflow: inspect 5-20 sample lines of the user's log/terminal output first, verify extraction fields, then bind " +
			"`m.labels` / `m.columns.<field>` / `m.latest.<field>` / `m.progress.pct` / `m.alerts` / `m.tail` to native widgets.",
		"",
		"### 8.1 `stream.parse` (Files, Running WSL 2 & Terminal Panes)",
		"- Arguments:",
		"  - `source` (required): `\"file\"` or `\"terminal\"`.",
		"  - `path` (when `source: \"file\"`): local path (rejects `\\\\wsl$` / `\\\\wsl.localhost` UNC; use `distro` instead).",
		"  - `distro` (optional with `source: \"file\"`): running WSL 2 distro name for Linux `/...` path (never wakes stopped distros).",
		"  - `pane_id` (when `source: \"terminal\"`): `\"active\"` or explicit pane ID from `terminal.list`.",
		"  - `format` (default `\"kv\"`): `\"regex\"` | `\"kv\"` | `\"jsonl\"` | `\"csv\"`.",
		"  - `pattern` (when `format: \"regex\"`): Go RE2 regex (<= 1024B) with named groups `(?P<loss>[0-9.eE+-]+)` " +
			"(escape backslashes as `\\\\` inside OpenUI double-quoted strings).",
		"  - `fields` (optional `[]string`): allowlist of extracted fields to retain in `series` and `columns`.",
		"  - `x_field` (optional): X-axis key for `labels` (auto-detects `step`/`epoch`/`iter` or monotonic index).",
		"  - `alert_pattern` (optional): Go RE2 regex (<= 512B) capturing warning/error/OOM/NaN lines into `alerts`.",
		"  - `progress_current` / `progress_total` (optional): numerator field name + denominator field name or fixed number " +
			"to auto-compute `progress.pct`, `progress.rate_per_sec`, and `progress.eta_seconds`.",
		"  - `max_points` (optional, default from Settings `240`, cap `1000`): bounded ring buffer with automatic downsampling.",
		"  - `tail_lines` (optional, default `20`, range `0..100`): recent ANSI-stripped lines returned in `tail`.",
		"  - `reset` (optional `bool`, default `false`): force reset parser cursor and buffered series.",
		"- Preprocessing: automatically strips ANSI CSI/OSC/SGR escapes, splits `\\r` carriage-return frames " +
			"(`tqdm`, `rich`, `ffmpeg`), and coerces numeric/unit tokens (`\"1.2e-4\"`, `\"91.4%\"`, `\"18.4GB\"`).",
		"- Return payload: `{status: \"live\"|\"idle\"|\"finished\", source_label, updated_at, bytes_read, lines_seen, " +
			"matched_points, latest: {<field>: val}, labels: [...], columns: {<field>: [...]}, series: [{...}], " +
			"stats: {<field>: {min, max, avg, delta, rate_per_sec}}, " +
			"progress: {current, total, pct, rate_per_sec, eta_seconds}, alerts: [{line, text}], alert_count, tail: [...]}`.",
		"",
		"### 8.2 Companion Live Tools",
		"- `process.stats`: args `{pid?: int, name?: string, include_children?: bool}` -> " +
			"`{status: \"live\"|\"exited\", pid, name, cpu_pct, rss_mb, private_mb, uptime_seconds, children, " +
			"history: {labels, cpu_pct, rss_mb}}`.",
		"- `http.get_local`: args `{url: \"http://127.0.0.1:8000/metrics\", format?: \"json\"|\"prometheus\", metrics?: []string}` -> " +
			"`{status, url, status_code, format, updated_at, metrics, latest, labels, columns, ...}`. " +
			"Loopback-only (`127.0.0.1`/`::1`/`localhost` pre-DNS + post-DNS `IsLoopback()` verified, redirects forbidden, 2s timeout, " +
			"512 KiB cap, zero ambient auth headers; controlled by Settings loopback HTTP toggle).",
		"- `terminal.list`: args `{}` -> `{panes: [{pane_id, title, cwd, running, active}]}`.",
		"",
		"### 8.3 Live Monitoring Copy-Paste Recipes",
		"",
		"PyTorch / HuggingFace training log (`format: \"regex\"`, alerts, progress, tail):",
		"```openui",
		"m = Query(\"stream.parse\", {",
		"  source: \"file\", path: \"runs/train.log\", format: \"regex\",",
		"  pattern: \"step\\\\s+(?P<step>\\\\d+)/(?P<total>\\\\d+).*loss[=:]\\\\s*(?P<loss>[0-9.eE+-]+).*lr[=:]\\\\s*(?P<lr>[0-9.eE+-]+)\",",
		"  x_field: \"step\", progress_current: \"step\", progress_total: \"total\",",
		"  alert_pattern: \"(?i)(OOM|CUDA error|NaN|Traceback|ERROR)\"",
		"}, {labels: [], columns: {loss: []}, latest: {loss: 0, lr: 0}, progress: {pct: 0, eta_seconds: 0}, " +
			"alerts: [], alert_count: 0, tail: [], updated_at: \"waiting\"}, 1)",
		"kpis = Row([KPI(\"Loss\", @Format(@Default(m.latest.loss, 0), \"number\", 4)), " +
			"KPI(\"LR\", @Default(m.latest.lr, \"-\")), KPI(\"Alerts\", @Default(m.alert_count, 0))])",
		"prog = Progress(@Default(m.progress.pct, 0), 100, \"Training progress\")",
		"alertBox = m.alert_count > 0 ? Alert(\"Stream Alerts\", @Join(m.alerts, \"\\n\", \"text\"), \"warning\") : " +
			"Text(\"No alerts\", \"muted\")",
		"chart = LineChart(m.labels, [Series(\"Loss\", m.columns.loss)], \"Loss Curve\")",
		"logs = Code(@Join(m.tail, \"\\n\"), \"text\")",
		"root = Card(\"Training Monitor\", [kpis, prog, alertBox, chart, logs], m.updated_at)",
		"```",
		"",
		"`tqdm` `\\r` progress bar from a running NeoWarp terminal pane (`source: \"terminal\"` + `pane_id`):",
		"```openui",
		"panes = Query(\"terminal.list\", {}, {panes: []}, 5)",
		"tq = Query(\"stream.parse\", {",
		"  source: \"terminal\", pane_id: \"active\", format: \"regex\",",
		"  pattern: \"(?P<pct>\\\\d+)%\\\\|[^|]*\\\\|\\\\s*(?P<step>\\\\d+)/(?P<total>\\\\d+).*loss[=:]\\\\s*(?P<loss>[0-9.eE+-]+)\",",
		"  x_field: \"step\", progress_current: \"step\", progress_total: \"total\"",
		"}, {labels: [], columns: {loss: []}, progress: {pct: 0}, tail: []}, 1)",
		"root = Card(\"tqdm Live\", [Progress(@Default(tq.progress.pct, 0), 100, \"Progress\"), " +
			"Sparkline(tq.columns.loss, \"accent\", 48), Code(@Join(tq.tail, \"\\n\"), \"text\")])",
		"```",
		"",
		"JSONL (`format: \"jsonl\"`), CSV (`format: \"csv\"`), and running WSL 2 file (`distro`):",
		"```openui",
		"j = Query(\"stream.parse\", {source: \"file\", path: \"logs/metrics.jsonl\", format: \"jsonl\", " +
			"x_field: \"step\", fields: [\"loss\", \"acc\"]}, {labels: [], columns: {loss: [], acc: []}}, 2)",
		"c = Query(\"stream.parse\", {source: \"file\", path: \"bench.csv\", format: \"csv\", " +
			"x_field: \"iter\", fields: [\"p50_ms\", \"p99_ms\"]}, {labels: [], columns: {p50_ms: [], p99_ms: []}}, 2)",
		"wsl = Query(\"stream.parse\", {source: \"file\", distro: \"Ubuntu\", path: \"/home/dev/train.log\", " +
			"format: \"kv\", x_field: \"step\"}, {labels: [], columns: {loss: []}, tail: []}, 2)",
		"root = Card(\"Structured & WSL Streams\", [" +
			"AreaChart(j.labels, [Series(\"Loss\", j.columns.loss), Series(\"Acc\", j.columns.acc)], \"JSONL\"), " +
			"LineChart(c.labels, [Series(\"p50\", c.columns.p50_ms), Series(\"p99\", c.columns.p99_ms)], \"CSV (ms)\"), " +
			"Sparkline(wsl.columns.loss, \"info\", 40)])",
		"```",
		"",
		"Companion OS process stats (`process.stats`) and local Prometheus/JSON (`http.get_local`):",
		"```openui",
		"proc = Query(\"process.stats\", {name: \"python\", include_children: true}, " +
			"{cpu_pct: 0, rss_mb: 0, history: {labels: [], cpu_pct: [], rss_mb: []}}, 2)",
		"svc = Query(\"http.get_local\", {url: \"http://127.0.0.1:8000/metrics\", format: \"prometheus\", " +
			"metrics: [\"http_requests_total\", \"request_latency_ms\"]}, {}, 2)",
		"root = Card(\"Host & Service Telemetry\", [Row([Gauge(\"CPU\", @Default(proc.cpu_pct, 0), 100, \"%\"), " +
			"KPI(\"RSS (MB)\", @Format(@Default(proc.rss_mb, 0), \"number\", 0))]), " +
			"Sparkline(proc.history.rss_mb, \"accent\", 40)])",
		"```",
		"",
		"## 9. Warehouse, Canvas & Board (Iterative Editing & MergePatch)",
		"",
		"Use the disk-backed 3-surface workflow via `$NEOWARP_BOT_CLI` whenever building complex dashboards or iterating " +
			"on an existing UI so you never rewrite untouched OpenUI source:",
		"- **Warehouse** (built-in starters: `live-train-monitor`, `live-log-watch`, `service-metrics`, " +
			"`architecture-explorer`, `release-gate` + global & Bot saved templates):",
		"  - `$NEOWARP_BOT_CLI warehouse list [--query <q>] [--tag <t>]` (metadata only: `id`, `name`, `description`, `tags`)",
		"  - `$NEOWARP_BOT_CLI warehouse get <id>` (full `openui_source` + `statement_names`)",
		"  - `$NEOWARP_BOT_CLI warehouse save --id <slug> --name <name> --description <desc> [--tags a,b] " +
			"[--source <src> | --source-file <f> | --from-canvas <cid> | --from-board <bid>]`",
		"  - `$NEOWARP_BOT_CLI warehouse delete <id>`",
		"- **Canvas** (disk-backed live workbench in `<botHome>/canvases.json` with 10-step Undo & instant Desktop sync):",
		"  - `$NEOWARP_BOT_CLI canvas list [--bot <id>]` (compact metadata + `statement_names`)",
		"  - `$NEOWARP_BOT_CLI canvas get <id>` (full record + `statement_names`)",
		"  - `$NEOWARP_BOT_CLI canvas create --title <t> [--id <slug>] [--from-warehouse <tpl-id>] " +
			"[--source <s> | --source-file <f>] [--patch <p> | --patch-file <f>] [--open=true]`",
		"  - `$NEOWARP_BOT_CLI canvas patch <id> (--patch <p> | --patch-file <f>) [--title <t>] [--expected-rev <n>] [--open=true]`",
		"  - `$NEOWARP_BOT_CLI canvas undo <id>` / `$NEOWARP_BOT_CLI canvas delete <id>`",
		"- **Board** (global collapsible Right Sidebar visible across Terminal, Bot Chat, Editor, and Diff tabs):",
		"  - `$NEOWARP_BOT_CLI board list` / `$NEOWARP_BOT_CLI board get <id>`",
		"  - `$NEOWARP_BOT_CLI board pin --canvas <canvas-id> [--board <existing-board-id>] [--title <t>]` " +
			"(also accepts `--source`/`--source-file` or `--from-warehouse`)",
		"  - `$NEOWARP_BOT_CLI board patch <id> (--patch <p> | --patch-file <f>) [--expected-rev <n>]` / `$NEOWARP_BOT_CLI board unpin <id>`",
		"",
		"### Incremental `MergePatch` Rules",
		"- Send ONLY changed top-level statements (`stmtName = NewExpr(...)`); untouched statements remain intact.",
		"- Delete a statement with `stmtName = null` (and update `root`/parent arrays that referenced it; unreachable " +
			"non-state/non-query statements are automatically garbage-collected when `root` exists).",
		"- `$state` values, form inputs, and live `Query(...)` / `Mutation(...)` buffers are preserved in place across " +
			"Canvas patches because Desktop reuses the same runtime for a matching `canvas_id`.",
		"- Fail-closed safety: empty/unparseable patches or patches that remove `root` fail with `InvalidParams` and " +
			"leave the persisted Canvas/Board untouched.",
		"- Inline fallback: fenced ```` ```openui-patch target=<canvas-id> ```` applies `canvas.patch` on fence close; " +
			"Canvas Quote Annotate injects `> [canvas:<id> rev=<n>] <component>` with the exact target ID and revision.",
		"",
		"```sh",
		"$NEOWARP_BOT_CLI warehouse list --tag live",
		"$NEOWARP_BOT_CLI canvas create --title \"LLM Run\" --from-warehouse live-train-monitor \\",
		"  --patch 'm = Query(\"stream.parse\", {source: \"file\", path: \"runs/train.log\", format: \"kv\", " +
			"x_field: \"step\"}, {labels: [], columns: {loss: []}, latest: {}, tail: []}, 1)'",
		"$NEOWARP_BOT_CLI canvas patch <canvas-id> --patch '",
		"lrChart = null",
		"lossChart = AreaChart(m.labels, [Series(\"Loss\", m.columns.loss)], \"Smoothed Loss\")",
		"root = Card(\"LLM Run\", [kpis, prog, lossChart, logs])",
		"'",
		"$NEOWARP_BOT_CLI board pin --canvas <canvas-id>",
		"```",
		"",
		"## 10. Quick Examples",
		"",
		"```openui",
		"$view = \"donut\"",
		"toggle = SegmentedControl([SelectItem(\"donut\", \"Donut\"), SelectItem(\"pie\", \"Pie\"), SelectItem(\"bar\", \"Bar\")], $view)",
		"chart = Chart(\"Module Share\", $view, [\"Core\", \"Desktop\", \"CLI\"], [Series(\"LOC\", [48, 34, 18])])",
		"root = Card(\"Codebase Split\", [toggle, chart])",
		"```",
		"",
		"```openui",
		"$sel = \"api\"",
		"g = Diagram(\"Request Flow\", [",
		"  DiagramNode(\"ui\", \"Desktop UI\", \"MyGo\", \"client\", \"accent\", \"rounded\", Action([@Set($sel, \"ui\")])),",
		"  DiagramNode(\"api\", \"Daemon RPC\", \"neowarpd\", \"core\", \"info\", \"box\", Action([@Set($sel, \"api\")])),",
		"  DiagramNode(\"db\", \"SQLite\", \"WAL\", \"core\", \"success\", \"database\", Action([@Set($sel, \"db\")]))",
		"], [DiagramEdge(\"ui\", \"api\", \"IPC\"), DiagramEdge(\"api\", \"db\", \"SQL\")], \"LR\", [",
		"  DiagramGroup(\"client\", \"Client\"), DiagramGroup(\"core\", \"Daemon\")",
		"])",
		"root = Card(\"Architecture\", [g, Text(\"Selected: \" + $sel)])",
		"```",
		"",
	}
	return strings.Join(lines, "\n")
}
