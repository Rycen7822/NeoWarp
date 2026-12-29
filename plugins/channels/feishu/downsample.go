package main

import (
	"math"
	"sort"
	"strconv"
)

// DefaultMaxChartPoints is the default per-series point cap before budget degradation.
const DefaultMaxChartPoints = 120

// DownsampleLTTB reduces points to at most maxPoints using Largest-Triangle-Three-Buckets
// while preserving endpoints, global peak/valley extrema, and alert-flagged points.
func DownsampleLTTB(points []ChartPoint, maxPoints int) []ChartPoint {
	clean := filterFinitePoints(points)
	if maxPoints <= 0 {
		maxPoints = DefaultMaxChartPoints
	}
	n := len(clean)
	if n <= maxPoints {
		out := make([]ChartPoint, n)
		copy(out, clean)
		return out
	}
	if maxPoints == 1 {
		return []ChartPoint{clean[n-1]}
	}
	if maxPoints == 2 {
		return []ChartPoint{clean[0], clean[n-1]}
	}

	minIdx, maxIdx := 0, 0
	for i := 1; i < n; i++ {
		if clean[i].Y < clean[minIdx].Y {
			minIdx = i
		}
		if clean[i].Y > clean[maxIdx].Y {
			maxIdx = i
		}
	}

	mandatory := map[int]struct{}{
		0:      {},
		n - 1:  {},
		minIdx: {},
		maxIdx: {},
	}
	var alertIndices []int
	for i := 1; i < n-1; i++ {
		if clean[i].Alert {
			alertIndices = append(alertIndices, i)
		}
	}
	for _, idx := range alertIndices {
		if len(mandatory) >= maxPoints {
			break
		}
		mandatory[idx] = struct{}{}
	}

	if len(mandatory) >= maxPoints {
		return pickSortedPoints(clean, mapKeysSorted(mandatory), maxPoints)
	}

	selected := map[int]struct{}{}
	for idx := range mandatory {
		selected[idx] = struct{}{}
	}

	lttbTarget := maxPoints
	lttbIndices := runStandardLTTB(clean, lttbTarget)
	for _, idx := range lttbIndices {
		if len(selected) >= maxPoints {
			break
		}
		selected[idx] = struct{}{}
	}

	indices := mapKeysSorted(selected)
	if len(indices) > maxPoints {
		indices = trimToCapPreserving(indices, mandatory, maxPoints)
	}
	out := make([]ChartPoint, 0, len(indices))
	for _, idx := range indices {
		out = append(out, clean[idx])
	}
	return out
}

func filterFinitePoints(points []ChartPoint) []ChartPoint {
	out := make([]ChartPoint, 0, len(points))
	for _, pt := range points {
		if math.IsNaN(pt.Y) || math.IsInf(pt.Y, 0) {
			continue
		}
		out = append(out, pt)
	}
	return out
}

func runStandardLTTB(points []ChartPoint, threshold int) []int {
	n := len(points)
	if threshold >= n {
		out := make([]int, n)
		for i := range points {
			out[i] = i
		}
		return out
	}
	if threshold <= 2 {
		return []int{0, n - 1}
	}

	xs := make([]float64, n)
	for i, pt := range points {
		xs[i] = numericX(pt.X, i)
	}

	sampled := make([]int, 0, threshold)
	sampled = append(sampled, 0)

	every := float64(n-2) / float64(threshold-2)
	prevIdx := 0

	for i := 0; i < threshold-2; i++ {
		avgStart := int(math.Floor(float64(i+1)*every)) + 1
		avgEnd := int(math.Floor(float64(i+2)*every)) + 1
		if avgEnd > n {
			avgEnd = n
		}
		if avgStart >= avgEnd {
			avgStart = avgEnd - 1
		}

		var avgX, avgY float64
		count := float64(avgEnd - avgStart)
		for j := avgStart; j < avgEnd; j++ {
			avgX += xs[j]
			avgY += points[j].Y
		}
		if count > 0 {
			avgX /= count
			avgY /= count
		}

		rangeStart := int(math.Floor(float64(i)*every)) + 1
		rangeEnd := int(math.Floor(float64(i+1)*every)) + 1
		if rangeEnd > n-1 {
			rangeEnd = n - 1
		}
		if rangeStart >= rangeEnd {
			rangeStart = rangeEnd - 1
		}
		if rangeStart < 1 {
			rangeStart = 1
		}

		ax := xs[prevIdx]
		ay := points[prevIdx].Y
		bestArea := -1.0
		bestIdx := rangeStart
		for j := rangeStart; j < rangeEnd; j++ {
			area := math.Abs((ax-avgX)*(points[j].Y-ay)-(ax-xs[j])*(avgY-ay)) * 0.5
			if area > bestArea {
				bestArea = area
				bestIdx = j
			}
		}
		sampled = append(sampled, bestIdx)
		prevIdx = bestIdx
	}

	sampled = append(sampled, n-1)
	return sampled
}

func numericX(raw any, fallbackIdx int) float64 {
	switch v := raw.(type) {
	case int:
		return float64(v)
	case int32:
		return float64(v)
	case int64:
		return float64(v)
	case float32:
		if !math.IsNaN(float64(v)) && !math.IsInf(float64(v), 0) {
			return float64(v)
		}
	case float64:
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			return v
		}
	case string:
		if parsed, err := strconv.ParseFloat(v, 64); err == nil && !math.IsNaN(parsed) && !math.IsInf(parsed, 0) {
			return parsed
		}
	}
	return float64(fallbackIdx)
}

func mapKeysSorted(m map[int]struct{}) []int {
	keys := make([]int, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	return keys
}

func pickSortedPoints(points []ChartPoint, indices []int, maxPoints int) []ChartPoint {
	if len(indices) > maxPoints {
		indices = indices[:maxPoints]
	}
	out := make([]ChartPoint, 0, len(indices))
	for _, idx := range indices {
		out = append(out, points[idx])
	}
	return out
}

func trimToCapPreserving(indices []int, mandatory map[int]struct{}, capN int) []int {
	if len(indices) <= capN {
		return indices
	}
	kept := make([]int, 0, capN)
	optional := make([]int, 0, len(indices))
	for _, idx := range indices {
		if _, req := mandatory[idx]; req {
			kept = append(kept, idx)
		} else {
			optional = append(optional, idx)
		}
	}
	rem := capN - len(kept)
	if rem > 0 && len(optional) > 0 {
		step := float64(len(optional)) / float64(rem)
		for i := 0; i < rem; i++ {
			pos := int(math.Floor(float64(i) * step))
			if pos >= len(optional) {
				pos = len(optional) - 1
			}
			kept = append(kept, optional[pos])
		}
	}
	sort.Ints(kept)
	if len(kept) > capN {
		kept = kept[:capN]
	}
	return kept
}
