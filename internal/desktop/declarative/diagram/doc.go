// Package diagram implements NeoWarp's zero-WebView structured interactive
// architecture diagram engine (Direction 3A): validated diagram specifications,
// deterministic Sugiyama layered layout with group clustering and cubic Bezier
// routing, standard SVG export for 8x Lightbox zoom, and a native MyGo canvas
// view with hover edge highlighting and node click callbacks.
//
// All colors derive strictly from internal/desktop/theme.DerivedPalette with
// zero hardcoded RGB/hex literals and zero WebView/network/process imports.
package diagram
