# OpenUI Reference: Standard Library @Functions (60 Pure Built-ins)

All 60 `@Functions` are pure, deterministic, and safe to use inside reactive expressions and `Query` bindings.

## List (19)

- `@Append(arr, item)` — returns new array with `item` appended
- `@Prepend(arr, item)` — returns new array with `item` prepended
- `@Concat(a, b, ...)` — concatenates arrays
- `@Remove(arr, keyOrItem, target?)` — removes matching item (2 args) or objects where `item[key] == target` (3 args)
- `@RemoveAt(arr, idx)` — removes element at 0-based index
- `@Update(arr, key, target, setKey, setVal)` — updates matching object field immutably
- `@Toggle(arr, item)` — adds `item` if absent, removes if present
- `@Includes(arrOrStr, item)` — membership / substring check
- `@Find(arr, key, target)` — first object where `item[key] == target`
- `@IndexOf(arr, item)` — 0-based index or `-1`
- `@Take(arr, n)` — first `n` elements
- `@Slice(arrOrStr, start, end?)` — slice of array or string
- `@Unique(arr, key?)` — deduplicates primitives or objects by `key`
- `@Reverse(arr)` — reversed copy
- `@Range(start, end, step?)` — numeric sequence
- `@Pick(arr, seed?)` — picks one element (deterministic when `seed` given)
- `@Shuffle(arr, seed?)` — shuffled copy (deterministic when `seed` given)
- `@Flatten(arr)` — flattens one level of nested arrays
- `@Chunk(arr, size)` — splits into sub-arrays of length `size`

## Math, Finance & Units (9)

- `@Pow(base, exp)` — exponentiation
- `@Sqrt(n)` — square root
- `@Random(min, max, asInt?)` — random float (or int when `asInt` is true)
- `@Clamp(n, min, max)` — clamps `n` to `[min, max]`
- `@Percent(part, total)` — percentage `(part / total) * 100`
- `@Lerp(a, b, t)` — linear interpolation `a + (b - a) * t`
- `@Allocate(total, weights, decimals?)` — cent-exact largest-remainder allocation summing to `total`
- `@Payment(principal, rate, periods)` — amortized periodic loan payment
- `@Convert(val, fromUnit, toUnit)` — length, mass, volume, speed, area, and temperature conversions

## Text & Formatting (12)

- `@Format(val, kind?, decimals?, currency?)` — `kind`: `number` | `currency` | `percent` | `compact`
- `@Join(arr, sep?, field?)` — joins array (or object field values when `field` is given)
- `@Plural(n, singular, plural?)` — singular/plural selection
- `@Pad(val, length, padChar?)` — left-pads string to `length`
- `@Upper(s)` / `@Lower(s)` / `@Trim(s)` / `@Capitalize(s)`
- `@Split(s, sep?)` — splits string into array
- `@Replace(s, find, repl)` — replaces all occurrences
- `@Duration(seconds, style?)` — `style`: `short` | `clock`
- `@Default(val, fallback)` — returns `fallback` when `val` is null/empty

## Date & Range (9)

- `@Now()` — current RFC3339 timestamp
- `@Today()` — current `YYYY-MM-DD` date
- `@FormatDate(date, style?)` — formats date (`short`, `long`, `iso`, etc.)
- `@AddDays(date, days)` / `@AddMonths(date, months)`
- `@DaysBetween(a, b)` / `@MonthsBetween(a, b)`
- `@StartOf(date, unit)` — `unit`: `week` | `month` | `year`
- `@DateRange(spec, offset?)` — `spec`: `7d` | `30d` | `90d` | `ytd` | `YYYY-MM-DD..YYYY-MM-DD`

## Analytics & Color (11)

- `@GroupBy(rows, groupKey, valueKey?, agg?)` — `agg`: `sum` | `avg` | `count` | `min` | `max`
- `@Pivot(rows, rowKey, colKey, valueKey?, agg?)`
- `@Top(rows, key, n, dir?)` — `dir`: `desc` | `asc`
- `@Between(rows, key, min, max)` — inclusive range filter
- `@Bucket(rows, dateKey, unit, valueKey?, agg?)` — `unit`: `day` | `week` | `month`
- `@Cumulative(rows, key)` — running sum
- `@MovingAvg(rows, key, window)` — rolling window average
- `@Change(cur, prev)` — percentage delta from `prev` to `cur`
- `@Histogram(nums, bins)` — binned frequency distribution
- `@Stats(nums)` — returns `{count, min, max, mean, median, stdev}`
- `@MixColor(fromHex, toHex, t)` — RGB interpolation between two hex colors
