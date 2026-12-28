package ui

import (
	"testing"
	"time"

	"github.com/egoist/mygo/style"
)

// listWheelView is a list of 100 rows 40 high in a window 200 by 100.
func listWheelView() (*Tester, *ListElement[int, int]) {
	var l *ListElement[int, int]
	tt := NewTester(func() {
		l = List(ints(100), self, func(i int, _ ListRow) {
			Box().Style(style.Width(style.Fill), style.Height(40))
		}).Style(style.Width(200), style.Height(100))
	}, 200, 100)
	tt.Frame()
	return tt, l
}

// listOffset returns how far down list l is scrolled.
func listOffset(tt *Tester, l *ListElement[int, int]) float32 {
	off, _, _ := l.v.bar()
	return float32(off)
}

// A notch of a mouse wheel over a list glides there over wheelDuration,
// as in a scroll view (TestWheelNotchGlides), rather than jumping in one
// frame; a touchpad scrolls it at once.
func TestListWheelNotchGlides(t *testing.T) {
	tt, l := listWheelView()
	p := Point{50, 50}
	tt.MoveTo(p)
	wheelNotch(tt, p, 120)
	if got := listOffset(tt, l); got != 0 {
		t.Fatalf("a notch scrolled the list at once, to %v", got)
	}
	tt.Advance(wheelDuration / 3)
	if mid := listOffset(tt, l); mid <= 0 || mid >= 120 {
		t.Fatalf("a third of the way through the glide, the list scrolled %v of 120", mid)
	}
	tt.Advance(wheelDuration)
	if got := listOffset(tt, l); got != 120 {
		t.Fatalf("a notch of 120 DIPs scrolled the list %v", got)
	}
	// Two notches in a row go twice as far.
	wheelNotch(tt, p, 120)
	tt.Advance(time.Millisecond)
	wheelNotch(tt, p, 120)
	tt.Advance(2 * wheelDuration)
	if got := listOffset(tt, l); got != 360 {
		t.Fatalf("two more notches scrolled the list to %v, want 360", got)
	}
	if tt.FrameRequested() {
		t.Error("the glide asks for frames once it ended")
	}
	// Reversed, it turns at once.
	wheelNotch(tt, p, 120)
	tt.Advance(wheelDuration / 3)
	wheelNotch(tt, p, -120)
	tt.Advance(2 * wheelDuration)
	if got := listOffset(tt, l); got >= 360+120 || got <= 360-120 {
		t.Fatalf("a notch back on the way scrolled the list to %v", got)
	}
	// A touchpad scrolls at once.
	at := listOffset(tt, l)
	tt.Scroll(p, 0, 30)
	if got := listOffset(tt, l); got != at+30 {
		t.Fatalf("a touchpad scrolled the list from %v to %v", at, got)
	}
}

// Notches past the end of a list stop there and ask for no more frames;
// the app scrolling the list on the way takes over; with less motion
// asked for, a notch scrolls at once.
func TestListWheelEnds(t *testing.T) {
	tt, l := listWheelView()
	p := Point{50, 50}
	tt.MoveTo(p)
	for range 60 {
		wheelNotch(tt, p, 120)
	}
	tt.Advance(time.Second)
	if got := listOffset(tt, l); got != 100*40-100 {
		t.Fatalf("past the end, the list is at %v", got)
	}
	if tt.FrameRequested() {
		t.Error("the glide asks for frames at the end")
	}
	wheelNotch(tt, p, -120)
	tt.Advance(wheelDuration / 3)
	handle(func() { l.ScrollTo(0, style.Start) })
	tt.Advance(time.Second)
	if got := listOffset(tt, l); got != 0 {
		t.Fatalf("scrolled to the top on the way: at %v", got)
	}
	tt.SetReduceMotion(true)
	wheelNotch(tt, p, 120)
	tt.Frame()
	if got := listOffset(tt, l); got != 120 {
		t.Fatalf("with less motion, a notch scrolled the list to %v", got)
	}
}

// A notch at the end of a list in a scroll view scrolls the view.
func TestListWheelPassesOnAtItsEnd(t *testing.T) {
	var sv Element
	tt := NewTester(func() {
		sv = ScrollView().Style(style.Width(200), style.Height(200)).Children(func() {
			List(ints(3), self, func(i int, _ ListRow) {
				Box().Style(style.Width(style.Fill), style.Height(40))
			}).Style(style.Width(200), style.Height(100), style.NoShrink(true))
			Box().Style(style.Height(1000), style.NoShrink(true))
		})
	}, 200, 200)
	tt.Frame()
	p := Point{50, 50}
	tt.MoveTo(p)
	for range 3 {
		wheelNotch(tt, p, 40)
		tt.Advance(time.Second)
	}
	if got := tt.e.x(sv.id).scrollY; got <= 0 {
		t.Fatalf("notches past the end of the list left the view around it at %v", got)
	}
}

func TestListWheelUpDuringPrependNeverJumpsDownward(t *testing.T) {
	initial := make([]int, 20)
	for i := range initial {
		initial[i] = 100 + i
	}
	items := NewSignalFunc(initial, nil)
	var l *ListElement[int, int]
	tt := NewTester(func() {
		l = List(items, self, func(id int, _ ListRow) {
			Box().Style(style.Width(style.Fill), style.Height(500))
		}).EstimatedRowHeight(96).Style(style.Width(200), style.Height(300))
	}, 200, 300)
	tt.Frame()

	p := Point{50, 50}
	tt.MoveTo(p)
	// Scroll down into the middle of row 102 (off = 350 > default estimate 96).
	tt.Scroll(p, 0, 1350)
	tt.Frame()
	if got := l.items[l.v.anchor]; got != 102 || l.v.off < 300 {
		t.Fatalf("setup anchor=%d (id=%d) off=%.1f, want id=102 off>=300", l.v.anchor, got, l.v.off)
	}
	startOff := l.v.off

	// Start an upward wheel glide and prepend 10 rows mid-glide.
	wheelNotch(tt, p, -120)
	tt.Advance(wheelDuration / 4)
	older := make([]int, 10)
	for i := range older {
		older[i] = 90 + i
	}
	handle(func() {
		items.Set(append(older, items.Peek()...))
	})
	for step := range 6 {
		tt.Advance(wheelDuration / 4)
		curID := l.items[l.v.anchor]
		if curID > 102 {
			t.Fatalf("step %d: upward wheel during prepend jumped downward to id=%d (anchor=%d off=%.1f)",
				step, curID, l.v.anchor, l.v.off)
		}
	}
	endID := l.items[l.v.anchor]
	if endID > 102 || (endID == 102 && l.v.off >= startOff) {
		t.Fatalf("upward wheel did not progress upward: id=%d off=%.1f (startOff=%.1f)", endID, l.v.off, startOff)
	}

	// Touchpad scroll followed by prepend before next layout must keep anchor key.
	beforeTouchID := l.items[l.v.anchor]
	l.v.scrollBy(-40)
	older2 := make([]int, 10)
	for i := range older2 {
		older2[i] = 80 + i
	}
	handle(func() {
		items.Set(append(older2, items.Peek()...))
	})
	tt.Frame()
	if got := l.items[l.v.anchor]; got != beforeTouchID && got != beforeTouchID-1 {
		t.Fatalf("prepend after scrollBy lost anchor: before=%d after=%d (anchor=%d off=%.1f)",
			beforeTouchID, got, l.v.anchor, l.v.off)
	}

	// At top (anchor==0, off==0), prepending then wheeling up must immediately scroll into older rows.
	handle(func() { l.ScrollTo(0, style.Start) })
	tt.Frame()
	older3 := make([]int, 5)
	for i := range older3 {
		older3[i] = 75 + i
	}
	handle(func() {
		items.Set(append(older3, items.Peek()...))
	})
	wheelNotch(tt, p, -120)
	tt.Advance(2 * wheelDuration)
	if got := l.items[l.v.anchor]; got >= 80 {
		t.Fatalf("upward wheel after prepend at top stayed stuck at id=%d (anchor=%d off=%.1f)",
			got, l.v.anchor, l.v.off)
	}
}
