package swarm

import (
	"fmt"
	"strings"

	swarmcore "github.com/Rycen7822/NeoWarp/core/chat/swarm"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type workerSyncInput struct {
	page          swarmcore.WorkerTranscriptPage
	isActive      bool
	currentAction string
	workerKey     string
}

func sameWorkerSyncInput(a, b workerSyncInput) bool {
	return a.isActive == b.isActive &&
		a.currentAction == b.currentAction &&
		a.workerKey == b.workerKey &&
		sameWorkerTranscriptPage(a.page, b.page)
}

func renderWorkerDetailView(t kit.Tokens, st *PanelState, workerName string, actions Actions) {
	p := t.Palette
	sep := max(float32(1), float32(t.Ruler.PanelSeparatorWidth))
	workerSess := st.ensureWorkerSession()

	readSyncInput := func() workerSyncInput {
		snap := st.Snapshot.Get()
		m, _ := findMember(snap, workerName)
		page := st.WorkerTranscript.Get()
		if !matchesWorkerPage(page, workerName) && (m.ConversationID == "" || !strings.EqualFold(page.WorkerID, m.ConversationID)) {
			page = swarmcore.WorkerTranscriptPage{}
		}
		key := firstNonEmptyStr(page.WorkerID, m.ConversationID, workerName)
		return workerSyncInput{
			page:          page,
			isActive:      m.Group == swarmcore.GroupActive,
			currentAction: m.CurrentAction,
			workerKey:     key,
		}
	}

	applySync := func(in workerSyncInput) {
		syncWorkerSessionFromPage(
			workerSess,
			in.workerKey,
			in.page,
			in.isActive,
			in.currentAction,
			actions.ToolBlockBuilder,
		)
	}

	ui.WatchFunc(readSyncInput, func(cur, _ workerSyncInput) {
		applySync(cur)
	}, sameWorkerSyncInput)

	if host := actions.HostSession; host != nil {
		if host.FontScale != nil && workerSess.FontScale != nil {
			ui.Watch(host.FontScale.Get, func(scale, _ int) {
				clamped := chatui.ClampFontScale(scale)
				if workerSess.FontScale.Peek() != clamped {
					workerSess.FontScale.Set(clamped)
				}
			})
		}
		if host.ContentWidth != nil && workerSess.ContentWidth != nil {
			ui.Watch(host.ContentWidth.Get, func(cw, _ chatui.ContentWidth) {
				if workerSess.ContentWidth.Peek() != cw {
					workerSess.ContentWidth.Set(cw)
				}
			})
		}
		if host.ExpandHeights != nil && workerSess.ExpandHeights != nil {
			ui.Watch(host.ExpandHeights.Get, func(eh, _ chatui.ExpandHeights) {
				norm := chatui.NormalizeExpandHeights(eh)
				if workerSess.ExpandHeights.Peek() != norm {
					workerSess.ExpandHeights.Set(norm)
				}
			})
		}
	}

	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0)).Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(8),
			s.Padding(8, 12),
			s.NoShrink(true),
			s.Background(kit.ChatCanvas(p)),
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
				s.Hover(s.Background(kit.ChatSurfaceHover(p)), s.TextColor(kit.Color(p.TextMain))),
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
				renderAvatarBoxWithState(
					t, firstNonEmptyStr(m.Name, workerName), m.Group,
					isMemberActive(m), isMemberSleeping(m), 24, true,
				)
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
				s.Hover(s.Background(kit.ChatSurfaceHover(p)), s.TextColor(kit.Color(p.TextMain))),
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
			if len(workerSess.Rows.Get()) == 0 {
				return "empty"
			}
			return "items"
		})

		ui.Show(func() bool { return statusMemo.Get() == "items" }, func() {
			ui.Box().Style(
				s.Width(s.Fill),
				s.Grow(1),
				s.MinHeight(0),
				s.Overflow(s.Clip),
			).Children(func() {
				chatui.RenderTranscript(chatui.TranscriptProps{
					Tokens:  t,
					State:   workerSess,
					Actions: actions.ChatActions,
				})
			})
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
