# NeoWarp 0.2.0 5-Scene Visual Baseline Capture Report

- **Captured At (Beijing)**: `2026-12-12 02:51`
- **Owner**: `ui-baseline` (P0a-W2)
- **Baseline Spec**: [`capture-spec.md`](capture-spec.md) · [`ui-tokens.json`](ui-tokens.json)
- **Baseline Commit**: `4189194008847275eca4e5f7b3f8ddc381bd2562`
- **Capture Mode**: Mode A — Headless Isolated Private Win32 Desktop (`CreateDesktopW`, zero `SwitchDesktop`)

---

## 1. Tested Rust v0.2.0 Binary

| Field | Value |
|---|---|
| Executable | `D:\app\NeoWarp\neowarp.exe` |
| File / Product Version | `0.2.0` / `0.2.0` |
| Size / Modified | `163,280,384` bytes (`2026-11-20 19:33:54`) |
| SHA-256 | `AB543CAAFE38F9AB87E8FDD3D27E514FAB40EC04FD9B67EB5FBAB2BD8EAA6556` |
| AccessKit Plugin | `D:\app\NeoWarp\plugins\accessibility.windows\neowarp_accessibility.dll` (enabled only in isolated `settings.toml`) |
| Graphics Backend | Direct3D11 (DXC shader compiler) |

---

## 2. Isolation, Safety & Host DPI Audit

1. **Zero Screen 1 Interference**:
   - Every run created a fresh private Win32 desktop (`neowarp_uib_<scene>_<id>`) via `.work/tools/gui-probes/desktop.ps1` without calling `SwitchDesktop`.
   - `GetForegroundWindow()` on the user's live desktop was polled throughout every run (`HOST_GUARD`): `fg_changed_during=False` across all 5 final captures.
   - Zero `agent-desktop --headed`, zero `agent-desktop close-app`, zero `SendInput`, and zero system clipboard mutations were used.
2. **Zero C-Drive / Real-Profile Writes**:
   - Every launch set `NEOWARP_BACKGROUND=1`, `WARP_INTEGRATION=1`, `NEOWARP_DATA_DIR=D:\dev\NeoWarp-go\.work\tmp\swarm\ui-baseline\profiles\scene0X`, and `TEMP`/`TMP` under `D:\dev\NeoWarp-go\.work\tmp\swarm\ui-baseline\tmp-runtime`.
   - Verified in source (`app/src/app_services/windows/{mod,registry,single_instance_manager}.rs`, `app/src/login_item/mod.rs`) that `NEOWARP_DATA_DIR` skips single-instance mutex/pipe and URI registry writes, and `WARP_INTEGRATION=1` skips login-item registration.
3. **Clean Process Shutdown**:
   - Zero live user NeoWarp processes were running before, during, or after capture.
   - Every spawned `neowarp.exe` received targeted `WM_CLOSE` on its verified main `Window Class` HWND (matching its exact spawned PID), exited cleanly (`exited=True`), and post-run checks confirmed zero lingering `neowarp.exe` / `pwsh.exe` / `conhost.exe` / `codex.ps1` child processes.
4. **Honest Host DPI & Private-Desktop Disclosure**:
   - Querying this host under `SetProcessDpiAwarenessContext(PER_MONITOR_AWARE_V2)` (`GetDpiForMonitor`) confirmed **both monitors run natively at `150%` (`144 DPI`)**:
     - `DISPLAY1`: `3840x2160 @ 144 DPI (150%)`
     - `DISPLAY2`: `2160x3840 @ 144 DPI (150%)`
   - Accordingly, all 5 scenes were captured at exact logical `1280x800` -> native physical **`1920x1200` (`-150dpi.png`)** via `PrintWindow(hwnd, hdc, PW_CLIENTONLY | PW_RENDERFULLCONTENT)`.
   - Per `capture-spec.md` §3–§4, **`100%` DPI (`1280x800`) was NOT faked by downscaling**. Generating true `96 DPI` `1280x800` PNGs requires a `100%`-scaled display (authorized Mode B or CI runner at 96 DPI).
   - Because Windows returns `NULL` for system foreground window on a non-active private desktop (without `SwitchDesktop`), NeoWarp's 34px top tab bar renders with its 45% unfocused header dimming overlay (e.g., top-bar diff green `#105E0D` vs undimmed bottom-bar `#13A10E`), while all body panes, sidebars, diff cards, toolbelt, Rich Input, and Settings pages render at full undimmed Campbell colors.

---

## 3. Captured Screenshots & Pixel Verification

All 5 raw PNGs live in `.work/stages/p0a-mygo-spike/ui-reference/` and were verified both programmatically (2px-stride pixel audit + SHA-256) and via direct visual inspection.

| Scene | File | Dimensions | Bytes | Opaque | Unique Colors | Key Pixel Checks (2px stride) | SHA-256 (first 16) |
|---|---|---|---|---:|---:|---|---|
| 1. Empty Terminal | [`01-empty-terminal-150dpi.png`](01-empty-terminal-150dpi.png) | `1920x1200` (`1280x800 @ 150%`) | `31,214` | `100%` | `547` | Center `(960,600) = #0C0C0C`; `#0C0C0C: 558,059`; `#151515: 5,112`; `#1F1F1F: 5,488`; prompt chips (`fixture-repo`, `main`, `3 · +63 -61`) & 51px (`34px` logical) tab bar crisp | `7A015E0D306AC075` |
| 2. 3-Pane Code Preview | [`02-three-pane-code-preview-150dpi.png`](02-three-pane-code-preview-150dpi.png) | `1920x1200` (`1280x800 @ 150%`) | `229,627` | `100%` | `2,128` | Left Files sidebar (`280px` logical) + vertical split center panes (active top pane w/ `#3B78FF` corner triangle [`66px`], dimmed bottom pane `#1F1F1F`) + right `sample.go` syntax preview (`#1F1F1F: 291,697`) | `C7258DE0843B3AA3` |
| 3. Git Review Diff | [`03-git-review-diff-150dpi.png`](03-git-review-diff-150dpi.png) | `1920x1200` (`1280x800 @ 150%`) | `151,418` | `100%` | `1,693` | Right panel resized to `~520px` logical; Codex CLI fills `#213A2B: 29,835` & `#4A221D: 21,562`; `surface_2 #1F1F1F: 36,084`; all 3 cards visible: start-elided `…p/review/very_long_component_header_layout_test.go`, expanded `src/theme.go`, auto-collapsed `> src/zz_collapsed_fixture.go` | `C3240263A074EB2D` |
| 4. Projects + Toolbelt + Rich Input | [`04-projects-toolbelt-rich-input-150dpi.png`](04-projects-toolbelt-rich-input-150dpi.png) | `1920x1200` (`1280x800 @ 150%`) | `144,351` | `100%` | `667` | Left Projects sidebar (`280px`, Local `fixture-repo` + WSL `neowarp-ade · Ubuntu`, all 4 provider icons Codex/Claude/Pi/Hermes + pin); mock Codex CLI + `#FFFFFF` cursor (`98px`); bottom Toolbelt (`#151515: 60,844`, `Hide Rich Input Ctrl G`) + expanded Rich Input drawer w/ 2 wrapped lines of English + Chinese CJK draft text | `EAA63CE81517BDEB` |
| 5. Settings Page | [`05-settings-page-150dpi.png`](05-settings-page-150dpi.png) | `1920x1200` (`1280x800 @ 150%`) | `119,051` | `100%` | `844` | Left Settings nav rail (`Appearance` active `#3B78FF: 3,733`, `Open settings file` footer) + Appearance page (`Language: English`, `Windows Terminal Campbell` swatch, `Window Opacity: 100`, `No material`, `Zoom: 100%`, `#151515: 40,298`) | `0934F2C9715371AF` |

### Full SHA-256 Checksums

- `01-empty-terminal-150dpi.png`: `7A015E0D306AC0750F25DA93C233BFD0E065147ABB32F8F692A0ADA8EF9335C6`
- `02-three-pane-code-preview-150dpi.png`: `C7258DE0843B3AA35AD58DEE9AF3E5DF0EA18B109DE79F90D00A5393CF5DBFAF`
- `03-git-review-diff-150dpi.png`: `C3240263A074EB2DFE5BD83098B32A72BC44805341B5EF720E3C7E212AC2DE86`
- `04-projects-toolbelt-rich-input-150dpi.png`: `EAA63CE81517BDEB46DEC4489122ACB112DD6368EA498AED07DBDB9B1BB15BD9`
- `05-settings-page-150dpi.png`: `0934F2C9715371AF137B375A59F2A2549A069D38AFC5715F63C25F4D6F9B32D0`

> **Note on Scene 3 inline word-diff pixels**: In the final Scene 3 capture, the shortened 2-vs-3 line hunk in `very_long_component_header_layout_test.go` and 3-vs-4 line hunk in `src/theme.go` fit all 3 cards (expanded start-elided card, expanded short card, and auto-collapsed `src/zz_collapsed_fixture.go` card) cleanly inside the 800px logical viewport; those multi-line replacement hunks rendered line-level `#213A2B` / `#4A221D` fills without 1:1 inline spans (earlier unshortened capture run verified inline `#2F4B3A` [42px] and `#5E2D28` [48px] fills on the same binary before trimming height for Card 3 visibility).

---

## 4. Exact Fixture Paths & Capture Commands

Disposable fixtures, isolated profiles, and capture harness scripts reside solely under `D:\dev\NeoWarp-go\.work\tmp\swarm\ui-baseline\`:

- Fixture Git repo: `.work/tmp/swarm/ui-baseline/fixture-repo/` (`main`, 3 modified files + clean `src/desktop/theme/sample.go`)
- Local CLI mock shim: `.work/tmp/swarm/ui-baseline/bin/codex.ps1`
- Per-scene isolated `NEOWARP_DATA_DIR` profiles: `.work/tmp/swarm/ui-baseline/profiles/scene01` .. `scene05`
  - Shared `settings.toml` baseline: `theme = "windows_terminal_campbell"`, `backdrop = "none"`, `override_opacity = 100`, `zoom_level = 100`, `language = "en"`, `font_name = "Hack"`, `font_size = 16.0`, `line_height_ratio = 1.2`, `ui_font_name = ""`, `ui_font_size = 12`, `login_item = false`, `restore_session = false`, `plugins.accessibility_windows.enabled = true`, `startup_shell_override = "pwsh"`, `notifications.preferences.mode = "dismissed"`.
  - Scene 2 overrides: `should_dim_inactive_panes = true` + `launch_configurations/scene02.yaml` (vertical split panes).
  - Scene 3 overrides: `code.review.auto_collapse_lines = 40` (auto-collapses `src/zz_collapsed_fixture.go` while keeping the other 2 cards expanded).
  - Scene 4 overrides: `launch_configurations/scene04.yaml` (runs local `codex.ps1` shim) + seeded `data/project_sessions.json` (Local + WSL projects, 4 sessions).
- Capture runner scripts:
  - Host driver: `.work/tmp/swarm/ui-baseline/scripts/capture-host.ps1`
  - Private-desktop worker: `.work/tmp/swarm/ui-baseline/scripts/capture-worker.ps1`

```powershell
$out = 'D:\dev\NeoWarp-go\.work\stages\p0a-mygo-spike\ui-reference'
$host = 'D:\dev\NeoWarp-go\.work\tmp\swarm\ui-baseline\scripts\capture-host.ps1'
$prof = 'D:\dev\NeoWarp-go\.work\tmp\swarm\ui-baseline\profiles'

# Scene 1: Empty terminal
& $host -SceneId 01-empty-terminal -ProfileDir "$prof\scene01" -OutputPng "$out\01-empty-terminal-150dpi.png" `
  -ExtraConfigJson '{"initial_wait_sec":4}'

# Scene 2: 3-pane code preview (LaunchConfig split + open_file_editor URI + headless UIA Sidebar click)
& $host -SceneId 02-three-pane-code-preview -ProfileDir "$prof\scene02" -OutputPng "$out\02-three-pane-code-preview-150dpi.png" `
  -LaunchArgs 'neowarp://launch/scene02 "neowarp://action/open_file_editor?path=D%3A%5Cdev%5CNeoWarp-go%5C.work%5Ctmp%5Cswarm%5Cui-baseline%5Cfixture-repo%5Csrc%5Cdesktop%5Ctheme%5Csample.go"' `
  -ExtraConfigJson '{"initial_wait_sec":5,"actions":[{"type":"a11y_click_name","name":"Sidebar"},{"type":"sleep_ms","ms":1200},{"type":"click_logical","x":480,"y":200},{"type":"sleep_ms","ms":600}]}'

# Scene 3: Git Review Diff (click header diff badge -> wait for #213A2B/#4A221D -> resize right panel to ~520px)
& $host -SceneId 03-git-review-diff -ProfileDir "$prof\scene03" -OutputPng "$out\03-git-review-diff-150dpi.png" `
  -ExtraConfigJson '{"initial_wait_sec":5,"actions":[{"type":"click_logical","x":1058,"y":18},{"type":"wait_diff_colors","timeout_sec":14},{"type":"sleep_ms","ms":600},{"type":"drag_logical","x1":480,"y1":400,"x2":760,"y2":400,"steps":15},{"type":"sleep_ms","ms":800}]}'

# Scene 4: Projects + Toolbelt + Rich Input (LaunchConfig codex.ps1 + UIA Sidebar/Projects + Rich Input click + VK_PACKET/WM_CHAR CJK draft)
& $host -SceneId 04-projects-toolbelt-rich-input -ProfileDir "$prof\scene04" -OutputPng "$out\04-projects-toolbelt-rich-input-150dpi.png" `
  -LaunchArgs 'neowarp://launch/scene04' `
  -ExtraConfigJson '{"initial_wait_sec":6,"actions":[{"type":"a11y_click_name","name":"Sidebar"},{"type":"sleep_ms","ms":700},{"type":"a11y_click_name","name":"Projects"},{"type":"sleep_ms","ms":700},{"type":"click_logical","x":488,"y":755},{"type":"sleep_ms","ms":500},{"type":"click_logical","x":500,"y":716},{"type":"sleep_ms","ms":250},{"type":"refocus"},{"type":"sleep_ms","ms":150},{"type":"type_unicode","text":"Verify Campbell theme tokens ..."},{"type":"sleep_ms","ms":700}]}'

# Scene 5: Settings Appearance page (direct URI deep link)
& $host -SceneId 05-settings-page -ProfileDir "$prof\scene05" -OutputPng "$out\05-settings-page-150dpi.png" `
  -LaunchArgs 'neowarp://settings/appearance' -ExtraConfigJson '{"initial_wait_sec":3}'
```

---

## 5. Embedded Capture Manifest (`capture-spec.md` §4 Schema)

*(Embedded here to respect strict P0a-W2 file ownership: only `*.png` and `capture-report.md` written inside `.work/stages/p0a-mygo-spike/ui-reference/`.)*

```json
{
  "baseline_version": "0.2.0",
  "baseline_commit": "4189194008847275eca4e5f7b3f8ddc381bd2562",
  "captured_at_beijing": "2026-12-12 02:51",
  "binary_path": "D:\\app\\NeoWarp\\neowarp.exe",
  "binary_sha256": "AB543CAAFE38F9AB87E8FDD3D27E514FAB40EC04FD9B67EB5FBAB2BD8EAA6556",
  "capture_mode": "private_desktop",
  "host_native_dpi_pct": 150,
  "pending_100dpi_reason": "Host monitors DISPLAY1 and DISPLAY2 both run natively at 144 DPI (150%); 100% DPI not faked by downscaling.",
  "scenes": [
    {
      "id": "01-empty-terminal",
      "dpi_pct": 150,
      "logical_size": [1280, 800],
      "physical_size": [1920, 1200],
      "file": "01-empty-terminal-150dpi.png",
      "sha256": "7A015E0D306AC0750F25DA93C233BFD0E065147ABB32F8F692A0ADA8EF9335C6",
      "pixel_checks_passed": true
    },
    {
      "id": "02-three-pane-code-preview",
      "dpi_pct": 150,
      "logical_size": [1280, 800],
      "physical_size": [1920, 1200],
      "file": "02-three-pane-code-preview-150dpi.png",
      "sha256": "C7258DE0843B3AA35AD58DEE9AF3E5DF0EA18B109DE79F90D00A5393CF5DBFAF",
      "pixel_checks_passed": true
    },
    {
      "id": "03-git-review-diff",
      "dpi_pct": 150,
      "logical_size": [1280, 800],
      "physical_size": [1920, 1200],
      "file": "03-git-review-diff-150dpi.png",
      "sha256": "C3240263A074EB2DFE5BD83098B32A72BC44805341B5EF720E3C7E212AC2DE86",
      "pixel_checks_passed": true
    },
    {
      "id": "04-projects-toolbelt-rich-input",
      "dpi_pct": 150,
      "logical_size": [1280, 800],
      "physical_size": [1920, 1200],
      "file": "04-projects-toolbelt-rich-input-150dpi.png",
      "sha256": "EAA63CE81517BDEB46DEC4489122ACB112DD6368EA498AED07DBDB9B1BB15BD9",
      "pixel_checks_passed": true
    },
    {
      "id": "05-settings-page",
      "dpi_pct": 150,
      "logical_size": [1280, 800],
      "physical_size": [1920, 1200],
      "file": "05-settings-page-150dpi.png",
      "sha256": "0934F2C9715371AF137B375A59F2A2549A069D38AFC5715F63C25F4D6F9B32D0",
      "pixel_checks_passed": true
    }
  ]
}
```
