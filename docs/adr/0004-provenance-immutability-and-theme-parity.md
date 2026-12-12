# ADR 0004: Research Provenance Immutability and Theme Blend Parity

## Context

NeoWarp combines a Vibe Research workbench (lineage, hypotheses, runs, artifacts) with a desktop theme engine that must stay visually pixel-aligned with the reference token set (`fixtures/ui-reference/ui-tokens.json`).

## Decisions

1. **Append-only provenance and immutable hypothesis criteria (`internal/domain/provenance.go`)**
   - Research provenance records are append-only; changing a hypothesis's acceptance criteria branches a new child hypothesis rather than mutating history.
   - Failed and negative experimental runs are permanently retained alongside positive runs, and raw experimental observations remain strictly separated from model-generated interpretations.
2. **IEEE-754 `float32` ceil parity in `theme.Blend` (`internal/desktop/theme/derive.go`)**
   - `Blend` computes `(overlay.A / 255.0) * 100.0` in IEEE-754 `float32` before `math.Ceil` to maintain bit-exact color parity with `fixtures/ui-reference/ui-tokens.json` (for example, 60% alpha `153/255 * 100` evaluates to `60.000004` in `float32`, yielding `ceil` `0.61`).

## Consequences

- Research audit trails cannot be silently rewritten, and theme token derivation stays bit-exact against reference fixtures across platforms.
