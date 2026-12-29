package openui

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxStdlibItems = 10000
	maxPadLength   = 1000
	maxHistBins    = 500
)

var NowFunc = time.Now

func nowFunc() time.Time {
	if NowFunc == nil {
		return time.Now()
	}
	return NowFunc()
}

type stdlibFn func(e *evalContext, stmtID string, args []any) (any, error)

var stdlibFuncs = map[string]stdlibFn{
	"Append":        fnAppend,
	"Prepend":       fnPrepend,
	"Concat":        fnConcat,
	"Remove":        fnRemove,
	"RemoveAt":      fnRemoveAt,
	"Update":        fnUpdate,
	"Toggle":        fnToggle,
	"Includes":      fnIncludes,
	"Find":          fnFind,
	"IndexOf":       fnIndexOf,
	"Take":          fnTake,
	"Slice":         fnSlice,
	"Unique":        fnUnique,
	"Reverse":       fnReverse,
	"Range":         fnRange,
	"Pick":          fnPick,
	"Shuffle":       fnShuffle,
	"Flatten":       fnFlatten,
	"Chunk":         fnChunk,
	"Pow":           fnPow,
	"Sqrt":          fnSqrt,
	"Random":        fnRandom,
	"Clamp":         fnClamp,
	"Percent":       fnPercent,
	"Lerp":          fnLerp,
	"Allocate":      fnAllocate,
	"Payment":       fnPayment,
	"Convert":       fnConvert,
	"Format":        fnFormat,
	"Join":          fnJoin,
	"Plural":        fnPlural,
	"Pad":           fnPad,
	"Upper":         fnUpper,
	"Lower":         fnLower,
	"Trim":          fnTrim,
	"Capitalize":    fnCapitalize,
	"Split":         fnSplit,
	"Replace":       fnReplace,
	"Duration":      fnDuration,
	"Default":       fnDefault,
	"Now":           fnNow,
	"Today":         fnToday,
	"FormatDate":    fnFormatDate,
	"AddDays":       fnAddDays,
	"AddMonths":     fnAddMonths,
	"DaysBetween":   fnDaysBetween,
	"MonthsBetween": fnMonthsBetween,
	"StartOf":       fnStartOf,
	"DateRange":     fnDateRange,
	"GroupBy":       fnGroupBy,
	"Pivot":         fnPivot,
	"Top":           fnTop,
	"Between":       fnBetween,
	"Bucket":        fnBucket,
	"Cumulative":    fnCumulative,
	"MovingAvg":     fnMovingAvg,
	"Change":        fnChange,
	"Histogram":     fnHistogram,
	"Stats":         fnStats,
	"MixColor":      fnMixColor,
}

func HasStdlibFunction(name string) bool {
	_, ok := stdlibFuncs[name]
	return ok
}

func StdlibFunctionNames() []string {
	return slices.Sorted(maps.Keys(stdlibFuncs))
}

func IsStdlibFunc(name string) bool {
	return isStdlibFunc(name)
}

func isStdlibFunc(name string) bool {
	_, ok := stdlibFuncs[name]
	return ok
}

func ParseNumber(v any) (float64, bool) {
	return stdNum(v)
}

func FormatValue(v any, formatKind string) (any, error) {
	return fnFormat(nil, "", []any{v, formatKind})
}

func AllocateShares(total float64, weights []any, decimals float64) (any, error) {
	return fnAllocate(nil, "", []any{total, weights, decimals})
}

func FormatGroupedNumber(n float64, minFrac, maxFrac int) string {
	return formatGroupedNumber(n, minFrac, maxFrac)
}

func LooksLikeISODate(v any) bool {
	return looksLikeISODate(v)
}

func ParseColorChannels(raw string) ([3]int, bool) {
	return parseColorChannels(raw)
}

type ParsedDate struct {
	Year    int
	Month   time.Month
	Day     int
	DayNum  int64
	Instant time.Time
	HasTime bool
}

func ParseDateInput(v any) (ParsedDate, error) {
	pd, err := parseDateInput(v)
	if err != nil {
		return ParsedDate{}, err
	}
	return ParsedDate{
		Year:    pd.year,
		Month:   pd.month,
		Day:     pd.day,
		DayNum:  pd.dayNum,
		Instant: pd.instant,
		HasTime: pd.hasTime,
	}, nil
}

func (e *evalContext) evalStdlibFunc(call *CallExpr, stmtID string) any {
	fn, ok := stdlibFuncs[call.Name]
	if !ok {
		return nil
	}
	args := make([]any, len(call.Args))
	for i, a := range call.Args {
		args[i] = e.evalValue(a, stmtID)
		if e.budgetExceeded {
			return nil
		}
	}
	res, err := fn(e, stmtID, args)
	if err != nil {
		if !e.streaming {
			e.addDiag("runtime", "runtime-error", stmtID, "", "", "@"+call.Name+": "+err.Error())
		}
		return nil
	}
	return res
}

func stdArg(args []any, i int) any {
	if i < len(args) {
		return args[i]
	}
	return nil
}

func stdSlice(v any) ([]any, bool) {
	arr, ok := v.([]any)
	return arr, ok
}

func stdNum(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return 0, false
		}
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case string:
		t := strings.TrimSpace(x)
		if t == "" {
			return 0, false
		}
		f, err := strconv.ParseFloat(t, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	}
	return 0, false
}

func stdFinite(v float64) (float64, error) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, errors.New("result is not a finite number")
	}
	if v == 0 {
		return 0, nil
	}
	return v, nil
}

func stdReadField(item any, field string) any {
	if field == "" {
		return item
	}
	cur := item
	for _, part := range strings.Split(field, ".") {
		if cur == nil {
			return nil
		}
		switch x := cur.(type) {
		case map[string]any:
			cur = x[part]
		case []any:
			if part == "length" {
				cur = float64(len(x))
			} else if idx, err := strconv.Atoi(part); err == nil && idx >= 0 && idx < len(x) {
				cur = x[idx]
			} else {
				return nil
			}
		default:
			return nil
		}
	}
	return cur
}

func stdSame(a, b any) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	switch xa := a.(type) {
	case float64:
		switch xb := b.(type) {
		case float64:
			return xa == xb
		case string:
			return formatNumberJS(xa) == xb
		default:
			return false
		}
	case string:
		switch xb := b.(type) {
		case string:
			return xa == xb
		case float64:
			return xa == formatNumberJS(xb)
		default:
			return false
		}
	case bool:
		xb, ok := b.(bool)
		return ok && xa == xb
	case []any:
		xb, ok := b.([]any)
		if !ok || len(xa) != len(xb) {
			return false
		}
		for i := range xa {
			if !stdSame(xa[i], xb[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		xb, ok := b.(map[string]any)
		if !ok || len(xa) != len(xb) {
			return false
		}
		for k, va := range xa {
			vb, exists := xb[k]
			if !exists || !stdSame(va, vb) {
				return false
			}
		}
		return true
	default:
		return fmt.Sprintf("%v", a) == fmt.Sprintf("%v", b)
	}
}

func stdSeededRand(seed any) *rand.Rand {
	h := fnv.New64a()
	_, _ = h.Write([]byte(toStringJS(seed)))
	s1 := h.Sum64()
	_, _ = h.Write([]byte(":openui"))
	s2 := h.Sum64()
	if s2 == 0 {
		s2 = 1
	}
	return rand.New(rand.NewPCG(s1, s2))
}

func fnAppend(_ *evalContext, _ string, args []any) (any, error) {
	arr, ok := stdSlice(stdArg(args, 0))
	if !ok {
		return nil, errors.New("list must be an array")
	}
	if len(arr)+1 > maxStdlibItems {
		return nil, fmt.Errorf("more than %d items", maxStdlibItems)
	}
	out := make([]any, len(arr)+1)
	copy(out, arr)
	out[len(arr)] = stdArg(args, 1)
	return out, nil
}

func fnPrepend(_ *evalContext, _ string, args []any) (any, error) {
	arr, ok := stdSlice(stdArg(args, 0))
	if !ok {
		return nil, errors.New("list must be an array")
	}
	if len(arr)+1 > maxStdlibItems {
		return nil, fmt.Errorf("more than %d items", maxStdlibItems)
	}
	out := make([]any, len(arr)+1)
	out[0] = stdArg(args, 1)
	copy(out[1:], arr)
	return out, nil
}

func fnConcat(_ *evalContext, _ string, args []any) (any, error) {
	total := 0
	for _, a := range args {
		if a == nil {
			continue
		}
		arr, ok := stdSlice(a)
		if !ok {
			return nil, errors.New("arguments must be arrays")
		}
		total += len(arr)
		if total > maxStdlibItems {
			return nil, fmt.Errorf("more than %d items", maxStdlibItems)
		}
	}
	out := make([]any, 0, total)
	for _, a := range args {
		if arr, ok := stdSlice(a); ok {
			out = append(out, arr...)
		}
	}
	return out, nil
}

func fnRemove(_ *evalContext, _ string, args []any) (any, error) {
	arr, ok := stdSlice(stdArg(args, 0))
	if !ok {
		return nil, errors.New("list must be an array")
	}
	field := ""
	if v := stdArg(args, 1); v != nil {
		field = toStringJS(v)
	}
	target := stdArg(args, 2)
	out := make([]any, 0, len(arr))
	for _, item := range arr {
		if !stdSame(stdReadField(item, field), target) {
			out = append(out, item)
		}
	}
	return out, nil
}

func fnRemoveAt(_ *evalContext, _ string, args []any) (any, error) {
	arr, ok := stdSlice(stdArg(args, 0))
	if !ok {
		return nil, errors.New("list must be an array")
	}
	idxF, ok := stdNum(stdArg(args, 1))
	if !ok {
		return nil, errors.New("index must be a number")
	}
	idx := int(math.Trunc(idxF))
	if idx < 0 {
		idx += len(arr)
	}
	out := make([]any, 0, len(arr))
	for i, item := range arr {
		if i != idx {
			out = append(out, item)
		}
	}
	return out, nil
}

func fnUpdate(_ *evalContext, _ string, args []any) (any, error) {
	arr, ok := stdSlice(stdArg(args, 0))
	if !ok {
		return nil, errors.New("list must be an array")
	}
	field := ""
	if v := stdArg(args, 1); v != nil {
		field = toStringJS(v)
	}
	target := stdArg(args, 2)
	setField := ""
	if v := stdArg(args, 3); v != nil {
		setField = toStringJS(v)
	}
	setVal := stdArg(args, 4)
	out := make([]any, len(arr))
	for i, item := range arr {
		if m, isMap := item.(map[string]any); isMap && stdSame(stdReadField(m, field), target) {
			cloned := maps.Clone(m)
			cloned[setField] = setVal
			out[i] = cloned
		} else {
			out[i] = item
		}
	}
	return out, nil
}

func fnToggle(_ *evalContext, _ string, args []any) (any, error) {
	arr, ok := stdSlice(stdArg(args, 0))
	if !ok {
		return nil, errors.New("list must be an array")
	}
	item := stdArg(args, 1)
	found := false
	for _, el := range arr {
		if stdSame(el, item) {
			found = true
			break
		}
	}
	if found {
		out := make([]any, 0, len(arr))
		for _, el := range arr {
			if !stdSame(el, item) {
				out = append(out, el)
			}
		}
		return out, nil
	}
	if len(arr)+1 > maxStdlibItems {
		return nil, fmt.Errorf("more than %d items", maxStdlibItems)
	}
	out := make([]any, len(arr)+1)
	copy(out, arr)
	out[len(arr)] = item
	return out, nil
}

func fnIncludes(_ *evalContext, _ string, args []any) (any, error) {
	src := stdArg(args, 0)
	item := stdArg(args, 1)
	if s, ok := src.(string); ok {
		if item == nil {
			return false, nil
		}
		return strings.Contains(s, toStringJS(item)), nil
	}
	arr, ok := stdSlice(src)
	if !ok {
		return false, nil
	}
	for _, el := range arr {
		if stdSame(el, item) {
			return true, nil
		}
	}
	return false, nil
}

func fnFind(_ *evalContext, _ string, args []any) (any, error) {
	arr, ok := stdSlice(stdArg(args, 0))
	if !ok {
		return nil, nil
	}
	field := ""
	if v := stdArg(args, 1); v != nil {
		field = toStringJS(v)
	}
	target := stdArg(args, 2)
	for _, item := range arr {
		if stdSame(stdReadField(item, field), target) {
			return item, nil
		}
	}
	return nil, nil
}

func fnIndexOf(_ *evalContext, _ string, args []any) (any, error) {
	arr, ok := stdSlice(stdArg(args, 0))
	if !ok {
		return float64(-1), nil
	}
	item := stdArg(args, 1)
	for i, el := range arr {
		if stdSame(el, item) {
			return float64(i), nil
		}
	}
	return float64(-1), nil
}

func fnTake(_ *evalContext, _ string, args []any) (any, error) {
	arr, ok := stdSlice(stdArg(args, 0))
	if !ok {
		return nil, errors.New("list must be an array")
	}
	nF, ok := stdNum(stdArg(args, 1))
	if !ok {
		return nil, errors.New("n must be a number")
	}
	k := int(math.Trunc(nF))
	if k == 0 || len(arr) == 0 {
		return []any{}, nil
	}
	if k > 0 {
		if k > len(arr) {
			k = len(arr)
		}
		return slices.Clone(arr[:k]), nil
	}
	start := len(arr) + k
	if start < 0 {
		start = 0
	}
	return slices.Clone(arr[start:]), nil
}

func clampSliceBounds(length, start, end int, hasEnd bool) (int, int) {
	if start < 0 {
		start += length
	}
	if start < 0 {
		start = 0
	} else if start > length {
		start = length
	}
	if !hasEnd {
		end = length
	} else {
		if end < 0 {
			end += length
		}
		if end < 0 {
			end = 0
		} else if end > length {
			end = length
		}
	}
	if end < start {
		return start, start
	}
	return start, end
}

func fnSlice(_ *evalContext, _ string, args []any) (any, error) {
	src := stdArg(args, 0)
	startF, ok := stdNum(stdArg(args, 1))
	if !ok {
		return nil, errors.New("start must be a number")
	}
	start := int(math.Trunc(startF))
	end := 0
	hasEnd := false
	if v := stdArg(args, 2); v != nil {
		endF, ok := stdNum(v)
		if !ok {
			return nil, errors.New("end must be a number")
		}
		end = int(math.Trunc(endF))
		hasEnd = true
	}
	if s, ok := src.(string); ok {
		runes := []rune(s)
		a, b := clampSliceBounds(len(runes), start, end, hasEnd)
		return string(runes[a:b]), nil
	}
	arr, ok := stdSlice(src)
	if !ok {
		return nil, errors.New("first argument must be an array or string")
	}
	a, b := clampSliceBounds(len(arr), start, end, hasEnd)
	return slices.Clone(arr[a:b]), nil
}

func fnUnique(_ *evalContext, _ string, args []any) (any, error) {
	arr, ok := stdSlice(stdArg(args, 0))
	if !ok {
		return nil, errors.New("list must be an array")
	}
	seenPrims := make(map[string]bool, len(arr))
	var seenObjs []any
	out := make([]any, 0, len(arr))
	for _, item := range arr {
		switch item.(type) {
		case []any, map[string]any:
			dup := false
			for _, kept := range seenObjs {
				if stdSame(kept, item) {
					dup = true
					break
				}
			}
			if !dup {
				seenObjs = append(seenObjs, item)
				out = append(out, item)
			}
		default:
			key := toStringJS(item)
			if !seenPrims[key] {
				seenPrims[key] = true
				out = append(out, item)
			}
		}
	}
	return out, nil
}

func fnReverse(_ *evalContext, _ string, args []any) (any, error) {
	arr, ok := stdSlice(stdArg(args, 0))
	if !ok {
		return nil, errors.New("list must be an array")
	}
	out := slices.Clone(arr)
	slices.Reverse(out)
	return out, nil
}

func fnRange(_ *evalContext, _ string, args []any) (any, error) {
	start, ok := stdNum(stdArg(args, 0))
	if !ok {
		return nil, errors.New("start must be a number")
	}
	end, ok := stdNum(stdArg(args, 1))
	if !ok {
		return nil, errors.New("end must be a number")
	}
	step := 1.0
	if v := stdArg(args, 2); v != nil {
		s, ok := stdNum(v)
		if !ok {
			return nil, errors.New("step must be a non-zero number")
		}
		step = s
	}
	if step == 0 || math.IsNaN(step) || math.IsInf(step, 0) {
		return nil, errors.New("step must be a non-zero number")
	}
	rawCount := math.Ceil((end - start) / step)
	if rawCount <= 0 {
		return []any{}, nil
	}
	if rawCount > maxStdlibItems {
		return nil, fmt.Errorf("more than %d items", maxStdlibItems)
	}
	count := int(rawCount)
	whole := math.Trunc(start) == start && math.Trunc(step) == step
	out := make([]any, count)
	for i := range count {
		val := start + float64(i)*step
		if !whole {
			if rounded, err := strconv.ParseFloat(strconv.FormatFloat(val, 'g', 12, 64), 64); err == nil {
				val = rounded
			}
		}
		if val == 0 {
			val = 0
		}
		out[i] = val
	}
	return out, nil
}

func fnPick(_ *evalContext, _ string, args []any) (any, error) {
	arr, ok := stdSlice(stdArg(args, 0))
	if !ok {
		return nil, errors.New("list must be an array")
	}
	if len(arr) == 0 {
		return nil, nil
	}
	if seed := stdArg(args, 1); seed != nil {
		rng := stdSeededRand(seed)
		return arr[rng.IntN(len(arr))], nil
	}
	return arr[rand.IntN(len(arr))], nil
}

func fnShuffle(_ *evalContext, _ string, args []any) (any, error) {
	arr, ok := stdSlice(stdArg(args, 0))
	if !ok {
		return nil, errors.New("list must be an array")
	}
	out := slices.Clone(arr)
	if seed := stdArg(args, 1); seed != nil {
		rng := stdSeededRand(seed)
		for i := len(out) - 1; i > 0; i-- {
			j := rng.IntN(i + 1)
			out[i], out[j] = out[j], out[i]
		}
		return out, nil
	}
	for i := len(out) - 1; i > 0; i-- {
		j := rand.IntN(i + 1)
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

func fnFlatten(_ *evalContext, _ string, args []any) (any, error) {
	arr, ok := stdSlice(stdArg(args, 0))
	if !ok {
		return nil, errors.New("list must be an array")
	}
	out := make([]any, 0, len(arr))
	for _, item := range arr {
		if sub, isArr := stdSlice(item); isArr {
			if len(out)+len(sub) > maxStdlibItems {
				return nil, fmt.Errorf("more than %d items", maxStdlibItems)
			}
			out = append(out, sub...)
		} else {
			if len(out)+1 > maxStdlibItems {
				return nil, fmt.Errorf("more than %d items", maxStdlibItems)
			}
			out = append(out, item)
		}
	}
	return out, nil
}

func fnChunk(_ *evalContext, _ string, args []any) (any, error) {
	arr, ok := stdSlice(stdArg(args, 0))
	if !ok {
		return nil, errors.New("list must be an array")
	}
	sizeF, ok := stdNum(stdArg(args, 1))
	if !ok {
		return nil, errors.New("size must be a number")
	}
	if math.IsNaN(sizeF) || math.IsInf(sizeF, 0) || sizeF < 1 {
		return nil, errors.New("size must be 1 or more")
	}
	if len(arr) == 0 {
		return []any{}, nil
	}
	var size int
	if sizeF >= float64(len(arr)) {
		size = len(arr)
	} else {
		size = int(math.Trunc(sizeF))
		if size < 1 {
			return nil, errors.New("size must be 1 or more")
		}
	}
	out := make([]any, 0, (len(arr)-1)/size+1)
	for i := 0; i < len(arr); i += size {
		end := min(i+size, len(arr))
		out = append(out, slices.Clone(arr[i:end]))
	}
	return out, nil
}

func fnPow(_ *evalContext, _ string, args []any) (any, error) {
	base, ok1 := stdNum(stdArg(args, 0))
	exp, ok2 := stdNum(stdArg(args, 1))
	if !ok1 || !ok2 {
		return nil, errors.New("base and exponent must be numbers")
	}
	return stdFinite(math.Pow(base, exp))
}

func fnSqrt(_ *evalContext, _ string, args []any) (any, error) {
	n, ok := stdNum(stdArg(args, 0))
	if !ok {
		return nil, errors.New("argument must be a number")
	}
	if n < 0 {
		return nil, nil
	}
	return stdFinite(math.Sqrt(n))
}

func fnRandom(_ *evalContext, _ string, args []any) (any, error) {
	a, ok1 := stdNum(stdArg(args, 0))
	b, ok2 := stdNum(stdArg(args, 1))
	if !ok1 || !ok2 {
		return nil, errors.New("min and max must be numbers")
	}
	lo := min(a, b)
	hi := max(a, b)
	isInt := toBool(stdArg(args, 2))
	var drawFloat func() float64
	if seed := stdArg(args, 3); seed != nil {
		rng := stdSeededRand(seed)
		drawFloat = rng.Float64
	} else {
		drawFloat = rand.Float64
	}
	if !isInt {
		return stdFinite(lo + drawFloat()*(hi-lo))
	}
	ca := math.Ceil(lo)
	fb := math.Floor(hi)
	if ca > fb {
		return nil, errors.New("no whole number between min and max")
	}
	span := fb - ca + 1
	return stdFinite(ca + math.Floor(drawFloat()*span))
}

func fnClamp(_ *evalContext, _ string, args []any) (any, error) {
	n, ok0 := stdNum(stdArg(args, 0))
	a, ok1 := stdNum(stdArg(args, 1))
	b, ok2 := stdNum(stdArg(args, 2))
	if !ok0 || !ok1 || !ok2 {
		return nil, errors.New("arguments must be numbers")
	}
	lo := min(a, b)
	hi := max(a, b)
	return stdFinite(min(max(n, lo), hi))
}

func fnPercent(_ *evalContext, _ string, args []any) (any, error) {
	part, ok1 := stdNum(stdArg(args, 0))
	total, ok2 := stdNum(stdArg(args, 1))
	if !ok1 || !ok2 {
		return nil, errors.New("arguments must be numbers")
	}
	if total == 0 {
		return float64(0), nil
	}
	return stdFinite((part / total) * 100)
}

func fnLerp(_ *evalContext, _ string, args []any) (any, error) {
	a, ok0 := stdNum(stdArg(args, 0))
	b, ok1 := stdNum(stdArg(args, 1))
	t, ok2 := stdNum(stdArg(args, 2))
	if !ok0 || !ok1 || !ok2 {
		return nil, errors.New("arguments must be numbers")
	}
	return stdFinite(a + (b-a)*t)
}

func fnAllocate(_ *evalContext, _ string, args []any) (any, error) {
	total, ok := stdNum(stdArg(args, 0))
	if !ok {
		return nil, errors.New("total must be a number")
	}
	rawWeights, ok := stdSlice(stdArg(args, 1))
	if !ok || len(rawWeights) == 0 {
		return nil, errors.New("weights must be a non-empty array of non-negative numbers")
	}
	weights := make([]float64, len(rawWeights))
	var sum float64
	for i, wv := range rawWeights {
		w, ok := stdNum(wv)
		if !ok || w < 0 {
			return nil, errors.New("weights must be zero or more")
		}
		weights[i] = w
		sum += w
	}
	if sum == 0 {
		zeros := make([]any, len(weights))
		for i := range zeros {
			zeros[i] = float64(0)
		}
		return zeros, nil
	}
	places := 2
	if dv := stdArg(args, 2); dv != nil {
		if d, ok := stdNum(dv); ok {
			places = min(6, max(0, int(math.Round(d))))
		}
	}
	scale := math.Pow10(places)
	units := int64(math.Round(math.Abs(total) * scale))
	parts := make([]int64, len(weights))
	type remItem struct {
		idx int
		rem float64
	}
	rems := make([]remItem, len(weights))
	var used int64
	for i, w := range weights {
		exact := (float64(units) * w) / sum
		fl := math.Floor(exact)
		parts[i] = int64(fl)
		used += parts[i]
		rems[i] = remItem{idx: i, rem: exact - fl}
	}
	left := units - used
	slices.SortFunc(rems, func(a, b remItem) int {
		if c := cmp.Compare(b.rem, a.rem); c != 0 {
			return c
		}
		return cmp.Compare(a.idx, b.idx)
	})
	for _, r := range rems {
		if left <= 0 {
			break
		}
		parts[r.idx]++
		left--
	}
	out := make([]any, len(parts))
	for i, p := range parts {
		val := float64(p) / scale
		if total < 0 && p != 0 {
			val = -val
		}
		out[i] = val
	}
	return out, nil
}

func fnPayment(_ *evalContext, _ string, args []any) (any, error) {
	principal, ok0 := stdNum(stdArg(args, 0))
	rate, ok1 := stdNum(stdArg(args, 1))
	periods, ok2 := stdNum(stdArg(args, 2))
	if !ok0 || !ok1 || !ok2 {
		return nil, errors.New("principal, rate, and periods must be numbers")
	}
	if periods <= 0 {
		return nil, errors.New("periods must be positive")
	}
	r := rate / 100
	if unit, ok := stdArg(args, 3).(string); ok && strings.EqualFold(strings.TrimSpace(unit), "decimal") {
		r = rate
	}
	if r <= -1 {
		return nil, errors.New("rate must exceed -100%")
	}
	if r == 0 {
		return stdFinite(principal / periods)
	}
	return stdFinite((principal * r) / -math.Expm1(-periods*math.Log1p(r)))
}

type unitDef struct {
	kind   string
	factor float64
}

var convertUnits = map[string]unitDef{
	"mm":   {"length", 0.001},
	"cm":   {"length", 0.01},
	"m":    {"length", 1},
	"km":   {"length", 1000},
	"in":   {"length", 0.0254},
	"ft":   {"length", 0.3048},
	"yd":   {"length", 0.9144},
	"mi":   {"length", 1609.344},
	"mg":   {"mass", 1e-6},
	"g":    {"mass", 0.001},
	"kg":   {"mass", 1},
	"oz":   {"mass", 0.028349523125},
	"lb":   {"mass", 0.45359237},
	"st":   {"mass", 6.35029318},
	"ml":   {"volume", 0.001},
	"l":    {"volume", 1},
	"tsp":  {"volume", 0.00492892159375},
	"tbsp": {"volume", 0.0147867647812},
	"floz": {"volume", 0.0295735295625},
	"cup":  {"volume", 0.2365882365},
	"pt":   {"volume", 0.473176473},
	"qt":   {"volume", 0.946352946},
	"gal":  {"volume", 3.785411784},
	"m/s":  {"speed", 1},
	"km/h": {"speed", 1.0 / 3.6},
	"mph":  {"speed", 0.44704},
	"kn":   {"speed", 0.514444},
	"m2":   {"area", 1},
	"km2":  {"area", 1e6},
	"ft2":  {"area", 0.09290304},
	"ha":   {"area", 10000},
	"acre": {"area", 4046.8564224},
}

func isTempUnit(u string) bool {
	return u == "c" || u == "f" || u == "k"
}

func toCelsius(v float64, u string) float64 {
	switch u {
	case "f":
		return (v - 32) * 5 / 9
	case "k":
		return v - 273.15
	default:
		return v
	}
}

func fromCelsius(v float64, u string) float64 {
	switch u {
	case "f":
		return v*9/5 + 32
	case "k":
		return v + 273.15
	default:
		return v
	}
}

func fnConvert(_ *evalContext, _ string, args []any) (any, error) {
	val, ok := stdNum(stdArg(args, 0))
	if !ok {
		return nil, errors.New("value must be a number")
	}
	fromRaw := toStringJS(stdArg(args, 1))
	toRaw := toStringJS(stdArg(args, 2))
	a := strings.ToLower(strings.TrimSpace(fromRaw))
	b := strings.ToLower(strings.TrimSpace(toRaw))
	if isTempUnit(a) && isTempUnit(b) {
		return stdFinite(fromCelsius(toCelsius(val, a), b))
	}
	ua, okA := convertUnits[a]
	ub, okB := convertUnits[b]
	if !okA || !okB || ua.kind != ub.kind {
		return nil, fmt.Errorf("cannot convert %s to %s", fromRaw, toRaw)
	}
	return stdFinite((val * ua.factor) / ub.factor)
}

var currencyAliases = map[string]string{
	"$":       "USD",
	"DOLLAR":  "USD",
	"DOLLARS": "USD",
	"€":       "EUR",
	"EURO":    "EUR",
	"EUROS":   "EUR",
	"£":       "GBP",
	"POUND":   "GBP",
	"POUNDS":  "GBP",
	"¥":       "JPY",
	"YEN":     "JPY",
	"YUAN":    "CNY",
	"RMB":     "CNY",
	"₹":       "INR",
	"RUPEE":   "INR",
	"RUPEES":  "INR",
	"₩":       "KRW",
	"WON":     "KRW",
}

var currencySymbols = map[string]string{
	"USD": "$",
	"EUR": "€",
	"GBP": "£",
	"JPY": "¥",
	"CNY": "¥",
	"INR": "₹",
	"KRW": "₩",
	"CAD": "CA$",
	"AUD": "A$",
}

func resolveCurrencyCode(raw string) string {
	upper := strings.ToUpper(strings.TrimSpace(raw))
	if upper == "" {
		return "USD"
	}
	for _, w := range strings.Fields(upper) {
		if code, ok := currencyAliases[w]; ok {
			return code
		}
	}
	if len(upper) == 3 {
		allAlpha := true
		for i := 0; i < 3; i++ {
			if upper[i] < 'A' || upper[i] > 'Z' {
				allAlpha = false
				break
			}
		}
		if allAlpha {
			return upper
		}
	}
	return "USD"
}

func currencyPrefix(code string) string {
	if sym, ok := currencySymbols[code]; ok {
		return sym
	}
	return code + " "
}

func formatGroupedNumber(val float64, minFrac, maxFrac int) string {
	if math.IsNaN(val) || math.IsInf(val, 0) {
		return "0"
	}
	neg := val < 0
	absVal := math.Abs(val)
	fixed := strconv.FormatFloat(absVal, 'f', maxFrac, 64)
	intPart, fracPart, hasDot := strings.Cut(fixed, ".")
	if hasDot {
		trimmed := strings.TrimRight(fracPart, "0")
		if len(trimmed) < minFrac {
			trimmed += strings.Repeat("0", minFrac-len(trimmed))
		}
		fracPart = trimmed
	}
	isZero := strings.Trim(intPart, "0") == "" && strings.Trim(fracPart, "0") == ""
	grouped := addThousandsCommas(intPart)
	var b strings.Builder
	if neg && !isZero {
		b.WriteByte('-')
	}
	b.WriteString(grouped)
	if fracPart != "" {
		b.WriteByte('.')
		b.WriteString(fracPart)
	}
	return b.String()
}

func addThousandsCommas(digits string) string {
	n := len(digits)
	if n <= 3 {
		return digits
	}
	var b strings.Builder
	b.Grow(n + (n-1)/3)
	rem := n % 3
	if rem == 0 {
		rem = 3
	}
	b.WriteString(digits[:rem])
	for i := rem; i < n; i += 3 {
		b.WriteByte(',')
		b.WriteString(digits[i : i+3])
	}
	return b.String()
}

func formatCompactNumber(val float64, maxFrac int) string {
	neg := val < 0
	absVal := math.Abs(val)
	suffixes := []struct {
		scale  float64
		suffix string
	}{
		{1e12, "T"},
		{1e9, "B"},
		{1e6, "M"},
		{1e3, "K"},
	}
	scaled := absVal
	suffix := ""
	for i, s := range suffixes {
		if absVal >= s.scale {
			scaled = absVal / s.scale
			suffix = s.suffix
			pow := math.Pow10(maxFrac)
			if math.Round(scaled*pow)/pow >= 1000 && i > 0 {
				scaled = absVal / suffixes[i-1].scale
				suffix = suffixes[i-1].suffix
			}
			break
		}
	}
	if neg {
		scaled = -scaled
	}
	return formatGroupedNumber(scaled, 0, maxFrac) + suffix
}

func fnFormat(_ *evalContext, _ string, args []any) (any, error) {
	val, ok := stdNum(stdArg(args, 0))
	if !ok {
		return nil, errors.New("value is not a finite number")
	}
	kind := "number"
	if k, ok := stdArg(args, 1).(string); ok && strings.TrimSpace(k) != "" {
		kind = strings.ToLower(strings.TrimSpace(k))
	}
	hasDec := false
	dec := 0
	if dv := stdArg(args, 2); dv != nil {
		d, ok := stdNum(dv)
		if !ok {
			return nil, errors.New("decimals must be a number")
		}
		dec = min(10, max(0, int(math.Trunc(d))))
		hasDec = true
	}
	currRaw := ""
	if cv, ok := stdArg(args, 3).(string); ok {
		currRaw = strings.TrimSpace(cv)
	}
	switch kind {
	case "currency":
		code := resolveCurrencyCode(currRaw)
		d := 2
		if !hasDec && (code == "JPY" || code == "KRW") {
			d = 0
		} else if hasDec {
			d = dec
		}
		numStr := formatGroupedNumber(val, d, d)
		prefix := currencyPrefix(code)
		if strings.HasPrefix(numStr, "-") {
			return "-" + prefix + numStr[1:], nil
		}
		return prefix + numStr, nil
	case "percent":
		maxF := 1
		if hasDec {
			maxF = dec
		}
		return formatGroupedNumber(val, 0, maxF) + "%", nil
	case "compact":
		maxF := 1
		if hasDec {
			maxF = dec
		}
		numStr := formatCompactNumber(val, maxF)
		if currRaw == "" {
			return numStr, nil
		}
		prefix := currencyPrefix(resolveCurrencyCode(currRaw))
		if strings.HasPrefix(numStr, "-") {
			return "-" + prefix + numStr[1:], nil
		}
		return prefix + numStr, nil
	default:
		maxF := 2
		if hasDec {
			maxF = dec
		}
		return formatGroupedNumber(val, 0, maxF), nil
	}
}

func fnJoin(e *evalContext, stmtID string, args []any) (any, error) {
	arr, ok := stdSlice(stdArg(args, 0))
	if !ok {
		return nil, errors.New("list must be an array")
	}
	sep := ", "
	if sv, ok := stdArg(args, 1).(string); ok {
		sep = sv
	}
	field := ""
	if fv, ok := stdArg(args, 2).(string); ok {
		field = fv
	}
	parts := make([]string, 0, len(arr))
	for _, item := range arr {
		v := stdReadField(item, field)
		if v == nil {
			continue
		}
		var s string
		switch v.(type) {
		case []any, map[string]any:
			raw, err := json.Marshal(v)
			if err != nil {
				s = toStringJS(v)
			} else {
				s = string(raw)
			}
		default:
			s = toStringJS(v)
		}
		if !e.chargeString(len(s)+len(sep), stmtID) {
			return "", nil
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, sep), nil
}

func fnPlural(_ *evalContext, _ string, args []any) (any, error) {
	n, ok := stdNum(stdArg(args, 0))
	if !ok {
		return nil, errors.New("count must be a number")
	}
	word := ""
	if w, ok := stdArg(args, 1).(string); ok {
		word = w
	} else if v := stdArg(args, 1); v != nil {
		word = toStringJS(v)
	}
	plural := word + "s"
	if p, ok := stdArg(args, 2).(string); ok {
		plural = p
	}
	label := plural
	if math.Abs(n) == 1 {
		label = word
	}
	return formatGroupedNumber(n, 0, 2) + " " + label, nil
}

func fnPad(_ *evalContext, _ string, args []any) (any, error) {
	v := stdArg(args, 0)
	if v == nil {
		return nil, nil
	}
	s := toStringJS(v)
	lenF, ok := stdNum(stdArg(args, 1))
	if !ok {
		return nil, errors.New("length must be a number")
	}
	target := min(maxPadLength, max(0, int(math.Trunc(lenF))))
	padChar := "0"
	if pc, ok := stdArg(args, 2).(string); ok && pc != "" {
		padChar = pc
	}
	curLen := utf8.RuneCountInString(s)
	if curLen >= target {
		return s, nil
	}
	need := target - curLen
	padRunes := []rune(padChar)
	var b strings.Builder
	for i := 0; i < need; i++ {
		b.WriteRune(padRunes[i%len(padRunes)])
	}
	b.WriteString(s)
	return b.String(), nil
}

func fnUpper(_ *evalContext, _ string, args []any) (any, error) {
	v := stdArg(args, 0)
	if v == nil {
		return nil, nil
	}
	return strings.ToUpper(toStringJS(v)), nil
}

func fnLower(_ *evalContext, _ string, args []any) (any, error) {
	v := stdArg(args, 0)
	if v == nil {
		return nil, nil
	}
	return strings.ToLower(toStringJS(v)), nil
}

func fnTrim(_ *evalContext, _ string, args []any) (any, error) {
	v := stdArg(args, 0)
	if v == nil {
		return nil, nil
	}
	return strings.TrimSpace(toStringJS(v)), nil
}

func fnCapitalize(_ *evalContext, _ string, args []any) (any, error) {
	v := stdArg(args, 0)
	if v == nil {
		return nil, nil
	}
	s := toStringJS(v)
	var b strings.Builder
	b.Grow(len(s))
	capNext := true
	for _, r := range s {
		if capNext && unicode.IsLetter(r) {
			b.WriteRune(unicode.ToUpper(r))
			capNext = false
			continue
		}
		b.WriteRune(r)
		capNext = unicode.IsSpace(r) || r == '-' || r == '(' || r == '/' || r == '"'
	}
	return b.String(), nil
}

func fnSplit(_ *evalContext, _ string, args []any) (any, error) {
	v := stdArg(args, 0)
	if v == nil {
		return []any{}, nil
	}
	text := toStringJS(v)
	sep := ","
	if len(args) >= 2 && args[1] != nil {
		sep = toStringJS(args[1])
	}
	var rawParts []string
	if sep == "" {
		for _, r := range text {
			rawParts = append(rawParts, string(r))
		}
	} else {
		rawParts = strings.Split(text, sep)
	}
	out := make([]any, 0, len(rawParts))
	for _, part := range rawParts {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		if len(out)+1 > maxStdlibItems {
			return nil, fmt.Errorf("more than %d items", maxStdlibItems)
		}
		out = append(out, trimmed)
	}
	return out, nil
}

func fnReplace(e *evalContext, stmtID string, args []any) (any, error) {
	v := stdArg(args, 0)
	if v == nil {
		return nil, nil
	}
	text := toStringJS(v)
	find := ""
	if f := stdArg(args, 1); f != nil {
		find = toStringJS(f)
	}
	repl := ""
	if r := stdArg(args, 2); r != nil {
		repl = toStringJS(r)
	}
	if find == "" {
		return text, nil
	}
	count := strings.Count(text, find)
	if count == 0 {
		if !e.chargeString(len(text), stmtID) {
			return "", nil
		}
		return text, nil
	}
	delta := int64(len(repl)) - int64(len(find))
	predicted := int64(len(text)) + int64(count)*delta
	if predicted < 0 || predicted > int64(maxStringBytes) {
		e.chargeString(maxStringBytes+1, stmtID)
		return "", nil
	}
	if !e.chargeString(int(predicted), stmtID) {
		return "", nil
	}
	return strings.ReplaceAll(text, find, repl), nil
}

func fnDuration(_ *evalContext, _ string, args []any) (any, error) {
	sec, ok := stdNum(stdArg(args, 0))
	if !ok {
		return nil, errors.New("seconds is not a finite number")
	}
	style := "short"
	if st, ok := stdArg(args, 1).(string); ok && strings.TrimSpace(st) != "" {
		style = strings.ToLower(strings.TrimSpace(st))
	}
	sign := ""
	if sec < 0 {
		sign = "-"
	}
	total := int64(math.Round(math.Abs(sec)))
	if total == 0 {
		sign = ""
	}
	h := total / 3600
	m := (total % 3600) / 60
	s := total % 60
	if style == "clock" {
		if h > 0 {
			return fmt.Sprintf("%s%d:%02d:%02d", sign, h, m, s), nil
		}
		return fmt.Sprintf("%s%d:%02d", sign, m, s), nil
	}
	if h > 0 {
		if m > 0 {
			return fmt.Sprintf("%s%dh %dm", sign, h, m), nil
		}
		return fmt.Sprintf("%s%dh", sign, h), nil
	}
	if m > 0 {
		if s > 0 {
			return fmt.Sprintf("%s%dm %02ds", sign, m, s), nil
		}
		return fmt.Sprintf("%s%dm", sign, m), nil
	}
	return fmt.Sprintf("%s%ds", sign, s), nil
}

func fnDefault(_ *evalContext, _ string, args []any) (any, error) {
	val := stdArg(args, 0)
	fallback := stdArg(args, 1)
	if val == nil {
		return fallback, nil
	}
	if s, ok := val.(string); ok && s == "" {
		return fallback, nil
	}
	if f, ok := val.(float64); ok && math.IsNaN(f) {
		return fallback, nil
	}
	return val, nil
}

type parsedDate struct {
	year    int
	month   time.Month
	day     int
	dayNum  int64
	instant time.Time
	hasTime bool
}

func civilDayNum(y int, m time.Month, d int) int64 {
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Unix() / 86400
}

func dayNumToDate(dayNum int64) time.Time {
	return time.Unix(dayNum*86400, 0).UTC()
}

func isoDayString(dayNum int64) string {
	return dayNumToDate(dayNum).Format("2006-01-02")
}

func parseDateInput(v any) (parsedDate, error) {
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return parsedDate{}, errors.New("invalid date")
		}
		inst := time.UnixMilli(int64(math.Trunc(x)))
		y, m, d := inst.Date()
		return parsedDate{
			year: y, month: m, day: d,
			dayNum: civilDayNum(y, m, d), instant: inst, hasTime: true,
		}, nil
	case string:
		trimmed := strings.TrimSpace(x)
		if len(trimmed) == 10 && trimmed[4] == '-' && trimmed[7] == '-' {
			t, err := time.Parse("2006-01-02", trimmed)
			if err != nil {
				return parsedDate{}, fmt.Errorf("invalid date %q", x)
			}
			y, m, d := t.Date()
			if t.Format("2006-01-02") != trimmed {
				return parsedDate{}, fmt.Errorf("invalid date %q", x)
			}
			return parsedDate{
				year: y, month: m, day: d,
				dayNum:  civilDayNum(y, m, d),
				instant: time.Date(y, m, d, 0, 0, 0, 0, time.UTC),
				hasTime: false,
			}, nil
		}
		for _, layout := range []string{
			time.RFC3339Nano,
			time.RFC3339,
			"2006-01-02T15:04:05",
			"2006-01-02 15:04:05",
			"2006-01-02T15:04",
			"2006-01-02 15:04",
		} {
			if t, err := time.Parse(layout, trimmed); err == nil {
				y, m, d := t.Date()
				return parsedDate{
					year: y, month: m, day: d,
					dayNum: civilDayNum(y, m, d), instant: t, hasTime: true,
				}, nil
			}
		}
		return parsedDate{}, fmt.Errorf("invalid date %q", x)
	default:
		return parsedDate{}, errors.New("invalid date")
	}
}

func fnNow(_ *evalContext, _ string, _ []any) (any, error) {
	return nowFunc().UTC().Format("2006-01-02T15:04:05.000Z"), nil
}

func fnToday(_ *evalContext, _ string, _ []any) (any, error) {
	return nowFunc().Format("2006-01-02"), nil
}

func fnFormatDate(_ *evalContext, _ string, args []any) (any, error) {
	pd, err := parseDateInput(stdArg(args, 0))
	if err != nil {
		return nil, err
	}
	style := "date"
	if st, ok := stdArg(args, 1).(string); ok && strings.TrimSpace(st) != "" {
		style = strings.TrimSpace(st)
	}
	at := pd.instant
	switch strings.ToLower(style) {
	case "iso":
		return isoDayString(pd.dayNum), nil
	case "date", "medium":
		return at.Format("Jan 2, 2006"), nil
	case "short", "monthday":
		return at.Format("Jan 2"), nil
	case "long":
		return at.Format("Monday, January 2, 2006"), nil
	case "weekday":
		return at.Format("Mon"), nil
	case "month", "monthyear":
		return at.Format("Jan 2006"), nil
	case "time":
		return at.Format("3:04 PM"), nil
	case "datetime":
		return at.Format("Jan 2, 3:04 PM"), nil
	default:
		return at.Format("Jan 2, 2006"), nil
	}
}

func fnAddDays(_ *evalContext, _ string, args []any) (any, error) {
	pd, err := parseDateInput(stdArg(args, 0))
	if err != nil {
		return nil, err
	}
	days, ok := stdNum(stdArg(args, 1))
	if !ok {
		return nil, errors.New("days must be a number")
	}
	return isoDayString(pd.dayNum + int64(math.Trunc(days))), nil
}

func shiftCivilMonths(year int, month time.Month, day, deltaMonths int) int64 {
	totalMonths := (year*12 + int(month) - 1) + deltaMonths
	targetYear := totalMonths / 12
	rem := totalMonths % 12
	if rem < 0 {
		rem += 12
		targetYear--
	}
	targetMonth := time.Month(rem + 1)
	lastDay := time.Date(targetYear, targetMonth+1, 0, 0, 0, 0, 0, time.UTC).Day()
	clampedDay := min(day, lastDay)
	return civilDayNum(targetYear, targetMonth, clampedDay)
}

func fnAddMonths(_ *evalContext, _ string, args []any) (any, error) {
	pd, err := parseDateInput(stdArg(args, 0))
	if err != nil {
		return nil, err
	}
	months, ok := stdNum(stdArg(args, 1))
	if !ok {
		return nil, errors.New("months must be a number")
	}
	return isoDayString(shiftCivilMonths(pd.year, pd.month, pd.day, int(math.Trunc(months)))), nil
}

func fnDaysBetween(_ *evalContext, _ string, args []any) (any, error) {
	a, err := parseDateInput(stdArg(args, 0))
	if err != nil {
		return nil, err
	}
	b, err := parseDateInput(stdArg(args, 1))
	if err != nil {
		return nil, err
	}
	return float64(b.dayNum - a.dayNum), nil
}

func fnMonthsBetween(_ *evalContext, _ string, args []any) (any, error) {
	a, err := parseDateInput(stdArg(args, 0))
	if err != nil {
		return nil, err
	}
	b, err := parseDateInput(stdArg(args, 1))
	if err != nil {
		return nil, err
	}
	months := (b.year-a.year)*12 + int(b.month-a.month)
	if months > 0 && b.day < a.day {
		months--
	} else if months < 0 && b.day > a.day {
		months++
	}
	return float64(months), nil
}

func startOfDayNum(dayNum int64, unit string) (int64, error) {
	t := dayNumToDate(dayNum)
	switch unit {
	case "day":
		return dayNum, nil
	case "week":
		offset := (int(t.Weekday()) + 6) % 7
		return dayNum - int64(offset), nil
	case "month":
		return civilDayNum(t.Year(), t.Month(), 1), nil
	case "year":
		return civilDayNum(t.Year(), time.January, 1), nil
	default:
		return 0, fmt.Errorf("unknown date unit %q", unit)
	}
}

func fnStartOf(_ *evalContext, _ string, args []any) (any, error) {
	pd, err := parseDateInput(stdArg(args, 0))
	if err != nil {
		return nil, err
	}
	unit := strings.ToLower(strings.TrimSpace(toStringJS(stdArg(args, 1))))
	if unit != "week" && unit != "month" && unit != "year" {
		return nil, fmt.Errorf("unit must be week, month, or year; got %q", unit)
	}
	start, err := startOfDayNum(pd.dayNum, unit)
	if err != nil {
		return nil, err
	}
	return isoDayString(start), nil
}

func fnDateRange(_ *evalContext, _ string, args []any) (any, error) {
	rawVal := strings.ToLower(strings.TrimSpace(toStringJS(stdArg(args, 0))))
	if rawVal == "" {
		return nil, errors.New("date range cannot be empty")
	}
	todayStr := nowFunc().Format("2006-01-02")
	if ov := stdArg(args, 1); ov != nil {
		pd, err := parseDateInput(ov)
		if err != nil {
			return nil, err
		}
		todayStr = isoDayString(pd.dayNum)
	}
	todayPD, err := parseDateInput(todayStr)
	if err != nil {
		return nil, err
	}
	var startDay, endDay int64
	if left, right, isCustom := strings.Cut(rawVal, ".."); isCustom {
		a, errA := parseDateInput(left)
		b, errB := parseDateInput(right)
		if errA != nil || errB != nil {
			return nil, fmt.Errorf("%q is not a valid date range", rawVal)
		}
		if a.dayNum <= b.dayNum {
			startDay, endDay = a.dayNum, b.dayNum
		} else {
			startDay, endDay = b.dayNum, a.dayNum
		}
	} else {
		ok := false
		switch rawVal {
		case "today":
			startDay, endDay, ok = todayPD.dayNum, todayPD.dayNum, true
		case "yesterday":
			startDay, endDay, ok = todayPD.dayNum-1, todayPD.dayNum-1, true
		case "mtd":
			startDay, endDay, ok = civilDayNum(todayPD.year, todayPD.month, 1), todayPD.dayNum, true
		case "qtd":
			qMonth := time.Month(((int(todayPD.month)-1)/3)*3 + 1)
			startDay, endDay, ok = civilDayNum(todayPD.year, qMonth, 1), todayPD.dayNum, true
		case "ytd":
			startDay, endDay, ok = civilDayNum(todayPD.year, time.January, 1), todayPD.dayNum, true
		case "all":
			startDay, endDay, ok = civilDayNum(1900, time.January, 1), todayPD.dayNum, true
		default:
			if len(rawVal) >= 2 {
				suffix := rawVal[len(rawVal)-1]
				if count, err := strconv.Atoi(rawVal[:len(rawVal)-1]); err == nil && count > 0 {
					switch suffix {
					case 'd':
						startDay, endDay, ok = todayPD.dayNum-int64(count-1), todayPD.dayNum, true
					case 'w':
						startDay, endDay, ok = todayPD.dayNum-int64(count*7-1), todayPD.dayNum, true
					case 'm':
						startDay = shiftCivilMonths(todayPD.year, todayPD.month, todayPD.day, -count) + 1
						endDay, ok = todayPD.dayNum, true
					case 'y':
						startDay = shiftCivilMonths(todayPD.year, todayPD.month, todayPD.day, -count*12) + 1
						endDay, ok = todayPD.dayNum, true
					}
				}
			}
		}
		if !ok {
			return nil, fmt.Errorf("%q is not a date range", rawVal)
		}
	}
	days := endDay - startDay + 1
	return map[string]any{
		"start":         isoDayString(startDay),
		"end":           isoDayString(endDay),
		"days":          float64(days),
		"previousStart": isoDayString(startDay - days),
		"previousEnd":   isoDayString(startDay - 1),
	}, nil
}

type orderedGroup struct {
	key  any
	rows []any
}

func groupRows(rows []any, keyField string) []orderedGroup {
	idxByKey := make(map[string]int, len(rows))
	var out []orderedGroup
	for _, row := range rows {
		raw := stdReadField(row, keyField)
		var k any
		var mapKey string
		switch x := raw.(type) {
		case float64:
			k = x
			mapKey = "n:" + formatNumberJS(x)
		case nil:
			k = "Unknown"
			mapKey = "s:Unknown"
		case string:
			if x == "" {
				k = "Unknown"
				mapKey = "s:Unknown"
			} else {
				k = x
				mapKey = "s:" + x
			}
		default:
			s := toStringJS(x)
			if s == "" {
				s = "Unknown"
			}
			k = s
			mapKey = "s:" + s
		}
		if idx, exists := idxByKey[mapKey]; exists {
			out[idx].rows = append(out[idx].rows, row)
		} else {
			idxByKey[mapKey] = len(out)
			out = append(out, orderedGroup{key: k, rows: []any{row}})
		}
	}
	return out
}

func resolveAggMode(field string, rawAgg any) string {
	if s, ok := rawAgg.(string); ok && strings.TrimSpace(s) != "" {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "sum", "avg", "count", "min", "max":
			return strings.ToLower(strings.TrimSpace(s))
		}
	}
	if field != "" {
		return "sum"
	}
	return "count"
}

func aggregateRows(rows []any, field, mode string) float64 {
	if mode == "count" {
		return float64(len(rows))
	}
	var vals []float64
	for _, row := range rows {
		if n, ok := stdNum(stdReadField(row, field)); ok {
			vals = append(vals, n)
		}
	}
	if len(vals) == 0 {
		return 0
	}
	switch mode {
	case "sum":
		var s float64
		for _, v := range vals {
			s += v
		}
		return sanitizeFiniteFloat(s)
	case "avg":
		var s float64
		for _, v := range vals {
			s += v
		}
		return sanitizeFiniteFloat(s / float64(len(vals)))
	case "min":
		best := vals[0]
		for _, v := range vals[1:] {
			if v < best {
				best = v
			}
		}
		return best
	case "max":
		best := vals[0]
		for _, v := range vals[1:] {
			if v > best {
				best = v
			}
		}
		return best
	default:
		return 0
	}
}

func fnGroupBy(_ *evalContext, _ string, args []any) (any, error) {
	rows, ok := stdSlice(stdArg(args, 0))
	if !ok {
		return nil, errors.New("rows must be an array")
	}
	keyField := ""
	if v := stdArg(args, 1); v != nil {
		keyField = toStringJS(v)
	}
	field := ""
	if v := stdArg(args, 2); v != nil {
		field = toStringJS(v)
	}
	mode := resolveAggMode(field, stdArg(args, 3))
	grouped := groupRows(rows, keyField)
	out := make([]any, len(grouped))
	for i, g := range grouped {
		out[i] = map[string]any{
			"key":   g.key,
			"value": aggregateRows(g.rows, field, mode),
		}
	}
	return out, nil
}

func fnPivot(_ *evalContext, _ string, args []any) (any, error) {
	rows, ok := stdSlice(stdArg(args, 0))
	if !ok {
		return nil, errors.New("rows must be an array")
	}
	rowKey := ""
	if v := stdArg(args, 1); v != nil {
		rowKey = toStringJS(v)
	}
	colKey := ""
	if v := stdArg(args, 2); v != nil {
		colKey = toStringJS(v)
	}
	field := ""
	if v := stdArg(args, 3); v != nil {
		field = toStringJS(v)
	}
	mode := resolveAggMode(field, stdArg(args, 4))
	colGroups := groupRows(rows, colKey)
	rowGroups := groupRows(rows, rowKey)
	if len(rowGroups) > maxStdlibItems || len(colGroups) > maxStdlibItems ||
		(len(rowGroups) > 0 && len(colGroups) > maxStdlibItems/len(rowGroups)) {
		return nil, fmt.Errorf("pivot cell count (%d x %d) exceeds limit %d", len(rowGroups), len(colGroups), maxStdlibItems)
	}
	colNames := make([]string, len(colGroups))
	for i, cg := range colGroups {
		colNames[i] = toStringJS(cg.key)
	}
	out := make([]any, len(rowGroups))
	for i, rg := range rowGroups {
		rec := make(map[string]any, len(colNames)+1)
		rec["key"] = rg.key
		for _, cn := range colNames {
			rec[cn] = float64(0)
		}
		for _, cell := range groupRows(rg.rows, colKey) {
			rec[toStringJS(cell.key)] = aggregateRows(cell.rows, field, mode)
		}
		out[i] = rec
	}
	return out, nil
}

func fnTop(_ *evalContext, _ string, args []any) (any, error) {
	rows, ok := stdSlice(stdArg(args, 0))
	if !ok {
		return nil, errors.New("rows must be an array")
	}
	field := ""
	if v := stdArg(args, 1); v != nil {
		field = toStringJS(v)
	}
	nF, ok := stdNum(stdArg(args, 2))
	if !ok {
		return nil, errors.New("n must be a number")
	}
	asc := false
	if dir, ok := stdArg(args, 3).(string); ok && strings.EqualFold(strings.TrimSpace(dir), "asc") {
		asc = true
	}
	type rankedRow struct {
		row   any
		idx   int
		val   float64
		valid bool
	}
	ranked := make([]rankedRow, len(rows))
	for i, r := range rows {
		v, ok := stdNum(stdReadField(r, field))
		ranked[i] = rankedRow{row: r, idx: i, val: v, valid: ok}
	}
	slices.SortFunc(ranked, func(a, b rankedRow) int {
		if !a.valid || !b.valid {
			if a.valid == b.valid {
				return cmp.Compare(a.idx, b.idx)
			}
			if !a.valid {
				return 1
			}
			return -1
		}
		c := cmp.Compare(b.val, a.val)
		if asc {
			c = -c
		}
		if c != 0 {
			return c
		}
		return cmp.Compare(a.idx, b.idx)
	})
	limit := min(max(0, int(math.Trunc(nF))), len(ranked))
	out := make([]any, limit)
	for i := range limit {
		out[i] = ranked[i].row
	}
	return out, nil
}

func looksLikeISODate(v any) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	t := strings.TrimSpace(s)
	if len(t) < 10 || t[4] != '-' || t[7] != '-' {
		return false
	}
	for _, pos := range []int{0, 1, 2, 3, 5, 6, 8, 9} {
		if t[pos] < '0' || t[pos] > '9' {
			return false
		}
	}
	return true
}

func compareBetweenValues(a, b any) int {
	na, okA := stdNum(a)
	nb, okB := stdNum(b)
	if okA && okB {
		return cmp.Compare(na, nb)
	}
	if (looksLikeISODate(a) || looksLikeISODate(b)) && (looksLikeISODate(a) || okA) && (looksLikeISODate(b) || okB) {
		pa, errA := parseDateInput(a)
		pb, errB := parseDateInput(b)
		if errA == nil && errB == nil {
			return cmp.Compare(pa.dayNum, pb.dayNum)
		}
	}
	return cmp.Compare(toStringJS(a), toStringJS(b))
}

func fnBetween(_ *evalContext, _ string, args []any) (any, error) {
	rows, ok := stdSlice(stdArg(args, 0))
	if !ok {
		return nil, errors.New("rows must be an array")
	}
	field := ""
	if v := stdArg(args, 1); v != nil {
		field = toStringJS(v)
	}
	minVal := stdArg(args, 2)
	maxVal := stdArg(args, 3)
	out := make([]any, 0, len(rows))
	for _, row := range rows {
		v := stdReadField(row, field)
		if v == nil {
			continue
		}
		if minVal != nil && compareBetweenValues(v, minVal) < 0 {
			continue
		}
		if maxVal != nil && compareBetweenValues(v, maxVal) > 0 {
			continue
		}
		out = append(out, row)
	}
	return out, nil
}

func nextPeriodDayNum(start int64, unit string) int64 {
	switch unit {
	case "day":
		return start + 1
	case "week":
		return start + 7
	case "month":
		t := dayNumToDate(start)
		return civilDayNum(t.Year(), t.Month()+1, 1)
	default:
		return start + 1
	}
}

func fnBucket(_ *evalContext, _ string, args []any) (any, error) {
	rows, ok := stdSlice(stdArg(args, 0))
	if !ok {
		return nil, errors.New("rows must be an array")
	}
	dateField := ""
	if v := stdArg(args, 1); v != nil {
		dateField = toStringJS(v)
	}
	unit := strings.ToLower(strings.TrimSpace(toStringJS(stdArg(args, 2))))
	if unit != "day" && unit != "week" && unit != "month" {
		return nil, fmt.Errorf("unit must be day, week, or month; got %q", unit)
	}
	field := ""
	if v := stdArg(args, 3); v != nil {
		field = toStringJS(v)
	}
	mode := resolveAggMode(field, stdArg(args, 4))
	byPeriod := make(map[int64][]any)
	var minStart, maxStart int64
	first := true
	for _, row := range rows {
		raw := stdReadField(row, dateField)
		pd, err := parseDateInput(raw)
		if err != nil {
			continue
		}
		start, err := startOfDayNum(pd.dayNum, unit)
		if err != nil {
			continue
		}
		byPeriod[start] = append(byPeriod[start], row)
		if first || start < minStart {
			minStart = start
		}
		if first || start > maxStart {
			maxStart = start
		}
		first = false
	}
	if first {
		return []any{}, nil
	}
	if maxStart < minStart {
		return nil, fmt.Errorf("invalid period range")
	}
	span := maxStart - minStart
	switch unit {
	case "day":
		if span < 0 || span >= int64(maxStdlibItems) {
			return nil, fmt.Errorf("more than %d periods", maxStdlibItems)
		}
	case "week":
		if span < 0 || span/7 >= int64(maxStdlibItems) {
			return nil, fmt.Errorf("more than %d periods", maxStdlibItems)
		}
	case "month":
		if span < 0 || span > int64(maxStdlibItems)*32 {
			return nil, fmt.Errorf("more than %d periods", maxStdlibItems)
		}
		minD := dayNumToDate(minStart)
		maxD := dayNumToDate(maxStart)
		months := int64(maxD.Year()-minD.Year())*12 + int64(maxD.Month()-minD.Month()) + 1
		if months <= 0 || months > int64(maxStdlibItems) {
			return nil, fmt.Errorf("more than %d periods", maxStdlibItems)
		}
	}
	fillZero := mode == "sum" || mode == "count"
	var out []any
	steps := 0
	for cur := minStart; cur <= maxStart; {
		steps++
		if steps > maxStdlibItems {
			return nil, fmt.Errorf("more than %d periods", maxStdlibItems)
		}
		key := isoDayString(cur)
		if unit == "month" {
			key = key[:7]
		}
		if members, exists := byPeriod[cur]; exists {
			out = append(out, map[string]any{"key": key, "value": aggregateRows(members, field, mode)})
		} else if fillZero {
			out = append(out, map[string]any{"key": key, "value": float64(0)})
		}
		if len(out) > maxStdlibItems {
			return nil, fmt.Errorf("more than %d periods", maxStdlibItems)
		}
		next := nextPeriodDayNum(cur, unit)
		if next <= cur {
			return nil, fmt.Errorf("period overflow")
		}
		cur = next
	}
	return out, nil
}

func mapRowField(rows []any, field string, values []float64) []any {
	out := make([]any, len(rows))
	for i, row := range rows {
		if field == "" {
			out[i] = values[i]
			continue
		}
		if m, ok := row.(map[string]any); ok {
			cloned := maps.Clone(m)
			cloned[field] = values[i]
			out[i] = cloned
		} else {
			out[i] = map[string]any{field: values[i]}
		}
	}
	return out
}

func fnCumulative(_ *evalContext, _ string, args []any) (any, error) {
	rows, ok := stdSlice(stdArg(args, 0))
	if !ok {
		return nil, errors.New("rows must be an array")
	}
	field := ""
	if v := stdArg(args, 1); v != nil {
		field = toStringJS(v)
	}
	vals := make([]float64, len(rows))
	var running float64
	for i, row := range rows {
		if n, ok := stdNum(stdReadField(row, field)); ok {
			running += n
		}
		vals[i] = sanitizeFiniteFloat(running)
	}
	return mapRowField(rows, field, vals), nil
}

func fnMovingAvg(_ *evalContext, _ string, args []any) (any, error) {
	rows, ok := stdSlice(stdArg(args, 0))
	if !ok {
		return nil, errors.New("rows must be an array")
	}
	field := ""
	if v := stdArg(args, 1); v != nil {
		field = toStringJS(v)
	}
	winF, ok := stdNum(stdArg(args, 2))
	if !ok {
		return nil, errors.New("window must be a number")
	}
	win := int(math.Trunc(winF))
	if win < 1 {
		return nil, errors.New("window must be at least 1")
	}
	nums := make([]float64, len(rows))
	for i, row := range rows {
		if n, ok := stdNum(stdReadField(row, field)); ok {
			nums[i] = n
		}
	}
	avgs := make([]float64, len(rows))
	var sum float64
	for i, v := range nums {
		sum += v
		if i >= win {
			sum -= nums[i-win]
		}
		denom := float64(min(i+1, win))
		avgs[i] = sanitizeFiniteFloat(sum / denom)
	}
	return mapRowField(rows, field, avgs), nil
}

func fnChange(_ *evalContext, _ string, args []any) (any, error) {
	cur, ok1 := stdNum(stdArg(args, 0))
	prev, ok2 := stdNum(stdArg(args, 1))
	if !ok1 || !ok2 {
		return nil, errors.New("current and previous must be numbers")
	}
	if prev == 0 {
		return nil, nil
	}
	return stdFinite(((cur - prev) / math.Abs(prev)) * 100)
}

func fnHistogram(_ *evalContext, _ string, args []any) (any, error) {
	raw, ok := stdSlice(stdArg(args, 0))
	if !ok {
		return nil, errors.New("values must be an array")
	}
	binsF, ok := stdNum(stdArg(args, 1))
	if !ok {
		return nil, errors.New("bins must be a number")
	}
	bins := int(math.Trunc(binsF))
	if bins < 1 || bins > maxHistBins {
		return nil, fmt.Errorf("bins must be from 1 to %d", maxHistBins)
	}
	var vals []float64
	for _, el := range raw {
		if f, ok := el.(float64); ok && !math.IsNaN(f) && !math.IsInf(f, 0) {
			vals = append(vals, f)
		}
	}
	lo := 0.0
	hi := 1.0
	if len(vals) > 0 {
		lo, hi = vals[0], vals[0]
		for _, v := range vals[1:] {
			if v < lo {
				lo = v
			}
			if v > hi {
				hi = v
			}
		}
	}
	if mv := stdArg(args, 2); mv != nil {
		if f, ok := stdNum(mv); ok {
			lo = f
		}
	}
	if mv := stdArg(args, 3); mv != nil {
		if f, ok := stdNum(mv); ok {
			hi = f
		}
	}
	if hi <= lo {
		hi = lo + 1
	}
	width := (hi - lo) / float64(bins)
	decimals := max(0, 1-int(math.Floor(math.Log10(width))))
	counts := make([]int, bins)
	for _, v := range vals {
		if v < lo || v > hi {
			continue
		}
		idx := min(bins-1, max(0, int(math.Floor((v-lo)/width))))
		counts[idx]++
	}
	out := make([]any, bins)
	for i, c := range counts {
		edge := lo + float64(i)*width
		fixed := strconv.FormatFloat(edge, 'f', decimals, 64)
		parsed, _ := strconv.ParseFloat(fixed, 64)
		if parsed == 0 {
			parsed = 0
		}
		out[i] = map[string]any{
			"key":   formatNumberJS(parsed),
			"value": float64(c),
		}
	}
	return out, nil
}

func fnStats(_ *evalContext, _ string, args []any) (any, error) {
	raw, ok := stdSlice(stdArg(args, 0))
	if !ok {
		return nil, errors.New("values must be an array")
	}
	var vals []float64
	for _, el := range raw {
		if f, ok := el.(float64); ok && !math.IsNaN(f) && !math.IsInf(f, 0) {
			vals = append(vals, f)
		}
	}
	count := len(vals)
	if count == 0 {
		return map[string]any{
			"count": float64(0), "min": float64(0), "max": float64(0),
			"mean": float64(0), "median": float64(0), "stdev": float64(0),
		}, nil
	}
	sorted := slices.Clone(vals)
	slices.Sort(sorted)
	var sum float64
	for _, v := range vals {
		sum += v
	}
	mean := sum / float64(count)
	mid := count / 2
	median := sorted[mid]
	if count%2 == 0 {
		median = (sorted[mid-1] + sorted[mid]) / 2
	}
	var sqDiff float64
	for _, v := range vals {
		d := v - mean
		sqDiff += d * d
	}
	stdev := math.Sqrt(sqDiff / float64(count))
	return map[string]any{
		"count":  float64(count),
		"min":    sorted[0],
		"max":    sorted[count-1],
		"mean":   sanitizeFiniteFloat(mean),
		"median": sanitizeFiniteFloat(median),
		"stdev":  sanitizeFiniteFloat(stdev),
	}, nil
}

func parseColorChannels(raw string) ([3]int, bool) {
	trimmed := strings.TrimPrefix(strings.TrimSpace(raw), "#")
	if len(trimmed) == 3 {
		var b [6]byte
		b[0], b[1] = trimmed[0], trimmed[0]
		b[2], b[3] = trimmed[1], trimmed[1]
		b[4], b[5] = trimmed[2], trimmed[2]
		trimmed = string(b[:])
	}
	if len(trimmed) != 6 {
		return [3]int{}, false
	}
	var out [3]int
	for i := range 3 {
		v, err := strconv.ParseUint(trimmed[i*2:i*2+2], 16, 8)
		if err != nil {
			return [3]int{}, false
		}
		out[i] = int(v)
	}
	return out, true
}

func fnMixColor(_ *evalContext, _ string, args []any) (any, error) {
	fromStr := strings.TrimSpace(toStringJS(stdArg(args, 0)))
	toStr := strings.TrimSpace(toStringJS(stdArg(args, 1)))
	if fromStr == "" || toStr == "" || stdArg(args, 0) == nil || stdArg(args, 1) == nil {
		return nil, errors.New("from and to colors are required")
	}
	tVal, ok := stdNum(stdArg(args, 2))
	if !ok {
		return nil, errors.New("t must be a number")
	}
	k := min(1.0, max(0.0, tVal))
	a, okA := parseColorChannels(fromStr)
	b, okB := parseColorChannels(toStr)
	if okA && okB {
		r := int(math.Round(float64(a[0]) + float64(b[0]-a[0])*k))
		g := int(math.Round(float64(a[1]) + float64(b[1]-a[1])*k))
		bl := int(math.Round(float64(a[2]) + float64(b[2]-a[2])*k))
		return fmt.Sprintf("#%02x%02x%02x", r, g, bl), nil
	}
	if k <= 0 {
		return fromStr, nil
	}
	if k >= 1 {
		return toStr, nil
	}
	return fmt.Sprintf("mix(%s, %s, %.2f)", fromStr, toStr, k), nil
}
