package ui

import (
	"testing"
	"time"

	"github.com/egoist/mygo/style"
)

// panelOf returns the root of the layer on top.
func panelOf(t *testing.T, tt *Tester) nodeID {
	t.Helper()
	if len(tt.e.layers) == 0 {
		t.Fatal("no layer shows")
	}
	return tt.e.layers[len(tt.e.layers)-1].root
}

// shows returns the opacity and the scale a node paints with.
func shows(tt *Tester, id nodeID) (float32, float32) {
	st := tt.e.paintStyle(id)
	o, ok := st.Opacity.Value()
	if !ok {
		o = 1
	}
	s := st.Pose.Scale
	if s == 0 {
		s = 1
	}
	return o, s
}

// TestOverlaysShowAtOnce: the theme's overlays show and go at once, as
// before 1.0, with nothing animating: a popover, a dialog and its
// backdrop, a select's options, a drawn menu and a tooltip. A panel the
// app gives a transition of its own still comes and goes with it.
func TestOverlaysShowAtOnce(t *testing.T) {
	pop, dlg, sel := NewSignal(false), NewSignal(false), NewSignal("A")
	var c *Context
	tt := NewTester(func() {
		c = Current()
		Column().Style(style.Padding(20), style.Gap(8), style.Align(style.Start)).Children(func() {
			more := Button("More").Tooltip("A hint").OnClick(func() { pop.Set(true) })
			Popover(more, pop, func(panel Element) { Text("In the popover") })
			Button("Other").Tooltip("Another hint")
			Dialog(dlg, func(panel Element) { Text("In the dialog") })
			Select(sel, []string{"A", "B"}).Label("Pick")
			Box().Style(style.Width(200), style.Height(60)).Label("Area").PopoverMenu(func(m *Menu) { m.Item("Open") })
		})
	}, 400, 400)
	settled := func(what string) {
		t.Helper()
		tt.Frame()
		for _, l := range tt.e.layers {
			if o, sc := shows(tt, l.root); o != 1 || sc != 1 {
				t.Errorf("%s: a layer paints with opacity %v, scale %v", what, o, sc)
			}
			if l.panel != 0 {
				if o, sc := shows(tt, l.panel); o != 1 || sc != 1 {
					t.Errorf("%s: its panel paints with opacity %v, scale %v", what, o, sc)
				}
			}
		}
		if tt.Animating() {
			t.Errorf("%s: something animates", what)
		}
	}
	open := func(what string, do func()) {
		t.Helper()
		do()
		if len(tt.e.layers) == 0 {
			t.Fatalf("%s: nothing shows", what)
		}
		settled(what)
		tt.Key(0, KeyEscape)
		tt.Frame()
		if len(tt.e.layers) != 0 || tt.Animating() {
			t.Errorf("%s: %d layers stay as it closes, animating %v", what, len(tt.e.layers), tt.Animating())
		}
	}
	open("popover", func() { handle(func() { pop.Set(true) }) })
	open("dialog", func() { handle(func() { dlg.Set(true) }) })
	open("select", func() { tt.Click("Pick") })
	open("menu", func() { tt.RightClick("Area") })
	open("tooltip", func() { tt.Focus("More") })

	// The app's own motion.
	handle(func() {
		c.SetTooltipStyle(style.Of(Animate(&Transition{Animation: Animation{Duration: 150 * time.Millisecond}, Opacity: true}),
			style.Enter(style.Opacity(0)), style.Exit(style.Opacity(0))))
	})
	tt.Focus("Other")
	tt.Frame()
	tt.Advance(20 * time.Millisecond)
	if o, _ := shows(tt, panelOf(t, tt)); o <= 0 || o >= 1 || !tt.Animating() {
		t.Errorf("a tip with the app's motion: opacity %v early in, animating %v", o, tt.Animating())
	}
}

// TestOverlayStyles: a drawn menu's panel takes Menu.Style, its
// submenus' too, and tooltips take SetTooltipStyle; empty Enter and
// Exit styles turn the fade off.
func TestOverlayStyles(t *testing.T) {
	var c *Context
	tt := NewTester(func() {
		c = Current()
		Column().Style(style.Padding(20), style.Gap(8), style.Align(style.Start)).Children(func() {
			Button("Hint").Tooltip("A hint")
			Box().Style(style.Width(200), style.Height(100)).Label("Area").PopoverMenu(func(m *Menu) {
				m.Style(style.Radius(12), style.Enter(), style.Exit())
				m.Item("Open")
				m.Submenu("More", func(m *Menu) { m.Item("Inner") })
			})
		})
	}, 400, 400)
	handle(func() { c.SetTooltipStyle(style.Radius(9)) })
	tt.Focus("Hint")
	tt.Frame()
	tip := panelOf(t, tt)
	if r := tt.e.style(tip).Radius; r != 9 {
		t.Errorf("the tip's radius is %v, want 9", r)
	}
	tt.Key(0, KeyEscape)
	tt.Advance(time.Second)

	tt.RightClick("Area")
	menu := panelOf(t, tt)
	if r := tt.e.style(menu).Radius; r != 12 {
		t.Errorf("the menu's radius is %v, want 12", r)
	}
	if o, _ := shows(tt, menu); o != 1 || tt.Animating() {
		t.Errorf("a menu without Enter fades in: opacity %v", o)
	}
	tt.Key(0, KeyDown)
	tt.Key(0, KeyDown)
	tt.Key(0, KeyRight)
	sub := panelOf(t, tt)
	if sub == menu || tt.e.style(sub).Radius != 12 {
		t.Errorf("the submenu's radius is %v, want 12", tt.e.style(sub).Radius)
	}
}

func TestFlippedOverlayMirrorsExplicitOriginAndWarmTooltipSkipsReplay(t *testing.T) {
	open := NewSignal(false)
	var c *Context
	tt := NewTester(func() {
		c = Current()
		Row().Style(style.Padding(4), style.Gap(8), style.Align(style.Start)).Children(func() {
			anchor := Button("TopBtn").Tooltip("First tip")
			PopoverBase(anchor, open, func(panel Element) {
				panel.Style(
					style.Size(120, 40),
					style.Origin(0.5, 1),
					style.Enter(style.Opacity(0), style.Scale(0.5), style.Y(4)),
					Animate(&Transition{
						Opacity:   true,
						Pose:      true,
						Flip:      true,
						Animation: Animation{Duration: 150 * time.Millisecond},
					}),
				)
			}, Placement{Side: SideTop, Align: style.Center, Offset: 4})
			Button("NextBtn").Tooltip("Second tip")
		})
	}, 400, 300)
	defer tt.Close()
	tt.Frame()

	handle(func() { open.Set(true) })
	tt.Frame()
	pID := panelOf(t, tt)
	r := tt.e.absRect(pID)
	tr := style.Transform{Scale: 0.5, OriginX: style.Frac(0.5), OriginY: style.Frac(1)}
	m, ok := tt.e.pose(pID, &tr, r, 0, 0)
	if !ok {
		t.Fatal("expected flipped panel pose matrix")
	}
	topMidY := m.Y + r.Y*m.D
	if topMidY < r.Y-1 || topMidY > r.Y+1 {
		t.Fatalf("flipped panel top edge moved to %.2f (r.Y=%.2f), expected mirrored origin at top edge (oy=0)", topMidY, r.Y)
	}
	handle(func() { open.Set(false) })
	tt.Advance(250 * time.Millisecond)

	handle(func() {
		c.SetTooltipStyle(style.Of(
			style.Enter(style.Opacity(0), style.Scale(0.97), style.Y(3)),
			style.Exit(style.Opacity(0), style.Scale(0.98), style.Y(2)),
			Animate(&Transition{
				Opacity:      true,
				Pose:         true,
				Flip:         true,
				Animation:    Animation{Duration: 125 * time.Millisecond},
				ExitDuration: 90 * time.Millisecond,
			}),
		))
	})

	b1, _ := tt.Find("TopBtn")
	b2, _ := tt.Find("NextBtn")
	tt.MoveTo(Point{X: b1.X + b1.W/2, Y: b1.Y + b1.H/2})
	tt.Advance(700 * time.Millisecond)
	if !tt.HasText("First tip") {
		t.Fatal("expected first tooltip after cold hover delay")
	}
	tt.Advance(200 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected cold tooltip enter to settle")
	}

	tt.MoveTo(Point{X: b2.X + b2.W/2, Y: b2.Y + b2.H/2})
	tt.Frame()
	if !tt.HasText("Second tip") {
		t.Fatal("expected second tooltip immediately on warm hop")
	}
	if tt.Animating() {
		t.Fatal("expected warm tooltip hop to skip Enter/Exit replay")
	}
	if len(tt.e.layers) != 1 {
		t.Fatalf("expected single tooltip layer with zero overlapping exit ghost, got %d", len(tt.e.layers))
	}

	tt.MoveTo(Point{X: 350, Y: 250})
	tt.Frame()
	if !tt.Animating() {
		t.Fatal("expected leaving tooltip completely to play Exit fade")
	}
	tt.Advance(150 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected tooltip Exit fade to settle")
	}
}

func TestInstantMatchRecordsPositionForNextPointerGlide(t *testing.T) {
	active := NewSignal(0)
	instant := NewSignal(true)
	type k struct{}
	tt := NewTester(func() {
		Column().Style(style.Size(200, 120)).Children(func() {
			for i := 0; i < 2; i++ {
				idx := i
				Box().Style(style.Size(200, 32)).Children(func() {
					Show(func() bool { return active.Get() == idx }, func() {
						dur := 160 * time.Millisecond
						if instant.Peek() {
							dur = -1
						}
						Box().Style(style.Size(200, 32), Animate(&Transition{
							Position:  true,
							Size:      true,
							Match:     k{},
							Animation: Animation{Duration: dur},
						}))
					})
				})
			}
		})
	}, 200, 120)
	defer tt.Close()

	tt.Frame()
	active.Set(1)
	tt.Frame()
	if tt.Animating() {
		t.Fatal("expected Duration<0 Match element to snap without animating")
	}

	instant.Set(false)
	active.Set(0)
	tt.Frame()
	if !tt.Animating() {
		t.Fatal("expected next pointer switch after instant Match to glide from recorded position")
	}
	tt.Advance(220 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected glide to settle cleanly")
	}
}
