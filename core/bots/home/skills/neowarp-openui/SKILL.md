---
name: neowarp-openui
description: "Build native NeoWarp OpenUI interactive cards, charts, architecture diagrams, declarative SVG, LaTeX math, live telemetry dashboards, and Warehouse/Canvas/Board surfaces."
---

# NeoWarp OpenUI Skill

Use fenced ```` ```openui ```` blocks (OpenUI Lang 1.0) in Bot replies, Canvas workbenches, Board cards, or work-item notes whenever interactive UI communicates better than plain text.

## Core Syntax & State

- Top-level statements: `name = Component(...)`, ending with `root = ...`.
- **Two argument styles (supported on every component)**:
  - Positional: `Component(arg1, arg2, ...)`
  - Named props object: `Component({prop: value, ...})` — **recommended for components with many optional props** (especially SVG primitives, `KPI`, `DiagramNode`, `Table`/`Col`, and form controls).
  - Container hybrid: `Component(children, {prop: value, ...})` (e.g. `G([r1, c1], {transform: "translate(0, 4)"})`).
  - Kebab/snake SVG attribute keys (such as `"stroke-width"`, `"text-anchor"`, `"marker-end"`) automatically normalize to camelCase.
- **Reactive state**: declare `$var = initialValue`; mutate via `Action([@Set($var, expr)])` or `@Reset($var)`. Bindable props marked `$prop?` accept `$var` or inline `$var = default`.
- **Built-in actions** inside `Action([...])`:
  - `@ToAssistant(message, context?)`
  - `@OpenFile(path, line?)`
  - `@OpenDiff(path?)`
  - `@ReplyItem(itemId, answer)`
  - `@OpenUrl("https://...")`
  - `@CopyToClipboard(text)`
  - `@Set($var, value)` / `@Reset($var)`
- **State persistence**: append a trailing `]]>openui:context` JSON block when state must survive reloads.

## On-Demand Reference Map

Read **only** the specific reference file needed for your current task:

| Need | Reference File |
|---|---|
| 22 vector charts, `Series`/`Slice`, confidence bands, `null` gaps | `references/charts.md` |
| Interactive `Diagram`/`FlowGraph`, all 10 SVG primitives, SVG geometry/pitfall rules & MyGo support matrix, LaTeX `Math` | `references/diagrams_svg_math.md` |
| Layout, overlays (`Modal`/`Popover`), controls, forms, BI widgets, `Table`/`EditableTable`, `SourceNote` | `references/widgets_forms_tables.md` |
| All 60 pure standard-library `@Functions` (List, Math, Text, Date, Analytics) | `references/functions.md` |
| Live read-only `Query(...)` telemetry (`stream.parse`, `process.stats`, `http.get_local`) & Warehouse/Canvas/Board CLI + `MergePatch` | `references/live_and_surfaces.md` |

## Minimal Working Example

```openui
$view = "donut"
toggle = SegmentedControl([SelectItem("donut", "Donut"), SelectItem("pie", "Pie"), SelectItem("bar", "Bar")], $view)
chart = Chart("Module Share", $view, ["Core", "Desktop", "CLI"], [Series("LOC", [48, 34, 18])])
root = Card("Codebase Split", [toggle, chart])
```
