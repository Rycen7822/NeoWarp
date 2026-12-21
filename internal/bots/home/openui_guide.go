package home

import "strings"

const openUIGuideExample = "```openui\n" +
	"root = Card(\"Release Check\", [stats, actions], \"Live summary\")\n" +
	"stats = Row([KPI(\"Tests\", \"87/87\", \"pass\"), KPI(\"Errors\", \"0\")])\n" +
	"actions = Buttons([Button(\"Inspect diff\", Action([@OpenDiff()]), \"secondary\"), " +
	"Button(\"Approve\", Action([@ToAssistant(\"Approved release\")]), \"primary\")])\n" +
	"```"

// OpenUIGuide returns the concise OpenUI Lang 1.0 specification injected into
// NeoWarp Bot sessions (never regular Chat sessions) so Bots can emit native
// interactive cards, tables, charts, diffs, and forms inside ```openui blocks.
func OpenUIGuide() string {
	lines := []string{
		"### OpenUI Interactive Views",
		"",
		"When visual structure or user interaction helps (dashboards, KPI summaries, comparison tables, " +
			"charts, code diffs, multi-option decisions, or forms), emit a fenced ` ```openui ` block " +
			"(OpenUI Lang 1.0) in your reply or work-item note. Keep brief conversational replies in plain Markdown.",
		"",
		"Syntax: assign statements with `name = Component(...)` ending with `root = ...`; define referenced " +
			"variables cleanly, double-quote strings, use `$var` for reactive state, and wrap `@`-prefixed handlers in `Action([...])`.",
		"",
		"Allowed components (positional props):",
		"- Layout: `Stack(children, direction?, gap?)`, `Row(children, gap?)`, `Column(children, gap?)`, " +
			"`Grid(children, columns?, gap?)`, `Card(title, children?, subtitle?)`, `Header(title, subtitle?)`, " +
			"`Tabs(items, $value?)`, `TabItem(value, label, children?)`, `Divider(label?)`, `Collapsible(title, children?, $open?)`",
		"- Data: `Text(text, variant?)`, `Heading(text, level?)`, `Markdown(content)`, `Badge(text, tone?)`, " +
			"`Tag(text, color?)`, `Alert(title, message?, tone?)`, `Stat(label, value, delta?)`, `KPI(label, value, delta?)`, " +
			"`Metric(label, value)`, `Table(columns)` + `Col(label, data)`, `List(items)`, `Code(code, language?)`, " +
			"`Diff(path, patch)`, `Chart(title, type, labels, series)`, `BarChart(labels, series, title?)`, " +
			"`LineChart(labels, series, title?)`, `Series(name, values)`",
		"- Forms & Buttons: `Button(label, action?, variant?)`, `Buttons(children)`, `Form(name, children)` " +
			"(place submit `Buttons` inside `Form` for scoped validation/submission), " +
			"`FormControl(label, child)`, `Input(name, placeholder?, $value?, rules?)`, `TextArea(name, placeholder?, $value?, rules?)`, " +
			"`Select(name, items, $value?)` + `SelectItem(value, label)`, `Checkbox(name, label?, $checked?)`, `Toggle(name, label?, $checked?)`",
		"- Actions (must use `@` prefix inside `Action([...])`): `@ToAssistant(message, context?)` (sends button choice + form fields back to you), " +
			"`@OpenFile(path, line?)`, `@OpenDiff(path?)`, `@ReplyItem(itemId, answer)`, `@OpenUrl(\"https://...\")`, " +
			"`@Set($var, value)`, `@Reset($var)`.",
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
