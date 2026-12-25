# OpenUI Reference: Layout, Controls, Display Widgets & Tables

Every component accepts positional args OR `{prop: value}` named props (containers also accept `Component(children, {prop: value})`). Bindable props marked `$prop?` accept `$var` or inline `$var = default`.

## 1. Layout & Overlays

Prefer flat `Column` + `Header` + `Divider` + spacing (`gap: "sm"|"md"`) over nested `Card` frames (see `references/design_craft.md`).

- `Stack(children, direction?, gap?)` — `direction`: `row` | `column`; `gap`: number or `xs` | `sm` | `md` | `lg` | `xl` (4/8/12/16/24px)
- `Row(children, gap?)`, `Column(children, gap?)`
- `Grid(children, columns?, gap?)` — auto-wraps to fewer columns in narrow sidebars/panes (keep <=4 columns for readable cards)
- `Box(children?, padding?, bg?, border?, radius?, direction?, gap?)` — `bg`: `card` | `surface` | `subtle` | `muted` | `header`; `direction`: `row` | `column`
- `Spacer(size?)`
- `Card(title, children?, subtitle?, variant?, action?)` — `variant`: `default` | `subtle` | `flat`; pass `action` for a clickable card instead of `Pressable([Card(...)])`
- `Header(title, subtitle?)`, `Divider(label?)`
- `Tabs(items, $value?)`, `TabItem(value, label, children?)`
- `Collapsible(title, children?, $open?)`, `Details(summary, children?, $open?)`
- `Accordion(items)` + `AccordionItem(title, children?, $open?)`
- `Modal(title, children?, $open?, size?)`
- `Popover(trigger, children?, $open?)`
- `Carousel(items, itemWidth?)`
- `Wireframe(title, children?, variant?)`, `Screen(title, children?, url?)`, `Phone(title, children?)`

## 2. Interactive Controls & Forms

- Validation `rules?` object for `Input`/`TextArea`: `{required?, email?, url?, numeric?, minLength?, maxLength?, min?, max?, pattern?}`.
- Option `items` for selection controls accept `[SelectItem(value, label, description?)]`, `[{value, label, description?}]`, or `string[]`.
- Place submit `Buttons` inside `Form(name, children)` so `@ToAssistant` includes validated form values.

- `Button(label, action?, variant?, share?)` — `variant`: `primary` | `secondary` | `danger`
- `Buttons(children)`
- `Form(name, children)`, `FormControl(label, child)`
- `Input(name, placeholder?, $value?, rules?)`, `TextArea(name, placeholder?, $value?, rules?)`
- `Select(name, items, $value?)`, `SelectItem(value, label, description?)`
- `Checkbox(name, label?, $checked?)`, `Toggle(name, label?, $checked?)`
- `Slider(name, min, max, step?, $value?, unit?, label?)`
- `RangeSlider(name, min, max, step?, $low?, $high?, unit?, label?)`
- `NumberInput(name, min?, max?, step?, $value?, placeholder?, label?)`
- `Stepper(name, min?, max?, step?, $value?, label?)`
- `DatePicker(name, $value?, min?, max?, label?)`
- `DateRangePicker(name, $start?, $end?, label?)`
- `Rating(name, max?, $value?, label?)`
- `ColorPicker(name, $value?, label?)`
- `Combobox(name, items, $value?, placeholder?, label?)`
- `SegmentedControl(items, $value?, name?)`
- `RadioGroup(name, items, $value?, allowDeselect?, label?)`
- `Choice(name, items, $value?, allowDeselect?, note?, label?)`
- `Chips(name, items, $value?, multi?, label?)`
- `OptionCards(name, items, $value?, multi?, label?)`
- `CheckBoxGroup(name, items, $value?, label?)`, `SwitchGroup(name, items, $value?, label?)`
- `Pressable(children, action?, selected?, label?, variant?)` — `variant`: `default` | `plain`; wrap `Column`/`Row` directly (never `Pressable([Card(...)])`)
- `Icon(name, size?, tone?)` — aliases: `alert`/`warn`/`warning`, `ok`/`success`, `fail`/`x`, `bot`, `code`, plus built-in icon names
- `IconButton(icon, label, action?, variant?)` — `variant`: `primary` | `secondary` | `danger` | `ghost`

## 3. Text, BI, Narrative & Display

- `Text(text, variant?)` — `variant`: `body` | `heading` | `muted` | `code`
- `TextContent(text)`, `Heading(text, level?)`, `Markdown(content)`
- `Badge(text, tone?)` — `tone`: `neutral` | `muted` | `accent` | `info` | `success` | `warning` | `error` | `gray` | `green` | `red`
- `Tag(text, color?)` — `color`: `gray` | `green` | `red` | `accent` | `warning`
- `Alert(title, message?, tone?)` — `tone`: `info` | `success` | `warning` | `error`
- `Callout(title, message?, tone?, $visible?)` — `tone`: `neutral` | `info` | `success` | `warning` | `error`
- `KPI(label, value, delta?, previous?, goodWhen?, format?, history?, unit?)` and alias `Stat(label, value, delta?, previous?, goodWhen?, format?, history?, unit?)`
  - `goodWhen`: `up` | `down` | `neutral`; `format`: `number` | `currency` | `percent` | `compact`; `history`: number array for inline sparkline
- `Goal(label, value, target, unit?, tone?, history?)`, `Metric(label, value)`
- `Breakdown(items, unit?, max?, title?)` — `items`: `[{label, value}]` or `[Slice(...)]` (max 6)
- `FilterBar(filters)` — compact horizontal filter row
- `Steps(items, direction?)` (`direction`: `column` | `row`) + `StepItem(title, status?, duration?, detail?)` (`status`: `done` | `active` | `error` | `pending`)
- `Timeline(items)` + `TimelineItem(title, timestamp?, detail?, tone?)`
- `KeyValue(items)` — `items`: `[{key|label, value}]`
- `Progress(value, max?, label?, tone?)` — auto-segmented when integer `max` is in `2..40`
- `Quote(text, cite?)`
- `Tree(nodes, $selected?)` — `nodes`: `[{id, label?, children?}]`
- `List(items)` — strings or child components
- `Avatar(name, src?, size?)`, `RelativeTime(timestamp)`
- `EmptyState(title, message?, action?)`, `Skeleton(variant?, lines?)`, `Spinner(label?)`
- `Image(src, alt?, aspectRatio?, fit?)` — external URLs gated behind click-to-load privacy shield
- `FollowUpBlock(items)` — strings or `[{label, prompt?}]`
- `Timer($seconds, label?, autoStart?)`, `Flashcard(front, back, hint?)`
- `Code(code, language?)`, `Diff(path, patch)`

## 4. Provenance & Tables

- `SourceNote(source, dateRange?, asOf?, basis?, url?, filters?)` — always cite data origin; set `basis: "own-knowledge"` for estimates rather than tool output.
- `Table(columns, searchable?, pageSize?, groupBy?, showTotals?, freezeFirst?, title?)` + `Col(label, data, kind?, sortable?, total?, format?, unit?)`
  - `kind`: `text` | `number` | `bar` | `delta` | `sparkline` | `progress` | `badge` | `link`
  - `total`: `sum` | `avg`; supports click-to-sort, search, pagination, totals row, and one-click Auto-Chart.
- `EditableTable(name, columns, rows)` — `columns`: `string[]`; `rows`: `[{col: val}]` or `[[v1, v2]]`.
