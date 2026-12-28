package swarm

import (
	"fmt"
	"strings"

	swarmcore "github.com/Rycen7822/NeoWarp/core/chat/swarm"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

type workerStepEntry struct {
	key  string
	item swarmcore.WorkerStepItem
}

func workerStepEntriesEqual(a, b []workerStepEntry) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].key != b[i].key ||
			a[i].item.StepIndex != b[i].item.StepIndex ||
			a[i].item.Kind != b[i].item.Kind ||
			a[i].item.Text != b[i].item.Text ||
			a[i].item.Thinking != b[i].item.Thinking ||
			a[i].item.ToolName != b[i].item.ToolName ||
			a[i].item.ToolInput != b[i].item.ToolInput ||
			a[i].item.ToolOutput != b[i].item.ToolOutput ||
			a[i].item.IsError != b[i].item.IsError {
			return false
		}
		ae, be := a[i].item.ExitCode, b[i].item.ExitCode
		if (ae == nil) != (be == nil) || (ae != nil && *ae != *be) {
			return false
		}
	}
	return true
}

func renderWorkerDetailView(t kit.Tokens, st *PanelState, workerName string, actions Actions) {
	p := t.Palette
	sep := max(float32(1), float32(t.Ruler.PanelSeparatorWidth))
	mdOpts := buildSwarmMarkdownOptions(t, actions)

	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0)).Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(8),
			s.Padding(8, 12),
			s.NoShrink(true),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(0, 0, sep, 0),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			backBtn := ui.Box().Role(ui.RoleButton).Label(t.T(i18n.KeyChatSwarmBackToSwarm)).Focusable().Style(
				s.Width(24),
				s.Height(24),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Radius(kit.RadiusSM),
				s.TextColor(kit.Color(p.TextSub)),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(kit.Color(p.Surface2)), s.TextColor(kit.Color(p.TextMain))),
			)
			backBtn.OnClick(func() { st.CloseWorker() })
			backBtn.Children(func() { icons.Render(icons.ChevronLeft, 14) })

			ui.Dynamic(func() {
				snap := st.Snapshot.Get()
				m, _ := findMember(snap, workerName)
				page := st.WorkerTranscript.Get()
				if !matchesWorkerPage(page, workerName) && (m.ConversationID == "" || !strings.EqualFold(page.WorkerID, m.ConversationID)) {
					page = swarmcore.WorkerTranscriptPage{}
				}
				renderAvatarBox(t, firstNonEmptyStr(m.Name, workerName), m.Group, 24, true)
				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(1)).Children(func() {
					ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
						ui.Text("@"+firstNonEmptyStr(m.Name, workerName)).Style(
							kit.ApplyTerminalFont(t.TerminalFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.FontWeight(s.Semibold),
							s.TextColor(kit.Color(p.TextMain)),
							s.SingleLine(true),
						)
						ui.Text(t.T(i18n.KeyChatSwarmReadOnlyHint)).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.MicroFontMinSize),
							s.TextColor(kit.Color(p.TextSub)),
							s.NoWrap(true),
						)
					})
					var sub []string
					if model := firstNonEmptyStr(m.Model, page.Model); model != "" {
						sub = append(sub, model)
					}
					if totalTok := page.Usage.InputTokens + page.Usage.OutputTokens; totalTok > 0 {
						sub = append(sub, formatWorkerTokens(totalTok))
					}
					if m.WorkspacePath != "" {
						sub = append(sub, m.WorkspaceMode+" · "+m.WorkspacePath)
					}
					if len(sub) > 0 {
						ui.Text(strings.Join(sub, " · ")).Style(
							kit.ApplyTerminalFont(t.TerminalFont),
							s.FontSize(kit.MicroFontMinSize),
							s.TextColor(kit.Color(p.TextSub)),
							s.SingleLine(true),
							s.Ellipsis("…"),
						)
					}
				})
			})

			refreshBtn := ui.Box().Role(ui.RoleButton).Label("Refresh worker").Focusable().Style(
				s.Width(24),
				s.Height(24),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Radius(kit.RadiusSM),
				s.TextColor(kit.Color(p.TextSub)),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(kit.Color(p.Surface2)), s.TextColor(kit.Color(p.TextMain))),
			)
			refreshBtn.OnClick(func() {
				if actions.OnRefreshWorker != nil {
					actions.OnRefreshWorker(workerName)
				}
			})
			refreshBtn.Children(func() { icons.Render(icons.Refresh, 13) })
		})

		statusMemo := ui.NewMemo(func() string {
			if st.WorkerLoading.Get() {
				return "loading"
			}
			if st.WorkerError != nil && strings.TrimSpace(st.WorkerError.Get()) != "" {
				return "error"
			}
			if len(st.WorkerTranscript.Get().Items) == 0 {
				return "empty"
			}
			return "items"
		})
		itemsMemo := ui.NewMemoFunc(func() []workerStepEntry {
			page := st.WorkerTranscript.Get()
			if len(page.Items) == 0 {
				return nil
			}
			out := make([]workerStepEntry, len(page.Items))
			for i, item := range page.Items {
				out[i] = workerStepEntry{
					key:  fmt.Sprintf("%s:%d:%d:%s", page.WorkerID, i, item.StepIndex, item.Kind),
					item: item,
				}
			}
			return out
		}, workerStepEntriesEqual)

		ui.Show(func() bool { return statusMemo.Get() == "items" }, func() {
			list := ui.List(itemsMemo, func(e workerStepEntry) string {
				return e.key
			}, func(e workerStepEntry, _ ui.ListRow) {
				renderWorkerStepCard(t, e.item, mdOpts, sep)
			}).
				EstimatedRowHeight(72).
				Overscan(4).
				Style(
					s.Width(s.Fill),
					s.Grow(1),
					s.MinHeight(0),
					s.Padding(10, 12, 16, 12),
					s.Gap(8),
				)
			list.TrackScroll(st.WorkerScroll)
		}, func() {
			ui.Column().Style(
				s.Width(s.Fill),
				s.Grow(1),
				s.MinHeight(0),
				s.Padding(10, 12, 16, 12),
			).Children(func() {
				ui.Dynamic(func() {
					if st.WorkerLoading.Get() {
						ui.Text(t.T(i18n.KeyChatSwarmLoadingTranscript)).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.TextColor(kit.Color(p.TextSub)),
						)
						return
					}
					if st.WorkerError != nil {
						if errMsg := strings.TrimSpace(st.WorkerError.Get()); errMsg != "" {
							ui.Text(errMsg).Style(
								kit.ApplyUIFont(t.UIFont),
								s.FontSize(kit.CompactFontSize(t.UIFont)),
								s.TextColor(kit.Color(p.StatusError.Solid())),
							)
							return
						}
					}
					ui.Text(t.T(i18n.KeyChatSwarmEmptyTranscript)).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextSub)),
					)
				})
			})
		})
	})
}

func renderWorkerStepCard(t kit.Tokens, item swarmcore.WorkerStepItem, mdOpts *markdown.Options, sep float32) {
	p := t.Palette
	switch item.Kind {
	case "assignment":
		ui.Column().Style(
			s.Width(s.Fill),
			s.Padding(8, 10),
			s.Gap(4),
			s.Radius(kit.RadiusMD),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(sep),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			ui.Text(t.T(i18n.KeyChatSwarmAssignment)).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.MicroFontMinSize),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextSub)),
			)
			markdown.View(item.Text, mdOpts).Style(s.Width(s.Fill))
		})
	case "thinking":
		ui.Column().Style(
			s.Width(s.Fill),
			s.Padding(6, 10),
			s.BorderWidth(0, 0, 0, 2),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			ui.Text(item.Thinking).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.MicroFontMinSize),
				s.TextColor(kit.Color(p.TextSub)),
			)
		})
	case "tool_call":
		ui.Column().Style(
			s.Width(s.Fill),
			s.Padding(6, 9),
			s.Gap(3),
			s.Radius(kit.RadiusSM),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(sep),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			ui.Text(item.ToolName).Style(
				kit.ApplyTerminalFont(t.TerminalFont),
				s.FontSize(kit.MicroFontMinSize),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextMain)),
			)
			if item.ToolInput != "" {
				preview := item.ToolInput
				if r := []rune(preview); len(r) > 260 {
					preview = string(r[:260]) + "…"
				}
				ui.Text(preview).Style(
					kit.ApplyTerminalFont(t.TerminalFont),
					s.FontSize(kit.MicroFontMinSize),
					s.TextColor(kit.Color(p.TextSub)),
				)
			}
		})
	case "tool_result":
		borderCol := kit.Color(p.Outline)
		if item.IsError {
			borderCol = kit.Color(p.StatusError.Solid())
		}
		ui.Column().Style(
			s.Width(s.Fill),
			s.Padding(6, 9),
			s.Gap(2),
			s.Radius(kit.RadiusSM),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(sep),
			s.BorderColor(borderCol),
		).Children(func() {
			if item.ExitCode != nil {
				ui.Text(fmt.Sprintf("exit %d", *item.ExitCode)).Style(
					kit.ApplyTerminalFont(t.TerminalFont),
					s.FontSize(kit.MicroFontMinSize),
					s.TextColor(borderCol),
				)
			}
			preview := item.ToolOutput
			if r := []rune(preview); len(r) > 480 {
				preview = string(r[:480]) + "…"
			}
			ui.Text(preview).Style(
				kit.ApplyTerminalFont(t.TerminalFont),
				s.FontSize(kit.MicroFontMinSize),
				s.TextColor(kit.Color(p.TextSub)),
			)
		})
	default:
		if strings.TrimSpace(item.Text) != "" {
			markdown.View(item.Text, mdOpts).Style(s.Width(s.Fill))
		}
	}
}

func formatWorkerTokens(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM tok", float64(n)/1_000_000)
	case n >= 1000:
		return fmt.Sprintf("%.1fk tok", float64(n)/1000)
	default:
		return fmt.Sprintf("%d tok", n)
	}
}
