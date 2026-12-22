package preview

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative/dataview"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

// OpenNotebookFile reads and parses a local/WSL .ipynb file into a read-only
// native NotebookView preview, falling back to raw text view on parse failure.
func (ps *PanelState) OpenNotebookFile(ctx context.Context, link ResolvedLink) error {
	if err := ValidateLinkTarget(link); err != nil {
		ps.setError(link, classifyPreviewError(link.HostPath, err))
		return err
	}
	raw, truncated, err := readBoundedPreviewBytes(ctx, resolveTargetPath(link), dataview.MaxNotebookBytes)
	if err != nil {
		ps.setError(link, classifyPreviewError(link.HostPath, err))
		return err
	}
	if truncated {
		return ps.OpenTextFile(ctx, link)
	}
	return ps.OpenNotebookBytes(ctx, link, raw)
}

// OpenNotebookBytes parses raw .ipynb bytes into ModeNotebook, falling back to
// bounded read-only text preview when JSON/nbformat parsing fails.
func (ps *PanelState) OpenNotebookBytes(ctx context.Context, link ResolvedLink, raw []byte) error {
	if err := ValidateLinkTarget(link); err != nil {
		ps.setError(link, classifyPreviewError(link.HostPath, err))
		return err
	}
	if err := checkContext(ctx); err != nil {
		return err
	}

	nb, err := dataview.ParseNotebook(raw)
	if err != nil {
		return ps.OpenTextBytes(link, raw, int64(len(raw)))
	}

	ps.releaseLSP()
	ps.mu.Lock()
	ps.cancelDecodeAndReleaseImageLocked()
	ps.clearStructuredDataLocked()
	ps.mode = ModeNotebook
	ps.currentLink = link
	ps.notebook = nb
	ps.rawDataSource = boundedRawCopy(raw, ps.maxTextBytes)
	ps.rawDataLang = editor.LanguageFor(link.HostPath)
	ps.truncated = int64(len(raw)) > ps.maxTextBytes
	ps.readOnly = true
	ps.totalBytes = int64(len(raw))
	ps.displayBytes = int64(len(raw))
	ps.previewErr = nil
	ps.mu.Unlock()

	meta := fmt.Sprintf("%d cells", len(nb.Cells))
	ps.dataShowRawSig.Set(false)
	ps.bumpDataRev()
	ps.publishFullSignals(ModeNotebook, displayPath(link), meta, false, nil)
	return nil
}

// OpenTabularFile reads and parses a CSV or TSV file into ModeTabular with
// built-in search, sort, and Auto-Chart controls, falling back to raw text on failure.
func (ps *PanelState) OpenTabularFile(ctx context.Context, link ResolvedLink) error {
	if err := ValidateLinkTarget(link); err != nil {
		ps.setError(link, classifyPreviewError(link.HostPath, err))
		return err
	}
	raw, truncated, err := readBoundedPreviewBytes(ctx, resolveTargetPath(link), dataview.MaxDelimitedBytes)
	if err != nil {
		ps.setError(link, classifyPreviewError(link.HostPath, err))
		return err
	}
	if truncated {
		return ps.OpenTextFile(ctx, link)
	}
	return ps.OpenTabularBytes(ctx, link, raw)
}

// OpenTabularBytes parses raw CSV/TSV bytes into ModeTabular, gracefully
// falling back to bounded read-only text preview when delimited parsing fails.
func (ps *PanelState) OpenTabularBytes(ctx context.Context, link ResolvedLink, raw []byte) error {
	if err := ValidateLinkTarget(link); err != nil {
		ps.setError(link, classifyPreviewError(link.HostPath, err))
		return err
	}
	if err := checkContext(ctx); err != nil {
		return err
	}

	data, err := dataview.ParseDelimited(string(raw), dataview.DefaultMaxTabularRows)
	if err != nil {
		return ps.OpenTextBytes(link, raw, int64(len(raw)))
	}

	ps.releaseLSP()
	ps.mu.Lock()
	ps.cancelDecodeAndReleaseImageLocked()
	ps.clearStructuredDataLocked()
	ps.mode = ModeTabular
	ps.currentLink = link
	ps.tabular = data
	ps.rawDataSource = boundedRawCopy(raw, ps.maxTextBytes)
	ps.rawDataLang = editor.LanguageFor(link.HostPath)
	ps.truncated = data.Truncated || int64(len(raw)) > ps.maxTextBytes
	ps.readOnly = true
	ps.totalBytes = int64(len(raw))
	ps.displayBytes = int64(len(raw))
	ps.previewErr = nil
	ps.mu.Unlock()

	meta := fmt.Sprintf("%d rows · %d cols", len(data.Rows), len(data.Headers))
	ps.dataShowRawSig.Set(false)
	ps.bumpDataRev()
	ps.publishFullSignals(ModeTabular, displayPath(link), meta, data.Truncated, nil)
	return nil
}

// OpenSQLiteFile opens a SQLite database strictly read-only (mode=ro) via
// dataview.InspectSQLite and renders its tables, schema, and bounded rows.
func (ps *PanelState) OpenSQLiteFile(ctx context.Context, link ResolvedLink, table string) error {
	if err := ValidateLinkTarget(link); err != nil {
		ps.setError(link, classifyPreviewError(link.HostPath, err))
		return err
	}
	if err := checkContext(ctx); err != nil {
		return err
	}

	ps.releaseLSP()
	ps.cancelAndReleaseImageLockedWrap()

	snap, err := dataview.InspectSQLite(resolveTargetPath(link), table, dataview.DefaultSQLiteRowLimit)
	if err != nil {
		ps.setError(link, classifyPreviewError(displayPath(link), err))
		return err
	}

	var fileSize int64
	if info, statErr := os.Stat(snap.Path); statErr == nil {
		fileSize = info.Size()
	}

	ps.mu.Lock()
	ps.clearStructuredDataLocked()
	ps.mode = ModeSQLite
	ps.currentLink = link
	ps.sqliteSnap = snap
	ps.readOnly = true
	ps.truncated = snap.Data != nil && snap.Data.Truncated
	ps.totalBytes = fileSize
	ps.displayBytes = fileSize
	ps.previewErr = nil
	ps.mu.Unlock()

	meta := fmt.Sprintf("%d tables", len(snap.Tables))
	ps.dataShowRawSig.Set(false)
	ps.bumpDataRev()
	ps.publishFullSignals(ModeSQLite, displayPath(link), meta, snap.Data != nil && snap.Data.Truncated, nil)
	return nil
}

// SelectSQLiteTable switches the active table in an open read-only SQLite preview.
func (ps *PanelState) SelectSQLiteTable(table string) error {
	ps.mu.Lock()
	if ps.mode != ModeSQLite {
		ps.mu.Unlock()
		return ErrInvalidLink
	}
	link := ps.currentLink
	ps.mu.Unlock()
	return ps.OpenSQLiteFile(context.Background(), link, table)
}

// SetShowRawSource toggles between native structured preview and bounded raw
// source view for ModeNotebook and ModeTabular previews.
func (ps *PanelState) SetShowRawSource(showRaw bool) {
	ps.mu.Lock()
	mode := ps.mode
	rawSrc := ps.rawDataSource
	lang := ps.rawDataLang
	zoom := ps.zoomScale
	wrap := ps.wordWrap
	ps.mu.Unlock()

	if mode != ModeNotebook && mode != ModeTabular {
		return
	}
	if showRaw {
		ps.editorState.ReadOnly = true
		ps.editorState.NoActiveLine = true
		ps.editorState.SoftWrap = wrap
		ps.editorState.Font = editor.Font{
			Family: ps.baseFontFam,
			Size:   ps.baseFontSize * zoom,
		}
		ps.editorState.Buffer.SetLanguage(lang)
		ps.editorState.Buffer.Reset(rawSrc)
		ps.editorState.Refresh()
	}
	ps.dataShowRawSig.Set(showRaw)
}

// ShowRawSource reports whether the active structured preview is showing raw source.
func (ps *PanelState) ShowRawSource() bool {
	return ps.dataShowRawSig.Peek()
}

// Notebook returns the currently loaded Notebook snapshot when in ModeNotebook.
func (ps *PanelState) Notebook() *dataview.Notebook {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.notebook
}

// Tabular returns the currently loaded TabularData snapshot when in ModeTabular.
func (ps *PanelState) Tabular() *dataview.TabularData {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.tabular
}

// SQLiteSnapshot returns the currently loaded read-only SQLite snapshot when in ModeSQLite.
func (ps *PanelState) SQLiteSnapshot() *dataview.SQLiteSnapshot {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.sqliteSnap
}

func (ps *PanelState) clearStructuredDataLocked() {
	ps.notebook = nil
	ps.tabular = nil
	ps.sqliteSnap = nil
	ps.rawDataSource = ""
	ps.rawDataLang = nil
}

func (ps *PanelState) bumpDataRev() {
	ps.dataRevSig.Update(func(v uint64) uint64 { return v + 1 })
}

func readBoundedPreviewBytes(ctx context.Context, nativePath string, maxBytes int64) ([]byte, bool, error) {
	if err := checkContext(ctx); err != nil {
		return nil, false, err
	}
	f, err := os.Open(nativePath)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()

	if info, statErr := f.Stat(); statErr == nil {
		if info.IsDir() {
			return nil, false, fmt.Errorf("preview: %q is a directory", nativePath)
		}
		if info.Size() > maxBytes {
			return nil, true, nil
		}
	}
	buf, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, false, err
	}
	if err := checkContext(ctx); err != nil {
		return nil, false, err
	}
	if int64(len(buf)) > maxBytes {
		return nil, true, nil
	}
	return buf, false, nil
}

func boundedRawCopy(raw []byte, limit int64) string {
	if limit <= 0 {
		limit = DefaultMaxTextPreviewBytes
	}
	if int64(len(raw)) <= limit {
		return string(raw)
	}
	return string(trimUTF8Boundary(raw[:limit]))
}

func isStructuredMode(mode PreviewMode) bool {
	return mode == ModeNotebook || mode == ModeTabular || mode == ModeSQLite
}

func renderStructuredPreviewBody(t kit.Tokens, st *PanelState, mode PreviewMode) {
	_ = st.dataRevSig.Get()
	showRaw := (mode == ModeNotebook || mode == ModeTabular) && st.dataShowRawSig.Get()
	if showRaw {
		editor.View(st.editorState).Style(
			s.Grow(1),
			s.Width(s.Fill),
			s.MinHeight(0),
		)
		return
	}

	st.mu.Lock()
	nb := st.notebook
	tab := st.tabular
	snap := st.sqliteSnap
	link := st.currentLink
	st.mu.Unlock()

	title := filepath.Base(strings.TrimSpace(displayPath(link)))
	if title == "" || title == "." {
		title = t.T(i18n.KeyFilesPreviewTitle)
	}

	var onExportCSV func(string)
	if st.onCopy != nil {
		onExportCSV = func(csvText string) {
			_ = st.onCopy(csvText)
		}
	}

	ui.ScrollView().Style(
		s.Grow(1),
		s.Width(s.Fill),
		s.MinHeight(0),
		s.Padding(12),
	).Children(func() {
		switch mode {
		case ModeNotebook:
			dataview.NotebookView(dataview.NotebookProps{
				Tokens:   t,
				Notebook: nb,
				Title:    title,
			})
		case ModeTabular:
			dataview.TabularView(dataview.TabularProps{
				Tokens:        t,
				Title:         title,
				Data:          tab,
				ShowAutoChart: true,
				Labels:        localizedTabularLabels(t),
				OnExportCSV:   onExportCSV,
			})
		case ModeSQLite:
			dataview.SQLiteView(dataview.SQLiteProps{
				Tokens:   t,
				Snapshot: snap,
				Title:    title,
				OnSelectTable: func(tbl string) {
					_ = st.SelectSQLiteTable(tbl)
				},
				OnExportCSV: onExportCSV,
			})
		}
	})
}

func localizedTabularLabels(t kit.Tokens) dataview.TabularLabels {
	return dataview.TabularLabels{
		SearchPlaceholder: t.T(i18n.KeyChatOpenuiSearchTable),
		AutoChart:         t.T(i18n.KeyChatOpenuiAutoChart),
		ExportCSV:         t.T(i18n.KeyChatOpenuiExport),
	}
}
