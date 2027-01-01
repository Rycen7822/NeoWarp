package desktop_ui_test

import (
	"fmt"
	"image/color"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/desktop/bots"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/projects"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func motionTestTokens() kit.Tokens {
	def := config.DefaultSettings()
	return kit.TokensFromTheme(theme.Campbell(), def.UIFont, def.TerminalFont)
}

func sameRGB(a color.RGBA, b s.Color) bool {
	return a.R == b.R && a.G == b.G && a.B == b.B
}

func TestDesktopMotionNoDriftToggleAndSegmentedControls(t *testing.T) {
	tokens := motionTestTokens()
	p := tokens.Palette
	accent := kit.AccentFill(p)
	bg := kit.Color(p.Raw.Background)

	spacerH := ui.NewSignal(float32(0))
	boxW := ui.NewSignal(float32(360))
	checked := ui.NewSignal(true)
	seg := ui.NewSignal("b")

	tt := ui.NewTester(func() {
		ui.Column().Style(s.Size(420, 320), s.Padding(12), s.Background(bg)).Children(func() {
			ui.Dynamic(func() {
				h := spacerH.Get()
				w := boxW.Get()
				ui.Untrack(func() struct{} {
					if h > 0 {
						ui.Box().Style(s.Width(s.Fill), s.Height(h), s.NoShrink(true))
					}
					ui.Column().Style(s.Width(w), s.Gap(12)).Children(func() {
						ui.ButtonBase().Label("Drift Guard Toggle").OnClick(func() {
							checked.Set(!checked.Peek())
						}).Style(s.Size(38, 20), s.Background(s.Transparent), s.BorderWidth(0)).Children(func() {
							kit.RenderToggleTrack(kit.ToggleTrackSpec{
								Key:            "drift-guard-toggle",
								On:             checked.Get(),
								Width:          38,
								Height:         20,
								ThumbSize:      16,
								BorderWidth:    1,
								OffTrackBg:     kit.Color(p.Surface2),
								OnTrackBg:      accent,
								OffTrackBorder: kit.Color(p.Outline),
								OnTrackBorder:  accent,
								OffThumbBg:     kit.ControlThumb(p),
								OnThumbBg:      kit.ControlThumb(p),
							})
						})
						kit.SegmentedControl(kit.SegmentedProps{
							Tokens:   tokens,
							Label:    "Drift Guard Mode",
							Selected: seg.Get(),
							Options: []kit.SegmentedOption{
								{ID: "a", Label: "Alpha"},
								{ID: "b", Label: "Beta"},
							},
							OnSelect: func(id string) { seg.Set(id) },
						})
					})
					return struct{}{}
				})
			})
		})
	}, 420, 320)
	defer tt.Close()

	tt.Frame()
	if tt.Animating() || tt.FrameRequested() {
		t.Fatal("expected initial Toggle and SegmentedControl at rest")
	}

	beforeTog, ok := tt.Find("Drift Guard Toggle")
	if !ok {
		t.Fatal("missing Drift Guard Toggle")
	}
	beforeSeg, ok := tt.Find("Drift Guard Mode")
	if !ok {
		t.Fatal("missing Drift Guard Mode")
	}

	spacerH.Set(96)
	boxW.Set(280)
	tt.Frame()

	afterTog, ok := tt.Find("Drift Guard Toggle")
	if !ok || afterTog.Y-beforeTog.Y < 90 {
		t.Fatalf("expected Toggle to shift down by >=90px, before=%+v after=%+v", beforeTog, afterTog)
	}
	afterSeg, ok := tt.Find("Drift Guard Mode")
	if !ok || afterSeg.Y-beforeSeg.Y < 90 {
		t.Fatalf("expected SegmentedControl to shift down by >=90px, before=%+v after=%+v", beforeSeg, afterSeg)
	}
	if tt.Animating() || tt.FrameRequested() {
		t.Fatal("vertical layout shift + width resize must not start drift animation on Toggle or SegmentedControl")
	}

	img := tt.Image()
	oldTogPx := img.RGBAAt(int(beforeTog.X+beforeTog.W*0.25), int(beforeTog.Y+beforeTog.H/2))
	newTogPx := img.RGBAAt(int(afterTog.X+afterTog.W*0.25), int(afterTog.Y+afterTog.H/2))
	if sameRGB(oldTogPx, accent) {
		t.Fatalf("Toggle accent fill remained floating at stale Y=%v: px=%v", beforeTog.Y, oldTogPx)
	}
	if !sameRGB(newTogPx, accent) {
		t.Fatalf("Toggle accent fill detached from shifted row %+v: px=%v want=%v", afterTog, newTogPx, accent)
	}
	oldSegPx := img.RGBAAt(int(beforeSeg.X+beforeSeg.W-6), int(beforeSeg.Y+6))
	newSegPx := img.RGBAAt(int(afterSeg.X+afterSeg.W-6), int(afterSeg.Y+6))
	if oldSegPx == newSegPx {
		t.Fatalf("SegmentedControl pill failed to move immediately with shifted track: old=%v new=%v", oldSegPx, newSegPx)
	}
}

func TestDesktopMotionNoDriftProjectsSidebarOnUpperSectionCollapse(t *testing.T) {
	tokens := motionTestTokens()
	st := projects.NewState()
	st.SetCatalog(rpcv1.CatalogSnapshot{
		Projects: []rpcv1.Project{
			{ID: "p-1", DisplayName: "Alpha"},
			{ID: "p-2", DisplayName: "NeoWarp"},
		},
		Workspaces: []rpcv1.Workspace{
			{ID: "ws-1", ProjectID: "p-1", DisplayName: "main", Branch: "main"},
			{ID: "ws-2", ProjectID: "p-2", DisplayName: "main", Branch: "main"},
		},
	})
	st.SetOpenChats([]rpcv1.ChatSessionSummary{
		{SessionID: "chat-2", WorkspaceID: "ws-2", Agent: "agy", Title: "Feature Upgrade", Status: "completed"},
	})
	st.SelectByPointer("ws-2", "chat-2")

	upperExpanded := ui.NewSignal(true)
	sideW := ui.NewSignal(float32(320))
	tt := ui.NewTester(func() {
		ui.Column().Style(s.Dynamic(func() s.Attr {
			return s.Of(s.Width(sideW.Get()), s.Height(560))
		})).Children(func() {
			ui.Dynamic(func() {
				topH := float32(36)
				if upperExpanded.Get() {
					topH = 120
				}
				ui.Untrack(func() struct{} {
					ui.Box().Style(s.Width(s.Fill), s.Height(topH), s.NoShrink(true), s.Background(kit.Color(tokens.Palette.Surface1)))
					ui.Box().Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(0)).Children(func() {
						projects.Panel(projects.Props{Tokens: tokens, State: st})
					})
					return struct{}{}
				})
			})
		})
	}, 360, 560)
	defer tt.Close()

	tt.Frame()
	tt.Advance(240 * time.Millisecond)

	beforeRow, ok := tt.Find("Agent Feature Upgrade")
	if !ok {
		t.Fatal("missing Agent Feature Upgrade row before collapse")
	}
	beforeImg := tt.Image()
	activeWashPx := beforeImg.RGBAAt(int(beforeRow.X+beforeRow.W-4), int(beforeRow.Y+beforeRow.H/2))
	canvasPx := beforeImg.RGBAAt(int(beforeRow.X+beforeRow.W-4), int(beforeRow.Y+beforeRow.H+16))
	if activeWashPx == canvasPx {
		t.Fatalf("expected active selection wash to contrast with canvas: active=%v canvas=%v", activeWashPx, canvasPx)
	}

	upperExpanded.Set(false)
	tt.Frame()

	afterRow, ok := tt.Find("Agent Feature Upgrade")
	if !ok || beforeRow.Y-afterRow.Y < 70 {
		t.Fatalf("expected Agent Feature Upgrade row to move up >=70px, before=%+v after=%+v", beforeRow, afterRow)
	}
	if tt.Animating() {
		t.Fatal("collapsing upper section above Projects sidebar must not detach/glide active selection box")
	}
	afterImg := tt.Image()
	newRowPx := afterImg.RGBAAt(int(afterRow.X+afterRow.W-4), int(afterRow.Y+afterRow.H/2))
	staleOldPx := afterImg.RGBAAt(int(beforeRow.X+beforeRow.W-4), int(beforeRow.Y+beforeRow.H/2))
	if newRowPx != activeWashPx {
		t.Fatalf("active highlight detached from shifted row %+v: got=%v want=%v", afterRow, newRowPx, activeWashPx)
	}
	if staleOldPx == activeWashPx {
		t.Fatalf("stale active highlight remained floating at pre-collapse Y=%v: got=%v", beforeRow.Y, staleOldPx)
	}

	sideW.Set(260)
	tt.Frame()
	if tt.Animating() {
		t.Fatal("resizing Projects sidebar width must not start highlight lag animation")
	}

	st.SelectByPointer("ws-1", "")
	tt.Frame()
	if !tt.Animating() {
		t.Fatal("genuine pointer switch to another row must still glide smoothly")
	}
	tt.Advance(240 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("pointer glide must settle cleanly")
	}
}

func TestDesktopMotionNoDriftBotsSidebarOnUpperSectionCollapse(t *testing.T) {
	tokens := motionTestTokens()
	mod := bots.NewModule(nil)
	mod.State.Bots.Set([]bots.BotSummary{{
		ID:   "b-1",
		Name: "Scout",
		Chats: []bots.BotChatNode{
			{ID: "main", Title: "Main chat"},
			{ID: "ops", Title: "Ops chat"},
		},
	}})
	activeChat := ui.NewSignal("bot-b-1-main")
	mod.State.MarkPointerNav("chat:bot-b-1-main")
	upperExpanded := ui.NewSignal(true)
	sideW := ui.NewSignal(float32(280))

	tt := ui.NewTester(func() {
		ui.Column().Style(s.Dynamic(func() s.Attr {
			return s.Of(s.Width(sideW.Get()), s.Height(480))
		})).Children(func() {
			ui.Dynamic(func() {
				topH := float32(24)
				if upperExpanded.Get() {
					topH = 104
				}
				ui.Untrack(func() struct{} {
					ui.Box().Style(s.Width(s.Fill), s.Height(topH), s.NoShrink(true), s.Background(kit.Color(tokens.Palette.Surface1)))
					ui.Box().Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(0)).Children(func() {
						bots.SidebarView(bots.SidebarProps{
							Tokens:        tokens,
							Module:        mod,
							ActiveChatKey: activeChat.Get,
						})
					})
					return struct{}{}
				})
			})
		})
	}, 320, 480)
	defer tt.Close()

	tt.Frame()
	tt.Advance(240 * time.Millisecond)

	beforeRow, ok := tt.Find("Chat Main chat")
	if !ok {
		t.Fatal("missing Chat Main chat row before collapse")
	}
	beforeImg := tt.Image()
	activeWashPx := beforeImg.RGBAAt(int(beforeRow.X+beforeRow.W-4), int(beforeRow.Y+beforeRow.H/2))
	canvasPx := beforeImg.RGBAAt(int(beforeRow.X+beforeRow.W-4), int(beforeRow.Y+beforeRow.H+48))
	if activeWashPx == canvasPx {
		t.Fatalf("expected active bot chat wash to contrast with canvas: active=%v canvas=%v", activeWashPx, canvasPx)
	}

	upperExpanded.Set(false)
	tt.Frame()

	afterRow, ok := tt.Find("Chat Main chat")
	if !ok || beforeRow.Y-afterRow.Y < 70 {
		t.Fatalf("expected Chat Main chat row to move up >=70px, before=%+v after=%+v", beforeRow, afterRow)
	}
	if tt.Animating() {
		t.Fatal("collapsing upper section above Bots sidebar must not detach/glide active chat highlight")
	}
	afterImg := tt.Image()
	newRowPx := afterImg.RGBAAt(int(afterRow.X+afterRow.W-4), int(afterRow.Y+afterRow.H/2))
	if newRowPx != activeWashPx {
		t.Fatalf("active bot highlight detached from shifted row %+v: got=%v want=%v", afterRow, newRowPx, activeWashPx)
	}

	sideW.Set(230)
	tt.Frame()
	if tt.Animating() {
		t.Fatal("resizing Bots sidebar width must not start highlight lag animation")
	}
}

func TestDesktopMotionNoDriftMatchedSlideForContextIsolationAndSameItemRemount(t *testing.T) {
	type sharedMatchKey struct{}

	makeWindow := func(active *ui.Signal[int], topPad *ui.Signal[float32]) *ui.Tester {
		return ui.NewTester(func() {
			ui.Column().Style(s.Size(240, 260)).Children(func() {
				ui.Dynamic(func() {
					pad := topPad.Get()
					ui.Untrack(func() struct{} {
						if pad > 0 {
							ui.Box().Style(s.Height(pad), s.NoShrink(true))
						}
						for i := 0; i < 2; i++ {
							idx := i
							ui.Box().Style(s.Size(200, 32)).Children(func() {
								ui.Show(func() bool { return active.Get() == idx }, func() {
									ui.Box().Style(
										s.Width(s.Fill),
										s.Height(s.Fill),
										kit.MatchedSlideFor(sharedMatchKey{}, fmt.Sprintf("row-%d", idx), true),
									)
								})
							})
						}
						return struct{}{}
					})
				})
			})
		}, 240, 260)
	}

	act1, pad1 := ui.NewSignal(0), ui.NewSignal(float32(0))
	act2, pad2 := ui.NewSignal(0), ui.NewSignal(float32(0))
	tt1 := makeWindow(act1, pad1)
	defer tt1.Close()
	tt2 := makeWindow(act2, pad2)
	defer tt2.Close()

	tt1.Frame()
	tt2.Frame()

	act1.Set(1)
	tt1.Frame()
	if !tt1.Animating() {
		t.Fatal("expected switching item in window 1 to glide")
	}
	tt1.Advance(240 * time.Millisecond)
	if tt1.Animating() {
		t.Fatal("expected window 1 glide to settle")
	}

	pad1.Set(80)
	tt1.Frame()
	if tt1.Animating() {
		t.Fatal("same-item remount shifted vertically in window 1 must not animate")
	}

	pad2.Set(80)
	tt2.Frame()
	if tt2.Animating() {
		t.Fatal("window 1 selection change must not cause window 2 same-item remount to animate")
	}
}
