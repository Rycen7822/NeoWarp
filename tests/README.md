# NeoWarp Test Architecture

NeoWarp uses a two-tier test layout separating centralized repository/black-box suites under `tests/` from minimal colocated white-box unit tests.

## Tier 1: Centralized Suites (`tests/`)

- `tests/arch/`: Repository-wide architecture gates enforcing import-direction boundaries, zero-WebView production builds, native desktop AST rules, `WriterDB` lifecycle invariants, and design-system / i18n rules.
- `tests/integration/`: Black-box contract and integration test suites exercising public APIs and repository artifacts:
  - `protocol/`: Wire, schema, framing, and capability contracts (`integrationsv1`, `rpcv1`, `viewsv1`).
  - `projects/`: Workspace/project service, WSL probe filtering, SSH config validation, and chat projection.
  - `migrations/`: SQLite schema migration idempotency, triggers, constraints, and concurrent apply safety.
  - `ci/`: CI guard scripts (`check_line_length`, `check_comments`, `check_ghostty_manifest`, `check_no_webview`).
  - `packaging/`: Windows Inno Setup installer coexistence and upgrade-handoff contracts.
- `tests/tear/`: Stateful model and fuzz testing harness (`gohost/` Go host targets + `specs/` Tear model specs).

## Tier 2: Colocated White-Box Tests (`*_test.go`)

- Production packages keep minimal colocated `*_test.go` files strictly where Go requires same-package access to unexported internals.
- New tests that only exercise exported APIs or cross-package contracts belong under `tests/integration/` (or `tests/arch/` / `tests/tear/`).

## Running Centralized Go Suites

```powershell
. .\.work\go-env.ps1
go test -tags mygo_nowebview -p 2 -parallel 2 -count=1 ./tests/arch/... ./tests/integration/...
```
