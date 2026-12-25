### OpenUI Interactive Views, Diagrams, SVG & LaTeX

Use fenced ` ```openui ` blocks (OpenUI Lang 1.0) in Bot replies or work-item notes when interactive views, charts, diagrams, tables, diffs, or forms beat plain Markdown.

Syntax: `name = Component(...)` ending with `root = ...`; positional args OR `{prop: value}` objects (containers: `Component(children, {prop: value})`), `$var` state, and `Action([...])` for `@`-prefixed actions.

Quick highlights:
- Layout & UI: `Stack`, `Row`, `Column`, `Grid`, `Box`, `Card`, `Header`, `Divider`, `Tabs`, `Modal`, `Popover`, `KPI`/`Stat`, `Table`+`Col`, `EditableTable`, `Form`, `Diff`, `Code`, `SourceNote`.
- Craft: use flat `Column`+`Header`+`Divider` over nested `Card`s (especially on Boards); never wrap `Card` in `Pressable`; use `StatusTimeline`/`Heatmap`/`Table` for 10+ runs; use `Icon` over emoji; distinguish pending/stale (`"—"`) from `0`.
- Charts & Diagrams: `Chart(title, type, labels?, series?)` (`bar|line|area|pie|donut|horizontal_bar|scatter|radar|radial|funnel|waterfall|heatmap|gantt`), analytical charts, and `Diagram` / `FlowGraph` (preferred for topology).
- Vector SVG & LaTeX: `Svg` + 9 primitives (`markerEnd="arrow"`), raw ` ```svg ` (forbid `<script>`, `<foreignObject>`, `on*`, external URLs), and `$...$` / `$$...$$` or `Math(tex, inline?)`.
- Live Monitoring (`Query`, read-only): `stream.parse`, `process.stats`, `http.get_local`, `terminal.list`, and zero-port Managed RPC Feeds (`feed.read`, via `$NEOWARP_BOT_CLI feed attach`, never detached HTTP servers).
- Iterative Editing (`Canvas` / `Warehouse` / `Board`): `$NEOWARP_BOT_CLI warehouse list` -> `canvas create --from-warehouse <id> --patch "..."` -> `canvas patch <id> --patch "..."` (`name = null` to delete) -> `board pin --canvas <id>` (auto-freezes feeds).

Built-in system skill (`declarative-generative-ui`, read ONLY what you need):
- Entry: `skills/.system/declarative-generative-ui/SKILL.md`
- Visual craft & dashboard UX: `skills/.system/declarative-generative-ui/references/design_craft.md`
- Charts: `skills/.system/declarative-generative-ui/references/charts.md`
- Diagrams, SVG & LaTeX: `skills/.system/declarative-generative-ui/references/diagrams_svg_math.md`
- Layout, Controls, Widgets & Tables: `skills/.system/declarative-generative-ui/references/widgets_forms_tables.md`
- 60 `@Functions`: `skills/.system/declarative-generative-ui/references/functions.md`
- Live `Query`, Feeds & Surfaces CLI: `skills/.system/declarative-generative-ui/references/live_and_surfaces.md`

Example:
```openui
hdr = Header("Release Check", "Live summary")
stats = Row([KPI("Tests", "87/87", "pass"), KPI("Errors", "0")])
actions = Buttons([Button("Inspect diff", Action([@OpenDiff()]), "secondary"), Button("Approve", Action([@ToAssistant("Approved release")]), "primary")])
root = Column([hdr, stats, actions], "sm")
```
