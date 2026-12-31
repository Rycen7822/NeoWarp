//go:build windows

package d3d11

import (
	"runtime"
	"testing"
	"time"
	"weak"

	"github.com/egoist/mygo/internal/scene"
	"github.com/egoist/mygo/internal/text"
)

func TestIdleReleasesCollectedImages(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	r, err := New(hiddenWindow(t, 64, 64))
	if err != nil {
		t.Skip("no Direct3D 11:", err)
	}
	defer r.Release()
	live := scene.NewImageRGBA(16, 16, make([]byte, 16*16*4))
	stale := scene.NewImageRGBA(16, 16, make([]byte, 16*16*4))
	liveID, staleID := live.ID(), stale.ID()
	if r.imageView(live) == 0 || r.imageView(stale) == 0 {
		t.Fatal("could not upload both images")
	}
	liveTexture := r.images[liveID]
	staleSource := weak.Make(stale)
	stale = nil
	runtime.GC()
	if staleSource.Value() != nil {
		t.Fatal("texture cache retains the source image")
	}
	r.TrimIdleImages()
	if r.images[staleID] != nil {
		t.Error("idle renderer retains the collected image's texture")
	}
	if r.images[liveID] != liveTexture || r.imageView(live) != liveTexture.srv {
		t.Error("idle cleanup replaced the texture of a live image")
	}
	runtime.KeepAlive(live)
}

func TestVisibleIdleTrimReclaimsTargetsAndText(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	prevDelay := idleTrimDelay
	idleTrimDelay = 25 * time.Millisecond
	t.Cleanup(func() { idleTrimDelay = prevDelay })

	r, err := New(hiddenWindow(t, 64, 64))
	if err != nil {
		t.Skip("no Direct3D 11:", err)
	}
	defer r.Release()

	posted := make(chan func(), 8)
	r.SetPost(func(fn func()) { posted <- fn })

	// Populate transient targets and a cached text layout.
	if err := r.newTarget(&r.blurTmp[0], 32, 32, true); err != nil {
		t.Fatal(err)
	}
	if err := r.newTarget(&r.grab, 32, 32, false); err != nil {
		t.Fatal(err)
	}
	if err := r.newTarget(&r.backdrop[0], 32, 32, true); err != nil {
		t.Fatal(err)
	}
	_ = text.Shared().Layout(text.Params{Text: "d3d11-visible-idle-trim-probe"})

	s := &scene.Scene{Width: 64, Height: 64, Clear: scene.Color{R: 255, G: 255, B: 255, A: 255}}
	if err := r.Render(s); err != nil {
		t.Fatal(err)
	}
	// Run posted UI-thread callbacks until idle trim completes.
	deadline := time.After(2 * time.Second)
	for !r.idle.trimmed {
		select {
		case fn := <-posted:
			fn()
		case <-deadline:
			t.Fatal("timed out waiting for visible-window idle trim")
		}
	}
	if r.blurTmp[0].tex != 0 || r.grab.tex != 0 || r.backdrop[0].tex != 0 {
		t.Fatalf("idle trim kept transient targets: blur=%v grab=%v backdrop=%v",
			r.blurTmp[0].tex, r.grab.tex, r.backdrop[0].tex)
	}
	// Subsequent frame draws cleanly after idle trim.
	s.Clear = scene.Color{R: 12, G: 34, B: 56, A: 255}
	if err := r.Render(s); err != nil {
		t.Fatalf("Render after idle trim failed: %v", err)
	}
}

func TestReleaseCancelsIdleTrim(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	prevDelay := idleTrimDelay
	idleTrimDelay = 30 * time.Millisecond
	t.Cleanup(func() { idleTrimDelay = prevDelay })

	r, err := New(hiddenWindow(t, 64, 64))
	if err != nil {
		t.Skip("no Direct3D 11:", err)
	}
	posted := make(chan func(), 4)
	r.SetPost(func(fn func()) { posted <- fn })
	s := &scene.Scene{Width: 64, Height: 64, Clear: scene.Color{R: 1, G: 2, B: 3, A: 255}}
	if err := r.Render(s); err != nil {
		r.Release()
		t.Fatal(err)
	}
	r.Release()
	time.Sleep(60 * time.Millisecond)
	select {
	case fn := <-posted:
		// Even if a callback raced with Release, invoking it must be a no-op.
		fn()
	default:
	}
	if r.idle.trimmed {
		t.Fatal("idle trim ran after Release")
	}
}

func TestSetOccludedShrinksLargeAtlas(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	r, err := New(hiddenWindow(t, 64, 64))
	if err != nil {
		t.Skip("no Direct3D 11:", err)
	}
	defer r.Release()

	sys := text.Shared()
	for sys.ColorAtlas.W < atlasShrinkMinSide && sys.ColorAtlas.Grow() {
	}
	if sys.ColorAtlas.W < atlasShrinkMinSide {
		t.Fatalf("ColorAtlas did not grow to %d: got %d", atlasShrinkMinSide, sys.ColorAtlas.W)
	}
	s := &scene.Scene{
		Width: 64, Height: 64,
		Clear:      scene.Color{R: 255, G: 255, B: 255, A: 255},
		MaskAtlas:  sys.MaskAtlas,
		ColorAtlas: sys.ColorAtlas,
	}
	if err := r.draw(s); err != nil {
		t.Fatal(err)
	}
	if r.color.w < atlasShrinkMinSide {
		t.Fatalf("expected large GPU color atlas, got %d", r.color.w)
	}
	r.SetOccluded(true)
	if sys.ColorAtlas.W >= atlasShrinkMinSide {
		t.Fatalf("SetOccluded(true) did not shrink CPU ColorAtlas: %dx%d", sys.ColorAtlas.W, sys.ColorAtlas.H)
	}
	if r.color.tex != 0 {
		t.Fatal("SetOccluded(true) did not release large GPU color atlas texture")
	}
	r.SetOccluded(false)
	if err := r.draw(s); err != nil {
		t.Fatalf("draw after SetOccluded(false) failed: %v", err)
	}
	if r.color.w != sys.ColorAtlas.W {
		t.Fatalf("GPU color atlas width=%d, want %d", r.color.w, sys.ColorAtlas.W)
	}
}

func TestVisibleLongIdleShrinksLargeAtlas(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	prevTrim, prevShrink := idleTrimDelay, idleAtlasShrinkDelay
	idleTrimDelay = 15 * time.Millisecond
	idleAtlasShrinkDelay = 30 * time.Millisecond
	t.Cleanup(func() {
		idleTrimDelay = prevTrim
		idleAtlasShrinkDelay = prevShrink
	})

	r, err := New(hiddenWindow(t, 64, 64))
	if err != nil {
		t.Skip("no Direct3D 11:", err)
	}
	defer r.Release()

	posted := make(chan func(), 16)
	r.SetPost(func(fn func()) { posted <- fn })

	sys := text.Shared()
	for sys.ColorAtlas.W < atlasShrinkMinSide && sys.ColorAtlas.Grow() {
	}
	for sys.MaskAtlas.W < atlasShrinkMinSide && sys.MaskAtlas.Grow() {
	}
	if sys.ColorAtlas.W < atlasShrinkMinSide || sys.MaskAtlas.W < atlasShrinkMinSide {
		t.Fatalf("atlases did not grow to %d: color=%d mask=%d", atlasShrinkMinSide, sys.ColorAtlas.W, sys.MaskAtlas.W)
	}
	maskWBefore := sys.MaskAtlas.W
	s := &scene.Scene{
		Width: 64, Height: 64,
		Clear:      scene.Color{R: 255, G: 255, B: 255, A: 255},
		MaskAtlas:  sys.MaskAtlas,
		ColorAtlas: sys.ColorAtlas,
	}
	if err := r.Render(s); err != nil {
		t.Fatal(err)
	}
	if r.color.w < atlasShrinkMinSide {
		t.Fatalf("expected large GPU color atlas, got %d", r.color.w)
	}

	deadline := time.After(2 * time.Second)
	for !r.idle.atlasShrunk {
		select {
		case fn := <-posted:
			fn()
		case <-deadline:
			t.Fatal("timed out waiting for visible-window long-idle atlas shrink")
		}
	}
	if sys.ColorAtlas.W >= atlasShrinkMinSide {
		t.Fatalf("long idle did not shrink CPU ColorAtlas: %dx%d", sys.ColorAtlas.W, sys.ColorAtlas.H)
	}
	if r.color.tex != 0 {
		t.Fatal("long idle did not release large GPU color atlas texture")
	}
	if sys.MaskAtlas.W != maskWBefore {
		t.Fatalf("visible long idle shrank MaskAtlas: %d -> %d, want preserved", maskWBefore, sys.MaskAtlas.W)
	}
	if err := r.Render(s); err != nil {
		t.Fatalf("Render after long-idle atlas shrink failed: %v", err)
	}
	if r.color.w != sys.ColorAtlas.W {
		t.Fatalf("GPU color atlas width=%d, want %d", r.color.w, sys.ColorAtlas.W)
	}
	r.SetOccluded(true)
	if sys.MaskAtlas.W >= atlasShrinkMinSide {
		t.Fatalf("SetOccluded(true) did not shrink MaskAtlas: %dx%d", sys.MaskAtlas.W, sys.MaskAtlas.H)
	}
}

func TestSweepReclaimsStaleTargetsAndOffscreenImagesDuringLowRateRepaints(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	prevTrim, prevImg := idleTrimDelay, idleImageTTL
	idleTrimDelay = 20 * time.Millisecond
	idleImageTTL = 25 * time.Millisecond
	t.Cleanup(func() {
		idleTrimDelay = prevTrim
		idleImageTTL = prevImg
	})

	r, err := New(hiddenWindow(t, 64, 64))
	if err != nil {
		t.Skip("no Direct3D 11:", err)
	}
	defer r.Release()

	if err := r.newTarget(&r.grab, 32, 32, false); err != nil {
		t.Fatal(err)
	}
	if err := r.newTarget(&r.backdrop[0], 32, 32, true); err != nil {
		t.Fatal(err)
	}
	if err := r.newTarget(&r.blurTmp[0], 32, 32, true); err != nil {
		t.Fatal(err)
	}
	r.lastBackdropAt = time.Now()
	r.lastBlurAt = time.Now()

	img := scene.NewImageRGBA(16, 16, make([]byte, 16*16*4))
	imgID := img.ID()
	sWithImg := &scene.Scene{
		Width:  64,
		Height: 64,
		Clear:  scene.Color{R: 255, G: 255, B: 255, A: 255},
		Ops: []scene.Op{{
			Kind:  scene.OpImage,
			Rect:  scene.Rect{W: 16, H: 16},
			Src:   scene.Rect{W: 16, H: 16},
			Image: img,
		}},
	}
	if err := r.Render(sWithImg); err != nil {
		t.Fatal(err)
	}
	if r.images[imgID] == nil {
		t.Fatal("expected image uploaded on first render")
	}

	time.Sleep(35 * time.Millisecond)
	sNoImg := &scene.Scene{
		Width:  64,
		Height: 64,
		Clear:  scene.Color{R: 10, G: 20, B: 30, A: 255},
	}
	if err := r.Render(sNoImg); err != nil {
		t.Fatal(err)
	}
	if r.grab.tex != 0 || r.backdrop[0].tex != 0 || r.blurTmp[0].tex != 0 {
		t.Fatalf("stale transient targets survived timed sweep: grab=%v backdrop=%v blur=%v",
			r.grab.tex, r.backdrop[0].tex, r.blurTmp[0].tex)
	}
	if r.images[imgID] != nil {
		t.Fatal("offscreen image texture survived idleImageTTL sweep")
	}
	runtime.KeepAlive(img)
}

func TestActiveTrimReclaimsCollectedImagesAndStaleTargetsUnderContinuousFrames(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	prevTrim, prevActive, prevImg := idleTrimDelay, activeTrimInterval, idleImageTTL
	idleTrimDelay = 20 * time.Millisecond
	activeTrimInterval = 25 * time.Millisecond
	idleImageTTL = time.Hour
	t.Cleanup(func() {
		idleTrimDelay = prevTrim
		activeTrimInterval = prevActive
		idleImageTTL = prevImg
	})

	r, err := New(hiddenWindow(t, 64, 64))
	if err != nil {
		t.Skip("no Direct3D 11:", err)
	}
	defer r.Release()

	posted := make(chan func(), 16)
	r.SetPost(func(fn func()) { posted <- fn })

	sys := text.Shared()
	live := scene.NewImageRGBA(16, 16, make([]byte, 16*16*4))
	stale := scene.NewImageRGBA(16, 16, make([]byte, 16*16*4))
	liveID, staleID := live.ID(), stale.ID()
	if r.imageView(live) == 0 || r.imageView(stale) == 0 {
		t.Fatal("could not upload test images")
	}
	liveTex := r.images[liveID]
	staleWeak := weak.Make(stale)
	stale = nil
	runtime.GC()
	if staleWeak.Value() != nil {
		t.Fatal("renderer texture cache retained collected image")
	}

	if err := r.newTarget(&r.grab, 32, 32, false); err != nil {
		t.Fatal(err)
	}
	if err := r.newTarget(&r.backdrop[0], 32, 32, true); err != nil {
		t.Fatal(err)
	}
	if err := r.newTarget(&r.blurTmp[0], 32, 32, true); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	r.lastBackdropAt = start
	r.lastBlurAt = start
	// Keep show()'s timed sweep suppressed so active-frame trim is exercised directly.
	r.lastSweepAt = start.Add(time.Hour)

	s := &scene.Scene{
		Width:      64,
		Height:     64,
		MaskAtlas:  sys.MaskAtlas,
		ColorAtlas: sys.ColorAtlas,
	}
	for i := 0; i < 8; i++ {
		s.Clear = scene.Color{R: uint8(i * 20), G: 10, B: 20, A: 255}
		if err := r.Render(s); err != nil {
			t.Fatal(err)
		}
		for {
			select {
			case fn := <-posted:
				fn()
			default:
				goto drained
			}
		}
	drained:
		time.Sleep(5 * time.Millisecond)
	}

	if r.idle.trimmed {
		t.Fatal("idle trim unexpectedly ran during continuous active frames")
	}
	if r.images[staleID] != nil {
		t.Fatal("active trim did not release collected image texture")
	}
	if r.images[liveID] != liveTex {
		t.Fatal("active trim evicted live image texture")
	}
	if r.grab.tex != 0 || r.backdrop[0].tex != 0 || r.blurTmp[0].tex != 0 {
		t.Fatalf("active trim kept stale transient targets: grab=%v backdrop=%v blur=%v",
			r.grab.tex, r.backdrop[0].tex, r.blurTmp[0].tex)
	}
	if r.mask.tex == 0 || r.color.tex == 0 {
		t.Fatal("active trim released active glyph atlas textures")
	}
	runtime.KeepAlive(live)
}

func TestActiveTrimPreservesFreshBackdropAndBlurTargets(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	prevTrim, prevActive := idleTrimDelay, activeTrimInterval
	idleTrimDelay = 500 * time.Millisecond
	activeTrimInterval = 15 * time.Millisecond
	t.Cleanup(func() {
		idleTrimDelay = prevTrim
		activeTrimInterval = prevActive
	})

	r, err := New(hiddenWindow(t, 64, 64))
	if err != nil {
		t.Skip("no Direct3D 11:", err)
	}
	defer r.Release()

	if err := r.newTarget(&r.grab, 32, 32, false); err != nil {
		t.Fatal(err)
	}
	if err := r.newTarget(&r.backdrop[0], 32, 32, true); err != nil {
		t.Fatal(err)
	}
	if err := r.newTarget(&r.blurTmp[0], 32, 32, true); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	r.lastBackdropAt = now
	r.lastBlurAt = now
	r.lastActiveTrimAt = now.Add(-activeTrimInterval)
	r.trimActive(now)

	if r.grab.tex == 0 || r.backdrop[0].tex == 0 || r.blurTmp[0].tex == 0 {
		t.Fatalf("active trim dropped fresh transient targets: grab=%v backdrop=%v blur=%v",
			r.grab.tex, r.backdrop[0].tex, r.blurTmp[0].tex)
	}
}
