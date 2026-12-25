# OpenUI Reference: Native Vector Charts

Zero-WebView vector charts with live pointer hover and clickable legend series toggles. Every component accepts positional args OR `{prop: value}` named props.

## Generic Switcher

- `Chart(title, type, labels?, series?)`
  - Allowed `type` enum: `bar`, `line`, `area`, `pie`, `donut`, `horizontal_bar`, `scatter`, `radar`, `radial`, `funnel`, `waterfall`, `heatmap`, `gantt` (supports reactive `$type`).

## Polar & Proportional

- `PieChart(labels, values?, title?, variant?)` — `variant`: `"pie"` | `"donut"`; `values` accepts number array, `[Series(...)]`, or `[Slice(...)]`
- `RadarChart(labels, series, title?)`
- `RadialChart(labels, values?, title?)`
- `Gauge(label, value, max?, unit?, tone?, min?)`
- `SingleStackedBarChart(items, title?, values?)` — pass `[Slice(...)]` as `items`, or `labels`, `title?`, `values?`
- `ChecksRing(items, size?, label?)` — `items`: `[{state, count}]` (worst-status-first compact status ring)

## Trend, Comparison & Analytical

- `BarChart(labels, series, title?)`
- `LineChart(labels, series, title?)`
- `AreaChart(labels, series, title?, stacked?, forecastFrom?)` — `stacked`: `"stacked"` | `"percent"`
- `HorizontalBarChart(labels, series, title?)`
- `Sparkline(values, tone?, height?, width?)`
- `WaterfallChart(labels, values?, title?, totals?)` — `totals`: optional boolean array marking subtotal/total bars
- `FunnelChart(labels, values?, title?)`
- `Heatmap(rowLabels, colLabels, cells, title?)` — `cells`: 2D number matrix `[row][col]`
- `Gantt(items, title?)` — `items`: `[{label, start, end, progress?}]`
- `DistributionChart(items, title?)` — `items`: `[{label, min, q1, median, q3, max}]`
- `DumbbellChart(items, title?)` — `items`: `[{label, start, end}]`
- `IntervalsChart(items, title?)` — `items`: `[{label, value, low, high}]`
- `StatusTimeline(rows, title?)` — `rows`: `[{label, cells: [{label?, state}]}]` or flat `[{label, state, value?}]`
- `Leaderboard(items, title?, unit?)` — `items`: `[{label, value, delta?}]` (ranked horizontal bars + delta)

## Data Helpers

- `Series(name, values, lows?, highs?, colorToken?)`
  - `null` entries in `values` create true line gaps (never coerced to `0`).
  - `lows` and `highs` draw translucent confidence bands around `LineChart` / `AreaChart`.
- `Slice(label, value, colorToken?)`

## Chart Selection & Data-Ink Notes

- Pick by question: trends -> `LineChart`/`AreaChart` (with `null` gaps, never fake `0`); ranked comparisons -> `HorizontalBarChart`/`Leaderboard`; 10+ run status matrix -> `StatusTimeline`/`Heatmap` (not dozens of nested cards); <=5 shares -> `SingleStackedBarChart`/`PieChart`.
- State units in titles or series names, pair live charts with a current-value `KPI` or summary `Table`, and never encode state by color alone.

## Example

```openui
$type = "line"
hdr = Header("Latency Trend (ms)", "Forecast vs Actual")
mode = SegmentedControl(["line", "bar", "area"], $type)
s1 = Series("Forecast", [42, 48, 55, 61, 58, 66], [36, 41, 47, 51, 49, 55], [48, 55, 64, 71, 67, 77])
s2 = Series("Actual", [40, 47, null, 63, 57, null])
viz = Chart("Latency Trend (ms)", $type, ["T1", "T2", "T3", "T4", "T5", "T6"], [s1, s2])
root = Column([hdr, mode, viz], "sm")
```
