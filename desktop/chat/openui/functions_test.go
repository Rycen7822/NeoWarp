package openui

import (
	"errors"
	"math"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func evalOpenUIValue(t *testing.T, lib *LibrarySpec, exprSrc string) (any, *Document) {
	t.Helper()
	src := "val = " + exprSrc + "\nroot = KPI(\"v\", val)"
	doc := ParseBatch(lib, src)
	if doc.Root == nil {
		return nil, doc
	}
	return doc.Root.Props["value"], doc
}

func assertFloatNear(t *testing.T, name string, got any, want, tol float64) {
	t.Helper()
	f, ok := got.(float64)
	if !ok {
		t.Fatalf("%s: expected float64, got %T (%#v)", name, got, got)
	}
	if math.Abs(f-want) > tol {
		t.Fatalf("%s: got %.8f, want %.8f (tol %.8f)", name, f, want, tol)
	}
}

func TestStdlibFunctionRegistryCountAndListFunctions(t *testing.T) {
	names := StdlibFunctionNames()
	if len(names) != 60 {
		t.Fatalf("expected exactly 60 stdlib functions, got %d: %v", len(names), names)
	}
	required := []string{
		"Append", "Prepend", "Concat", "Remove", "RemoveAt", "Update", "Toggle",
		"Includes", "Find", "IndexOf", "Take", "Slice", "Unique", "Reverse",
		"Range", "Pick", "Shuffle", "Flatten", "Chunk",
		"Pow", "Sqrt", "Random", "Clamp", "Percent", "Lerp", "Allocate", "Payment", "Convert",
		"Format", "Join", "Plural", "Pad", "Upper", "Lower", "Trim", "Capitalize",
		"Split", "Replace", "Duration", "Default",
		"Now", "Today", "FormatDate", "AddDays", "AddMonths", "DaysBetween",
		"MonthsBetween", "StartOf", "DateRange",
		"GroupBy", "Pivot", "Top", "Between", "Bucket", "Cumulative", "MovingAvg",
		"Change", "Histogram", "Stats", "MixColor",
	}
	for _, fn := range required {
		if !HasStdlibFunction(fn) {
			t.Errorf("missing required stdlib function %q", fn)
		}
	}

	lib := DefaultNeoWarpLibrary()
	cases := []struct {
		name string
		expr string
		want any
	}{
		{"Append", `@Append([1, 2], 3)`, []any{1.0, 2.0, 3.0}},
		{"Prepend", `@Prepend([2, 3], 1)`, []any{1.0, 2.0, 3.0}},
		{"Concat", `@Concat([1, 2], [3, 4])`, []any{1.0, 2.0, 3.0, 4.0}},
		{"RemoveScalar", `@Remove([1, 2, 3, 2], "", 2)`, []any{1.0, 3.0}},
		{"RemoveField", `@Remove([{id: 1}, {id: 2}], "id", "1")`, []any{map[string]any{"id": 2.0}}},
		{"RemoveAtNeg", `@RemoveAt(["a", "b", "c"], -1)`, []any{"a", "b"}},
		{"Update", `@Update([{id: 1, done: false}, {id: 2, done: false}], "id", 2, "done", true)`,
			[]any{map[string]any{"id": 1.0, "done": false}, map[string]any{"id": 2.0, "done": true}}},
		{"ToggleAdd", `@Toggle(["a", "b"], "c")`, []any{"a", "b", "c"}},
		{"ToggleRemove", `@Toggle(["a", "b"], "a")`, []any{"b"}},
		{"IncludesList", `@Includes([1, 2, 3], "2")`, true},
		{"IncludesString", `@Includes("NeoWarp", "Warp")`, true},
		{"FindHit", `@Find([{id: 1, n: "A"}, {id: 2, n: "B"}], "id", 2)`, map[string]any{"id": 2.0, "n": "B"}},
		{"FindMiss", `@Find([{id: 1}], "id", 9)`, nil},
		{"IndexOfHit", `@IndexOf(["x", "y", "z"], "y")`, 1.0},
		{"IndexOfMiss", `@IndexOf(["x", "y"], "q")`, -1.0},
		{"TakePos", `@Take([10, 20, 30, 40], 2)`, []any{10.0, 20.0}},
		{"TakeNeg", `@Take([10, 20, 30, 40], -2)`, []any{30.0, 40.0}},
		{"SliceList", `@Slice([10, 20, 30, 40], 1, -1)`, []any{20.0, 30.0}},
		{"SliceString", `@Slice("hello", 1, 4)`, "ell"},
		{"Unique", `@Unique([1, "1", 2, {a: 1, b: 2}, {b: 2, a: 1}])`, []any{1.0, 2.0, map[string]any{"a": 1.0, "b": 2.0}}},
		{"Reverse", `@Reverse([1, 2, 3])`, []any{3.0, 2.0, 1.0}},
		{"RangeDefault", `@Range(0, 4)`, []any{0.0, 1.0, 2.0, 3.0}},
		{"RangeFrac", `@Range(0, 0.5, 0.1)`, []any{0.0, 0.1, 0.2, 0.3, 0.4}},
		{"RangeNegStep", `@Range(3, 0, -1)`, []any{3.0, 2.0, 1.0}},
		{"Flatten", `@Flatten([[1, 2], 3, [4]])`, []any{1.0, 2.0, 3.0, 4.0}},
		{"Chunk", `@Chunk([1, 2, 3, 4, 5], 2)`, []any{[]any{1.0, 2.0}, []any{3.0, 4.0}, []any{5.0}}},
		{"ExistingCoreCount", `@Count(@Append([1, 2], 3))`, 3.0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, doc := evalOpenUIValue(t, lib, tc.expr)
			if len(doc.Errors) != 0 && tc.want != nil {
				t.Fatalf("unexpected errors: %+v", doc.Errors)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %#v, want %#v", got, tc.want)
			}
		})
	}

	pickEmpty, _ := evalOpenUIValue(t, lib, `@Pick([])`)
	if pickEmpty != nil {
		t.Fatalf("Pick([]) expected nil, got %#v", pickEmpty)
	}
	pick1, _ := evalOpenUIValue(t, lib, `@Pick(["a", "b", "c", "d"], "seed-1")`)
	pick2, _ := evalOpenUIValue(t, lib, `@Pick(["a", "b", "c", "d"], "seed-1")`)
	if pick1 != pick2 || pick1 == nil {
		t.Fatalf("seeded Pick not deterministic: %#v vs %#v", pick1, pick2)
	}
	shuf1, _ := evalOpenUIValue(t, lib, `@Shuffle([1, 2, 3, 4, 5, 6], 42)`)
	shuf2, _ := evalOpenUIValue(t, lib, `@Shuffle([1, 2, 3, 4, 5, 6], 42)`)
	if !reflect.DeepEqual(shuf1, shuf2) {
		t.Fatalf("seeded Shuffle not deterministic: %#v vs %#v", shuf1, shuf2)
	}
	shufUnseeded, _ := evalOpenUIValue(t, lib, `@Shuffle([1, 2, 3, 4])`)
	if arr, ok := shufUnseeded.([]any); !ok || len(arr) != 4 {
		t.Fatalf("unseeded Shuffle expected length 4, got %#v", shufUnseeded)
	}

	_, badRange := evalOpenUIValue(t, lib, `@Range(0, 5, 0)`)
	if !hasDiagCode(badRange.Errors, "runtime-error") {
		t.Fatalf("expected runtime-error for Range step=0, got %+v", badRange.Errors)
	}
	_, badChunk := evalOpenUIValue(t, lib, `@Chunk([1, 2], 0)`)
	if !hasDiagCode(badChunk.Errors, "runtime-error") {
		t.Fatalf("expected runtime-error for Chunk size=0, got %+v", badChunk.Errors)
	}
}

func TestStdlibMathFinanceAndUnitFunctions(t *testing.T) {
	lib := DefaultNeoWarpLibrary()

	val, _ := evalOpenUIValue(t, lib, `@Pow(2, 10)`)
	assertFloatNear(t, "Pow", val, 1024, 1e-9)

	val, _ = evalOpenUIValue(t, lib, `@Sqrt(81)`)
	assertFloatNear(t, "Sqrt", val, 9, 1e-9)

	negSqrt, negDoc := evalOpenUIValue(t, lib, `@Sqrt(-4)`)
	if negSqrt != nil || hasDiagCode(negDoc.Errors, "runtime-error") {
		t.Fatalf("Sqrt(-4) should return nil without runtime error, got %#v errs=%+v", negSqrt, negDoc.Errors)
	}

	r1, _ := evalOpenUIValue(t, lib, `@Random(1, 6, true, "dice")`)
	r2, _ := evalOpenUIValue(t, lib, `@Random(1, 6, true, "dice")`)
	if r1 != r2 {
		t.Fatalf("seeded Random not deterministic: %#v vs %#v", r1, r2)
	}
	if rf, ok := r1.(float64); !ok || rf < 1 || rf > 6 || math.Trunc(rf) != rf {
		t.Fatalf("Random integer out of range: %#v", r1)
	}
	rFloat, _ := evalOpenUIValue(t, lib, `@Random(10, 20)`)
	if rf, ok := rFloat.(float64); !ok || rf < 10 || rf > 20 {
		t.Fatalf("Random float out of range: %#v", rFloat)
	}

	val, _ = evalOpenUIValue(t, lib, `@Clamp(15, 0, 10)`)
	assertFloatNear(t, "Clamp", val, 10, 1e-9)
	val, _ = evalOpenUIValue(t, lib, `@Percent(3, 4)`)
	assertFloatNear(t, "Percent", val, 75, 1e-9)
	val, _ = evalOpenUIValue(t, lib, `@Percent(3, 0)`)
	assertFloatNear(t, "PercentZero", val, 0, 1e-9)
	val, _ = evalOpenUIValue(t, lib, `@Lerp(10, 20, 0.25)`)
	assertFloatNear(t, "Lerp", val, 12.5, 1e-9)

	alloc, doc := evalOpenUIValue(t, lib, `@Allocate(100, [1, 1, 1])`)
	if len(doc.Errors) != 0 || !reflect.DeepEqual(alloc, []any{33.34, 33.33, 33.33}) {
		t.Fatalf("Allocate cent-exact failed: got %#v errs=%+v", alloc, doc.Errors)
	}
	allocNeg, _ := evalOpenUIValue(t, lib, `@Allocate(-100, [1, 1, 1])`)
	if !reflect.DeepEqual(allocNeg, []any{-33.34, -33.33, -33.33}) {
		t.Fatalf("Allocate negative failed: got %#v", allocNeg)
	}
	allocZeroW, _ := evalOpenUIValue(t, lib, `@Allocate(100, [0, 0])`)
	if !reflect.DeepEqual(allocZeroW, []any{0.0, 0.0}) {
		t.Fatalf("Allocate zero weights failed: got %#v", allocZeroW)
	}

	pmt, _ := evalOpenUIValue(t, lib, `@Payment(400000, 6.5 / 12, 360)`)
	assertFloatNear(t, "PaymentPercent", pmt, 2528.272094, 1e-4)
	pmtDec, _ := evalOpenUIValue(t, lib, `@Payment(400000, 0.065 / 12, 360, "decimal")`)
	assertFloatNear(t, "PaymentDecimal", pmtDec, 2528.272094, 1e-4)
	pmtZero, _ := evalOpenUIValue(t, lib, `@Payment(1200, 0, 12)`)
	assertFloatNear(t, "PaymentZeroRate", pmtZero, 100, 1e-9)
	_, badPmt := evalOpenUIValue(t, lib, `@Payment(1000, 5, 0)`)
	if !hasDiagCode(badPmt.Errors, "runtime-error") {
		t.Fatalf("expected runtime-error for Payment periods=0")
	}

	convCases := []struct {
		expr string
		want float64
		tol  float64
	}{
		{`@Convert(1000, "m", "km")`, 1, 1e-9},
		{`@Convert(1, "mi", "km")`, 1.609344, 1e-6},
		{`@Convert(1, "lb", "g")`, 453.59237, 1e-4},
		{`@Convert(1, "gal", "l")`, 3.785411784, 1e-6},
		{`@Convert(36, "km/h", "m/s")`, 10, 1e-9},
		{`@Convert(1, "ha", "m2")`, 10000, 1e-9},
		{`@Convert(100, "c", "f")`, 212, 1e-9},
		{`@Convert(32, "f", "k")`, 273.15, 1e-9},
	}
	for _, tc := range convCases {
		got, doc := evalOpenUIValue(t, lib, tc.expr)
		if len(doc.Errors) != 0 {
			t.Fatalf("%s errors: %+v", tc.expr, doc.Errors)
		}
		assertFloatNear(t, tc.expr, got, tc.want, tc.tol)
	}
	_, badConv := evalOpenUIValue(t, lib, `@Convert(1, "m", "kg")`)
	if !hasDiagCode(badConv.Errors, "runtime-error") {
		t.Fatalf("expected runtime-error for mismatched unit conversion")
	}
}

func TestStdlibTextAndLocaleFunctions(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	cases := []struct {
		name string
		expr string
		want any
	}{
		{"FormatNumber", `@Format(12345.678, "number")`, "12,345.68"},
		{"FormatNumberTrim", `@Format(600, "number", 2)`, "600"},
		{"FormatCurrencyUSD", `@Format(12345.678, "currency", 2, "USD")`, "$12,345.68"},
		{"FormatCurrencyEUR", `@Format(-1234.5, "currency", 2, "EUR")`, "-€1,234.50"},
		{"FormatCurrencyJPY", `@Format(12345, "currency", null, "JPY")`, "¥12,345"},
		{"FormatPercent", `@Format(45, "percent")`, "45%"},
		{"FormatNegZero", `@Format(-0.0001, "percent", 1)`, "0%"},
		{"FormatCompact", `@Format(1200000, "compact")`, "1.2M"},
		{"FormatCompactCurr", `@Format(1200000, "compact", 1, "USD")`, "$1.2M"},
		{"JoinDefault", `@Join(["a", null, "b", "c"])`, "a, b, c"},
		{"JoinField", `@Join([{n: "X"}, {n: "Y"}], " | ", "n")`, "X | Y"},
		{"PluralOne", `@Plural(1, "guest")`, "1 guest"},
		{"PluralMany", `@Plural(3, "guest")`, "3 guests"},
		{"PluralCustom", `@Plural(2, "person", "people")`, "2 people"},
		{"Pad", `@Pad(7, 2)`, "07"},
		{"PadCustom", `@Pad("hi", 5, ".")`, "...hi"},
		{"Upper", `@Upper("hello")`, "HELLO"},
		{"Lower", `@Lower("HeLLo")`, "hello"},
		{"Trim", `@Trim("  hi  ")`, "hi"},
		{"Capitalize", `@Capitalize("new york-city (us)")`, "New York-City (Us)"},
		{"Split", `@Split("a, b,,c")`, []any{"a", "b", "c"}},
		{"Replace", `@Replace("foo bar foo", "foo", "baz")`, "baz bar baz"},
		{"DurationShortH", `@Duration(4800)`, "1h 20m"},
		{"DurationShortM", `@Duration(245)`, "4m 05s"},
		{"DurationShortS", `@Duration(45)`, "45s"},
		{"DurationClockH", `@Duration(4800, "clock")`, "1:20:00"},
		{"DurationClockM", `@Duration(245, "clock")`, "4:05"},
		{"DefaultEmpty", `@Default("", 42)`, 42.0},
		{"DefaultNull", `@Default(null, "fallback")`, "fallback"},
		{"DefaultPresent", `@Default(0, 99)`, 0.0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, doc := evalOpenUIValue(t, lib, tc.expr)
			if len(doc.Errors) != 0 {
				t.Fatalf("unexpected errors: %+v", doc.Errors)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestStdlibDateAndRangeFunctions(t *testing.T) {
	origNow := nowFunc
	nowFunc = func() time.Time {
		return time.Date(2026, time.October, 9, 21, 30, 0, 0, time.UTC)
	}
	t.Cleanup(func() { nowFunc = origNow })

	lib := DefaultNeoWarpLibrary()
	cases := []struct {
		name string
		expr string
		want any
	}{
		{"Now", `@Now()`, "2026-10-09T21:30:00.000Z"},
		{"Today", `@Today()`, "2026-10-09"},
		{"FormatShort", `@FormatDate("2026-10-09", "short")`, "Oct 9"},
		{"FormatMedium", `@FormatDate("2026-10-09", "medium")`, "Oct 9, 2026"},
		{"FormatLong", `@FormatDate("2026-10-09", "long")`, "Friday, October 9, 2026"},
		{"FormatISO", `@FormatDate("2026-10-09T21:30:00Z", "iso")`, "2026-10-09"},
		{"FormatMonthDay", `@FormatDate("2026-10-09", "monthDay")`, "Oct 9"},
		{"FormatWeekday", `@FormatDate("2026-10-09", "weekday")`, "Fri"},
		{"FormatTime", `@FormatDate("2026-10-09T21:30:00Z", "time")`, "9:30 PM"},
		{"FormatMonthYear", `@FormatDate("2026-10-09", "monthYear")`, "Oct 2026"},
		{"AddDays", `@AddDays("2026-10-09", 5)`, "2026-10-14"},
		{"AddDaysNeg", `@AddDays("2026-10-09", -10)`, "2026-09-29"},
		{"AddMonthsClamp", `@AddMonths("2026-01-31", 1)`, "2026-02-28"},
		{"AddMonthsLeap", `@AddMonths("2024-01-31", 1)`, "2024-02-29"},
		{"DaysBetween", `@DaysBetween("2026-10-01", "2026-10-09")`, 8.0},
		{"MonthsBetween", `@MonthsBetween("2025-01-15", "2026-03-10")`, 13.0},
		{"StartOfWeek", `@StartOf("2026-10-09", "week")`, "2026-10-05"},
		{"StartOfMonth", `@StartOf("2026-10-09", "month")`, "2026-10-01"},
		{"StartOfYear", `@StartOf("2026-10-09", "year")`, "2026-01-01"},
		{"DateRange7d", `@DateRange("7d")`, map[string]any{
			"start": "2026-10-03", "end": "2026-10-09", "days": 7.0,
			"previousStart": "2026-09-26", "previousEnd": "2026-10-02",
		}},
		{"DateRange30d", `@DateRange("30d")`, map[string]any{
			"start": "2026-09-10", "end": "2026-10-09", "days": 30.0,
			"previousStart": "2026-08-11", "previousEnd": "2026-09-09",
		}},
		{"DateRange90d", `@DateRange("90d")`, map[string]any{
			"start": "2026-07-12", "end": "2026-10-09", "days": 90.0,
			"previousStart": "2026-04-13", "previousEnd": "2026-07-11",
		}},
		{"DateRangeYTD", `@DateRange("ytd")`, map[string]any{
			"start": "2026-01-01", "end": "2026-10-09", "days": 282.0,
			"previousStart": "2025-03-25", "previousEnd": "2025-12-31",
		}},
		{"DateRangeCustom", `@DateRange("2026-10-01..2026-10-31")`, map[string]any{
			"start": "2026-10-01", "end": "2026-10-31", "days": 31.0,
			"previousStart": "2026-08-31", "previousEnd": "2026-09-30",
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, doc := evalOpenUIValue(t, lib, tc.expr)
			if len(doc.Errors) != 0 {
				t.Fatalf("unexpected errors: %+v", doc.Errors)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %#v, want %#v", got, tc.want)
			}
		})
	}

	_, badDate := evalOpenUIValue(t, lib, `@DateRange("2026-02-30..2026-03-01")`)
	if !hasDiagCode(badDate.Errors, "runtime-error") {
		t.Fatalf("expected runtime-error for invalid calendar date")
	}
}

func TestStdlibDataAnalyticsAndMixColor(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	rowsDecl := `rows = [` +
		`{cat: "A", region: "US", date: "2026-10-01", v: 10}, ` +
		`{cat: "B", region: "EU", date: "2026-10-01", v: 20}, ` +
		`{cat: "A", region: "EU", date: "2026-10-03", v: 30}]`

	evalWithRows := func(expr string) (any, *Document) {
		doc := ParseBatch(lib, rowsDecl+"\nres = "+expr+"\nroot = KPI(\"r\", res)")
		if doc.Root == nil {
			return nil, doc
		}
		return doc.Root.Props["value"], doc
	}

	gb, doc := evalWithRows(`@GroupBy(rows, "cat", "v", "sum")`)
	if len(doc.Errors) != 0 || !reflect.DeepEqual(gb, []any{
		map[string]any{"key": "A", "value": 40.0},
		map[string]any{"key": "B", "value": 20.0},
	}) {
		t.Fatalf("GroupBy mismatch: got %#v errs=%+v", gb, doc.Errors)
	}

	pv, _ := evalWithRows(`@Pivot(rows, "cat", "region", "v", "sum")`)
	if !reflect.DeepEqual(pv, []any{
		map[string]any{"key": "A", "US": 10.0, "EU": 30.0},
		map[string]any{"key": "B", "US": 0.0, "EU": 20.0},
	}) {
		t.Fatalf("Pivot mismatch: got %#v", pv)
	}

	top, _ := evalWithRows(`@Top(rows, "v", 2)`)
	topArr, _ := top.([]any)
	if len(topArr) != 2 || topArr[0].(map[string]any)["v"] != 30.0 || topArr[1].(map[string]any)["v"] != 20.0 {
		t.Fatalf("Top mismatch: got %#v", top)
	}

	btw, _ := evalWithRows(`@Between(rows, "date", "2026-10-02", "2026-10-05")`)
	if arr, ok := btw.([]any); !ok || len(arr) != 1 || arr[0].(map[string]any)["v"] != 30.0 {
		t.Fatalf("Between date mismatch: got %#v", btw)
	}

	bktDay, _ := evalWithRows(`@Bucket(rows, "date", "day", "v", "sum")`)
	if !reflect.DeepEqual(bktDay, []any{
		map[string]any{"key": "2026-10-01", "value": 30.0},
		map[string]any{"key": "2026-10-02", "value": 0.0},
		map[string]any{"key": "2026-10-03", "value": 30.0},
	}) {
		t.Fatalf("Bucket day zero-fill mismatch: got %#v", bktDay)
	}

	bktMonth, _ := evalOpenUIValue(t, lib, `@Bucket([{d: "2026-01-15", v: 5}, {d: "2026-03-02", v: 7}], "d", "month", "v")`)
	if !reflect.DeepEqual(bktMonth, []any{
		map[string]any{"key": "2026-01", "value": 5.0},
		map[string]any{"key": "2026-02", "value": 0.0},
		map[string]any{"key": "2026-03", "value": 7.0},
	}) {
		t.Fatalf("Bucket month zero-fill mismatch: got %#v", bktMonth)
	}

	cum, _ := evalOpenUIValue(t, lib, `@Cumulative([10, 20, 30], "")`)
	if !reflect.DeepEqual(cum, []any{10.0, 30.0, 60.0}) {
		t.Fatalf("Cumulative mismatch: got %#v", cum)
	}

	mavg, _ := evalOpenUIValue(t, lib, `@MovingAvg([10, 20, 30, 40], "", 2)`)
	if !reflect.DeepEqual(mavg, []any{10.0, 15.0, 25.0, 35.0}) {
		t.Fatalf("MovingAvg mismatch: got %#v", mavg)
	}

	chg, _ := evalOpenUIValue(t, lib, `@Change(120, 100)`)
	assertFloatNear(t, "Change", chg, 20, 1e-9)
	chgZero, chgDoc := evalOpenUIValue(t, lib, `@Change(10, 0)`)
	if chgZero != nil || hasDiagCode(chgDoc.Errors, "runtime-error") {
		t.Fatalf("Change(10, 0) should be nil with no error, got %#v errs=%+v", chgZero, chgDoc.Errors)
	}

	hist, _ := evalOpenUIValue(t, lib, `@Histogram([0, 1, 2, 8, 9, 10], 2, 0, 10)`)
	if !reflect.DeepEqual(hist, []any{
		map[string]any{"key": "0", "value": 3.0},
		map[string]any{"key": "5", "value": 3.0},
	}) {
		t.Fatalf("Histogram mismatch: got %#v", hist)
	}

	stats, _ := evalOpenUIValue(t, lib, `@Stats([2, 4, 4, 4, 5, 5, 7, 9])`)
	sm, ok := stats.(map[string]any)
	if !ok {
		t.Fatalf("Stats expected map, got %#v", stats)
	}
	assertFloatNear(t, "Stats.count", sm["count"], 8, 1e-9)
	assertFloatNear(t, "Stats.min", sm["min"], 2, 1e-9)
	assertFloatNear(t, "Stats.max", sm["max"], 9, 1e-9)
	assertFloatNear(t, "Stats.mean", sm["mean"], 5, 1e-9)
	assertFloatNear(t, "Stats.median", sm["median"], 4.5, 1e-9)
	assertFloatNear(t, "Stats.stdev", sm["stdev"], 2, 1e-9)

	mixHex, _ := evalOpenUIValue(t, lib, `@MixColor("#ffffff", "#0285ff", 0.5)`)
	if mixHex != "#81c2ff" {
		t.Fatalf("MixColor hex got %#v want #81c2ff", mixHex)
	}
	mixSem, _ := evalOpenUIValue(t, lib, `@MixColor("surface", "accent", 0.4)`)
	if mixSem != "mix(surface, accent, 0.40)" {
		t.Fatalf("MixColor semantic got %#v want mix(surface, accent, 0.40)", mixSem)
	}
}

func TestRuntimeCopyToClipboardContextAndQueryStatus(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	rawEnvelope, err := FormatOpenUIContext(
		strings.Join([]string{
			`$query = "default"`,
			`qFast = Query("fetchMetrics", {q: $query}, [], 15)`,
			`qStatic = Query("fetchStatic", {}, [])`,
			`btn = Button("Copy", Action([@CopyToClipboard("Copied: " + $query)]))`,
			`root = Stack([Text($query), btn])`,
		}, "\n"),
		map[string]any{"$query": "restored"},
		true,
	)
	if err != nil {
		t.Fatalf("FormatOpenUIContext: %v", err)
	}

	parsedCtx, rawCtx, ok := ParseOpenUIContext(rawEnvelope)
	if !ok || rawCtx == "" {
		t.Fatalf("ParseOpenUIContext failed: ok=%v raw=%q", ok, rawCtx)
	}
	if m, ok := parsedCtx.(map[string]any); !ok || m["$query"] != "restored" {
		t.Fatalf("unexpected decoded context: %#v", parsedCtx)
	}

	doc := ParseBatchWithContext(lib, rawEnvelope)
	if len(doc.Errors) != 0 {
		t.Fatalf("unexpected parse errors: %+v", doc.Errors)
	}
	if doc.ContextJSON != rawCtx {
		t.Fatalf("Document.ContextJSON mismatch: got %q want %q", doc.ContextJSON, rawCtx)
	}

	var loadingDuringExec []string
	failMetrics := true
	calls := 0
	var rt *Runtime
	rt = NewRuntime(func(tool string, args map[string]any) (any, error) {
		calls++
		if tool == "fetchMetrics" {
			loadingDuringExec = rt.QueryLoading()
			if failMetrics {
				return nil, errors.New("metrics timeout")
			}
			return []any{map[string]any{"ok": true, "q": args["q"]}}, nil
		}
		return []any{"static"}, nil
	})
	rt.SyncDocument(doc)

	if got := rt.GetState("$query"); got != "restored" {
		t.Fatalf("expected ContextJSON to hydrate $query=restored, got %#v", got)
	}
	if !slices.Equal(loadingDuringExec, []string{"qFast"}) {
		t.Fatalf("expected qFast reported in QueryLoading during execution, got %v", loadingDuringExec)
	}
	if len(rt.QueryLoading()) != 0 {
		t.Fatalf("expected QueryLoading empty after completion, got %v", rt.QueryLoading())
	}
	errs := rt.QueryErrors()
	if diag, exists := errs["qFast"]; !exists || diag.ToolName != "fetchMetrics" || !strings.Contains(diag.Message, "timeout") {
		t.Fatalf("expected qFast error diagnostic, got %+v", errs)
	}
	if len(rt.QueryErrorList()) != 1 {
		t.Fatalf("expected 1 entry in QueryErrorList, got %+v", rt.QueryErrorList())
	}
	sched := rt.RefreshScheduleSeconds()
	if !reflect.DeepEqual(sched, map[string]float64{"qFast": 15}) {
		t.Fatalf("RefreshScheduleSeconds mismatch: got %+v", sched)
	}

	failMetrics = false
	if !rt.RefreshDueQueries() {
		t.Fatalf("expected RefreshDueQueries to execute qFast")
	}
	if len(rt.QueryErrors()) != 0 {
		t.Fatalf("expected qFast error cleared after successful refresh, got %+v", rt.QueryErrors())
	}

	evalDoc := rt.EvaluateCurrent()
	if evalDoc.ContextJSON != rawCtx {
		t.Fatalf("EvaluateCurrent dropped ContextJSON: got %q want %q", evalDoc.ContextJSON, rawCtx)
	}
	kids := evalDoc.Root.Props["children"].([]any)
	btnNode := kids[1].(*ComponentNode)
	plan := btnNode.Props["action"].(*ActionPlan)
	var events []ActionEvent
	rt.DispatchAction(plan, "", func(ev ActionEvent) { events = append(events, ev) })
	if len(events) != 1 || events[0].Type != "copy_to_clipboard" || events[0].Params["text"] != "Copied: restored" {
		t.Fatalf("unexpected CopyToClipboard event: %+v", events)
	}
}

func TestRepairOpenUISourceAndStreamingSettling(t *testing.T) {
	lib := DefaultNeoWarpLibrary()

	unclosed := "root = Stack([Card(\"Sales\", [Text(\"Q4\"),"
	repaired, hints := RepairOpenUISource(unclosed)
	if repaired != "root = Stack([Card(\"Sales\", [Text(\"Q4\")])])" {
		t.Fatalf("unclosed repair mismatch: got %q", repaired)
	}
	if len(hints) == 0 {
		t.Fatalf("expected repair hint for unclosed delimiters")
	}
	if doc := ParseBatch(lib, repaired); doc.Root == nil || len(doc.Errors) != 0 {
		t.Fatalf("repaired source failed to parse cleanly: root=%v errs=%+v", doc.Root, doc.Errors)
	}

	unclosedQuote := "t = Text(\"Hello)\nroot = Stack([t])"
	repQ, hintsQ := RepairOpenUISource(unclosedQuote)
	if repQ != "t = Text(\"Hello\")\nroot = Stack([t])" {
		t.Fatalf("unclosed quote repair mismatch: got %q", repQ)
	}
	if len(hintsQ) == 0 {
		t.Fatalf("expected quote repair hint")
	}

	strayQuote := "root = Text(\"Hello\")\""
	repStray, hintsStray := RepairOpenUISource(strayQuote)
	if repStray != "root = Text(\"Hello\")" || len(hintsStray) == 0 {
		t.Fatalf("stray quote repair mismatch: got %q hints=%v", repStray, hintsStray)
	}

	curly := "root = Text(\u201cHello\u201d)"
	repCurly, hintsCurly := RepairOpenUISource(curly)
	if repCurly != `root = Text("Hello")` || len(hintsCurly) == 0 {
		t.Fatalf("curly quote repair mismatch: got %q hints=%v", repCurly, hintsCurly)
	}

	named := `root = Card(title="Sales", subtitle="Q4")`
	_, namedHints := RepairOpenUISource(named)
	if len(namedHints) != 2 || !strings.Contains(namedHints[0], "title=") || !strings.Contains(namedHints[0], "positional") {
		t.Fatalf("expected named-argument hints, got %v", namedHints)
	}

	validBind := `root = Input("q", "Search", $q = "init")`
	_, bindHints := RepairOpenUISource(validBind)
	if len(bindHints) != 0 {
		t.Fatalf("valid $binding assignment triggered false hint: %v", bindHints)
	}

	fenced := "```openui\nroot = Stack([Text(\"Hi\")\n```"
	repFenced, _ := RepairOpenUISource(fenced)
	if repFenced != "```openui\nroot = Stack([Text(\"Hi\")])\n```" {
		t.Fatalf("fenced repair broke fence boundary: %q", repFenced)
	}

	if got := SettleStreamingValue(42.0, false); got != 42.0 {
		t.Fatalf("SettleStreamingValue(streaming=false) altered value: %#v", got)
	}
	if got := SettleStreamingValue(42.0, true); got != nil {
		t.Fatalf("SettleStreamingValue(float, true) should withhold, got %#v", got)
	}
	if got := SettleStreamingValue("12.", true); got != nil {
		t.Fatalf("SettleStreamingValue partial number text should withhold, got %#v", got)
	}
	if got := SettleStreamingValue("Revenue", true); got != "Revenue" {
		t.Fatalf("SettleStreamingValue normal string should pass through, got %#v", got)
	}
	if got := SettleStreamingValue([]any{10.0, 20.0, 3.0}, true); !reflect.DeepEqual(got, []any{10.0, 20.0}) {
		t.Fatalf("SettleStreamingValue numeric slice mismatch: %#v", got)
	}

	rows := []any{
		map[string]any{"name": "A", "v": 10.0},
		map[string]any{"name": "B", "v": 20.0},
		map[string]any{"name": "C", "v": 3.0},
	}
	if got := SettleStreamingRows(rows, false); len(got) != 3 {
		t.Fatalf("SettleStreamingRows(false) expected 3 rows, got %d", len(got))
	}
	if got := SettleStreamingRows(rows, true); len(got) != 2 {
		t.Fatalf("SettleStreamingRows(true) expected 2 settled rows, got %d", len(got))
	}
	if got := SettleStreamingRows(rows[:1], true); len(got) != 0 {
		t.Fatalf("SettleStreamingRows(1 row, true) expected 0 settled rows, got %d", len(got))
	}
}

func TestTraceDataSourcesProvenance(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	src := strings.Join([]string{
		`$region = "US"`,
		`$suffix = "USD"`,
		`sales = Query("get_sales", {region: $region}, [])`,
		`detail = Query("get_detail", {sales: sales}, [])`,
		`saveMut = Mutation("save_note", {region: $region})`,
		`filtered = @Filter(sales, "active", "==", true)`,
		`total = @Sum(filtered.amount)`,
		`kpi = KPI("Revenue", total)`,
		`row = Text("unrelated")`,
		`listBox = Stack(@Each(detail, "row", Text(row.name + $suffix)))`,
		`btn = Button("Save", Action([@Set($region, "EU"), @Run(saveMut)]))`,
		`root = Stack([kpi, listBox, btn])`,
	}, "\n")

	doc := ParseBatch(lib, src)
	if len(doc.Errors) != 0 {
		t.Fatalf("unexpected parse errors: %+v", doc.Errors)
	}
	prov := TraceDataSources(doc)

	kpiProv, ok := prov["kpi"]
	if !ok {
		t.Fatalf("missing kpi provenance")
	}
	if kpiProv.Component != "KPI" ||
		!slices.Equal(kpiProv.Queries, []string{"sales"}) ||
		!slices.Equal(kpiProv.StateVars, []string{"$region"}) ||
		!slices.Equal(kpiProv.Formulas, []string{"filtered", "total"}) {
		t.Fatalf("unexpected kpi provenance: %+v", kpiProv)
	}
	if kpiProv.FormulaText["total"] != "@Sum(filtered.amount)" {
		t.Fatalf("unexpected FormulaText for total: %+v", kpiProv.FormulaText)
	}

	listProv := prov["listBox"]
	if !slices.Equal(listProv.Queries, []string{"detail", "sales"}) ||
		!slices.Equal(listProv.StateVars, []string{"$region", "$suffix"}) ||
		len(listProv.Children) != 0 {
		t.Fatalf("unexpected listBox provenance (Each shadowing failed?): %+v", listProv)
	}

	btnProv := prov["btn"]
	if len(btnProv.Queries) != 0 || len(btnProv.StateVars) != 0 || len(btnProv.Formulas) != 0 {
		t.Fatalf("Action expressions must not pollute button provenance: %+v", btnProv)
	}

	rootProv := prov["root"]
	if !slices.Equal(rootProv.Queries, []string{"detail", "sales"}) ||
		!slices.Equal(rootProv.StateVars, []string{"$region", "$suffix"}) ||
		!slices.Equal(rootProv.Children, []string{"btn", "kpi", "listBox"}) {
		t.Fatalf("unexpected root provenance: %+v", rootProv)
	}

	cycleDoc := ParseBatch(lib, "a = b\nb = a\nroot = Text(\"ok\")")
	if got := TraceDataSources(cycleDoc); len(got) == 0 {
		t.Fatalf("expected cycle document provenance to terminate cleanly")
	}
	if got := TraceDataSources(nil); len(got) != 0 {
		t.Fatalf("expected empty map for nil doc")
	}
}

func TestBucketPeriodLimitAllModesAndReplaceBudgetUpfront(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	for _, mode := range []string{"sum", "count", "avg", "min", "max"} {
		src := `root = Text("" + @Count(@Bucket([{d: 0, v: 1}, {d: 86400000000000, v: 2}], "d", "day", "v", "` + mode + `")))`
		t0 := time.Now()
		doc := ParseBatch(lib, src)
		if len(doc.Errors) == 0 {
			t.Fatalf("@Bucket mode=%s bypassed maxStdlibItems period limit", mode)
		}
		if dur := time.Since(t0); dur > 50*time.Millisecond {
			t.Fatalf("@Bucket mode=%s took %v, expected immediate upfront rejection", mode, dur)
		}
	}

	replSrc := strings.Join([]string{
		`s1 = @Pad("a", 1000, "a")`,
		`s2 = @Pad("b", 1000, "b")`,
		`s3 = s2 + s2 + s2 + s2 + s2 + s2 + s2 + s2 + s2 + s2`,
		`s4 = s3 + s3 + s3 + s3 + s3 + s3 + s3 + s3 + s3 + s3`,
		`boom = @Replace(s1, "a", s4)`,
		`root = Text(boom)`,
	}, "\n")
	var mBefore, mAfter runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&mBefore)
	doc := ParseBatch(lib, replSrc)
	runtime.ReadMemStats(&mAfter)
	if len(doc.Errors) == 0 || doc.Errors[0].Code != "string-budget-exceeded" {
		t.Fatalf("expected string-budget-exceeded from @Replace, got %+v", doc.Errors)
	}
	if allocMB := float64(mAfter.TotalAlloc-mBefore.TotalAlloc) / (1024 * 1024); allocMB > 10 {
		t.Fatalf("@Replace allocated %.1f MB before budget rejection", allocMB)
	}
}

func TestPivotCellBudgetAndChunkOverflowSafety(t *testing.T) {
	lib := DefaultNeoWarpLibrary()

	pivotSrc := strings.Join([]string{
		`xs = @Range(0, 2000)`,
		`p = @Pivot(xs, "", "", "")`,
		`root = Text("" + @Count(p))`,
	}, "\n")
	var mBefore, mAfter runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&mBefore)
	doc := ParseBatch(lib, pivotSrc)
	runtime.ReadMemStats(&mAfter)
	if len(doc.Errors) == 0 || !strings.Contains(doc.Errors[0].Message, "pivot cell count") {
		t.Fatalf("expected upfront pivot cell-count error, got %+v", doc.Errors)
	}
	if allocMB := float64(mAfter.TotalAlloc-mBefore.TotalAlloc) / (1024 * 1024); allocMB > 15 {
		t.Fatalf("@Pivot allocated %.1f MB before budget rejection", allocMB)
	}

	smallPivot, smallDoc := evalOpenUIValue(t, lib, `@Pivot([{r: "a", c: "x", v: 2}, {r: "a", c: "y", v: 3}], "r", "c", "v", "sum")`)
	if len(smallDoc.Errors) != 0 {
		t.Fatalf("small @Pivot failed unexpectedly: %+v", smallDoc.Errors)
	}
	if rows, ok := smallPivot.([]any); !ok || len(rows) != 1 {
		t.Fatalf("small @Pivot unexpected result: %#v", smallPivot)
	}

	chunkSrc := strings.Join([]string{
		`xs = @Range(0, 2000)`,
		`c = @Chunk(xs, 9223372036854774784)`,
		`root = Text("" + @Count(c))`,
	}, "\n")
	chunkDoc := ParseBatch(lib, chunkSrc)
	if len(chunkDoc.Errors) != 0 || chunkDoc.Root == nil || chunkDoc.Root.Props["text"] != "1" {
		t.Fatalf("large @Chunk failed: root=%+v errs=%+v", chunkDoc.Root, chunkDoc.Errors)
	}
	emptyChunk, emptyDoc := evalOpenUIValue(t, lib, `@Chunk([], 9223372036854774784)`)
	if len(emptyDoc.Errors) != 0 {
		t.Fatalf("empty @Chunk failed: %+v", emptyDoc.Errors)
	}
	if arr, ok := emptyChunk.([]any); !ok || len(arr) != 0 {
		t.Fatalf("empty @Chunk got %#v, want []", emptyChunk)
	}
}
