// Package mathview implements a pure-Go, zero-WebView, zero-CGo LaTeX math
// parser, TeX Box-and-Glue layout engine, and MyGo vector renderer.
//
// All visual colors are resolved strictly from caller ink and
// theme.DerivedPalette without hardcoded RGB or hex literals. Laid-out math
// boxes are cached in a bounded 512-entry LRU keyed by TeX source, font size,
// display mode, and font family so streaming Markdown paragraphs avoid repeated
// parsing and text shaping.
package mathview
