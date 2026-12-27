package swarm

import (
	"fmt"
	"sync/atomic"
	"time"

	swarmcore "github.com/Rycen7822/NeoWarp/core/chat/swarm"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

var replaySpeedSteps = []float32{0.5, 1, 2, 4}

func renderGraphTab(t kit.Tokens, st *PanelState, actions Actions) {
	p := t.Palette
	sep := max(float32(1), float32(t.Ruler.PanelSeparatorWidth))
	var playGen atomic.Uint64
	var activeTimer atomic.Pointer[time.Timer]

	stopPlayback := func() {
		playGen.Add(1)
		if tm := activeTimer.Swap(nil); tm != nil {
			tm.Stop()
		}
		if st.GraphPlaying.Peek() {
			st.GraphPlaying.Set(false)
		}
	}
	ui.OnCleanup(stopPlayback)

	var scheduleNextStep func(gen uint64)
	scheduleNextStep = func(gen uint64) {
		if playGen.Load() != gen || !st.GraphPlaying.Peek() {
			return
		}
		snap := st.Snapshot.Peek()
		cur := st.GraphSeq.Peek()
		if cur >= snap.TotalPosts {
			stopPlayback()
			return
		}
		delay := computeReplayStepDelay(snap, cur, st.GraphPacing.Peek(), st.GraphSpeed.Peek())
		uiCtx := ui.Current()
		var tm *time.Timer
		tm = time.AfterFunc(delay, func() {
			if playGen.Load() != gen {
				return
			}
			advance := func() {
				if playGen.Load() != gen || !st.GraphPlaying.Peek() {
					return
				}
				latest := st.Snapshot.Peek()
				nextSeq := st.GraphSeq.Peek() + 1
				if nextSeq >= latest.TotalPosts {
					st.GraphSeq.Set(latest.TotalPosts)
					stopPlayback()
					return
				}
				st.GraphSeq.Set(nextSeq)
				scheduleNextStep(gen)
			}
			if uiCtx != nil {
				uiCtx.Post(advance)
			}
		})
		if prev := activeTimer.Swap(tm); prev != nil {
			prev.Stop()
		}
	}

	togglePlay := func() {
		if st.GraphPlaying.Peek() {
			stopPlayback()
			return
		}
		snap := st.Snapshot.Peek()
		if snap.TotalPosts <= 0 {
			return
		}
		st.GraphLive.Set(false)
		if st.GraphSeq.Peek() >= snap.TotalPosts || st.GraphSeq.Peek() <= 0 {
			st.GraphSeq.Set(1)
		}
		gen := playGen.Add(1)
		st.GraphPlaying.Set(true)
		scheduleNextStep(gen)
	}

	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0)).Children(func() {
		renderReplayTransportBar(t, st, stopPlayback, togglePlay, sep)
		renderGraphControlsBar(t, st, actions, sep)

		ui.Box().Style(
			s.Width(s.Fill),
			s.Grow(1),
			s.MinHeight(220),
			s.Overflow(s.Clip),
			s.Background(kit.Color(p.Raw.Background)),
		).Children(func() {
			ui.Dynamic(func() {
				if st.GraphMode.Get() == GraphMentions {
					renderMentionsCanvas(t, st, actions)
					return
				}
				renderHiveCanvas(t, st, actions)
			})
		})

		renderGraphLegendBar(t, st, sep)
	})
}

func renderReplayTransportBar(
	t kit.Tokens,
	st *PanelState,
	stopPlayback func(),
	togglePlay func(),
	sep float32,
) {
	p := t.Palette
	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(4),
		s.Padding(8, 12, 6, 12),
		s.NoShrink(true),
		s.BorderWidth(0, 0, sep, 0),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		renderTransportBtn(t, "Jump to start", "|<", false, func() {
			stopPlayback()
			st.GraphLive.Set(false)
			if st.Snapshot.Peek().TotalPosts > 0 {
				st.GraphSeq.Set(1)
			}
		})
		renderTransportBtn(t, "Previous post", "<", false, func() {
			stopPlayback()
			st.GraphLive.Set(false)
			cur := st.GraphSeq.Peek()
			if cur > 1 {
				st.GraphSeq.Set(cur - 1)
			}
		})
		playBtn := ui.Row().Role(ui.RoleButton).Label("Play or pause replay").Focusable().Style(
			s.Width(28),
			s.Height(26),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Radius(kit.RadiusSM),
			s.Background(kit.Color(p.Surface2)),
			s.TextColor(kit.Color(p.TextMain)),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(p.Surface3))),
			s.NoShrink(true),
		)
		playBtn.OnClick(togglePlay)
		playBtn.Children(func() {
			ui.Dynamic(func() {
				if st.GraphPlaying.Get() {
					ui.Text("||").Style(
						kit.ApplyTerminalFont(t.TerminalFont),
						s.FontSize(kit.MicroFontMinSize),
						s.FontWeight(s.Semibold),
					)
					return
				}
				icons.Render(icons.Play, 12)
			})
		})
		renderTransportBtn(t, "Next post", ">", false, func() {
			stopPlayback()
			snap := st.Snapshot.Peek()
			cur := st.GraphSeq.Peek()
			if cur < snap.TotalPosts {
				st.GraphSeq.Set(cur + 1)
				if cur+1 >= snap.TotalPosts {
					st.GraphLive.Set(true)
				} else {
					st.GraphLive.Set(false)
				}
			}
		})

		renderReplayScrubber(t, st, stopPlayback)

		liveBtn := ui.Row().Role(ui.RoleButton).Label("Jump to live").Focusable().Style(
			s.Height(24),
			s.Align(s.Center),
			s.Gap(5),
			s.Padding(0, 8),
			s.Radius(kit.RadiusSM),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(p.Surface2))),
			s.NoShrink(true),
		)
		liveBtn.OnClick(func() {
			stopPlayback()
			st.GraphLive.Set(true)
			st.GraphSeq.Set(st.Snapshot.Peek().TotalPosts)
		})
		liveBtn.Children(func() {
			ui.Dynamic(func() {
				isLive := st.GraphLive.Get()
				dotCol := kit.Color(p.TextSub)
				ink := kit.Color(p.TextSub)
				if isLive {
					dotCol = kit.Color(p.StatusGreen.Solid())
					ink = kit.Color(p.TextMain)
				}
				ui.Box().Style(s.Width(6), s.Height(6), s.Radius(3), s.Background(dotCol))
				ui.Text(t.T(i18n.KeyChatSwarmStatusLive)).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.MicroFontMinSize),
					s.FontWeight(s.Medium),
					s.TextColor(ink),
					s.NoWrap(true),
				)
			})
		})
	})
}

func renderTransportBtn(t kit.Tokens, label, glyph string, active bool, onClick func()) {
	p := t.Palette
	bg := s.Transparent
	if active {
		bg = kit.Color(p.Surface2)
	}
	btn := ui.Box().Role(ui.RoleButton).Label(label).Focusable().Style(
		s.Width(24),
		s.Height(24),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Radius(kit.RadiusSM),
		s.Background(bg),
		s.TextColor(kit.Color(p.TextSub)),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(kit.Color(p.Surface2)), s.TextColor(kit.Color(p.TextMain))),
		s.NoShrink(true),
	)
	btn.OnClick(onClick)
	btn.Children(func() {
		ui.Text(glyph).Style(
			kit.ApplyTerminalFont(t.TerminalFont),
			s.FontSize(kit.MicroFontMinSize),
			s.FontWeight(s.Medium),
		)
	})
}

func renderReplayScrubber(t kit.Tokens, st *PanelState, stopPlayback func()) {
	p := t.Palette
	var dragging bool
	track := ui.Box().Role(ui.RoleButton).Label("Timeline scrubber").Style(
		s.Grow(1),
		s.MinWidth(60),
		s.Height(22),
		s.Margin(0, 4),
		s.Cursor(s.CursorPointer),
	)
	applyX := func(x float32) {
		b := track.Bounds()
		if b.W <= 0 {
			return
		}
		total := st.Snapshot.Peek().TotalPosts
		if total <= 0 {
			return
		}
		frac := max(float32(0), min(float32(1), (x-6)/max(b.W-12, 1)))
		seq := max(1, int(frac*float32(total-1)+0.5)+1)
		stopPlayback()
		st.GraphSeq.Set(seq)
		st.GraphLive.Set(seq >= total)
	}
	track.OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			dragging = true
			applyX(ev.X)
		case ui.PointerMove:
			if dragging {
				applyX(ev.X)
			}
		case ui.PointerRelease, ui.PointerCancel:
			dragging = false
		}
	})
	track.Draw(func(pa *ui.Painter, r ui.Rect) {
		total := st.Snapshot.Peek().TotalPosts
		cur := st.GraphSeq.Peek()
		frac := float32(1)
		if total > 1 {
			frac = max(float32(0), min(float32(1), float32(cur-1)/float32(total-1)))
		}
		pad := float32(6)
		tw := max(r.W-pad*2, 1)
		cy := r.Y + r.H/2
		pa.Fill(ui.Rect{X: r.X + pad, Y: cy - 1.5, W: tw, H: 3}, kit.Color(p.Surface3), 1.5)
		pa.Fill(ui.Rect{X: r.X + pad, Y: cy - 1.5, W: tw * frac, H: 3}, kit.Color(p.Raw.Foreground.Solid()), 1.5)
		kx := r.X + pad + tw*frac
		pa.Fill(ui.Rect{X: kx - 4.5, Y: cy - 4.5, W: 9, H: 9}, kit.Color(p.Raw.Foreground.Solid()), 4.5)
	})
	ui.Watch(st.GraphSeq.Get, func(_, _ int) { track.Repaint() })
	ui.Watch(func() uint64 { return st.Snapshot.Get().Revision }, func(_, _ uint64) { track.Repaint() })
}

func renderGraphControlsBar(t kit.Tokens, st *PanelState, actions Actions, sep float32) {
	p := t.Palette
	c := ui.Current()
	nowFn := func() time.Time {
		if c != nil {
			return c.Now()
		}
		return time.Now()
	}
	mountWall := time.Now()
	mountClock := nowFn()
	wallNow := func() time.Time {
		return mountWall.Add(nowFn().Sub(mountClock))
	}
	liveNow := ui.NewSignal(wallNow())
	isLiveTicking := func() bool {
		return st.Snapshot.Get().Status == swarmcore.StatusLive && st.GraphLive.Get()
	}
	isLiveTickingPeek := func() bool {
		return st.Snapshot.Peek().Status == swarmcore.StatusLive && st.GraphLive.Peek()
	}
	var cancelTick func()
	stopTick := func() {
		if cancelTick != nil {
			cancelTick()
			cancelTick = nil
		}
	}
	var scheduleTick func()
	scheduleTick = func() {
		stopTick()
		if c == nil || !isLiveTickingPeek() {
			return
		}
		snap := st.Snapshot.Peek()
		cur := wallNow()
		elapsed := swarmcore.ElapsedDurationSec(snap, snap.TotalPosts, true, cur)
		delay := time.Second - time.Duration(cur.Nanosecond())
		if elapsed >= 3600 {
			remSec := 60 - (elapsed % 60)
			if remSec <= 0 {
				remSec = 60
			}
			delay = time.Duration(remSec)*time.Second - time.Duration(cur.Nanosecond())
		}
		if delay < 50*time.Millisecond {
			delay = time.Second
		}
		cancelTick = c.After(delay, func() {
			cancelTick = nil
			if !isLiveTickingPeek() {
				return
			}
			liveNow.Set(wallNow())
			scheduleTick()
		})
	}
	ui.Watch(isLiveTicking, func(live, _ bool) {
		if live {
			liveNow.Set(wallNow())
			scheduleTick()
			return
		}
		stopTick()
	})
	if isLiveTickingPeek() {
		scheduleTick()
	}
	ui.OnCleanup(stopTick)

	ui.Column().Style(
		s.Width(s.Fill),
		s.Padding(6, 12),
		s.Gap(6),
		s.NoShrink(true),
		s.BorderWidth(0, 0, sep, 0),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
			ui.Dynamic(func() {
				snap := st.Snapshot.Get()
				seq := st.GraphSeq.Get()
				liveMode := st.GraphLive.Get()
				if seq <= 0 || seq > snap.TotalPosts {
					seq = snap.TotalPosts
				}
				var now time.Time
				if liveMode && snap.Status == swarmcore.StatusLive {
					now = liveNow.Get()
				}
				dur := swarmcore.FormatDurationCompact(swarmcore.ElapsedDurationSec(snap, seq, liveMode, now))
				ui.Text(t.Tf(i18n.KeyChatSwarmGraphPostsOverFmt, seq, dur)).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.MicroFontMinSize),
					s.FontWeight(s.Medium),
					s.TextColor(kit.Color(p.TextSub)),
					s.SingleLine(true),
				)
			})
			ui.Spacer()
			renderGraphModeToggle(t, st)
		})

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
			pacingBtn := ui.Row().Role(ui.RoleButton).Label("Cycle pacing").Focusable().Style(
				s.Height(22),
				s.Align(s.Center),
				s.Gap(4),
				s.Padding(0, 6),
				s.Radius(kit.RadiusSM),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(kit.Color(p.Surface2))),
			)
			pacingBtn.OnClick(func() {
				if st.GraphPacing.Peek() == PacingEven {
					st.GraphPacing.Set(PacingRealtime)
				} else {
					st.GraphPacing.Set(PacingEven)
				}
			})
			pacingBtn.Children(func() {
				ui.Dynamic(func() {
					lbl := t.T(i18n.KeyChatSwarmGraphEvenPacing)
					if st.GraphPacing.Get() == PacingRealtime {
						lbl = t.T(i18n.KeyChatSwarmGraphRealTime)
					}
					ui.Text(lbl).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.MicroFontMinSize),
						s.TextColor(kit.Color(p.TextSub)),
						s.NoWrap(true),
					)
				})
				ui.Box().Style(s.TextColor(kit.Color(p.TextSub))).Children(func() { icons.Render(icons.ChevronDown, 10) })
			})

			speedBtn := ui.Row().Role(ui.RoleButton).Label("Cycle speed").Focusable().Style(
				s.Height(22),
				s.Align(s.Center),
				s.Gap(4),
				s.Padding(0, 6),
				s.Radius(kit.RadiusSM),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(kit.Color(p.Surface2))),
			)
			speedBtn.OnClick(func() {
				cur := st.GraphSpeed.Peek()
				next := replaySpeedSteps[0]
				for i, v := range replaySpeedSteps {
					if v == cur && i+1 < len(replaySpeedSteps) {
						next = replaySpeedSteps[i+1]
						break
					}
				}
				st.GraphSpeed.Set(next)
			})
			speedBtn.Children(func() {
				ui.Dynamic(func() {
					sp := st.GraphSpeed.Get()
					txt := fmt.Sprintf("%g×", sp)
					ui.Text(txt).Style(
						kit.ApplyTerminalFont(t.TerminalFont),
						s.FontSize(kit.MicroFontMinSize),
						s.TextColor(kit.Color(p.TextSub)),
						s.NoWrap(true),
					)
				})
				ui.Box().Style(s.TextColor(kit.Color(p.TextSub))).Children(func() { icons.Render(icons.ChevronDown, 10) })
			})

			ui.Dynamic(func() {
				if st.GraphMode.Get() != GraphMentions {
					return
				}
				renderMiniSwitch(t, t.T(i18n.KeyChatSwarmGraphHideInactive), st.GraphHideInactive)
				renderMiniSwitch(t, t.T(i18n.KeyChatSwarmGraphExpandAll), st.GraphExpandAll)
				ui.Spacer()
				expBtn := ui.Row().Role(ui.RoleButton).Label(t.T(i18n.KeyChatSwarmGraphExportSVG)).Focusable().Style(
					s.Height(22),
					s.Align(s.Center),
					s.Gap(4),
					s.Padding(0, 6),
					s.Radius(kit.RadiusSM),
					s.TextColor(kit.Color(p.TextSub)),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(kit.Color(p.Surface2)), s.TextColor(kit.Color(p.TextMain))),
				)
				expBtn.OnClick(func() {
					if actions.OnExportSVG == nil {
						return
					}
					snap := st.Snapshot.Peek()
					g := swarmcore.BuildMentionsGraph(snap, swarmcore.GraphOptions{
						MaxSeq:       st.GraphSeq.Peek(),
						HideInactive: st.GraphHideInactive.Peek(),
						ExpandAll:    st.GraphExpandAll.Peek(),
					})
					actions.OnExportSVG(ExportMentionsSVG(g, t.Palette))
				})
				expBtn.Children(func() {
					icons.Render(icons.Download, 11)
					ui.Text(t.T(i18n.KeyChatSwarmGraphExportSVG)).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.MicroFontMinSize),
						s.NoWrap(true),
					)
				})
			})
		})
	})
}

func renderGraphModeToggle(t kit.Tokens, st *PanelState) {
	p := t.Palette
	ui.Row().Style(
		s.Padding(2),
		s.Radius(kit.RadiusSM),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(1),
		s.BorderColor(kit.Color(p.Outline)),
		s.NoShrink(true),
	).Children(func() {
		renderModeSeg := func(mode GraphMode, label string) {
			btn := ui.Box().Role(ui.RoleButton).Label(label).Focusable().Style(
				s.Padding(2, 9),
				s.Radius(kit.RadiusSM),
				s.Cursor(s.CursorPointer),
				s.Dynamic(func() s.Attr {
					if st.GraphMode.Get() == mode {
						return s.Of(s.Background(kit.Color(p.Surface3)), s.TextColor(kit.Color(p.TextMain)))
					}
					return s.Of(s.Background(s.Transparent), s.TextColor(kit.Color(p.TextSub)))
				}),
			)
			btn.OnClick(func() { st.GraphMode.Set(mode) })
			btn.Children(func() {
				ui.Text(label).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.MicroFontMinSize),
					s.FontWeight(s.Medium),
					s.NoWrap(true),
				)
			})
		}
		renderModeSeg(GraphHive, t.T(i18n.KeyChatSwarmGraphHive))
		renderModeSeg(GraphMentions, t.T(i18n.KeyChatSwarmGraphMentions))
	})
}

func renderMiniSwitch(t kit.Tokens, label string, sig *ui.Signal[bool]) {
	p := t.Palette
	row := ui.Row().Role(ui.RoleButton).Label(label).Focusable().Style(
		s.Align(s.Center),
		s.Gap(5),
		s.Cursor(s.CursorPointer),
		s.NoShrink(true),
	)
	row.OnClick(func() { sig.Set(!sig.Peek()) })
	row.Children(func() {
		pill := ui.Box().Style(s.Width(24), s.Height(14), s.NoShrink(true))
		pill.Draw(func(pa *ui.Painter, r ui.Rect) {
			on := sig.Peek()
			bg := kit.Color(p.Surface3)
			knobX := r.X + 2
			if on {
				bg = kit.Color(p.Raw.Foreground.Solid()).Alpha(0.75)
				knobX = r.X + r.W - 12
			}
			pa.Fill(r, bg, 7)
			pa.Fill(ui.Rect{X: knobX, Y: r.Y + 2, W: 10, H: 10}, kit.Color(p.Raw.Background.Solid()), 5)
		})
		ui.Watch(sig.Get, func(_, _ bool) { pill.Repaint() })
		ui.Text(label).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.MicroFontMinSize),
			s.TextColor(kit.Color(p.TextSub)),
			s.NoWrap(true),
		)
	})
}

func renderGraphLegendBar(t kit.Tokens, st *PanelState, sep float32) {
	p := t.Palette
	ui.Box().Style(
		s.Width(s.Fill),
		s.Padding(8, 12),
		s.NoShrink(true),
		s.BorderWidth(sep, 0, 0, 0),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		ui.Dynamic(func() {
			if st.GraphMode.Get() == GraphMentions {
				snap := st.Snapshot.Get()
				ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
					ui.Row().Style(s.Align(s.Center), s.Gap(12)).Children(func() {
						renderLegendSwatch(t, "→", kit.Color(p.TextSub), t.T(i18n.KeyChatSwarmLegendMentionWidth))
						renderLegendSwatch(t, "-->", kit.Color(p.TextSub), t.T(i18n.KeyChatSwarmLegendViaAll))
						renderLegendSwatch(t, "◌", kit.Color(p.TextSub), t.T(i18n.KeyChatSwarmLegendNoMention))
					})
					if snap.AllMentionPosts > 0 {
						ui.Text(t.Tf(i18n.KeyChatSwarmLegendAllPostsFmt, snap.AllMentionPosts)).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.MicroFontMinSize),
							s.TextColor(kit.Color(p.TextSub)),
						)
					}
				})
				return
			}
			ui.Row().Style(s.Align(s.Center), s.Gap(14)).Children(func() {
				renderLegendSwatch(t, "—", kit.Color(p.StatusGreen.Solid()), t.T(i18n.KeyChatSwarmLegendTasksDone))
				renderLegendSwatch(t, "—", kit.Color(p.StatusWarning.Solid()), t.T(i18n.KeyChatSwarmLegendJustSent))
				renderLegendSwatch(t, "-->", kit.Color(p.StatusWarning.Solid()), t.T(i18n.KeyChatSwarmLegendWaitingOn))
			})
		})
	})
}

func renderLegendSwatch(t kit.Tokens, symbol string, col s.Color, label string) {
	p := t.Palette
	ui.Row().Style(s.Align(s.Center), s.Gap(5), s.NoShrink(true)).Children(func() {
		ui.Text(symbol).Style(
			kit.ApplyTerminalFont(t.TerminalFont),
			s.FontSize(kit.MicroFontMinSize),
			s.FontWeight(s.Semibold),
			s.TextColor(col),
			s.NoWrap(true),
		)
		ui.Text(label).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.MicroFontMinSize),
			s.TextColor(kit.Color(p.TextSub)),
			s.NoWrap(true),
		)
	})
}

func computeReplayStepDelay(snap swarmcore.Snapshot, curSeq int, pacing PacingMode, speed float32) time.Duration {
	if speed <= 0 {
		speed = 1
	}
	baseMs := float64(420)
	if pacing == PacingRealtime && curSeq > 0 {
		var tCur, tNext int64
		for _, p := range snap.Posts {
			if p.Seq == curSeq {
				tCur = p.UnixSec
			} else if p.Seq == curSeq+1 {
				tNext = p.UnixSec
				break
			}
		}
		if tCur > 0 && tNext > tCur {
			delta := float64(tNext-tCur) * 150
			baseMs = max(140, min(1600, delta))
		}
	}
	return time.Duration(baseMs/float64(speed)) * time.Millisecond
}
