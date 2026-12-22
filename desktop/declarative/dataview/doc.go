// Package dataview provides zero-WebView, zero-external-dependency native data
// and document viewers for NeoWarp: read-only Jupyter Notebook (.ipynb)
// rendering, RFC 4180 CSV/TSV parsing with automatic chart inference, read-only
// SQLite table inspection via modernc.org/sqlite, and pure-Go CSV/Markdown/SVG/PNG
// exporters.
//
// All UI colors derive strictly from internal/desktop/theme.DerivedPalette with
// zero hardcoded RGB/hex color literals and zero WebView/network/process imports.
package dataview
