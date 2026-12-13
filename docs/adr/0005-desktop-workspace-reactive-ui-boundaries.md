# ADR 0005: Desktop Workspace Reactive UI Update Boundaries

## Context

`internal/desktop/workspace` bridges asynchronous PTY/shell metadata events (OSC 7 working-directory changes, OSC 133 prompt markers, title updates, process exit) and interactive split-pane divider drags onto MyGo's single-threaded reactive UI (`ui.Signal` and `ui.Context.Post`).

## Decisions

1. **Reactive change-kind partitioning (`internal/desktop/workspace/workspace.go`, `internal/desktop/workspace/view.go`)**
   - `session.ChangeStructure` bumps `treeRev` to remount the split-pane widget tree.
   - `session.ChangeFocus` bumps `overlayRev` synchronously on the UI thread to repaint chrome/focus overlays without remounting live terminals.
   - `session.ChangeMetadata` marshals overlay invalidation asynchronously through `bumpOverlayAsync`.
   - `session.ChangeResize` is an intentional no-op in `onManagerChange`: interactive split-divider drags mutate the live MyGo `SplitPercent` signal directly, and persisting the ratio back to the headless `SplitTree` inside `ui.Watch` must not write reactive signals or remount terminal widgets.

2. **Frame-coalesced UI thread marshaling (`internal/desktop/workspace/workspace.go`)**
   - `bumpOverlayAsync` marshals background PTY metadata updates onto the MyGo UI thread via `ui.Context.Post` so reader goroutines never mutate `ui.Signal` concurrently.
   - Rapid metadata bursts (e.g., high-frequency OSC title/prompt output across multiple tabs) are coalesced to at most one UI flush per frame interval after a short immediate burst budget so MyGo's `Post` drain loop never starves rendering or input handling.

## Consequences

- Interactive split resizing never remounts active PTY views or triggers MyGo `OwnedWrites` violations inside `ui.Watch`.
- Heavy background terminal metadata traffic remains thread-safe and bounded in UI frame cost.
