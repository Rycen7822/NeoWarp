// Package chart implements NeoWarp's native MyGo vector chart renderer and
// deterministic chart layout engine for declarative views and Bot OpenUI.
//
// It renders line, bar, and scatter plots directly with MyGo vector primitives
// and derives every color strictly from internal/desktop/theme.DerivedPalette
// (zero hardcoded RGB values, zero WebView, zero HTML/JS). Complex unsupported
// chart types render explicitly via verified PNG/SVG ArtifactFallback cards.
package chart
