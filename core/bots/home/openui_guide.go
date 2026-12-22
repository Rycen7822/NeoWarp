package home

import "strings"

const openUIGuideExample = "```openui\n" +
	"root = Card(\"Release Check\", [stats, actions], \"Live summary\")\n" +
	"stats = Row([KPI(\"Tests\", \"87/87\", \"pass\"), KPI(\"Errors\", \"0\")])\n" +
	"actions = Buttons([Button(\"Inspect diff\", Action([@OpenDiff()]), \"secondary\"), " +
	"Button(\"Approve\", Action([@ToAssistant(\"Approved release\")]), \"primary\")])\n" +
	"```"

// OpenUIGuide returns the concise high-signal OpenUI Lang 1.0 summary injected
// into NeoWarp Bot sessions (never regular Chat sessions). Full catalogs for
// all 60 @Functions and advanced charts live in OPENUI_REFERENCE.md.
func OpenUIGuide() string {
	lines := []string{
		"### OpenUI Interactive Views, Diagrams, SVG & LaTeX",
		"",
		"Use fenced ` ```openui ` blocks (OpenUI Lang 1.0) in Bot replies or work-item notes when " +
			"interactive cards, charts, architecture diagrams, tables, diffs, or forms help. Keep brief replies in plain Markdown.",
		"",
		"Syntax: assign `name = Component(...)` ending with `root = ...`; use positional args, " +
			"double-quoted strings, `$var` for reactive state, and `Action([...])` for `@`-prefixed actions.",
		"",
		"Core components (positional props):",
		"- Layout: `Stack(children, direction?, gap?)`, `Row(children, gap?)`, `Column(children, gap?)`, " +
			"`Grid(children, columns?, gap?)`, `Box(...)`, `Spacer()`, `Card(title, children?, subtitle?)`, " +
			"`Header(title, subtitle?)`, `Tabs(items, $value?)`, `TabItem(value, label, children?)`, " +
			"`Divider(label?)`, `Collapsible(title, children?, $open?)`, `Details(summary, children, $open?)`",
		"- Charts: `Chart(title, type, labels, series)` where `type` MUST be one of " +
			"`bar|line|area|pie|donut|horizontal_bar|scatter|radar|radial|funnel|waterfall|heatmap|gantt` " +
			"(supports reactive `$type`); convenience helpers `BarChart`, `LineChart`, `AreaChart`, " +
			"`PieChart(labels, values, title?, variant?)`, `HorizontalBarChart`, `Gauge(label, value, max?, unit?, tone?)`, " +
			"`Sparkline(values, tone?, height?)`, `Series(name, values)`, `Slice(label, value)`",
		"- Interactive Architecture Diagrams (PREFERRED for architecture, flows, pipelines, topology): " +
			"`Diagram(title, nodes, edges?, direction?, groups?)` (alias `FlowGraph`), " +
			"`DiagramNode(id, label, subtitle?, group?, tone?, shape?, action?)`, " +
			"`DiagramEdge(from, to, label?, style?)`, `DiagramGroup(id, label, tone?)`; " +
			"attach node `Action([@Set(...)/@OpenFile(...)/@ToAssistant(...)])` for clickable drill-down",
		"- Vector SVG & Native LaTeX: declarative `Svg(children, viewBox?, title?, height?)` + " +
			"`G`, `Rect`, `Circle`, `Ellipse`, `Line`, `Path`, `Polyline`, `Polygon`, `SvgText` (`markerEnd=\"arrow\"`); " +
			"raw ` ```svg ` blocks are natively rendered (STRICTLY FORBID `<script>`, `<foreignObject>`, `on*`, external URLs); " +
			"math uses `$...$` / `$$...$$` in Markdown or reactive `Math(tex, inline?)` in OpenUI",
		"- Data & BI: `Text`, `Heading`, `Markdown`, `Badge`, `Tag`, `Alert`, `Callout`, `Stat`, `KPI`, `Goal`, " +
			"`Metric`, `Breakdown`, `FilterBar`, `SourceNote`, `Steps`+`StepItem`, `Timeline`, `KeyValue`, `Progress`, " +
			"`Table(columns)`+`Col(label, data, kind?)`, `EditableTable`, `List`, `Code`, `Diff`",
		"- Interactive Controls & Forms: `Button`, `Buttons`, `Form(name, children)` (place submit `Buttons` inside `Form`), " +
			"`FormControl`, `Input`, `TextArea`, `NumberInput`, `Stepper`, `Slider`, `RangeSlider`, `DatePicker`, " +
			"`Select`+`SelectItem`, `Combobox`, `SegmentedControl`, `RadioGroup`, `Choice`, `Chips`, `Checkbox`, `Toggle`",
		"- Actions (`Action([...])`): `@ToAssistant(message, context?)`, `@OpenFile(path, line?)`, " +
			"`@OpenDiff(path?)`, `@ReplyItem(itemId, answer)`, `@OpenUrl(\"https://...\")`, " +
			"`@CopyToClipboard(text)`, `@Set($var, value)`, `@Reset($var)`",
		"",
		"Reference manual: read `OPENUI_REFERENCE.md` in your home folder on demand for all 60 standard library " +
			"`@Functions`, advanced analytical charts (`WaterfallChart`, `FunnelChart`, `Heatmap`, `Gantt`, " +
			"`DistributionChart`, `DumbbellChart`, `IntervalsChart`, `StatusTimeline`, `Leaderboard`, `ChecksRing`, " +
			"`SingleStackedBarChart`), `SourceNote` provenance rules, and full widget signatures.",
		"",
		"Example:",
		openUIGuideExample,
	}
	return strings.Join(lines, "\n")
}

// OpenUIGuideExample returns the canonical fenced example embedded in OpenUIGuide.
func OpenUIGuideExample() string {
	return openUIGuideExample
}
