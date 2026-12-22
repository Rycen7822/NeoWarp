# OpenUI Reference: Diagrams, Vector SVG & LaTeX Math

Every component accepts positional args OR `{prop: value}` named props (and containers also accept `Component(children, {prop: value})`).

## 1. Interactive Architecture Diagrams (Preferred for Topology & Flows)

- `Diagram(title, nodes, edges?, direction?, groups?)` and alias `FlowGraph(title, nodes, edges?, direction?, groups?)`
  - `direction`: `"TB"` (top-down) or `"LR"` (left-right); supports live TB/LR toggle, inline Ctrl+wheel cursor-anchored zoom & drag-pan, and Lightbox expand.
- `DiagramNode(id, label, subtitle?, group?, tone?, shape?, action?, badge?)`
  - `shape`: `box` | `rounded` | `pill` | `database` | `diamond`
  - `tone`: `neutral` | `accent` | `info` | `success` | `warning` | `error`
  - `action`: `Action([@Set($selected, "id")])`, `@OpenFile`, or `@ToAssistant`
  - `badge`: short top-right tag (e.g. `"v2"`, `"HOT"`, `"99.9%"`)
- `DiagramEdge(from, to, label?, style?)` — `style`: `solid` | `dashed`
- `DiagramGroup(id, label, tone?)` — clusters related nodes into bordered containers

```openui
$sel = "api"
g = Diagram("Request Flow", [
  DiagramNode({id: "ui", label: "Desktop UI", subtitle: "MyGo", group: "client", tone: "accent", shape: "rounded", action: Action([@Set($sel, "ui")])}),
  DiagramNode({id: "api", label: "Daemon RPC", subtitle: "neowarpd", group: "core", tone: "info", shape: "box", badge: "v2", action: Action([@Set($sel, "api")])}),
  DiagramNode({id: "db", label: "SQLite", subtitle: "WAL", group: "core", tone: "success", shape: "database", action: Action([@Set($sel, "db")])})
], [DiagramEdge("ui", "api", "IPC"), DiagramEdge("api", "db", "SQL", "dashed")], "LR", [
  DiagramGroup("client", "Client", "accent"), DiagramGroup("core", "Daemon", "info")
])
root = Card("Architecture", [g, Text("Selected: " + $sel)])
```

## 2. Custom Vector SVG & Safety Rules

Declarative primitives (max 256 per `Svg`; `{prop: value}` named props are recommended; kebab-case keys like `"stroke-width"` / `"text-anchor"` / `"marker-end"` also work):

- `Svg(children, viewBox?, title?, height?)`
- `G(children, transform?, fill?, stroke?, opacity?)`
- `Rect(x, y, width, height, rx?, fill?, stroke?, strokeWidth?, opacity?)`
- `Circle(cx, cy, r, fill?, stroke?, strokeWidth?, opacity?)`
- `Ellipse(cx, cy, rx, ry, fill?, stroke?, strokeWidth?, opacity?)`
- `Line(x1, y1, x2, y2, stroke?, strokeWidth?, strokeDasharray?, markerEnd?, opacity?)`
- `Path(d, fill?, stroke?, strokeWidth?, strokeDasharray?, markerEnd?, opacity?)`
- `Polyline(points, fill?, stroke?, strokeWidth?, markerEnd?, opacity?)`
- `Polygon(points, fill?, stroke?, strokeWidth?, opacity?)`
- `SvgText(x, y, text, fontSize?, fill?, textAnchor?, fontWeight?)`

Semantic color tokens for `fill` / `stroke`:
- `fg`, `muted`, `bg`, `card`, `border`, `accent`, `success`, `warning`, `error`, `info`, `purple`, `ramp-1`..`ramp-9`, `none`, or `#hex`.
- Set `markerEnd: "arrow"` for built-in arrowheads automatically colored to match `stroke`.

Raw fenced ```` ```svg ```` safety rules (enforced natively):
- NEVER emit `<script>`, `<iframe>`, `<object>`, `<embed>`, `<foreignObject>`, `<image>`, `<animate*>`, `on*` event attributes, or external URLs.

## 3. Native LaTeX Mathematics

- Inline `$x_i^2$` or `\(...\)` and display `$$...$$` or `\[...\]` render natively across Markdown prose and GFM tables.
- Inside OpenUI, use `Math(tex, inline?)` for reactive formulas bound to `$var`.
- Supported constructs: Greek letters, `\frac`/`\binom`, `\sqrt[n]{}`, big operators (`\sum`, `\prod`, `\int`, `\lim`), `\left...\right` delimiters, accents (`\hat`, `\vec`, `\overline`, `\widetilde`, `\overbrace`, `\underbrace`, `\cancel`, `\boxed`), and environments (`matrix`, `pmatrix`, `bmatrix`, `vmatrix`, `cases`, `aligned`, `gather`).
