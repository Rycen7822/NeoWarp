# NeoWarp 0.2.0 Visual Baseline 5-Scene Capture Specification

**Scope**: P0a-W2 `ui-baseline` visual reference capture of Rust NeoWarp `v0.2.0` (`4189194008847275eca4e5f7b3f8ddc381bd2562`).  
**Companion Data**: [`ui-tokens.json`](ui-tokens.json) (authoritative pure-data color, layout, typography, and icon tokens).  
**Promotion Target**: After P0a Go decision, the 5 captured scene sets and `ui-tokens.json` promote to `fixtures/ui-reference/` for P1a/P1b visual parity verification (ADE §3.4).

---

## 1. Standard Window Geometry & DPI Matrix

Every scene MUST be captured at the exact canonical logical window dimensions matching Rust `v0.2.0` (`DEFAULT_WINDOW_SIZE` in `crates/warpui/src/windowing/winit/window.rs#L62`) across two DPI scale factors:

| Target | Scale Factor | Windows DPI | Logical Size (px) | Physical PNG Size (px) | Filename Suffix |
|---|---|---|---|---|---|
| **Standard 100%** | `1.0x` | `96 DPI` | `1280 × 800` | `1280 × 800` | `-100dpi.png` |
| **HiDPI 150%** | `1.5x` | `144 DPI` | `1280 × 800` | `1920 × 1200` | `-150dpi.png` |

### Fixed Baseline Environment Settings (Isolated Profile)
Configure the isolated test profile (`NEOWARP_DATA_DIR`) deterministically before capture so screenshots are repeatable and independent of the developer's personal configuration:

- **Theme**: `Windows Terminal Campbell` (`bg #0C0C0C`, `fg #CCCCCC`, `accent #3B78FF`, `cursor #FFFFFF`).
- **Window backdrop / opacity**: Solid opaque (`background_backdrop = None`, `background_opacity = 100`, `zoom_level = 100`).
- **Fonts**: Independent defaults — UI font `""` (Windows system default) at `12px`; Terminal monospace font `"Hack"` at `16px` (`Weight::Normal`, `line_height_ratio = 1.2`).
- **UI Language**: English (`en-US`) for primary cross-platform baseline consistency (note CJK rendering is verified separately in P0a-W1 `proto-ime-conpty` and Scene 4 Rich Input draft sample).
- **Window state**: Active/focused on the isolated capture desktop so unfocused header dimming (`45%`) does NOT mask active chrome colors.
- **Pane widths for multi-pane scenes (`1280 × 800` logical)**:
  - Left sidebar (Files / Projects): `280px` (0.2.0 default in `app/src/workspace/view.rs#L1487`; note ADE `kit.ResizableSidebar` default is `320px`, min `240px`).
  - Right panel (Code Preview / Git Review): `520px` (clamped cleanly above `MIN_REVIEW_WIDTH = 320px`, preserving `>= 480px` center terminal width well above `MIN_TERMINAL_WIDTH = 240px`).

---

## 2. The 5 Standard Reference Scenes (ADE §3.4)

Output directory: `fixtures/ui-reference/` (captured reference PNGs + `ui-tokens.json` + `capture-report.md`).

### Scene 1: `01-empty-terminal`
- **Files**: `01-empty-terminal-100dpi.png`, `01-empty-terminal-150dpi.png`
- **Purpose**: Baseline window chrome, `34px` title/tab bar, and clean Campbell terminal canvas.
- **Setup**:
  - Single tab open in disposable fixture directory `.work/tmp/swarm/ui-baseline/fixture-repo/`.
  - All sidebars and right panels closed.
  - Wait until shell prompt is painted and cursor is visible; no transient banners/toasts.
- **Visual Checkpoints (cross-check against `ui-tokens.json`)**:
  - Top title/tab bar height = `34px` logical (`51px` @ 150% DPI) + `1px` bottom border (`outline`, `#CCCCCC19`).
  - Terminal canvas solid `#0C0C0C`, foreground text `#CCCCCC`, cursor `#FFFFFF`.
  - Window controls (min/max/close) vertically centered inside the `34px` title bar.
  - Zero clipping, zero unintended dimming overlay, crisp Hack `16px` glyphs.

### Scene 2: `02-three-pane-code-preview`
- **Files**: `02-three-pane-code-preview-100dpi.png`, `02-three-pane-code-preview-150dpi.png`
- **Purpose**: Canonical three-column workbench skeleton, split terminal divider, inactive pane dimming, and read-only file preview.
- **Setup**:
  - Left panel open on **Files** tab (`280px` logical width) showing `fixture-repo` tree with nested folders (`src/desktop/theme/`, `README.md`, `sample.go`).
  - Center workspace split into two terminal panes (left/right or top/bottom) with active focus in Pane A and inactive Pane B visibly dimmed (`inactive_pane_overlay`, `#CCCCCC19`).
  - Right panel (`520px` logical width) displaying read-only syntax-highlighted preview of a fixture source file (~35 lines with line numbers).
- **Visual Checkpoints**:
  - `1px` vertical panel separators (`outline`, `#CCCCCC19`) between left/center and center/right columns.
  - `1px` minimalist split divider (`split_pane_border_color`, `#CCCCCC26`) between split panes.
  - Active vs inactive pane dimming contrast clearly visible without obscuring terminal text.
  - Independent UI font (`12px` in Files tree / headers) vs monospace font (`16px` in terminal / preview editor).

### Scene 3: `03-git-review-diff`
- **Files**: `03-git-review-diff-100dpi.png`, `03-git-review-diff-150dpi.png`
- **Purpose**: Codex CLI Diff truecolor palette, diff file row elision/ordering, and review toolbar geometry.
- **Setup**:
  - Disposable `fixture-repo` initialized with a base commit and deterministic uncommitted edits across at least 3 files:
    1. A short path (`src/theme.go`) with pure additions, pure deletions, and an inline word replacement hunk (expanded).
    2. A deeply nested path (`packages/workspace/internal/desktop/review/very_long_component_header_layout_test.go`) demonstrating **start-of-path pixel ellipsis** (`…/very_long_component_header_layout_test.go`).
    3. A collapsed file card showing header-only height and chevron right.
  - Left sidebar closed (or `240px` if testing 3-col); right **Git Review** panel open at `520px` logical width, `HEAD` diff mode selected.
- **Visual Checkpoints**:
  - Dark Codex CLI line fills: added `#213A2B`, removed `#4A221D`; inline word highlights: added `#2F4B3A`, removed `#5E2D28`.
  - Card header (`surface_2` `#1F1F1F`, `8px` padding) left-to-right order:
    `[Chevron] [Start-Elided Path (13px)] [+N −M Badge (12px, #13A10E / #C50F1F)] [Copy] [Open External]`.
  - Toolbar buttons (`Refresh`, `Word Wrap`, `Collapse/Expand All`) sized `28 × 28px`, diff selector menu button visible, panel padding `16px`.

### Scene 4: `04-projects-toolbelt-rich-input`
- **Files**: `04-projects-toolbelt-rich-input-100dpi.png`, `04-projects-toolbelt-rich-input-150dpi.png`
- **Purpose**: Projects sidebar density, CLI Agent bottom Toolbelt bar, and `Ctrl+G` Rich Input multiline draft drawer.
- **Setup**:
  - Populate isolated `project_sessions.json` inside `NEOWARP_DATA_DIR` (NEVER touch real user session files) with 2 sample projects (one Local, one WSL label) and 3–4 mock sessions (including 1 pinned and 1 active).
  - Left panel open on **Projects** tab (`280px` logical width).
  - Center terminal running a harmless local mock CLI session (or recognized provider shim in `.work/tmp/swarm/ui-baseline/`) so the bottom **CLI Agent Toolbelt** renders (`surface_1` `#151515`, `1px` top border, provider icon `16px`, context chips, `Hide Rich Input  Ctrl G`).
  - Trigger `Ctrl+G` to expand the **Rich Input** multiline draft box (`max_height 180px`, `12px` padding) containing 2–3 lines of mixed English + Chinese (`CJK`) sample draft text so both wrapping and CJK font fallback are captured.
- **Visual Checkpoints**:
  - Projects sidebar header (`Files` / `Projects` tab icons + close button) and row selection/pin/provider icon contrast.
  - Toolbelt chip borders (`1px` `outline`), `surface_1` fill, `16px` horizontal / `4px` vertical toolbar padding, and Rich Input drawer alignment above the footer bar.

### Scene 5: `05-settings-page`
- **Files**: `05-settings-page-100dpi.png`, `05-settings-page-150dpi.png`
- **Purpose**: Settings navigation rail, section borders, theme swatch presentation, independent font controls, and standard form controls.
- **Setup**:
  - Open Settings (`Ctrl+,`), navigate to **Appearance** section scrolled to top so **Theme** (`Windows Terminal Campbell` selected) and **Text / Fonts** (independent UI Font vs Terminal Font controls) are visible.
  - All transient popups/tooltips closed.
- **Visual Checkpoints**:
  - Settings navigation rail (`200px` default or `248px` with settings-file footer) separated by `1px` `outline` border (`SECTION_BORDER_WIDTH`).
  - Surface hierarchy clearly distinguishes page background (`#0C0C0C`), raised cards/inputs (`surface_1 #151515` / `surface_2 #1F1F1F`), and disabled controls (`surface_3 #282828`).
  - Text hierarchy distinguishes `main` (`90%`), `sub` (`60%`), `hint` (`40%`), and `disabled` (`20%` ADE target / `40%` 0.2.0 baseline).
  - Standard control border radius (`4px`), input borders (`fg @ 20%`), and button padding (`5px 15px`).

---

## 3. Safe Non-Focus-Stealing Capture Protocol (Mandatory)

These rules strictly enforce `AGENTS.md`, `BITTER_LESSON.md`, `.work/tools/agent-desktop/README.md`, and `.work/tools/gui-probes/README.md`.

### Hard Safety Prohibitions
1. **Exclusive Hardware Lock**: Acquire `@coordinator [hw-lock-req] GUI` before launching any GUI process, and release via `@coordinator [hw-lock-rel] GUI` immediately after cleanup.
2. **Zero Screen 1 Interference**: NEVER activate, focus, click, move windows onto, or send keyboard/mouse input to Screen 1 (the user's active working desktop).
3. **Zero Active-Desktop Launch**: Launching NeoWarp via `agent-desktop` steals foreground focus even without `--activate`. NEVER launch NeoWarp on the active input desktop while the user is working.
4. **No `--headed`, No Global Clipboard, No `close-app`**:
   - Never pass `--headed` to `agent-desktop`, never send global `press` / mouse events on the user desktop, and never mutate the system clipboard.
   - NEVER call `agent-desktop close-app` against NeoWarp (verified on this host to kill Winit auxiliary windows while leaving the main window orphaned).
5. **Zero C-Drive / Real-Profile Writes**:
   - All temp files, fixture repos, and isolated app data MUST live on `D:` under `.work/tmp/swarm/ui-baseline/` and `.work/runtime/swarm/ui-baseline/`.
   - Never touch `%APPDATA%`, `%LOCALAPPDATA%`, `references/warp/`, `~/.codex`, `~/.claude`, `~/.pi/agent`, or `~/.hermes`.

### Mode A: Headless Isolated Private Windows Desktop (Primary / Automated)
Use when capturing without interrupting the user:

1. **Create Isolated Desktop**: Load `.work/tools/gui-probes/desktop.ps1` and create a dedicated private Windows desktop (`CreateDesktopW`) **without calling `SwitchDesktop`**.
2. **Isolated Launch Env**:
   - `NEOWARP_BACKGROUND=1`
   - `NEOWARP_DATA_DIR=D:\dev\NeoWarp\.work\runtime\swarm\ui-baseline`
   - `WARP_INTEGRATION=1` (prevents URI-scheme / auto-start registry mutations)
   - `TEMP=D:\dev\NeoWarp\.work\tmp\swarm\ui-baseline`
   - `TMP=D:\dev\NeoWarp\.work\tmp\swarm\ui-baseline`
   - Pin the exact intended Rust `0.2.0` executable path (record binary path, size, and timestamp in `capture-manifest.json`).
3. **Window Sizing & Capture**:
   - Set exact client/window logical bounds to `1280 × 800` (accounting for DPI scale factor per `BITTER_LESSON.md` — physical `1280 × 800` @ 100%, `1920 × 1200` @ 150%).
   - Wait for bounded UI readiness (never blind fixed `sleep` alone; confirm window handle, painted non-uniform frame, and expected UI state).
   - Capture full raw PNG directly from the private desktop window (if 150% DPI is not available on the headless desktop session, capture 100% in Mode A and schedule 150% via Mode B on Screen 2 with user authorization — do NOT fake 150% by upscaling 100% PNGs!).
4. **Safe Shutdown**:
   - Close ONLY the verified main window HWND/PID via `.work/tools/gui-probes/close-task-window.ps1` with a fresh `ResultPath` inside `.work/`.
   - Wait for actual process exit and confirm zero lingering child shell / ConPTY / WSL processes spawned by the capture run.

### Mode B: Screen 2 Physical DPI Capture (Only When Needed for 150% DPI or Native DWM/Snap Check)
Use ONLY if Mode A cannot switch display scale to `150%` (`144 DPI`) or cannot exercise physical monitor DPI:

1. Pause active Goal / notify user and obtain explicit verification authorization first.
2. Operate **exclusively on Screen 2** configured at `150%` scaling (`144 DPI`); verify window origin lies strictly within Screen 2 monitor bounds before any capture.
3. Never click, focus, or cross cursor coordinates onto Screen 1.
4. Keep the same isolated `NEOWARP_DATA_DIR` / `WARP_INTEGRATION=1` profile and clean up via `close-task-window.ps1` afterward.

---

## 4. Raw PNG Verification & Manifest Contract

Per `.work/tools/gui-probes/README.md` and `BITTER_LESSON.md`:
- **Never judge black/broken frames from sparse diff thumbnails alone**: always inspect the raw PNG dimensions, alpha channel, and pixel histogram directly.
- **Never retouch, composite, upscale, or patch screenshots** to pass validation.
- **Pixel Spot Checks** (automated script in `ui-baseline` / `verifier-p0a`):
  1. Exact PNG dimensions match `1280 × 800` (`100%`) or `1920 × 1200` (`150%`).
  2. Scene 1 terminal canvas interior samples `#0C0C0C` (`±1` channel tolerance for compositor dithering; `0` tolerance expected for solid Campbell).
  3. Scene 3 diff body contains Campbell dark Codex CLI fills `#213A2B` (added) and `#4A221D` (removed), and card header samples `#1F1F1F` (`surface_2`).
  4. Scene 4 displays Projects left sidebar, bottom Toolbelt bar (`#151515` `surface_1`), and Rich Input box with CJK text.
  5. Scene 5 displays Settings nav rail and Appearance controls without blank/black regions.

### Required `capture-manifest.json` Schema (Written by P0a-W2 `ui-baseline`)
Store alongside the PNGs at `fixtures/ui-reference/capture-manifest.json` (or embedded in `fixtures/ui-reference/capture-report.md`):

```json
{
  "baseline_version": "0.2.0",
  "baseline_commit": "4189194008847275eca4e5f7b3f8ddc381bd2562",
  "captured_at_beijing": "yyyy-MM-dd HH:mm",
  "binary_path": "<absolute path to tested 0.2.0 binary>",
  "capture_mode": "private_desktop | screen_2_authorized",
  "scenes": [
    {
      "id": "01-empty-terminal",
      "dpi_pct": 100,
      "logical_size": [1280, 800],
      "physical_size": [1280, 800],
      "file": "01-empty-terminal-100dpi.png",
      "pixel_checks_passed": true
    }
  ]
}
```
