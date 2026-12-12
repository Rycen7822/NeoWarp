package declarative

import (
	"fmt"

	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
)

// ClampedPage holds normalized, bounded pagination window metrics for a Table
// view so oversized or out-of-range page metadata never breaks native rendering.
type ClampedPage struct {
	Offset       int
	Limit        int
	Total        int
	VisibleCount int
	VisibleStart int // 1-based start index (0 when empty)
	VisibleEnd   int // 1-based inclusive end index (0 when empty)
	PageIndex    int // 1-based current page
	PageCount    int // total pages (>= 1)
	HasPrev      bool
	HasNext      bool
	Clamped      bool
}

// ClampPagination normalizes p against protocol/viewsv1 bounds
// ([1, MaxTablePageLimit]) and rowCount so every table renders a strictly
// bounded window.
func ClampPagination(p viewsv1.PageInfo, rowCount int) ClampedPage {
	if rowCount < 0 {
		rowCount = 0
	}
	clamped := false

	limit := p.Limit
	if limit <= 0 {
		limit = viewsv1.DefaultTablePageLimit
		clamped = true
	} else if limit > viewsv1.MaxTablePageLimit {
		limit = viewsv1.MaxTablePageLimit
		clamped = true
	}

	total := p.Total
	if total < 0 {
		total = rowCount
		clamped = true
	}
	if p.Offset <= 0 && rowCount > total {
		total = rowCount
		clamped = true
	}

	offset := p.Offset
	if offset < 0 {
		offset = 0
		clamped = true
	}
	if total == 0 {
		if offset != 0 {
			offset = 0
			clamped = true
		}
	} else if offset >= total {
		// Clamp to the start of the last valid page.
		offset = ((total - 1) / limit) * limit
		clamped = true
	}

	visible := rowCount
	if visible > limit {
		visible = limit
		clamped = true
	}
	if total > 0 && offset+visible > total {
		remaining := total - offset
		if remaining < 0 {
			remaining = 0
		}
		if visible > remaining {
			visible = remaining
			clamped = true
		}
	}

	pageCount := 1
	if total > 0 {
		pageCount = (total + limit - 1) / limit
	}
	pageIndex := (offset / limit) + 1
	if pageIndex > pageCount {
		pageIndex = pageCount
	}

	visStart, visEnd := 0, 0
	if visible > 0 {
		visStart = offset + 1
		visEnd = offset + visible
	}

	return ClampedPage{
		Offset:       offset,
		Limit:        limit,
		Total:        total,
		VisibleCount: visible,
		VisibleStart: visStart,
		VisibleEnd:   visEnd,
		PageIndex:    pageIndex,
		PageCount:    pageCount,
		HasPrev:      offset > 0,
		HasNext:      total > 0 && offset+limit < total,
		Clamped:      clamped,
	}
}

// ClampRows caps rows to page.VisibleCount so a runaway plugin payload never
// forces the UI to materialize more than one bounded page window.
func ClampRows(rows []viewsv1.TableRow, page ClampedPage) []viewsv1.TableRow {
	if page.VisibleCount <= 0 || len(rows) == 0 {
		return nil
	}
	if len(rows) <= page.VisibleCount {
		return rows
	}
	return rows[:page.VisibleCount]
}

// NextPageRequest returns the clamped next-page PageRequest, or false when
// already on the last page.
func NextPageRequest(page ClampedPage) (viewsv1.PageRequest, bool) {
	if !page.HasNext {
		return viewsv1.PageRequest{}, false
	}
	nextOffset := page.Offset + page.Limit
	if page.Total > 0 && nextOffset >= page.Total {
		return viewsv1.PageRequest{}, false
	}
	return viewsv1.PageRequest{
		Offset: nextOffset,
		Limit:  page.Limit,
	}, true
}

// PrevPageRequest returns the clamped previous-page PageRequest, or false when
// already on the first page.
func PrevPageRequest(page ClampedPage) (viewsv1.PageRequest, bool) {
	if !page.HasPrev {
		return viewsv1.PageRequest{}, false
	}
	prevOffset := page.Offset - page.Limit
	if prevOffset < 0 {
		prevOffset = 0
	}
	return viewsv1.PageRequest{
		Offset: prevOffset,
		Limit:  page.Limit,
	}, true
}

// FormatPageRange returns a compact tabular range summary (e.g. "1–100 / 2500").
func FormatPageRange(page ClampedPage) string {
	if page.Total == 0 || page.VisibleCount == 0 {
		return fmt.Sprintf("0 / %d", page.Total)
	}
	return fmt.Sprintf("%d\u2013%d / %d", page.VisibleStart, page.VisibleEnd, page.Total)
}
