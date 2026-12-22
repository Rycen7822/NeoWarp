package dataview

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"image/color"
	"strconv"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative/chart"
	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative/svgview"
	"github.com/egoist/mygo/ui"
)

// ExportTabularCSV serializes data into an RFC 4180 CSV string.
func ExportTabularCSV(data *TabularData) string {
	if data == nil || len(data.Headers) == 0 {
		return ""
	}
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	_ = w.Write(data.Headers)
	for _, row := range data.Rows {
		record := make([]string, len(data.Headers))
		copy(record, row)
		_ = w.Write(record)
	}
	w.Flush()
	return buf.String()
}

// ExportTabularMarkdown serializes data into a GitHub Flavored Markdown table,
// right-aligning columns whose values are predominantly numeric.
func ExportTabularMarkdown(data *TabularData) string {
	if data == nil || len(data.Headers) == 0 {
		return ""
	}
	colCount := len(data.Headers)
	numeric := make([]bool, colCount)
	for c := 0; c < colCount; c++ {
		nonEmpty, hits := 0, 0
		for _, row := range data.Rows {
			if c >= len(row) {
				continue
			}
			v := strings.TrimSpace(row[c])
			if v == "" {
				continue
			}
			nonEmpty++
			if _, ok := parseNumericCell(v); ok {
				hits++
			}
		}
		if nonEmpty > 0 && float64(hits)/float64(nonEmpty) >= 0.75 {
			numeric[c] = true
		}
	}

	var b strings.Builder
	writeMDRow(&b, data.Headers, colCount)
	b.WriteString("|")
	for c := 0; c < colCount; c++ {
		if numeric[c] {
			b.WriteString(" ---: |")
		} else {
			b.WriteString(" --- |")
		}
	}
	b.WriteByte('\n')
	for _, row := range data.Rows {
		writeMDRow(&b, row, colCount)
	}
	return b.String()
}

func writeMDRow(b *strings.Builder, cells []string, colCount int) {
	b.WriteByte('|')
	for c := 0; c < colCount; c++ {
		val := ""
		if c < len(cells) {
			val = escapeMDCell(cells[c])
		}
		b.WriteByte(' ')
		b.WriteString(val)
		b.WriteString(" |")
	}
	b.WriteByte('\n')
}

func escapeMDCell(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "|", `\|`)
	return strings.TrimSpace(s)
}

// ExportChartCSV exports a chart.ChartSpec into RFC 4180 CSV across standard
// series, heatmap, range/gantt, box-whisker distribution, and status timelines.
func ExportChartCSV(spec chart.ChartSpec) string {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)

	if len(spec.HeatCells) > 0 {
		_ = w.Write([]string{"row", "col", "label", "value"})
		for _, cell := range spec.HeatCells {
			val := ""
			if cell.Value != nil {
				val = strconv.FormatFloat(*cell.Value, 'g', -1, 64)
			}
			_ = w.Write([]string{strconv.Itoa(cell.Row), strconv.Itoa(cell.Col), cell.Label, val})
		}
		w.Flush()
		return buf.String()
	}

	if len(spec.Series) == 0 {
		return ""
	}

	firstKind := spec.Series[0].Kind
	switch firstKind {
	case chart.SeriesGantt, chart.SeriesDumbbell:
		_ = w.Write([]string{"series", "label", "start", "end", "progress"})
		for _, ser := range spec.Series {
			for _, pt := range ser.Points {
				start, end, prog := "", "", ""
				if pt.Range != nil {
					start = strconv.FormatFloat(pt.Range.Start, 'g', -1, 64)
					end = strconv.FormatFloat(pt.Range.End, 'g', -1, 64)
				}
				if pt.Progress != nil {
					prog = strconv.FormatFloat(*pt.Progress, 'g', -1, 64)
				}
				_ = w.Write([]string{ser.Label, pt.Label, start, end, prog})
			}
		}
		w.Flush()
		return buf.String()

	case chart.SeriesDistribution:
		_ = w.Write([]string{"series", "label", "min", "q1", "median", "q3", "max"})
		for _, ser := range spec.Series {
			for _, pt := range ser.Points {
				if pt.Box == nil {
					continue
				}
				_ = w.Write([]string{
					ser.Label,
					pt.Label,
					strconv.FormatFloat(pt.Box.Min, 'g', -1, 64),
					strconv.FormatFloat(pt.Box.Q1, 'g', -1, 64),
					strconv.FormatFloat(pt.Box.Median, 'g', -1, 64),
					strconv.FormatFloat(pt.Box.Q3, 'g', -1, 64),
					strconv.FormatFloat(pt.Box.Max, 'g', -1, 64),
				})
			}
		}
		w.Flush()
		return buf.String()

	case chart.SeriesStatusTimeline:
		_ = w.Write([]string{"series", "label", "state"})
		for _, ser := range spec.Series {
			for _, pt := range ser.Points {
				_ = w.Write([]string{ser.Label, pt.Label, pt.State})
			}
		}
		w.Flush()
		return buf.String()
	}

	xHeader := strings.TrimSpace(spec.XAxis.Label)
	if xHeader == "" {
		xHeader = "label"
	}
	headers := make([]string, 0, len(spec.Series)+1)
	headers = append(headers, xHeader)
	maxPts := 0
	for i, ser := range spec.Series {
		name := strings.TrimSpace(ser.Label)
		if name == "" {
			name = fmt.Sprintf("series_%d", i+1)
		}
		headers = append(headers, name)
		if len(ser.Points) > maxPts {
			maxPts = len(ser.Points)
		}
	}
	_ = w.Write(headers)

	for r := 0; r < maxPts; r++ {
		rec := make([]string, len(spec.Series)+1)
		if r < len(spec.XAxis.Categories) && spec.XAxis.Categories[r] != "" {
			rec[0] = spec.XAxis.Categories[r]
		} else if r < len(spec.Series[0].Points) {
			pt := spec.Series[0].Points[r]
			if pt.Label != "" {
				rec[0] = pt.Label
			} else {
				rec[0] = strconv.FormatFloat(pt.X, 'g', -1, 64)
			}
		}
		for sIdx, ser := range spec.Series {
			if r >= len(ser.Points) {
				continue
			}
			pt := ser.Points[r]
			if pt.NonFinite || pt.Y == nil {
				continue
			}
			rec[sIdx+1] = strconv.FormatFloat(*pt.Y, 'g', -1, 64)
		}
		_ = w.Write(rec)
	}
	w.Flush()
	return buf.String()
}

// ExportSVGBytes sanitizes raw SVG XML and verifies MyGo parseability before
// returning canonical UTF-8 SVG bytes.
func ExportSVGBytes(raw string) ([]byte, error) {
	res, err := svgview.SanitizeSVG(raw)
	if err != nil {
		return nil, err
	}
	data := []byte(res.Sanitized)
	if _, err := ui.ParseSVG(data); err != nil {
		return nil, err
	}
	return data, nil
}

// ExportSVGPNG sanitizes, parses, and rasterizes raw SVG markup into bounded 2x
// PNG bytes using fg for currentColor.
func ExportSVGPNG(raw string, fg color.Color) ([]byte, error) {
	prep := svgview.ParseAndPrepare(raw)
	if prep.ParseErr != nil {
		return nil, prep.ParseErr
	}
	if prep.Doc == nil {
		return nil, errors.New("dataview: svg document unavailable")
	}
	pngBytes, _, _ := svgview.RenderPNGForLightbox(prep.Doc, fg)
	if len(pngBytes) == 0 {
		return nil, errors.New("dataview: png rasterization produced empty output")
	}
	return pngBytes, nil
}
