// Package previewcapture implements NeoWarp's zero-WebView offscreen visual
// self-QA rasterizer (Wave 6 ui.preview_capture) for OpenUI, SVG, Diagram, and
// LaTeX Math previews.
//
// Captures enforce bounded viewport dimensions (240..1440 x 120..2400), a hard
// 1-second timeout with context cancellation, serialized MyGo headless
// offscreen rendering, and strictly theme.DerivedPalette styling with zero
// hardcoded RGB/hex literals and zero browser/network/process dependencies.
package previewcapture
