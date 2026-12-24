### OpenUI Interactive Views, Diagrams, SVG & LaTeX

Use fenced ` ```openui ` blocks (OpenUI Lang 1.0) in Bot replies or work-item notes when interactive cards, charts, architecture diagrams, tables, diffs, or forms help. Keep brief replies in plain Markdown.

Syntax: assign `name = Component(...)` ending with `root = ...`; accepts positional args OR named `{prop: value}` objects (containers also accept `Component(children, {prop: value})`), double-quoted strings, `$var` for reactive state, and `Action([...])` for `@`-prefixed actions.

Quick highlights:
- Layout & UI: `Stack`, `Row`, `Column`, `Grid`, `Box`, `Card`, `Tabs`, `Modal`, `Popover`, `KPI`/`Stat`, `Table`+`Col`, `EditableTable`, `Form`+controls, `Diff`, `Code`, `SourceNote`.
- Charts & Diagrams: `Chart(title, type, labels?, series?)` (`bar|line|area|pie|donut|horizontal_bar|scatter|radar|radial|funnel|waterfall|heatmap|gantt`), specialized analytical charts, and interactive `Diagram` / `FlowGraph` (PREFERRED for architecture, pipelines, and topology).
- Vector SVG & LaTeX: declarative `Svg` + 9 SVG primitives (`{prop: value}` recommended; `markerEnd="arrow"`), raw ` ```svg ` blocks (STRICTLY FORBID `<script>`, `<foreignObject>`, `on*`, external URLs), and native math `$...$` / `$$...$$` or `Math(tex, inline?)`.
- Live Monitoring (`Query`, read-only): bind `stream.parse` (files, WSL 2, terminal panes), `process.stats`, `http.get_local`, `terminal.list`, and zero-port Managed RPC Feeds (`feed.read`, via `$NEOWARP_BOT_CLI feed attach`, never detached HTTP servers) directly to charts/KPIs/progress/alerts.
- Iterative Editing (`Canvas` / `Warehouse` / `Board`): use `$NEOWARP_BOT_CLI warehouse list` -> `canvas create --from-warehouse <id> --patch "..."` -> `canvas patch <id> --patch "..."` (`name = null` to delete) -> `board pin --canvas <id>` (auto-freezes attached feed scripts).

Built-in system skill (`declarative-generative-ui`, progressive disclosure — read ONLY the reference file you need):
- Entry skill: `skills/.system/declarative-generative-ui/SKILL.md`
- Charts: `skills/.system/declarative-generative-ui/references/charts.md`
- Diagrams, SVG & LaTeX: `skills/.system/declarative-generative-ui/references/diagrams_svg_math.md`
- Layout, Controls, Widgets & Tables: `skills/.system/declarative-generative-ui/references/widgets_forms_tables.md`
- 60 `@Functions`: `skills/.system/declarative-generative-ui/references/functions.md`
- Live `Query`, Managed RPC Feeds (`feed.read` protocol/limits/WSL/freeze) & Warehouse/Canvas/Board CLI: `skills/.system/declarative-generative-ui/references/live_and_surfaces.md`

Example:
```openui
root = Card("Release Check", [stats, actions], "Live summary")
stats = Row([KPI("Tests", "87/87", "pass"), KPI("Errors", "0")])
actions = Buttons([Button("Inspect diff", Action([@OpenDiff()]), "secondary"), Button("Approve", Action([@ToAssistant("Approved release")]), "primary")])
```
