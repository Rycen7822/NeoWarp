# NeoWarp Benchmarks

This directory holds repeatable performance and resource benchmarks covering:

- Cold/warm desktop startup latency and first-prompt readiness.
- Steady-state memory attribution (Windows PWS/Private Bytes/process tree, Linux
  PSS/RSS, macOS physical footprint) and idle CPU (cursor blink on/off).
- 60Hz local input-to-present latency and WSL shell startup latency.
- Terminal output flood, scrollback budget, and Mirror attach/detach stability.
