# OpenUI Reference: Visual Craft, Layout Hierarchy & Dashboard UX

Native desktop design discipline distilled for OpenUI Lang 1.0 across Chat replies, Canvas workbenches, and Pinned Boards. Prioritize scan speed, honest state, crisp spatial hierarchy, and restraint over box stacking.

## 1. Use Space, Not Boxes (Anti-Nesting Discipline)

- **One frame per visual group**: never nest `Card` inside `Card` merely to label a sub-group. Use `Header`, `Text(title, "heading")`, `Divider`, `Column`, or `Card(..., {variant: "flat"})` / `Card(..., {variant: "subtle"})`.
- **Flat roots for Boards & Widgets**: Pinned Boards and Home Widgets already sit inside a framed host card with a title bar. Use `root = Column([Header(...), ...], "md")` instead of wrapping the whole dashboard in another `Card`.
- **Never wrap `Card` inside `Pressable`**: `Pressable` already provides an interactive surface. For clickable cards use `Card(title, [...], subtitle, "subtle", Action(...))` (or named `{title, children, action}`), or wrap plain layout `Pressable([Column([...])], Action(...))`.
- **Do not over-frame leaves**: `KPI`, `Table`, `Chart`, `Code`, `Diff`, and `KeyValue` already establish their own visual structure. Place them directly in `Row`, `Grid`, or `Column` sections rather than wrapping each in an extra `Card`.
- **Spacing rhythm (4/8px scale)**: use `gap` tiers deliberately (`"xs"` = 4px tight inline badges, `"sm"` = 8px siblings inside a section, `"md"` = 12px distinct sections, `"lg"` = 16px major regions) instead of cramming boxes edge-to-edge.
- **Avoid decorative clutter**: skip numbered eyebrows (`01 / 02`), repeated giant headings, decorative dividers between every row, and badges that restate obvious prose.

## 2. Operational Dashboards & Monitoring Layout

- **Open directly on the task**: lead with current status, key numbers, and primary evidence — no marketing intro or decorative filler metrics.
- **Scannable top-to-bottom rhythm**:
  1. Compact status & action strip (`Row` of status `Badge` + `Button` controls beside the results they affect).
  2. High-signal KPI strip (2–4 `KPI` tiles, not 12 micro-boxes).
  3. Primary visual or table evidence (`LineChart`, `StatusTimeline`, `Heatmap`, `Table`).
  4. Progressive detail (`Collapsible`, `Tabs`, or `Modal` for deep logs, raw config, or secondary tables).
- **Large matrices (10–60 items)**: never generate dozens of nested `Pressable([Card(...)])` tiles in `Grid(..., 13)` — narrow sidebars collapse them into cramped multi-row walls. Use `StatusTimeline`, `Heatmap`, or a sortable/searchable `Table` with row drill-down, or keep clickable tile grids to 2–4 clean columns.
- **State honesty**: always distinguish `loading`/`pending`, `stale`/`stopped`, `unavailable`, and genuine `0`:
  - Render `"—"` (not `0`) for missing or unavailable values; use `null` in chart `Series` for gaps.
  - Check `m.status == "running" || m.status == "live"` before showing a live badge; label hibernated/stale states explicitly.
  - Name scope, period, units, update timestamp, and origin (`SourceNote`); keep totals reconciled when filtering.
- **Keep work visible during refresh**: bind reactive props (`Text`, `KPI`, `Progress`, `Table`) so live polls update values in place without collapsing or flashing the layout.

## 3. Typography, Controls & Plain Copy

- **Group label, value, and unit**: pass explicit `format` and `unit` on `KPI` and `Col` so tabular numbers stay aligned and intact.
- **Direct action labels (2–4 words)**: name the action and object (`"Pause polling"`, `"Refresh now"`, `"Inspect diff"`). Read every label alone; never invent metrics, commands, or success claims.
- **No emoji as structural UI icons**: use native vector `Icon("refresh")`, `Icon("check")`, `Icon("alert")`, `IconButton(...)`, and semantic `Badge` tones instead of raw emojis (`🚀`, `⏸`, `●`, `⚠`) inside buttons or headings.
- **Never rely on color alone**: pair `success` / `warning` / `error` tones with explicit status text or icons so color-vision and dark/light themes remain unambiguous.
- **Restrained interactive density**: keep controls next to the view they change, provide pause/refresh on live views, and keep `Badge` / `Button` text short so labels do not wrap into multi-line pills.

## 4. Chart Selection & Data-Ink Hygiene

| Question | Preferred OpenUI Component | Avoid |
|---|---|---|
| Live or historical trend | `LineChart` / `AreaChart` (`null` gaps, `lows`/`highs` bands) | Coercing missing points to `0` |
| Category ranking / delta | `HorizontalBarChart`, `BarChart`, `Leaderboard` | Pie chart with >5 slices |
| Run matrix / 10+ status cells | `StatusTimeline`, `Heatmap`, or `Table` (`kind: "badge"\|"delta"`) | 20–50 nested `Card` tiles |
| Part-to-whole (<=5 shares) | `SingleStackedBarChart` or `PieChart(..., "donut")` | Unlabeled slices without totals |
| Current health + history | `KPI({..., history: [...]})` or `Gauge` + `Sparkline` | Stacking 3 redundant charts |

Include units in chart titles or series labels, and pair live charts with a current-value KPI or summary table for exact-number reading.

## 5. Avoid vs Prefer Patterns

```openui
// AVOID: double-framed Pressable([Card(...)]) + Card-wrapped Board root
bad_tile = Pressable([Card(c.head, [Badge(c.t, c.tone), Text(c.sub, "muted")])], Action([@Set($sel, c.id)]))
bad_root = Card("Monitor", [Card("Metrics", [kpis, chart, logs])])

// PREFER: flat Board root + single-surface clickable Card or plain Pressable + Column
good_tile = Card({title: c.head, variant: "subtle", action: Action([@Set($sel, c.id)]), children: [Badge(c.t, c.tone), Text(c.sub, "muted")]})
good_root = Column([Header("Monitor", "Updated " + m.updated_at), kpis, chart, Collapsible("Logs", [logs], false)], "md")
```

## 6. Pre-Delivery Self-Check

- No `Card` nested inside `Card` or `Pressable([Card(...)])`.
- Board / Widget roots use `Column` + `Header` (not an outer `Card`).
- Missing/loading/stopped data shows `"—"` / explicit status (never fake `0` or fake `"Live"`).
- Structural indicators use `Icon(...)` / `Badge(...)`, not emojis, and pair color with text.
- Narrow sidebar check: grids use <=4 columns (or `Table`/`StatusTimeline`/`Heatmap` for large matrices) with short, non-wrapping control labels.
- Data provenance attached via `SourceNote` where measurements or estimates are shown.
