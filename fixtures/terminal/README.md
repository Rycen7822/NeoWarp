# Terminal Byte-Stream Regression Fixtures

Fixtures in this directory store **pure ANSI/OSC VT byte streams** alongside
engine-independent expected observable semantics (`.expected.json`). They are
deliberately decoupled from any legacy internal terminal grid layout so they can
verify `libghostty-vt` / MyGo terminal adapters across upgrades.

## Included Fixtures

- `osc7-osc133-sgr-basic.bin` + `osc7-osc133-sgr-basic.expected.json`:
  UTF-8 + ANSI 16-color SGR + OSC 7 working directory update + OSC 133 A/B/C/D
  prompt/command lifecycle with exit code `0`.
