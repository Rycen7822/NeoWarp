package dataview

import (
	"database/sql"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite"

	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative/chart"
	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	// MaxDelimitedBytes caps accepted CSV/TSV text size.
	MaxDelimitedBytes = 4 * 1024 * 1024
	// DefaultMaxTabularRows caps parsed CSV/TSV rows when caller passes <= 0.
	DefaultMaxTabularRows = 500
	// MaxTabularRowsCap is the hard ceiling for parsed CSV/TSV rows.
	MaxTabularRowsCap = 5000
	// DefaultSQLiteRowLimit caps inspected SQLite rows when caller passes <= 0.
	DefaultSQLiteRowLimit = 200
	// MaxSQLiteRowLimit is the hard ceiling for read-only SQLite inspection rows.
	MaxSQLiteRowLimit = 2000

	defaultTabularPageSize = 25
	maxAutoChartSeries     = 6
	maxAutoChartPoints     = 60
)

var (
	// ErrEmptyTabularData reports empty CSV/TSV input with no header row.
	ErrEmptyTabularData = errors.New("dataview: empty delimited tabular data")
	// ErrTabularTooLarge reports CSV/TSV input exceeding MaxDelimitedBytes.
	ErrTabularTooLarge = errors.New("dataview: delimited data exceeds max byte budget")
	// ErrInvalidSQLitePath reports a missing, unreadable, or directory SQLite path.
	ErrInvalidSQLitePath = errors.New("dataview: invalid sqlite database path")
	// ErrSQLiteTableNotFound reports a requested SQLite table not present in sqlite_master.
	ErrSQLiteTableNotFound = errors.New("dataview: sqlite table not found")
)

// TabularData holds parsed columns and rows from CSV, TSV, or SQLite sources.
type TabularData struct {
	Delimiter rune
	Headers   []string
	Rows      [][]string
	TotalRows int
	Truncated bool
}

// SQLiteColumn describes one column returned by PRAGMA table_info.
type SQLiteColumn struct {
	Name       string
	Type       string
	NotNull    bool
	PrimaryKey bool
}

// SQLiteSnapshot holds the read-only table catalog, active schema, and bounded
// row preview of a SQLite database file.
type SQLiteSnapshot struct {
	Path        string
	Tables      []string
	ActiveTable string
	Schema      []SQLiteColumn
	Data        *TabularData
}

// ParseDelimited auto-detects CSV/TSV/semicolon delimiter and parses raw into
// a bounded TabularData snapshot following RFC 4180 quoting rules.
func ParseDelimited(raw string, maxRows int) (*TabularData, error) {
	cleaned := strings.TrimPrefix(raw, "\uFEFF")
	if strings.TrimSpace(cleaned) == "" {
		return nil, ErrEmptyTabularData
	}
	if len(raw) > MaxDelimitedBytes {
		return nil, fmt.Errorf("%w (%d > %d)", ErrTabularTooLarge, len(raw), MaxDelimitedBytes)
	}
	if maxRows <= 0 {
		maxRows = DefaultMaxTabularRows
	}
	if maxRows > MaxTabularRowsCap {
		maxRows = MaxTabularRowsCap
	}

	delim := detectDelimiter(cleaned)
	reader := csv.NewReader(strings.NewReader(cleaned))
	reader.Comma = delim
	reader.FieldsPerRecord = -1
	reader.LazyQuotes = true

	var headers []string
	var rows [][]string
	totalRows := 0
	truncated := false

	for {
		rec, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("dataview: parse delimited: %w", err)
		}
		if len(headers) == 0 {
			if isAllBlankRecord(rec) {
				continue
			}
			headers = make([]string, len(rec))
			for i, h := range rec {
				h = strings.TrimSpace(h)
				if h == "" {
					h = fmt.Sprintf("col_%d", i+1)
				}
				headers[i] = h
			}
			continue
		}
		if isAllBlankRecord(rec) {
			continue
		}
		totalRows++
		if len(rows) >= maxRows {
			truncated = true
			continue
		}
		if len(rec) > len(headers) {
			for k := len(headers); k < len(rec); k++ {
				headers = append(headers, fmt.Sprintf("col_%d", k+1))
			}
		}
		row := make([]string, len(headers))
		for i := range rec {
			row[i] = strings.TrimSpace(rec[i])
		}
		rows = append(rows, row)
	}

	if len(headers) == 0 {
		return nil, ErrEmptyTabularData
	}
	for i := range rows {
		if len(rows[i]) < len(headers) {
			padded := make([]string, len(headers))
			copy(padded, rows[i])
			rows[i] = padded
		}
	}

	return &TabularData{
		Delimiter: delim,
		Headers:   headers,
		Rows:      rows,
		TotalRows: totalRows,
		Truncated: truncated,
	}, nil
}

func detectDelimiter(raw string) rune {
	lines := make([]string, 0, 6)
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		lines = append(lines, trimmed)
		if len(lines) >= 6 {
			break
		}
	}
	if len(lines) == 0 {
		return ','
	}
	candidates := []rune{'\t', ',', ';'}
	bestDelim := ','
	bestScore := -1
	for _, cand := range candidates {
		counts := make([]int, len(lines))
		for i, line := range lines {
			counts[i] = countUnquotedRune(line, cand)
		}
		if counts[0] == 0 {
			continue
		}
		consistent := 0
		for _, c := range counts {
			if c == counts[0] {
				consistent++
			}
		}
		score := consistent*100 + counts[0]
		if cand == '\t' {
			score += 5
		}
		if score > bestScore {
			bestScore = score
			bestDelim = cand
		}
	}
	return bestDelim
}

func countUnquotedRune(line string, target rune) int {
	inQuotes := false
	count := 0
	for _, r := range line {
		if r == '"' {
			inQuotes = !inQuotes
			continue
		}
		if !inQuotes && r == target {
			count++
		}
	}
	return count
}

func isAllBlankRecord(rec []string) bool {
	for _, cell := range rec {
		if strings.TrimSpace(cell) != "" {
			return false
		}
	}
	return true
}

// InferAutoChartSpec inspects data to locate a date/ISO or categorical label
// column alongside numeric columns and returns a ready-to-render Line or Bar
// chart.ChartSpec.
func InferAutoChartSpec(title string, data *TabularData) (chart.ChartSpec, bool) {
	if data == nil || len(data.Headers) < 2 || len(data.Rows) < 2 {
		return chart.ChartSpec{}, false
	}
	colCount := len(data.Headers)
	sampleN := min(len(data.Rows), 200)

	isNumeric := make([]bool, colCount)
	isDate := make([]bool, colCount)
	for c := 0; c < colCount; c++ {
		nonEmpty := 0
		numHits := 0
		dateHits := 0
		for r := 0; r < sampleN; r++ {
			if c >= len(data.Rows[r]) {
				continue
			}
			val := strings.TrimSpace(data.Rows[r][c])
			if val == "" {
				continue
			}
			nonEmpty++
			if _, ok := parseNumericCell(val); ok {
				numHits++
			}
			if isDateLikeCell(val) {
				dateHits++
			}
		}
		if nonEmpty == 0 {
			continue
		}
		if float64(dateHits)/float64(nonEmpty) >= 0.75 {
			isDate[c] = true
		} else if float64(numHits)/float64(nonEmpty) >= 0.75 {
			isNumeric[c] = true
		}
	}

	xCol := -1
	kind := chart.SeriesBar
	for c := 0; c < colCount; c++ {
		if isDate[c] {
			xCol = c
			kind = chart.SeriesLine
			break
		}
	}
	if xCol < 0 {
		for c := 0; c < colCount; c++ {
			if !isNumeric[c] {
				xCol = c
				kind = chart.SeriesBar
				break
			}
		}
	}
	if xCol < 0 {
		xCol = 0
		kind = chart.SeriesLine
	}

	yCols := make([]int, 0, maxAutoChartSeries)
	for c := 0; c < colCount && len(yCols) < maxAutoChartSeries; c++ {
		if c == xCol || !isNumeric[c] {
			continue
		}
		yCols = append(yCols, c)
	}
	if len(yCols) == 0 {
		return chart.ChartSpec{}, false
	}

	pointCount := min(len(data.Rows), maxAutoChartPoints)
	categories := make([]string, pointCount)
	for r := 0; r < pointCount; r++ {
		if xCol < len(data.Rows[r]) {
			categories[r] = strings.TrimSpace(data.Rows[r][xCol])
		}
		if categories[r] == "" {
			categories[r] = fmt.Sprintf("#%d", r+1)
		}
	}

	series := make([]chart.ChartSeries, 0, len(yCols))
	for _, yc := range yCols {
		pts := make([]chart.ChartPoint, 0, pointCount)
		validPts := 0
		for r := 0; r < pointCount; r++ {
			var rawCell string
			if yc < len(data.Rows[r]) {
				rawCell = data.Rows[r][yc]
			}
			if v, ok := parseNumericCell(rawCell); ok {
				val := v
				pts = append(pts, chart.ChartPoint{
					X:     float64(r),
					Y:     &val,
					Label: categories[r],
				})
				validPts++
			} else {
				pts = append(pts, chart.ChartPoint{
					X:         float64(r),
					NonFinite: true,
					Label:     categories[r],
				})
			}
		}
		if validPts == 0 {
			continue
		}
		series = append(series, chart.ChartSeries{
			ID:     fmt.Sprintf("col_%d", yc),
			Label:  data.Headers[yc],
			Kind:   kind,
			Points: pts,
		})
	}
	if len(series) == 0 {
		return chart.ChartSpec{}, false
	}

	chartTitle := strings.TrimSpace(title)
	if chartTitle == "" {
		chartTitle = "Auto Chart"
	}
	yLabel := data.Headers[yCols[0]]
	if len(yCols) > 1 {
		yLabel = "Value"
	}
	spec := chart.ChartSpec{
		ID:    "dataview-auto-chart",
		Title: chartTitle,
		XAxis: chart.AxisSpec{
			Label:      data.Headers[xCol],
			Scale:      chart.AxisLinear,
			Categories: categories,
		},
		YAxis: chart.AxisSpec{
			Label: yLabel,
			Scale: chart.AxisLinear,
		},
		Series:          series,
		HideAxisSummary: true,
	}
	if err := spec.Validate(); err != nil {
		return chart.ChartSpec{}, false
	}
	return spec, true
}

func parseNumericCell(raw string) (float64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	s = strings.TrimPrefix(s, "$")
	s = strings.TrimPrefix(s, "€")
	s = strings.TrimPrefix(s, "¥")
	s = strings.TrimPrefix(s, "£")
	s = strings.TrimSuffix(s, "%")
	s = strings.ReplaceAll(s, ",", "")
	s = strings.TrimSpace(s)
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}

func isDateLikeCell(raw string) bool {
	s := strings.TrimSpace(raw)
	if len(s) < 7 || len(s) > 35 {
		return false
	}
	for _, layout := range []string{
		time.RFC3339,
		"2006-01-02 15:04:05",
		"2006-01-02",
		"2006/01/02",
		"2006-01",
		"01/02/2006",
	} {
		if _, err := time.Parse(layout, s); err == nil {
			return true
		}
	}
	return false
}

// InspectSQLite opens dbPath strictly read-only (mode=ro, PRAGMA query_only=ON)
// using modernc.org/sqlite, lists user tables/views, inspects schema, and reads
// up to limit rows from table (defaulting to the first table).
func InspectSQLite(dbPath string, table string, limit int) (*SQLiteSnapshot, error) {
	trimmed := strings.TrimSpace(dbPath)
	if trimmed == "" {
		return nil, ErrInvalidSQLitePath
	}
	absPath, err := filepath.Abs(trimmed)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidSQLitePath, err)
	}
	info, err := os.Stat(absPath)
	if err != nil || info.IsDir() {
		return nil, fmt.Errorf("%w: %s", ErrInvalidSQLitePath, absPath)
	}
	if limit <= 0 {
		limit = DefaultSQLiteRowLimit
	}
	if limit > MaxSQLiteRowLimit {
		limit = MaxSQLiteRowLimit
	}

	dsn := buildReadOnlySQLiteURI(absPath)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("dataview: open sqlite: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	if _, err := db.Exec("PRAGMA query_only = ON;"); err != nil {
		return nil, fmt.Errorf("dataview: enforce query_only: %w", err)
	}

	tables, err := listSQLiteTables(db)
	if err != nil {
		return nil, err
	}

	snap := &SQLiteSnapshot{
		Path:   absPath,
		Tables: tables,
	}
	if len(tables) == 0 {
		return snap, nil
	}

	active := strings.TrimSpace(table)
	if active == "" {
		active = tables[0]
	} else {
		found := false
		for _, candidate := range tables {
			if candidate == active {
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("%w: %q", ErrSQLiteTableNotFound, active)
		}
	}
	snap.ActiveTable = active

	schema, err := querySQLiteSchema(db, active)
	if err != nil {
		return nil, err
	}
	snap.Schema = schema

	data, err := querySQLiteTableRows(db, active, limit)
	if err != nil {
		return nil, err
	}
	snap.Data = data
	return snap, nil
}

func buildReadOnlySQLiteURI(absPath string) string {
	slashPath := filepath.ToSlash(absPath)
	if !strings.HasPrefix(slashPath, "/") {
		slashPath = "/" + slashPath
	}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", "query_only(ON)")
	q.Add("_pragma", "busy_timeout(3000)")
	u := url.URL{
		Scheme:   "file",
		Path:     slashPath,
		RawQuery: q.Encode(),
	}
	return u.String()
}

func quoteSQLiteIdent(ident string) string {
	return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"`
}

func listSQLiteTables(db *sql.DB) ([]string, error) {
	rows, err := db.Query(
		"SELECT name FROM sqlite_master WHERE type IN ('table','view') AND name NOT LIKE 'sqlite_%' ORDER BY name ASC",
	)
	if err != nil {
		return nil, fmt.Errorf("dataview: list sqlite tables: %w", err)
	}
	defer rows.Close()

	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		tables = append(tables, name)
	}
	return tables, rows.Err()
}

func querySQLiteSchema(db *sql.DB, table string) ([]SQLiteColumn, error) {
	rows, err := db.Query("PRAGMA table_info(" + quoteSQLiteIdent(table) + ")")
	if err != nil {
		return nil, fmt.Errorf("dataview: query sqlite schema: %w", err)
	}
	defer rows.Close()

	var cols []SQLiteColumn
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols = append(cols, SQLiteColumn{
			Name:       name,
			Type:       colType,
			NotNull:    notNull != 0,
			PrimaryKey: pk != 0,
		})
	}
	return cols, rows.Err()
}

func querySQLiteTableRows(db *sql.DB, table string, limit int) (*TabularData, error) {
	quoted := quoteSQLiteIdent(table)
	var totalRows int
	if err := db.QueryRow("SELECT COUNT(*) FROM " + quoted).Scan(&totalRows); err != nil {
		return nil, fmt.Errorf("dataview: count rows: %w", err)
	}

	rows, err := db.Query("SELECT * FROM "+quoted+" LIMIT ?", limit)
	if err != nil {
		return nil, fmt.Errorf("dataview: select rows: %w", err)
	}
	defer rows.Close()

	headers, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	outRows := make([][]string, 0, min(totalRows, limit))
	rawVals := make([]any, len(headers))
	scanPtrs := make([]any, len(headers))
	for i := range rawVals {
		scanPtrs[i] = &rawVals[i]
	}

	for rows.Next() {
		if err := rows.Scan(scanPtrs...); err != nil {
			return nil, err
		}
		row := make([]string, len(headers))
		for i, v := range rawVals {
			row[i] = formatSQLiteCell(v)
		}
		outRows = append(outRows, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	return &TabularData{
		Delimiter: ',',
		Headers:   headers,
		Rows:      outRows,
		TotalRows: totalRows,
		Truncated: totalRows > len(outRows),
	}, nil
}

func formatSQLiteCell(v any) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case []byte:
		if utf8.Valid(x) {
			return string(x)
		}
		return fmt.Sprintf("<blob %dB>", len(x))
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case bool:
		if x {
			return "true"
		}
		return "false"
	case time.Time:
		return x.Format(time.RFC3339)
	default:
		return fmt.Sprint(x)
	}
}

// TabularLabels customizes user-facing labels for TabularView.
type TabularLabels struct {
	Title             string
	SearchPlaceholder string
	RowsFmt           string
	AutoChart         string
	TableMode         string
	ExportCSV         string
	Empty             string
	Prev              string
	Next              string
}

// TabularProps configures a sortable, searchable native table view with
// optional automatic chart toggle and CSV export callback.
type TabularProps struct {
	Tokens        kit.Tokens
	Title         string
	Data          *TabularData
	Label         string
	PageSize      int
	ShowAutoChart bool
	Labels        TabularLabels
	OnExportCSV   func(csvText string)
}

func resolveTabularLabels(in TabularLabels) TabularLabels {
	if strings.TrimSpace(in.Title) == "" {
		in.Title = "Table"
	}
	if strings.TrimSpace(in.SearchPlaceholder) == "" {
		in.SearchPlaceholder = "Filter rows..."
	}
	if strings.TrimSpace(in.RowsFmt) == "" {
		in.RowsFmt = "%d rows · %d cols"
	}
	if strings.TrimSpace(in.AutoChart) == "" {
		in.AutoChart = "Auto Chart"
	}
	if strings.TrimSpace(in.TableMode) == "" {
		in.TableMode = "Table"
	}
	if strings.TrimSpace(in.ExportCSV) == "" {
		in.ExportCSV = "Export CSV"
	}
	if strings.TrimSpace(in.Empty) == "" {
		in.Empty = "No matching rows."
	}
	if strings.TrimSpace(in.Prev) == "" {
		in.Prev = "Prev"
	}
	if strings.TrimSpace(in.Next) == "" {
		in.Next = "Next"
	}
	return in
}

// TabularView renders a sortable, searchable, paginated native MyGo table for
// TabularData with optional one-click Auto Chart visualization.
func TabularView(props TabularProps) ui.Element {
	t := kit.ResolveTokensOrDefault(props.Tokens)
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	labels := resolveTabularLabels(props.Labels)
	cardBg, innerBg := cardSurfaceColors(p)

	title := strings.TrimSpace(props.Title)
	if title == "" {
		title = labels.Title
	}
	rootLabel := strings.TrimSpace(props.Label)
	if rootLabel == "" {
		rootLabel = title
	}
	pageSize := props.PageSize
	if pageSize <= 0 {
		pageSize = defaultTabularPageSize
	}

	data := props.Data
	autoSpec, canChart := chart.ChartSpec{}, false
	if props.ShowAutoChart && data != nil {
		autoSpec, canChart = InferAutoChartSpec(title, data)
	}

	query := ui.NewSignal("")
	sortCol := ui.NewSignal(-1)
	sortDir := ui.NewSignal(0)
	page := ui.NewSignal(0)
	chartMode := ui.NewSignal(false)

	var chartState *chart.ChartState
	ui.OnCleanup(func() {
		if chartState != nil {
			chartState.Close()
		}
	})

	root := ui.Column().Label(rootLabel).Style(
		s.Width(s.Fill),
		s.Gap(8),
		s.Padding(12),
		s.Radius(kit.RadiusMD),
		s.Background(kit.Color(cardBg)),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline)),
	)

	root.Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Wrap(true),
			s.Gap(6),
		).Children(func() {
			ui.Text(title).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextMain)),
			)
			if data != nil {
				kit.Badge(kit.BadgeProps{
					Tokens:  t,
					Text:    fmt.Sprintf(labels.RowsFmt, len(data.Rows), len(data.Headers)),
					Tone:    kit.BadgeNeutral,
					Tabular: true,
				})
			}
			ui.Box().Style(s.Grow(1), s.MinWidth(0))

			if data != nil && len(data.Rows) > 0 {
				ui.TextInput(query).Placeholder(labels.SearchPlaceholder).Label(labels.SearchPlaceholder).
					OnChange(func() {
						page.Set(0)
					}).Style(
					s.Width(168),
					s.MinHeight(kit.ControlHeightCompact),
					s.Padding(4, 8),
					s.Radius(kit.RadiusSM),
					s.Background(kit.Color(innerBg)),
					s.BorderWidth(sep),
					s.BorderColor(kit.Color(p.Outline)),
					s.TextColor(kit.Color(p.TextMain)),
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
				)
			}

			if canChart {
				ui.Dynamic(func() {
					showing := chartMode.Get()
					btnText := labels.AutoChart
					if showing {
						btnText = labels.TableMode
					}
					kit.Button(kit.ButtonProps{
						Tokens:  t,
						Text:    btnText,
						Label:   btnText,
						Variant: kit.ButtonSecondary,
						Compact: true,
						OnClick: func() {
							if !chartMode.Peek() && chartState == nil {
								st := chart.NewChartState(t)
								_ = st.SetSpec(autoSpec, chart.LayoutOptions{})
								chartState = st
							}
							chartMode.Set(!chartMode.Peek())
						},
					})
				})
			}

			if props.OnExportCSV != nil && data != nil {
				kit.Button(kit.ButtonProps{
					Tokens:  t,
					Text:    labels.ExportCSV,
					Label:   labels.ExportCSV,
					Icon:    icons.Download,
					Variant: kit.ButtonGhost,
					Compact: true,
					OnClick: func() { props.OnExportCSV(ExportTabularCSV(data)) },
				})
			}
		})

		if data == nil || len(data.Headers) == 0 {
			ui.Text(labels.Empty).Style(
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(p.TextSub)),
			)
			return
		}

		ui.Show(chartMode, func() {
			if chartState != nil {
				chart.View(chart.Props{State: chartState, Label: title + " Auto Chart"})
			}
		}, func() {
			ui.Dynamic(func() {
				q := strings.ToLower(strings.TrimSpace(query.Get()))
				sc := sortCol.Get()
				sd := sortDir.Get()
				curPage := page.Get()

				filtered := filterAndSortRows(data.Rows, q, sc, sd)
				totalPages := max((len(filtered)+pageSize-1)/pageSize, 1)
				if curPage >= totalPages {
					curPage = totalPages - 1
				}
				if curPage < 0 {
					curPage = 0
				}
				start := curPage * pageSize
				end := min(start+pageSize, len(filtered))

				renderTabularGrid(t, innerBg, data.Headers, filtered[start:end], sc, sd, labels.Empty, func(colIdx int) {
					if sortCol.Peek() != colIdx {
						sortCol.Set(colIdx)
						sortDir.Set(1)
					} else if sortDir.Peek() == 1 {
						sortDir.Set(-1)
					} else {
						sortCol.Set(-1)
						sortDir.Set(0)
					}
					page.Set(0)
				})

				if totalPages > 1 {
					ui.Row().Style(
						s.Width(s.Fill),
						s.Align(s.Center),
						s.Justify(s.End),
						s.Gap(8),
					).Children(func() {
						kit.Button(kit.ButtonProps{
							Tokens:   t,
							Text:     labels.Prev,
							Label:    labels.Prev,
							Variant:  kit.ButtonGhost,
							Compact:  true,
							Disabled: curPage <= 0,
							OnClick:  func() { page.Set(max(page.Peek()-1, 0)) },
						})
						pageLabel := fmt.Sprintf("%d / %d", curPage+1, totalPages)
						kit.TabularText(
							pageLabel,
							kit.MonoMicroAttrs(t, pageLabel),
							s.TextColor(kit.Color(p.TextSub)),
						)
						kit.Button(kit.ButtonProps{
							Tokens:   t,
							Text:     labels.Next,
							Label:    labels.Next,
							Variant:  kit.ButtonGhost,
							Compact:  true,
							Disabled: curPage >= totalPages-1,
							OnClick:  func() { page.Set(min(page.Peek()+1, totalPages-1)) },
						})
					})
				}
			})
		})
	})

	return root
}

func filterAndSortRows(rows [][]string, lowerQuery string, sortCol, sortDir int) [][]string {
	out := make([][]string, 0, len(rows))
	for _, row := range rows {
		if lowerQuery != "" && !rowMatchesQuery(row, lowerQuery) {
			continue
		}
		out = append(out, row)
	}
	if sortCol >= 0 && sortDir != 0 {
		sort.SliceStable(out, func(i, j int) bool {
			a, b := "", ""
			if sortCol < len(out[i]) {
				a = out[i][sortCol]
			}
			if sortCol < len(out[j]) {
				b = out[j][sortCol]
			}
			cmp := compareTabularCells(a, b)
			if sortDir < 0 {
				return cmp > 0
			}
			return cmp < 0
		})
	}
	return out
}

func rowMatchesQuery(row []string, lowerQuery string) bool {
	for _, cell := range row {
		if strings.Contains(strings.ToLower(cell), lowerQuery) {
			return true
		}
	}
	return false
}

func compareTabularCells(a, b string) int {
	na, okA := parseNumericCell(a)
	nb, okB := parseNumericCell(b)
	if okA && okB {
		if na < nb {
			return -1
		}
		if na > nb {
			return 1
		}
		return 0
	}
	return strings.Compare(strings.ToLower(a), strings.ToLower(b))
}

func renderTabularGrid(
	t kit.Tokens,
	innerBg theme.RGBA,
	headers []string,
	rows [][]string,
	sortCol, sortDir int,
	emptyLabel string,
	onHeaderClick func(colIdx int),
) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	colW := float32(132)
	if len(headers) <= 4 {
		colW = 160
	}

	ui.Box().Style(
		s.Width(s.Fill),
		s.Overflow(s.ScrollX),
		s.Radius(kit.RadiusMD),
		s.Background(kit.Color(innerBg)),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		ui.Column().Style(s.MinWidth(s.Fill)).Children(func() {
			ui.Row().Style(
				s.MinWidth(s.Fill),
				s.Background(kit.Color(p.Surface2)),
				s.BorderWidth(0, 0, sep, 0),
				s.BorderColor(kit.Color(p.Outline)),
			).Children(func() {
				for idx, h := range headers {
					colIdx := idx
					caption := h
					if sortCol == colIdx {
						if sortDir > 0 {
							caption += " ↑"
						} else if sortDir < 0 {
							caption += " ↓"
						}
					}
					cell := ui.Row().Role(ui.RoleButton).Label("Sort "+h).Focusable().
						OnClick(func() { onHeaderClick(colIdx) }).Style(
						s.Width(colW),
						s.NoShrink(true),
						s.Padding(6, 8),
						s.Cursor(s.CursorPointer),
					)
					cell.Children(func() {
						ui.Text(caption).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.FontWeight(s.Semibold),
							s.TextColor(kit.Color(p.TextMain)),
							s.NoWrap(true),
						)
					})
				}
			})

			if len(rows) == 0 {
				ui.Box().Style(s.Padding(12)).Children(func() {
					ui.Text(emptyLabel).Style(
						kit.ApplyUIFont(t.UIFont),
						s.TextColor(kit.Color(p.TextSub)),
					)
				})
				return
			}

			for rIdx, row := range rows {
				rowBg := s.Transparent
				if rIdx%2 == 1 {
					rowBg = kit.Color(p.Surface1)
				}
				ui.Row().Style(
					s.MinWidth(s.Fill),
					s.Background(rowBg),
					s.BorderWidth(0, 0, sep, 0),
					s.BorderColor(kit.Color(p.Outline).Alpha(0.45)),
				).Children(func() {
					for cIdx := range headers {
						val := ""
						if cIdx < len(row) {
							val = row[cIdx]
						}
						ui.Box().Style(s.Width(colW), s.NoShrink(true), s.Padding(5, 8)).Children(func() {
							ui.Text(val).Style(
								kit.ApplyUIFont(t.UIFont),
								s.FontSize(kit.CompactFontSize(t.UIFont)),
								s.TextColor(kit.Color(p.TextMain)),
							)
						})
					}
				})
			}
		})
	})
}

// SQLiteProps configures SQLiteView for a read-only SQLiteSnapshot.
type SQLiteProps struct {
	Tokens        kit.Tokens
	Snapshot      *SQLiteSnapshot
	Title         string
	Label         string
	OnSelectTable func(table string)
	OnExportCSV   func(csvText string)
}

// SQLiteView renders a read-only SQLite browser showing available tables,
// active table schema badges, and an interactive TabularView with Auto Chart.
func SQLiteView(props SQLiteProps) ui.Element {
	t := kit.ResolveTokensOrDefault(props.Tokens)
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	cardBg, _ := cardSurfaceColors(p)

	snap := props.Snapshot
	title := strings.TrimSpace(props.Title)
	if title == "" {
		if snap != nil && snap.Path != "" {
			title = filepath.Base(snap.Path)
		} else {
			title = "SQLite Inspector"
		}
	}
	rootLabel := strings.TrimSpace(props.Label)
	if rootLabel == "" {
		rootLabel = title
	}

	root := ui.Column().Label(rootLabel).Style(
		s.Width(s.Fill),
		s.Gap(8),
		s.Padding(12),
		s.Radius(kit.RadiusMD),
		s.Background(kit.Color(cardBg)),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline)),
	)

	root.Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Wrap(true), s.Gap(6)).Children(func() {
			ui.Text(title).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextMain)),
			)
			kit.Badge(kit.BadgeProps{
				Tokens: t,
				Text:   "SQLite · Read-Only",
				Tone:   kit.BadgeAccent,
			})
		})

		if snap == nil || len(snap.Tables) == 0 {
			ui.Text("No user tables found.").Style(
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(p.TextSub)),
			)
			return
		}

		ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(6)).Children(func() {
			for _, tbl := range snap.Tables {
				name := tbl
				variant := kit.ButtonGhost
				if name == snap.ActiveTable {
					variant = kit.ButtonSecondary
				}
				kit.Button(kit.ButtonProps{
					Tokens:  t,
					Text:    name,
					Label:   "Table " + name,
					Variant: variant,
					Compact: true,
					OnClick: func() {
						if props.OnSelectTable != nil {
							props.OnSelectTable(name)
						}
					},
				})
			}
		})

		if len(snap.Schema) > 0 {
			ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(4)).Children(func() {
				for _, col := range snap.Schema {
					desc := col.Name
					if col.Type != "" {
						desc += " " + col.Type
					}
					if col.PrimaryKey {
						desc += " PK"
					}
					kit.Badge(kit.BadgeProps{
						Tokens: t,
						Text:   desc,
						Tone:   kit.BadgeMuted,
					})
				}
			})
		}

		if snap.Data != nil {
			TabularView(TabularProps{
				Tokens:        t,
				Title:         snap.ActiveTable,
				Data:          snap.Data,
				ShowAutoChart: true,
				OnExportCSV:   props.OnExportCSV,
			})
		}
	})

	return root
}
