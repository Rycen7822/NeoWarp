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
root = Column([Header("Architecture"), g, Text("Selected: " + $sel, "muted")], "sm")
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

### 2.1 Choose the Right Renderer First

- **Charts & gauges** (bar, line, area, pie, donut, scatter, radar, radial gauge, funnel, waterfall, heatmap, gantt): use `Chart(...)` / specialized OpenUI charts (`references/charts.md`) instead of hand-drawing SVG axes or arcs.
- **Architecture, pipelines & topology**: use `Diagram(...)` / `FlowGraph(...)` for automatic edge routing and interactive nodes.
- **Formulas**: use native LaTeX (`$...$`, `$$...$$`, or `Math(tex)`) rather than hand-positioned `<text>` fractions or integrals.
- **Custom vector illustrations**: use OpenUI `Svg(...)` when you need reactive `$var` bindings and theme tokens (max 256 primitives), or raw ```` ```svg ```` when you need `<linearGradient>`/`<radialGradient>`, `<clipPath>`, `<mask>`, `<use>`, custom `<marker>`, or multi-line `<tspan>`.

### 2.2 Native SVG Engine Capabilities & Hard Limits (MyGo)

Supported natively in raw ```` ```svg ````:
- **Shapes & paths**: `<path>` (`M/L/H/V/C/S/Q/T/A/Z`, absolute & relative), `<rect>` (`rx`/`ry`), `<circle>`, `<ellipse>`, `<line>`, `<polyline>`, `<polygon>`.
- **Structure & reuse**: `<g>`, `<defs>`, nested `<svg>`, `<use href="#id">`, `<symbol>`, `<switch>`.
- **Paint & effects**: solid colors, `currentColor`, `context-fill`/`context-stroke` (inside `<marker>`), `<linearGradient>`, `<radialGradient>` (`gradientUnits`, `gradientTransform`, `spreadMethod`), `opacity`/`fill-opacity`/`stroke-opacity`, `fill-rule="evenodd"`, `paint-order`.
- **Strokes & markers**: `stroke-width`, `stroke-linecap`, `stroke-linejoin`, `stroke-miterlimit`, `stroke-dasharray`, `stroke-dashoffset`, `<marker>` (`marker-start`/`marker-mid`/`marker-end`, `orient="auto"|"auto-start-reverse"`, `refX`/`refY`, `markerUnits`).
- **Clipping & masking**: `<clipPath>` (shapes & `<use>` of shapes only), `<mask>` (`maskUnits`, `maskContentUnits`, `mask-type="alpha"`).
- **Text**: `<text>`, `<tspan>` (`x`, `y`, `dx`, `dy`), `text-anchor` (`start`/`middle`/`end`), `dominant-baseline` (`auto`/`middle`/`central`/`hanging`/`top`/`bottom`/`math`), `font-family`, `font-size`, `font-weight`, `font-style`, `letter-spacing`, `white-space`.
- **Transforms & CSS**: `translate`, `scale`, `rotate(deg [cx cy])`, `skewX`, `skewY`, `matrix`, `<style>` (type/class/id/`:root`, descendant/child combinators, `--custom` / `var()`, `@media (prefers-color-scheme: dark)`).

**NOT supported (silently ignored, dropped, or warned — NEVER rely on these)**:
- **Ignored attributes**: `pathLength` (compute true arc/path length for `stroke-dasharray` instead), `textLength`, `lengthAdjust`, per-glyph `rotate` on `<text>`/`<tspan>`.
- **Unsupported elements**: `<filter>` / `<feDropShadow>` / `<feGaussianBlur>` (no blur/drop-shadow), `<pattern>` (draw explicit grid/hatch `<line>`s instead), `<textPath>` (no curved text), `<text>` inside `<clipPath>`, `<image>`, `<foreignObject>`, `<animate*>`, `<set>`.
- **Unsupported CSS**: `@font-face`, `@import`, sibling/pseudo selectors (`a + b`, `:hover`, `:nth-child`).

### 2.3 SVG Geometry & Layout Pitfalls (All High-Frequency Scenarios)

Follow these rules whenever generating custom SVG (especially math plots, gauges, physics/geometry diagrams, timelines, sequence diagrams, and icons):

1. **Arc gauges, donut rings & circular arcs (`A rx ry rot large-arc sweep x y`)**:
   - **Never guess arc endpoints or `large-arc`**: `large-arc` MUST be `1` iff the swept angle is strictly `> 180°`, and `0` for `<= 180°`. Wrong `large-arc` flips the circle center to the opposite side of the chord. Rounded/guessed `(x, y)` that does not satisfy `(x-cx)^2 + (y-cy)^2 = r^2` shifts each arc's implied center so tracks and progress rings fail to overlap.
   - **Preferred zero-error pattern**: let background track and foreground progress share the **exact same `<path>` or `<circle>` geometry**, and cut the progress arc using `stroke-dasharray="<progressLen> <totalLen>"` with true arc length `L = r * (sweepDeg * π / 180)` (remember `pathLength` is NOT supported). Example (`r=58`, `240°` track from `150°` to `390°`, `L ≈ 242.95`, `78%` = `189.5`):
     ```xml
     <g transform="translate(100, 100)">
       <path d="M -50.23 29.00 A 58 58 0 1 1 50.23 29.00" fill="none" stroke="#1e293b" stroke-width="12" stroke-linecap="round" />
       <path d="M -50.23 29.00 A 58 58 0 1 1 50.23 29.00" fill="none" stroke="#34d399" stroke-width="12" stroke-linecap="round" stroke-dasharray="189.5 243" />
     </g>
     ```
   - **If computing separate arc endpoints**: compute exact `x = cx + r*cos(θ)`, `y = cy + r*sin(θ)` (screen coords: `0°` = right, `90°` = down, clockwise increases `θ`), keep 2 decimals, and set `large-arc = 1` iff `|Δθ| > 180°`.
   - **Full `360°` circle**: never write `A` with identical start and end (degenerate); use `<circle>` or two `180°` semicircles.

2. **Shaded area under a curve / definite integral / confidence band**:
   - **Never hand-invent a second Bézier curve for the shaded top edge** — two separately guessed cubics will not coincide with the function stroke.
   - **Zero-error pattern**: reuse the **exact same curve path** closed down to the axis (`... L xMax yAxis L xMin yAxis Z`) clipped by `<clipPath id="ab"><rect x="a" y="0" width="b-a" height="H"/></clipPath>`. Both fill and stroke share identical geometry with 0 px gap. Alternatively, sample `y = f(x)` densely (`>= 24` points) and reuse the exact same point sequence for both fill and stroke.

3. **Points, tangents, normals & markers on curves**:
   - **Never eyeball a point or tangent onto a cubic Bézier `C x1 y1, x2 y2, x3 y3`**: a cubic Bézier does NOT pass through control points `(x1, y1)`/`(x2, y2)`, so guessed points float off the curve and guessed tangent lines cut through it as secants.
   - **Exact parametric check**: for cubic `P0, P1, P2, P3` at `t ∈ [0, 1]`, position is `B(t) = (1-t)^3 P0 + 3(1-t)^2 t P1 + 3(1-t) t^2 P2 + t^3 P3` and tangent vector is `B'(t) = 3(1-t)^2(P1-P0) + 6(1-t)t(P2-P1) + 3t^2(P3-P2)`. Or use a simple analytic curve (e.g. quadratic/parabola or sine) where `P(x0, f(x0))` and derivative `f'(x0)` are exact.
   - **Y-axis direction**: SVG `y` increases **downward**; a positive mathematical slope `+m` has SVG slope `dy/dx = -m`.

4. **Arrows, `<marker>` scaling & box-to-box connectors**:
   - Stop lines at the **perimeter** of boxes/circles (minus `1–2px` clearance), never at their centers.
   - Set `refX` to the arrow tip (e.g. for `<path d="M 0 1 L 10 5 L 0 9 z"/>`, use `refX="9"` or `"10"`, `refY="5"`) so the line end does not poke past the tip.
   - `markerUnits` defaults to `strokeWidth`: changing `stroke-width` scales the arrowhead proportionally; set `markerUnits="userSpaceOnUse"` when consistent pixel arrow size is needed across lines of different thickness.
   - For bidirectional arrows (`marker-start` + `marker-end`), ALWAYS use `orient="auto-start-reverse"` (not `"auto"`).
   - Inside OpenUI declarative `Line`/`Path`/`Polyline`, `markerEnd` only accepts `"arrow"` (auto-colored to match `stroke`).

5. **Text layout, centering, wrapping & collision avoidance**:
   - **No auto-wrap**: SVG `<text>` never wraps; break multi-line labels explicitly with `<tspan x="sameX" dy="1.35em">` (never `\n`).
   - **Alignment**: use `text-anchor="middle"` for horizontal centering and `dominant-baseline="central"` (or `y = centerY + 0.35 * fontSize`) for vertical centering — `y` alone is the alphabetic baseline.
   - **Font & width budget**: always declare `font-family="sans-serif"` (or `"monospace"` for numbers/code); default unspecified font is `serif`. Budget box width `>= max(latinChars * 0.65, cjkChars * 1.05) * fontSize + 24`.
   - **Clearance**: keep text labels off curves, tangent lines, and grid strokes; place a subtle background `<rect>` pill behind labels that must sit over lines.

6. **Canvas bounds, `viewBox`, transforms & axis-aligned gradients**:
   - Always set `viewBox="0 0 W H"` with matching `width` and `height`, and keep `8–16px` outer padding (at least `strokeWidth / 2` on outer borders) so strokes, round caps, and markers are never clipped at the canvas edge.
   - Always pass an explicit pivot in `rotate(deg cx cy)` or wrap in `<g transform="translate(cx, cy)">`; bare `rotate(deg)` rotates around `(0, 0)` and flings elements off-canvas.
   - **Zero-bbox gradient trap**: `<linearGradient>` / `<radialGradient>` defaults to `gradientUnits="objectBoundingBox"`. On strictly horizontal or vertical `<line>` elements (zero width or height bbox), the stroke becomes invisible — set `gradientUnits="userSpaceOnUse"` with explicit coordinates instead.

7. **Dark / Light theme contrast & budgets**:
   - In OpenUI `Svg(...)`, prefer semantic color tokens (`fg`, `muted`, `bg`, `card`, `border`, `accent`, `success`, `warning`, `error`, `info`, `purple`, `ramp-1`..`ramp-9`) so both themes stay legible.
   - In raw ```` ```svg ````: either draw an explicit self-contained background `<rect>` with high-contrast foreground colors, OR style via `@media (prefers-color-scheme: dark)` CSS variables (`var(--...)`). Never draw dark `#111` strokes/text on a transparent canvas.
   - Keep declarative `Svg` `<= 256` primitives and raw SVG `< 256 KiB`.

8. **Coupled geometry rule**:
   - For diagrams with coupled geometry (integral shading + tangents, concentric arcs, intersecting circles, polygons, polar/clock layouts, rotated orbits), derive coordinates from shared formulas (or compute them with a quick script when shell tools are available) instead of eyeballing integers.

## 3. Native LaTeX Mathematics

- Inline `$x_i^2$` or `\(...\)` and display `$$...$$` or `\[...\]` render natively across Markdown prose and GFM tables.
- Inside OpenUI, use `Math(tex, inline?)` for reactive formulas bound to `$var`.
- Supported constructs: Greek letters, `\frac`/`\binom`, `\sqrt[n]{}`, big operators (`\sum`, `\prod`, `\int`, `\lim`), `\left...\right` delimiters, accents (`\hat`, `\vec`, `\overline`, `\widetilde`, `\overbrace`, `\underbrace`, `\cancel`, `\boxed`), and environments (`matrix`, `pmatrix`, `bmatrix`, `vmatrix`, `cases`, `aligned`, `gather`).
