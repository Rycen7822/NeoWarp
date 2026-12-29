package swarm

import (
	"hash/fnv"
	"strings"

	swarmcore "github.com/Rycen7822/NeoWarp/core/chat/swarm"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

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
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.ToLower(strings.TrimSpace(name))))
	base := swatches[int(h.Sum32())%len(swatches)]
	if group == swarmcore.GroupRetired {
		return theme.Blend(pal.Surface2.Solid(), theme.WithOpacity(base, 36))
	}
	return base
}

// PaintAvatar draws a crisp theme-derived pixel-bee sprite at (cx, cy) with
// optional Coordinator crown, Active green dot, or Standing-by Zzz badge.
func PaintAvatar(
	p *ui.Painter,
	cx, cy, size float32,
	pal theme.DerivedPalette,
	name string,
	group swarmcore.MemberGroup,
	showBadge bool,
) {
	if size <= 0 {
		return
	}
	x0 := cx - size/2
	y0 := cy - size/2
	accent := memberAccentRGBA(pal, name, group)
	tileBG := theme.Blend(pal.Surface1.Solid(), theme.WithOpacity(accent, 14))
	tileBorder := theme.Blend(pal.Outline.Solid(), theme.WithOpacity(accent, 28))
	if group == swarmcore.GroupRetired {
		tileBG = pal.Surface1.Solid()
		tileBorder = pal.Outline.Solid()
	}
	rad := max(float32(4), size*0.2)
	rect := ui.Rect{X: x0, Y: y0, W: size, H: size}
	p.Fill(rect, kit.Color(tileBG), rad)
	strokeRoundedRect(p, rect, rad, 1, kit.Color(tileBorder))

	u := size / 10
	px := func(gx, gy, gw, gh float32, col theme.RGBA) {
		p.Fill(ui.Rect{X: x0 + gx*u, Y: y0 + gy*u, W: gw * u, H: gh * u}, kit.Color(col), max(float32(0.5), u*0.18))
	}

	wingCol := theme.Blend(pal.Raw.Foreground.Solid(), theme.WithOpacity(accent, 24))
	if group == swarmcore.GroupRetired {
		wingCol = theme.Blend(pal.Surface2.Solid(), theme.WithOpacity(pal.TextSub.Solid(), 45))
	}
	stripeCol := theme.Blend(pal.Raw.Background.Solid(), theme.WithOpacity(accent, 26))
	eyeCol := pal.Raw.Background.Solid()

	px(3.2, 2.1, 1.5, 1.4, wingCol)
	px(5.1, 2.1, 1.5, 1.4, wingCol)
	px(2.4, 3.6, 5.2, 3.4, accent)
	px(4.1, 3.6, 1.0, 3.4, stripeCol)
	px(5.8, 3.6, 1.0, 3.4, stripeCol)
	px(2.8, 4.6, 0.9, 0.9, eyeCol)

	if group == swarmcore.GroupCoordinator {
		crown := pal.StatusWarning.Solid()
		px(2.4, 2.3, 0.7, 1.2, crown)
		px(3.5, 1.7, 0.8, 1.8, crown)
		px(4.6, 2.3, 0.7, 1.2, crown)
		px(2.4, 3.0, 2.9, 0.7, crown)
	}

	if showBadge && size >= 20 {
		switch group {
		case swarmcore.GroupActive:
			dotR := max(float32(3), size*0.13)
			dx := x0 + size - dotR*1.45
			dy := y0 + size - dotR*1.45
			p.Fill(ui.Rect{X: dx - 1, Y: dy - 1, W: dotR*2 + 2, H: dotR*2 + 2}, kit.Color(pal.Raw.Background.Solid()), dotR+1)
			p.Fill(ui.Rect{X: dx, Y: dy, W: dotR * 2, H: dotR * 2}, kit.Color(pal.StatusGreen.Solid()), dotR)
		case swarmcore.GroupStandingBy:
			zCol := kit.Color(pal.TextSub.Solid())
			var zp ui.Path
			zx, zy, zw := x0+size*0.12, y0+size*0.12, max(float32(4), size*0.2)
			zp.MoveTo(zx, zy)
			zp.LineTo(zx+zw, zy)
			zp.LineTo(zx, zy+zw)
			zp.LineTo(zx+zw, zy+zw)
			p.StrokePath(&zp, 1.2, zCol)
		}
	}
}

func renderAvatarBox(t kit.Tokens, name string, group swarmcore.MemberGroup, size float32, showBadge bool) {
	pal := t.Palette
	box := ui.Box().Style(
		s.Width(size),
		s.Height(size),
		s.NoShrink(true),
	)
	box.Draw(func(p *ui.Painter, r ui.Rect) {
		PaintAvatar(p, r.X+r.W/2, r.Y+r.H/2, min(r.W, r.H), pal, name, group, showBadge)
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
		p.Fill(r, kit.Color(pal.Surface1.Solid()), 6)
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
