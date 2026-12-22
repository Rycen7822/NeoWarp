package home

import "strings"

// OpenUIReferenceFileName is the managed on-demand OpenUI handbook written to
// each Bot's home folder so the main system prompt stays compact.
const OpenUIReferenceFileName = "OPENUI_REFERENCE.md"

// OpenUIReferenceDoc returns the complete progressive-disclosure reference
// manual covering all OpenUI charts, diagrams, SVG, LaTeX, widgets, tables,
// provenance rules, and the 60 standard library @Functions.
func OpenUIReferenceDoc() string {
	lines := []string{
		"# NeoWarp OpenUI Reference Handbook",
		"",
		"Read this file on demand when building rich interactive dashboards, analytical charts, " +
			"architecture diagrams, custom vector graphics, or stateful forms in fenced ` ```openui ` blocks.",
		"",
		"## 1. Grammar, State & Actions",
		"- Assign `name = Component(arg1, arg2, ...)` with final `root = ...`.",
		"- Reactive state: `$var = initialValue`; mutate via `Action([@Set($var, expr)])` or `@Reset($var)`.",
		"- Built-in actions: `@ToAssistant(message, context?)`, `@OpenFile(path, line?)`, `@OpenDiff(path?)`, " +
			"`@ReplyItem(itemId, answer)`, `@OpenUrl(\"https://...\")`, `@CopyToClipboard(text)`, `@Set($var, value)`, `@Reset($var)`.",
		"- Persist state across reloads with a trailing `]]>openui:context` JSON block when needed.",
		"",
		"## 2. Native Vector Charts",
		"Zero-WebView vector charts with live pointer hover and clickable legend series toggles:",
		"- Generic switcher: `Chart(title, type, labels, series)`",
		"  Allowed `type` enum: `bar`, `line`, `area`, `pie`, `donut`, `horizontal_bar`, " +
			"`scatter`, `radar`, `radial`, `funnel`, `waterfall`, `heatmap`, `gantt` (supports `$type`).",
		"- Polar & proportional:",
		"  - `PieChart(labels, values?, title?, variant?)` (`variant`: `\"pie\"` or `\"donut\"`; accepts numbers, `[Series(...)]`, or `[Slice(...)]`)",
		"  - `RadarChart(labels, series, title?)`",
		"  - `RadialChart(labels, values?, title?)`",
		"  - `Gauge(label, value, max?, unit?, tone?, min?)`",
		"  - `SingleStackedBarChart(items, title?, values?)` (pass `[Slice(...)]` as `items`, or `labels`, `title?`, `values?`)",
		"  - `ChecksRing(items, size?, label?)` (items `[{state, count}]`, worst-status-first compact status ring)",
		"- Trend, comparison & analytical:",
		"  - `BarChart(labels, series, title?)`, `LineChart(labels, series, title?)`",
		"  - `AreaChart(labels, series, title?, stacked?, forecastFrom?)` (`stacked`: `\"stacked\"` | `\"percent\"`)",
		"  - `HorizontalBarChart(labels, series, title?)`",
		"  - `Sparkline(values, tone?, height?, width?)`",
		"  - `WaterfallChart(labels, values?, title?, totals?)`",
		"  - `FunnelChart(labels, values?, title?)`",
		"  - `Heatmap(rowLabels, colLabels, cells, title?)`",
		"  - `Gantt(items, title?)` (items `[{label, start, end, progress?}]`)",
		"  - `DistributionChart(items, title?)` (items `[{label, min, q1, median, q3, max}]`)",
		"  - `DumbbellChart(items, title?)` (items `[{label, start, end}]`)",
		"  - `IntervalsChart(items, title?)` (items `[{label, value, low, high}]`)",
		"  - `StatusTimeline(rows, title?)` (discrete uptime strip + availability %)",
		"  - `Leaderboard(items, title?, unit?)` (items `[{label, value, delta?}]`, ranked horizontal bars + delta)",
		"- Data helpers: `Series(name, values, lows?, highs?, colorToken?)`, `Slice(label, value, colorToken?)`.",
		"",
		"## 3. Interactive Architecture Diagrams (Preferred for Topology & Flows)",
		"- `Diagram(title, nodes, edges?, direction?, groups?)` (alias `FlowGraph`)",
		"  - `direction`: `\"TB\"` (top-down) or `\"LR\"` (left-right); interactive toggle + 8x Lightbox zoom.",
		"- `DiagramNode(id, label, subtitle?, group?, tone?, shape?, action?)`",
		"  - `shape`: `box` | `rounded` | `pill` | `database` | `diamond`",
		"  - `tone`: `neutral` | `accent` | `info` | `success` | `warning` | `error`",
		"  - `action`: `Action([@Set($selected, \"id\")])`, `@OpenFile`, or `@ToAssistant`.",
		"- `DiagramEdge(from, to, label?, style?)` (`style`: `solid` | `dashed`).",
		"- `DiagramGroup(id, label, tone?)` clusters related nodes into bordered containers.",
		"",
		"## 4. Custom Vector SVG & Safety Rules",
		"- Declarative primitives (max 256 per `Svg`): `Svg(children, viewBox?, title?, height?)`, " +
			"`G`, `Rect`, `Circle`, `Ellipse`, `Line`, `Path`, `Polyline`, `Polygon`, `SvgText`.",
		"- Use `markerEnd=\"arrow\"` for built-in theme-matched arrowheads and semantic tone/ramp tokens.",
		"- Raw ` ```svg ` fenced blocks are sanitized natively: NEVER emit `<script>`, `<iframe>`, " +
			"`<object>`, `<embed>`, `<foreignObject>`, `<image>`, `<animate*>`, `on*` attributes, or external URLs.",
		"",
		"## 5. Native LaTeX Mathematics",
		"- Inline `$x_i^2$` or `\\(...\\)` and display `$$...$$` or `\\[...\\]` render natively in all Markdown.",
		"- Inside OpenUI, use `Math(tex, inline?)` for reactive formulas bound to `$var`.",
		"- Supports Greek letters, `\\frac`/`\\binom`, `\\sqrt[n]{}`, big ops (`\\sum`, `\\prod`, `\\int`, `\\lim`), " +
			"`\\left...\\right` delimiters, accents (`\\hat`, `\\vec`, `\\overline`), and environments " +
			"(`matrix`, `pmatrix`, `bmatrix`, `cases`, `aligned`, `gather`).",
		"",
		"## 6. Controls, Display Widgets, Tables & Provenance",
		"- Controls: `Slider`, `RangeSlider`, `NumberInput`, `Stepper`, `DatePicker`, `DateRangePicker`, " +
			"`Rating`, `ColorPicker`, `Combobox`, `SegmentedControl`, `RadioGroup`, `Choice` (with per-choice note), " +
			"`Chips`, `OptionCards`, `CheckBoxGroup`, `SwitchGroup`, `Pressable`, `Icon`, `IconButton`.",
		"- Layout & overlays: `Box`, `Spacer`, `Accordion`+`AccordionItem`, `Details(summary, children, $open?)`, " +
			"`Modal(title, children, $open?, size?)`, `Popover(trigger, children?, $open?)`, `Carousel(items, itemWidth?)`, " +
			"`Wireframe`/`Screen`/`Phone`.",
		"- Narrative & BI: `Callout`, `Steps`+`StepItem`, `Timeline`+`TimelineItem`, `KeyValue`, " +
			"`Progress` (auto-segmented for integer max in 2..40), `Quote`, `Tree`, `Avatar`, `RelativeTime`, " +
			"`EmptyState`, `Skeleton`, `Spinner`, `Image` (external URLs gated behind click-to-load privacy shield), " +
			"`FollowUpBlock`, `Timer($seconds, label?)`, `Flashcard(front, back, hint?)`, " +
			"`KPI`/`Stat`/`Goal` (previous + `goodWhen` + inline `history` sparkline), " +
			"`Breakdown(items, unit?, max?)`, `FilterBar(filters)`.",
		"- Provenance (`SourceNote`): `SourceNote(source, dateRange?, asOf?, basis?, url?, filters?)`. " +
			"Always cite data origin; set `basis=\"own-knowledge\"` when values are estimates rather than tool output.",
		"- Tables: `Table(columns, searchable?, pageSize?, groupBy?, showTotals?, freezeFirst?)` + " +
			"`Col(label, data, kind?, sortable?, total?)` (`kind`: `text|number|bar|delta|sparkline|progress|badge|link`; " +
			"supports click-to-sort, search, pagination, totals, and one-click Auto-Chart); " +
			"`EditableTable(name, columns, rows)` for inline-editable form tables.",
		"",
		"## 7. Standard Library @Functions (60 Pure Built-ins)",
		"- List (19): `@Append`, `@Prepend`, `@Concat`, `@Remove`, `@RemoveAt`, `@Update`, `@Toggle`, " +
			"`@Includes`, `@Find`, `@IndexOf`, `@Take`, `@Slice`, `@Unique`, `@Reverse`, `@Range`, `@Pick`, " +
			"`@Shuffle`, `@Flatten`, `@Chunk`",
		"- Math / Finance / Units (9): `@Pow`, `@Sqrt`, `@Random`, `@Clamp`, `@Percent`, `@Lerp`, " +
			"`@Allocate` (cent-exact largest remainder), `@Payment` (amortized loan), `@Convert` (length/mass/volume/speed/area/temp)",
		"- Text / Format (12): `@Format` (`number|currency|percent|compact`), `@Join`, `@Plural`, `@Pad`, " +
			"`@Upper`, `@Lower`, `@Trim`, `@Capitalize`, `@Split`, `@Replace`, `@Duration` (`short|clock`), `@Default`",
		"- Date / Range (9): `@Now`, `@Today`, `@FormatDate`, `@AddDays`, `@AddMonths`, `@DaysBetween`, " +
			"`@MonthsBetween`, `@StartOf` (`week|month|year`), `@DateRange` (`7d|30d|90d|ytd|YYYY-MM-DD..YYYY-MM-DD`)",
		"- Analytics / Color (11): `@GroupBy`, `@Pivot`, `@Top`, `@Between`, `@Bucket` (`day|week|month`), " +
			"`@Cumulative`, `@MovingAvg`, `@Change`, `@Histogram`, `@Stats` (`{count,min,max,mean,median,stdev}`), `@MixColor`",
		"",
		"## 8. Quick Examples",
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
