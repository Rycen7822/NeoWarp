package swarm

import (
	"hash/fnv"
	"math"
	"strings"

	swarmcore "github.com/Rycen7822/NeoWarp/core/chat/swarm"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	beeWingFlapPeriodMS = int64(260)
	beeWingFlapFPS      = float32(24)
)

func isMemberActive(m swarmcore.Member) bool {
	if m.Group == swarmcore.GroupActive {
		return true
	}
	return m.Group == swarmcore.GroupCoordinator && strings.EqualFold(m.WakeMode, "working")
}

func isMemberSleeping(m swarmcore.Member) bool {
	if m.Group == swarmcore.GroupStandingBy {
		return true
	}
	return m.Group == swarmcore.GroupCoordinator && !isMemberActive(m)
}

func hashMemberName(name string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.ToLower(strings.TrimSpace(name))))
	return h.Sum32()
}

func beePhaseOffsetMS(name string) int64 {
	return int64(hashMemberName(name)) % beeWingFlapPeriodMS
}

func beeWingFlapOffset(nowMS int64, name string, active, reduceMotion bool) float32 {
	if !active || reduceMotion {
		return 0
	}
	ms := (nowMS + beePhaseOffsetMS(name)) % beeWingFlapPeriodMS
	if ms < 0 {
		ms += beeWingFlapPeriodMS
	}
	phase := (float64(ms) / float64(beeWingFlapPeriodMS)) * 2 * math.Pi
	return float32(math.Sin(phase))
}

func memberAccentRGBA(pal theme.DerivedPalette, name string, group swarmcore.MemberGroup) theme.RGBA {
	if group == swarmcore.GroupCoordinator || strings.EqualFold(name, "coordinator") {
		return pal.StatusWarning.Solid()
	}
	swatches := []theme.RGBA{
		pal.Raw.ANSI.Bright.Magenta.Solid(),
		pal.Raw.ANSI.Bright.Red.Solid(),
		pal.Raw.ANSI.Bright.Blue.Solid(),
		pal.Raw.ANSI.Bright.Cyan.Solid(),
		pal.Raw.ANSI.Bright.Green.Solid(),
		pal.Raw.ANSI.Bright.Yellow.Solid(),
		pal.UIAccentFill().Solid(),
	}
	base := swatches[int(hashMemberName(name))%len(swatches)]
	if group == swarmcore.GroupRetired {
		return theme.Blend(pal.UIChatSurface().Solid(), theme.WithOpacity(base, 36))
	}
	return base
}

// PaintAvatar draws a crisp theme-derived pixel-bee sprite at (cx, cy) with
// optional Coordinator crown, Active flapping wings & green dot, or Standing-by Zzz badge.
func PaintAvatar(
	p *ui.Painter,
	cx, cy, size float32,
	pal theme.DerivedPalette,
	name string,
	group swarmcore.MemberGroup,
	showBadge bool,
) {
	paintAvatarWithState(
		p, cx, cy, size, pal, name, group, showBadge,
		group == swarmcore.GroupActive,
		group == swarmcore.GroupStandingBy,
	)
}

func avatarTileColors(pal theme.DerivedPalette, name string, group swarmcore.MemberGroup) (tileBG, tileBorder theme.RGBA) {
	canvas := pal.UIChatCanvas().Solid()
	surf := pal.UIChatSurface().Solid()
	accent := memberAccentRGBA(pal, name, group)
	switch group {
	case swarmcore.GroupCoordinator:
		return surf, theme.Blend(pal.Outline.Solid(), theme.WithOpacity(pal.Raw.Foreground.Solid(), 10))
	case swarmcore.GroupRetired:
		return surf, pal.Outline.Solid()
	default:
		return theme.Blend(canvas, theme.WithOpacity(accent, 34)), theme.Blend(canvas, theme.WithOpacity(accent, 52))
	}
}

func paintAvatarWithState(
	p *ui.Painter,
	cx, cy, size float32,
	pal theme.DerivedPalette,
	name string,
	group swarmcore.MemberGroup,
	showBadge, active, sleeping bool,
) {
	paintAvatarLayer(p, cx, cy, size, pal, name, group, showBadge, active, sleeping, true)
}

func paintAvatarLayer(
	p *ui.Painter,
	cx, cy, size float32,
	pal theme.DerivedPalette,
	name string,
	group swarmcore.MemberGroup,
	showBadge, active, sleeping, drawTile bool,
) {
	if size <= 0 {
		return
	}
	x0 := cx - size/2
	y0 := cy - size/2
	canvas := pal.UIChatCanvas().Solid()
	surf := pal.UIChatSurface().Solid()
	accent := memberAccentRGBA(pal, name, group)

	if drawTile {
		tileBG, tileBorder := avatarTileColors(pal, name, group)
		rad := max(float32(5), size*0.24)
		rect := ui.Rect{X: x0, Y: y0, W: size, H: size}
		p.Fill(rect, kit.Color(tileBG), rad)
		strokeRoundedRect(p, rect, rad, 1, kit.Color(tileBorder))
	}

	flap := float32(0)
	if active {
		reduce := p.ReduceMotion()
		flap = beeWingFlapOffset(p.Now().UnixMilli(), name, true, reduce)
		if !reduce {
			p.AnimationFrameRate(beeWingFlapFPS)
		}
	}
	bobY := -flap * 0.28

	u := size / 10
	px := func(gx, gy, gw, gh float32, col theme.RGBA) {
		p.Fill(ui.Rect{X: x0 + gx*u, Y: y0 + gy*u, W: gw * u, H: gh * u}, kit.Color(col), max(float32(0.5), u*0.18))
	}

	wingCol := theme.Blend(pal.Raw.Foreground.Solid(), theme.WithOpacity(accent, 18))
	wingTipCol := theme.WithOpacity(wingCol, 72)
	bodyCol := theme.Blend(pal.StatusYellow.Solid(), theme.WithOpacity(accent, 18))
	switch group {
	case swarmcore.GroupCoordinator:
		bodyCol = pal.StatusWarning.Solid()
	case swarmcore.GroupRetired:
		wingCol = theme.Blend(surf, theme.WithOpacity(pal.TextSub.Solid(), 45))
		wingTipCol = theme.WithOpacity(wingCol, 60)
		bodyCol = accent
	}
	stripeCol := theme.Blend(pal.Raw.Background.Solid(), theme.WithOpacity(bodyCol, 14))
	eyeCol := pal.Raw.Background.Solid()

	wy := 2.15 + flap*0.75 + bobY*0.25
	wh := 1.45 - flap*0.42
	ww := 1.75 + flap*0.32
	splay := flap * 0.35
	px(3.05-splay, wy, ww, wh, wingCol)
	px(5.20+splay, wy, ww, wh, wingCol)
	if active {
		tipH := max(float32(0.7), wh*0.65)
		px(2.45-splay*1.2, wy+0.25, 0.85, tipH, wingTipCol)
		px(6.70+splay*1.2, wy+0.25, 0.85, tipH, wingTipCol)
	}

	by := 3.8 + bobY
	px(2.3, by, 5.4, 3.4, bodyCol)
	px(4.1, by, 1.0, 3.4, stripeCol)
	px(5.8, by, 1.0, 3.4, stripeCol)
	px(7.6, by+1.2, 0.7, 1.0, stripeCol)
	px(2.8, by+0.9, 0.9, 0.9, eyeCol)

	if group == swarmcore.GroupCoordinator {
		crown := pal.StatusWarning.Solid()
		px(2.4, by-1.4, 0.7, 1.2, crown)
		px(3.5, by-2.0, 0.8, 1.8, crown)
		px(4.6, by-1.4, 0.7, 1.2, crown)
		px(2.4, by-0.7, 2.9, 0.7, crown)
	}

	if showBadge && size >= 20 {
		switch {
		case active:
			dotR := max(float32(3), size*0.13)
			dx := x0 + size - dotR*1.45
			dy := y0 + size - dotR*1.45
			p.Fill(ui.Rect{X: dx - 1.2, Y: dy - 1.2, W: dotR*2 + 2.4, H: dotR*2 + 2.4}, kit.Color(canvas), dotR+1.2)
			p.Fill(ui.Rect{X: dx, Y: dy, W: dotR * 2, H: dotR * 2}, kit.Color(pal.StatusGreen.Solid()), dotR)
		case sleeping:
			zCol := kit.Color(pal.TextSub.Solid())
			var zp ui.Path
			zx, zy, zw := x0+size*0.12, y0+size*0.12, max(float32(4), size*0.18)
			zp.MoveTo(zx, zy)
			zp.LineTo(zx+zw, zy)
			zp.LineTo(zx, zy+zw)
			zp.LineTo(zx+zw, zy+zw)
			p.StrokePath(&zp, 1.2, zCol)
		}
	}
}

func renderAvatarBox(t kit.Tokens, name string, group swarmcore.MemberGroup, size float32, showBadge bool) {
	renderAvatarBoxWithState(
		t, name, group,
		group == swarmcore.GroupActive,
		group == swarmcore.GroupStandingBy,
		size, showBadge,
	)
}

func renderMemberAvatarBox(t kit.Tokens, m swarmcore.Member, size float32, showBadge bool) {
	renderAvatarBoxWithState(t, m.Name, m.Group, isMemberActive(m), isMemberSleeping(m), size, showBadge)
}

func renderAvatarBoxWithState(
	t kit.Tokens,
	name string,
	group swarmcore.MemberGroup,
	active, sleeping bool,
	size float32,
	showBadge bool,
) {
	pal := t.Palette
	tileBG, tileBorder := avatarTileColors(pal, name, group)
	rad := max(float32(5), size*0.24)
	box := ui.Box().Style(
		s.Width(size),
		s.Height(size),
		s.Radius(rad),
		s.Background(kit.Color(tileBG)),
		s.BorderWidth(1),
		s.BorderColor(kit.Color(tileBorder)),
		s.NoShrink(true),
	)
	box.Draw(func(p *ui.Painter, r ui.Rect) {
		paintAvatarLayer(p, r.X+r.W/2, r.Y+r.H/2, min(r.W, r.H), pal, name, group, showBadge, active, sleeping, false)
	})
}

type memberAvatarState struct {
	group    swarmcore.MemberGroup
	active   bool
	sleeping bool
}

func renderReactiveAvatarBox(
	t kit.Tokens,
	st *PanelState,
	name string,
	size float32,
	showBadge bool,
) {
	pal := t.Palette
	rad := max(float32(5), size*0.24)
	stateMemo := ui.NewMemo(func() memberAvatarState {
		snap := st.Snapshot.Get()
		if m, ok := findMember(snap, name); ok {
			return memberAvatarState{
				group:    m.Group,
				active:   isMemberActive(m),
				sleeping: isMemberSleeping(m),
			}
		}
		return memberAvatarState{}
	})
	box := ui.Box().Style(
		s.Width(size),
		s.Height(size),
		s.Radius(rad),
		s.BorderWidth(1),
		s.NoShrink(true),
		s.Dynamic(func() s.Attr {
			av := stateMemo.Get()
			tileBG, tileBorder := avatarTileColors(pal, name, av.group)
			return s.Of(
				s.Background(kit.Color(tileBG)),
				s.BorderColor(kit.Color(tileBorder)),
			)
		}),
	)
	box.Draw(func(p *ui.Painter, r ui.Rect) {
		av := stateMemo.Peek()
		paintAvatarLayer(p, r.X+r.W/2, r.Y+r.H/2, min(r.W, r.H), pal, name, av.group, showBadge, av.active, av.sleeping, false)
	})
}

func renderAllTeamAvatarBox(t kit.Tokens, members []swarmcore.Member, size float32) {
	pal := t.Palette
	names := make([]string, 0, 4)
	groups := make([]swarmcore.MemberGroup, 0, 4)
	for _, m := range members {
		if m.Group == swarmcore.GroupCoordinator || m.Internal {
			continue
		}
		names = append(names, m.Name)
		groups = append(groups, m.Group)
		if len(names) == 4 {
			break
		}
	}
	box := ui.Box().Style(s.Width(size), s.Height(size), s.NoShrink(true))
	box.Draw(func(p *ui.Painter, r ui.Rect) {
		p.Fill(r, kit.ChatSurface(pal), 6)
		strokeRoundedRect(p, r, 6, 1.2, kit.Color(pal.Raw.Foreground.Solid()).Alpha(0.7))
		if len(names) == 0 {
			return
		}
		half := (min(r.W, r.H) - 6) / 2
		for i, nm := range names {
			col := i % 2
			row := i / 2
			cx := r.X + 3 + half/2 + float32(col)*half
			cy := r.Y + 3 + half/2 + float32(row)*half
			PaintAvatar(p, cx, cy, half-1, pal, nm, groups[i], false)
		}
	})
}

func statusDotColor(pal theme.DerivedPalette, st swarmcore.Status) s.Color {
	switch st {
	case swarmcore.StatusLive:
		return kit.Color(pal.StatusGreen.Solid())
	case swarmcore.StatusDone:
		return kit.Color(pal.UIAccentFill().Solid())
	default:
		return kit.Color(pal.StatusWarning.Solid())
	}
}

func strokeRoundedRect(p *ui.Painter, r ui.Rect, radius, width float32, col s.Color) {
	var path ui.Path
	addRoundedRectPath(&path, r, radius)
	p.StrokePath(&path, width, col)
}

func addRoundedRectPath(path *ui.Path, r ui.Rect, radius float32) {
	if r.W <= 0 || r.H <= 0 {
		return
	}
	rad := min(radius, min(r.W, r.H)/2)
	if rad <= 0.1 {
		path.MoveTo(r.X, r.Y)
		path.LineTo(r.X+r.W, r.Y)
		path.LineTo(r.X+r.W, r.Y+r.H)
		path.LineTo(r.X, r.Y+r.H)
		path.Close()
		return
	}
	const k float32 = 0.5522847498
	c := rad * k
	x0, y0, x1, y1 := r.X, r.Y, r.X+r.W, r.Y+r.H
	path.MoveTo(x0+rad, y0)
	path.LineTo(x1-rad, y0)
	path.CubeTo(x1-rad+c, y0, x1, y0+rad-c, x1, y0+rad)
	path.LineTo(x1, y1-rad)
	path.CubeTo(x1, y1-rad+c, x1-rad+c, y1, x1-rad, y1)
	path.LineTo(x0+rad, y1)
	path.CubeTo(x0+rad-c, y1, x0, y1-rad+c, x0, y1-rad)
	path.LineTo(x0, y0+rad)
	path.CubeTo(x0, y0+rad-c, x0+rad-c, y0, x0+rad, y0)
	path.Close()
}
