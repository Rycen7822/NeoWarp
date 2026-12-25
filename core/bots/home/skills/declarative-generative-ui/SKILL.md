---
name: declarative-generative-ui
description: "Use when replying in chat and visual or interactive presentation communicates better than plain text — such as showing charts (bar, line, area, pie, donut, scatter, radar, heatmap, gantt, funnel, waterfall), architecture or flow diagrams, custom SVG vector illustrations, LaTeX math formulas, KPI summary cards, interactive tables/forms/tabs, live log or telemetry monitoring dashboards, or creating and iteratively patching Canvas/Board views."
---

# Declarative Generative UI (声明式生成式 UI)

Use fenced ```` ```openui ```` blocks (OpenUI Lang 1.0) in Bot replies, Canvas workbenches, Board cards, or work-item notes whenever showing charts, diagrams, math, tables, interactive cards, or live dashboards communicates more clearly than plain text.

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

## Visual Craft & Anti-Nesting Rules

- **Use space, not boxes**: keep at most one structural card frame per visual group. Never nest `Card` inside `Card` just to title a subgroup (use `Header`, `Text(..., "heading")`, `Divider`, `Column`, or `Card` `variant: "flat"|"subtle"`).
- **Flat roots for Boards & Widgets**: Pinned Boards and Home Widgets already have a framed outer shell — start with `root = Column([Header(...), ...], "md")` instead of wrapping everything in `Card`.
- **Never wrap `Card` in `Pressable`**: use `Card({title, children, variant: "subtle", action: Action(...)})` for clickable cards, or `Pressable([Column([...])], Action(...))`.
- **Match density to sidebars**: for 10+ status cells or experiment runs, use `StatusTimeline`, `Heatmap`, or a sortable `Table` instead of dozens of tiny cards in `Grid(..., 13)`.
- **Honest states & plain labels**: distinguish pending/stale/unavailable (`"—"`, `null` chart gaps, explicit status text) from `0`; use `Icon(...)`/`Badge(...)` instead of emojis; pair status colors with text; name actions in 2–4 direct words.

## On-Demand Reference Map

Read **only** the specific reference file needed for your current task:

| Need | Reference File |
|---|---|
| Visual craft, anti-nesting, dashboard layout, chart selection & UX self-check | `references/design_craft.md` |
| 22 vector charts, `Series`/`Slice`, confidence bands, `null` gaps | `references/charts.md` |
| Interactive `Diagram`/`FlowGraph`, all 10 SVG primitives, SVG geometry/pitfall rules & MyGo support matrix, LaTeX `Math` | `references/diagrams_svg_math.md` |
| Layout, overlays (`Modal`/`Popover`), controls, forms, BI widgets, `Table`/`EditableTable`, `SourceNote` | `references/widgets_forms_tables.md` |
| All 60 pure standard-library `@Functions` (List, Math, Text, Date, Analytics) | `references/functions.md` |
| Live read-only `Query(...)` telemetry (`stream.parse`, `process.stats`, `http.get_local`, Managed RPC `feed.read` protocol/limits/WSL/freeze) & Warehouse/Canvas/Board/Feed CLI + `MergePatch` | `references/live_and_surfaces.md` |

## Minimal Working Example

```openui
$view = "donut"
hdr = Header("Codebase Split", "Share by layer")
toggle = SegmentedControl([SelectItem("donut", "Donut"), SelectItem("pie", "Pie"), SelectItem("bar", "Bar")], $view)
chart = Chart("Module Share (%)", $view, ["Core", "Desktop", "CLI"], [Series("LOC", [48, 34, 18])])
root = Column([hdr, toggle, chart], "sm")
```
