# ADR 0004: Theme Blend Parity (Supersedes Removed Vibe Research Provenance)

## Context

NeoWarp's desktop theme engine must stay visually pixel-aligned with the reference token set (`fixtures/ui-reference/ui-tokens.json`). The earlier Vibe Research workbench provenance subsystem referenced in this ADR was removed as unused.

## Decisions

1. **IEEE-754 `float32` ceil parity in `theme.Blend` (`internal/desktop/theme/derive.go`)**
   - `Blend` computes `(overlay.A / 255.0) * 100.0` in IEEE-754 `float32` before `math.Ceil` to maintain bit-exact color parity with `fixtures/ui-reference/ui-tokens.json` (for example, 60% alpha `153/255 * 100` evaluates to `60.000004` in `float32`, yielding `ceil` `0.61`).

## Consequences

- Theme token derivation stays bit-exact against reference fixtures across platforms.
