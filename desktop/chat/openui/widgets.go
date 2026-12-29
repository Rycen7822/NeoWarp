package openui

import (
	"fmt"
	"maps"
	"math"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	coreopenui "github.com/Rycen7822/NeoWarp/core/openui"
	"github.com/Rycen7822/NeoWarp/desktop/declarative/chart"
	"github.com/Rycen7822/NeoWarp/desktop/declarative/mathview"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func (rc *renderCtx) renderWidgetContainerNode(node *ComponentNode, formName string) bool {
	switch node.Type {
	case "Box":
		rc.renderBoxNode(node, formName)
	case "Details":
		rc.renderDetailsNode(node, formName)
	case "Accordion":
		rc.renderAccordionNode(node, formName)
	case "Modal":
		rc.renderModalNode(node, formName)
	case "Popover":
		rc.renderPopoverNode(node, formName)
	case "Carousel":
		rc.renderCarouselNode(node, formName)
	case "FilterBar":
		rc.renderFilterBarNode(node, formName)
	case "Wireframe", "Screen", "Phone":
		rc.renderWireframeNode(node, formName)
	case "Breakdown":
		rc.renderBreakdownNode(node, formName)
	case "Timer":
		rc.renderTimerNode(node)
	case "Flashcard":
		rc.renderFlashcardNode(node)
	case "Callout":
		rc.renderCalloutNode(node)
	case "Image":
		rc.renderImageNode(node)
	case "Tree":
		rc.renderTreeNode(node)
	default:
		return false
	}
	return true
}

func (rc *renderCtx) renderWidgetLeafNode(node *ComponentNode, formName string) bool {
	switch node.Type {
	case "Goal":
		rc.renderGoalNode(node)
	case "Math":
		rc.renderMathNode(node)
	case "Spacer":
		rc.renderSpacerNode(node)
	case "Steps":
		rc.renderStepsNode(node)
	case "Timeline":
		rc.renderTimelineNode(node)
	case "KeyValue":
		rc.renderKeyValueNode(node)
	case "Progress":
		rc.renderProgressNode(node)
	case "Quote":
		rc.renderQuoteNode(node)
	case "Avatar":
		rc.renderAvatarNode(node)
	case "RelativeTime":
		rc.renderRelativeTimeNode(node)
	case "EmptyState":
		rc.renderEmptyStateNode(node, formName)
	case "Skeleton":
		rc.renderSkeletonNode(node)
	case "Spinner":
		rc.renderSpinnerNode(node)
	case "FollowUpBlock":
		rc.renderFollowUpBlockNode(node, formName)
	case "SourceNote":
		rc.renderSourceNoteNode(node, formName)
	default:
		return false
	}
	return true
}

func (rc *renderCtx) renderMathNode(node *ComponentNode) {
	tex := propString(node, "tex")
	if strings.TrimSpace(tex) == "" {
		return
	}
	if toBool(node.Props["inline"]) {
		mathview.InlineView(rc.t, tex, rc.ot.bodySize)
		return
	}
	mathview.BlockView(mathview.BlockProps{
		Tokens:        rc.t,
		TeX:           tex,
		FontSize:      rc.ot.bodySize + 1,
		Ink:           rc.ot.strongInk,
		Label:         "OpenUI math",
		CopyLabel:     rc.t.T(i18n.KeyChatCopyTex),
		SourceLabel:   rc.t.T(i18n.KeyChatMathSource),
		RenderLabel:   rc.t.T(i18n.KeyChatMathRender),
		CopyTooltip:   rc.t.T(i18n.KeyChatCopyTex),
		SourceTooltip: rc.t.T(i18n.KeyChatMathSource),
		RenderTooltip: rc.t.T(i18n.KeyChatMathRender),
	})
}

func (rc *renderCtx) renderBoxNode(node *ComponentNode, formName string) {
	ot := rc.ot
	dir := s.Vertical
	if strings.EqualFold(propString(node, "direction"), "row") {
		dir = s.Horizontal
	}
	gap := propGapFloat32(node, "gap", 8)
	pad := propFloat32(node, "padding", 10)
	rad := propFloat32(node, "radius", openuiRadiusCard)
	attrs := []s.Attr{s.Direction(dir), s.Gap(gap), s.Padding(pad), s.Radius(rad), s.Width(s.Fill)}
	if dir == s.Horizontal {
		attrs = append(attrs, s.Wrap(true), s.Align(s.Center))
	}
	hasSurface := false
	switch strings.ToLower(strings.TrimSpace(propString(node, "bg"))) {
	case "card", "surface":
		attrs = append(attrs, s.Background(ot.cardBG))
		hasSurface = true
	case "subtle", "muted":
		attrs = append(attrs, s.Background(ot.subtleFill))
		hasSurface = true
	case "header":
		attrs = append(attrs, s.Background(ot.headerBG))
		hasSurface = true
	}
	if toBool(node.Props["border"]) {
		attrs = append(attrs, s.BorderWidth(ot.borderW), s.BorderColor(ot.hairlineSubtle))
		hasSurface = true
	}
	childDepth := rc.surfaceDepth
	if hasSurface {
		childDepth++
	}
	ui.Box().Style(attrs...).Children(func() {
		rc.withSurfaceDepth(childDepth, func() {
			rc.renderChildrenProp(node, "children", formName, dir == s.Horizontal)
		})
	})
}

func (rc *renderCtx) renderSpacerNode(node *ComponentNode) {
	if sz, ok := stdNum(node.Props["size"]); ok && sz > 0 {
		ui.Box().Style(s.Size(float32(sz)), s.NoShrink(true))
		return
	}
	ui.Spacer()
}

func (rc *renderCtx) renderCalloutNode(node *ComponentNode) {
	ot := rc.ot
	visSig, writeVis := bindPropSignal(rc.rt, node.Props["visible"], func(raw any) bool {
		if raw == nil {
			return true
		}
		return toBool(raw)
	})
	tone := strings.ToLower(strings.TrimSpace(propString(node, "tone")))
	iconName := icons.Info
	iconCol := ot.infoInk
	bg := s.Transparent
	border := ot.hairlineSubtle
	switch tone {
	case "warning", "warn":
		iconName = icons.AlertTriangle
		iconCol = ot.warnInk
		bg = ot.warnInk.Alpha(0.10)
		border = ot.warnInk.Alpha(0.32)
	case "error", "danger":
		iconName = icons.AlertTriangle
		iconCol = ot.errorInk
		bg = ot.errorTint
		border = ot.errorInk.Alpha(0.35)
	case "success":
		iconName = icons.CheckCircle
		iconCol = ot.successInk
	default:
		if tone == "neutral" {
			iconCol = ot.mutedInk
		}
	}
	dismissible := boundVarName(node.Props["visible"]) != ""

	ui.Show(visSig, func() {
		ui.Row().Role(ui.RoleStatus).Style(
			openuiSurfaceAttrs(ot, bg, border, openuiRadiusCard, s.Width(s.Fill), s.Align(s.Start), s.Padding(10, 12), s.Gap(8))...,
		).Children(func() {
			ui.Box().Style(s.TextColor(iconCol), s.Margin(1, 0, 0, 0), s.NoShrink(true)).Children(func() {
				icons.Render(iconName, 15)
			})
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
				if title := propString(node, "title"); title != "" {
					ui.Text(title).Style(ot.sansAttrs(ot.uiSize, s.Semibold, ot.strongInk)...)
				}
				if msg := propString(node, "message"); msg != "" {
					ui.Text(msg).Style(ot.sansAttrs(ot.uiSize, s.Regular, ot.mutedInk)...)
				}
			})
			if dismissible {
				btn := ui.Box().Role(ui.RoleButton).Label("Dismiss").Focusable().Style(
					s.Padding(2), s.Radius(openuiRadiusControl), s.TextColor(ot.mutedInk),
					s.Cursor(s.CursorPointer), s.Hover(s.Background(ot.hoverBG)),
				)
				btn.OnClick(func() {
					visSig.Set(false)
					writeVis(false)
				})
				btn.Children(func() { icons.Render(icons.Close, 12) })
			}
		})
	})
}

func (rc *renderCtx) renderStepsNode(node *ComponentNode) {
	ot := rc.ot
	items := toNodeSlice(node.Props["items"])
	if len(items) == 0 {
		return
	}
	horiz := strings.EqualFold(propString(node, "direction"), "row") ||
		strings.EqualFold(propString(node, "direction"), "horizontal")
	attrs := []s.Attr{s.Width(s.Fill), s.Gap(8)}
	if horiz {
		attrs = append(attrs, s.Direction(s.Horizontal), s.Wrap(true))
	} else {
		attrs = append(attrs, s.Direction(s.Vertical))
	}
	ui.Box().Role(ui.RoleList).Label("Steps").Style(attrs...).Children(func() {
		for i, st := range items {
			if !rc.claimRenderNode() {
				break
			}
			status := strings.ToLower(strings.TrimSpace(propString(st, "status")))
			badgeCol := ot.mutedInk
			iconName := ""
			switch status {
			case "done", "completed", "success":
				badgeCol = ot.successInk
				iconName = icons.Check
			case "active", "running", "current":
				badgeCol = ot.infoInk
			case "error", "failed":
				badgeCol = ot.errorInk
				iconName = icons.Close
			}
			itemAttrs := []s.Attr{s.Align(s.Start), s.Gap(8)}
			if horiz {
				itemAttrs = append(itemAttrs, s.Grow(1), s.MinWidth(130))
			} else {
				itemAttrs = append(itemAttrs, s.Width(s.Fill))
			}
			ui.Row().Style(itemAttrs...).Children(func() {
				ui.Box().Style(
					s.Size(20), s.Radius(10), s.NoShrink(true),
					s.Align(s.Center), s.Justify(s.Center),
					s.BorderWidth(ot.borderW), s.BorderColor(badgeCol),
					s.Background(badgeCol.Alpha(0.14)), s.TextColor(badgeCol),
				).Children(func() {
					if iconName != "" {
						icons.Render(iconName, 11)
					} else {
						ui.Text(fmt.Sprintf("%d", i+1)).Style(s.FontSize(ot.microSize), s.FontWeight(s.Semibold))
					}
				})
				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
					ui.Row().Style(s.Align(s.Center), s.Gap(6), s.Wrap(true)).Children(func() {
						ui.Text(propString(st, "title")).Style(ot.sansAttrs(ot.uiSize, s.Medium, ot.strongInk)...)
						if dur := propString(st, "duration"); dur != "" {
							kit.TabularText(dur, ot.sansAttrs(ot.microSize, s.Regular, ot.mutedInk)...)
						}
					})
					if det := propString(st, "detail"); det != "" {
						ui.Text(det).Style(ot.sansAttrs(ot.captionSize, s.Regular, ot.mutedInk)...)
					}
				})
			})
		}
	})
}

func (rc *renderCtx) renderTimelineNode(node *ComponentNode) {
	ot := rc.ot
	items := toNodeSlice(node.Props["items"])
	if len(items) == 0 {
		return
	}
	ui.Column().Role(ui.RoleList).Label("Timeline").Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
		for _, it := range items {
			if !rc.claimRenderNode() {
				break
			}
			dotCol := rc.toneColor(propString(it, "tone"))
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Start), s.Gap(10)).Children(func() {
				ui.Box().Style(s.Size(8), s.Radius(4), s.Margin(5, 0, 0, 0), s.NoShrink(true), s.Background(dotCol))
				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Center), s.Gap(8)).Children(func() {
						ui.Text(propString(it, "title")).Style(ot.sansAttrs(ot.uiSize, s.Medium, ot.strongInk)...)
						if ts := propString(it, "timestamp"); ts != "" {
							kit.TabularText(ts, ot.sansAttrs(ot.microSize, s.Regular, ot.mutedInk, s.NoWrap(true))...)
						}
					})
					if det := propString(it, "detail"); det != "" {
						ui.Text(det).Style(ot.sansAttrs(ot.captionSize, s.Regular, ot.mutedInk)...)
					}
				})
			})
		}
	})
}

func (rc *renderCtx) renderKeyValueNode(node *ComponentNode) {
	ot := rc.ot
	items := asAnySlice(node.Props["items"])
	if len(items) == 0 {
		return
	}
	ui.Column().Style(rc.nestedSurfaceAttrs(s.Width(s.Fill), s.Overflow(s.Clip), s.Padding(8, 12), s.Gap(6))...).Children(func() {
		for i, el := range items {
			if !rc.claimRenderNode() {
				break
			}
			m, ok := el.(map[string]any)
			if !ok {
				continue
			}
			k := concatStringJS(m["key"])
			if k == "" {
				k = concatStringJS(m["label"])
			}
			v := concatStringJS(m["value"])
			rowAttrs := []s.Attr{s.Width(s.Fill), s.Justify(s.SpaceBetween), s.Align(s.Start), s.Gap(12)}
			if i > 0 {
				rowAttrs = append(rowAttrs, s.Padding(6, 0, 0, 0), s.BorderWidth(ot.borderW, 0, 0, 0), s.BorderColor(ot.hairlineSubtle))
			}
			ui.Row().Style(rowAttrs...).Children(func() {
				ui.Box().Style(s.MinWidth(72), s.MaxWidth(s.Percent(44)), s.NoShrink(true)).Children(func() {
					ui.Text(k).Style(ot.sansAttrs(ot.captionSize, s.Medium, ot.mutedInk)...)
				})
				ui.Box().Style(s.Grow(1), s.MinWidth(0), s.Overflow(s.Clip)).Children(func() {
					ui.Text(v).Style(ot.sansAttrs(
						ot.uiSize,
						s.Medium,
						ot.strongInk,
						s.FontFeatures(kit.TabularFeature),
						s.TextAlign(s.End),
					)...)
				})
			})
		}
	})
}

func (rc *renderCtx) renderProgressNode(node *ComponentNode) {
	ot := rc.ot
	val := toNumber(node.Props["value"])
	maxVal := 100.0
	if mv, ok := stdNum(node.Props["max"]); ok && mv > 0 {
		maxVal = mv
	}
	ratio := min(1.0, max(0.0, val/maxVal))
	complete := ratio >= 1.0
	fillCol := rc.toneColor(propString(node, "tone"))
	if complete {
		fillCol = ot.successInk
	} else if propString(node, "tone") == "" {
		fillCol = ot.primaryFill
	}
	label := propString(node, "label")
	segmented := math.Trunc(maxVal) == maxVal && maxVal >= 2 && maxVal <= 40

	ui.Column().Role(ui.RoleProgress).Label(label).Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
			if label != "" {
				ui.Text(label).Style(ot.sansAttrs(ot.captionSize, s.Medium, ot.mutedInk)...)
			}
			ui.Row().Style(s.Align(s.Center), s.Gap(4)).Children(func() {
				if complete {
					ui.Box().Style(s.TextColor(ot.successInk)).Children(func() {
						icons.Render(icons.CheckCircle, 13)
					})
				}
				kit.TabularText(
					fmt.Sprintf("%.0f%%", ratio*100),
					ot.sansAttrs(ot.captionSize, s.Medium, ot.strongInk)...,
				)
			})
		})
		if segmented {
			segs := int(maxVal)
			filled := int(math.Round(min(max(val, 0), maxVal)))
			ui.Row().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
				for i := range segs {
					bg := ot.subtleFill
					if i < filled {
						bg = fillCol
					}
					ui.Box().Style(s.Grow(1), s.Height(7), s.Radius(2), s.Background(bg))
				}
			})
			return
		}
		ui.Box().Style(s.Width(s.Fill), s.Height(7), s.Radius(4), s.Background(ot.subtleFill), s.Overflow(s.Clip)).Children(func() {
			ui.Box().Style(s.Width(s.Percent(float32(ratio*100))), s.Height(7), s.Radius(4), s.Background(fillCol))
		})
	})
}

func (rc *renderCtx) renderQuoteNode(node *ComponentNode) {
	ot := rc.ot
	ui.Column().Style(
		s.Width(s.Fill), s.Padding(6, 12), s.Gap(4),
		s.BorderWidth(0, 0, 0, 2.5), s.BorderColor(ot.hairlineDefault), s.Background(ot.subtleFill),
	).Children(func() {
		ui.Text(propString(node, "text")).Style(ot.sansAttrs(ot.bodySize, s.Regular, ot.bodyInk)...)
		if cite := propString(node, "cite"); cite != "" {
			ui.Text("— " + cite).Style(ot.sansAttrs(ot.captionSize, s.Medium, ot.mutedInk)...)
		}
	})
}

func (rc *renderCtx) renderTreeNode(node *ComponentNode) {
	ot := rc.ot
	treeKey := rc.widgetKey(node, "")
	selSig, writeSel := bindPropSignal(rc.rt, node.Props["selected"], concatStringJS)
	var renderLevel func(items []any, depth int, parentScope string)
	renderLevel = func(items []any, depth int, parentScope string) {
		for idx, el := range items {
			if !rc.claimRenderNode() {
				break
			}
			m, ok := el.(map[string]any)
			if !ok {
				continue
			}
			id := concatStringJS(m["id"])
			lbl := concatStringJS(m["label"])
			if lbl == "" {
				lbl = id
			}
			if id == "" {
				id = lbl
			}
			kids := asAnySlice(m["children"])
			openSig := getOrCreateWidgetState(rc.rt, treeKey+":node:"+id, func() *ui.Signal[bool] {
				return ui.NewSignal(true)
			})
			indent := float32(depth * 14)
			row := ui.Row().Role(ui.RoleButton).Label(lbl).Focusable().Style(
				s.Width(s.Fill), s.Align(s.Center), s.Gap(6), s.Padding(4, 8, 4, 8+indent),
				s.Radius(openuiRadiusControl), s.Cursor(s.CursorPointer),
				s.Dynamic(func() s.Attr {
					if selSig.Get() == id {
						return s.Of(s.Background(ot.subtleFill), s.TextColor(ot.strongInk))
					}
					return s.Of(s.Background(s.Transparent), s.TextColor(ot.bodyInk), s.Hover(s.Background(ot.hoverBG)))
				}),
			)
			row.OnClick(func() {
				if len(kids) > 0 {
					openSig.Set(!openSig.Peek())
				}
				selSig.Set(id)
				writeSel(id)
			})
			row.Children(func() {
				if len(kids) > 0 {
					ui.Box().Style(
						s.TextColor(ot.mutedInk), s.NoShrink(true),
						s.Dynamic(func() s.Attr {
							if openSig.Get() {
								return s.Rotate(90)
							}
							return s.Rotate(0)
						}),
					).Children(func() { icons.Render(icons.ChevronRight, 12) })
				}
				ui.Text(lbl).Style(s.FontSize(ot.uiSize), s.FontWeight(s.Regular))
			})
			if len(kids) > 0 {
				childScope := fmt.Sprintf("%s/node:%d:%s", parentScope, idx, id)
				treeDepth := rc.surfaceDepth
				ui.Show(openSig, func() {
					rc.runScopedPassAt(childScope, treeDepth, func() {
						renderLevel(kids, depth+1, childScope)
					})
				})
			}
		}
	}
	ui.Column().Role(ui.RoleTree).Label("Tree").Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
		if nodesExpr := rc.propExpr(node, "nodes"); nodesExpr != nil {
			if deps := rc.depsFor(nodesExpr); !deps.empty() {
				stmtID, locals := node.StatementID, node.Locals()
				rc.renderDynamicDeps(deps, func() {
					renderLevel(asAnySlice(rc.evalLive(nodesExpr, stmtID, locals)), 0, treeKey)
				})
				return
			}
		}
		rawNodes := asAnySlice(node.Props["nodes"])
		if len(rawNodes) > 0 {
			renderLevel(rawNodes, 0, treeKey)
		}
	})
}

func (rc *renderCtx) renderAvatarNode(node *ComponentNode) {
	name := propString(node, "name")
	sz := propFloat32(node, "size", 32)
	ui.Avatar(name, nil).Style(s.Size(sz))
}

func formatRelativeTimeText(t kit.Tokens, raw any, now time.Time) string {
	pd, err := parseDateInput(raw)
	if err != nil {
		return concatStringJS(raw)
	}
	if now.IsZero() {
		now = nowFunc()
	}
	diff := now.Sub(pd.Instant)
	future := diff < 0
	if future {
		diff = -diff
	}
	switch {
	case diff < time.Minute:
		return t.T(i18n.KeyChatOpenuiRelJustNow)
	case diff < time.Hour:
		mins := int(diff.Minutes())
		if future {
			return t.Tf(i18n.KeyChatOpenuiRelInM, mins)
		}
		return t.Tf(i18n.KeyChatOpenuiRelAgoM, mins)
	case diff < 24*time.Hour:
		hrs := int(diff.Hours())
		if future {
			return t.Tf(i18n.KeyChatOpenuiRelInH, hrs)
		}
		return t.Tf(i18n.KeyChatOpenuiRelAgoH, hrs)
	default:
		days := int(diff.Hours() / 24)
		if future {
			return t.Tf(i18n.KeyChatOpenuiRelInD, days)
		}
		return t.Tf(i18n.KeyChatOpenuiRelAgoD, days)
	}
}

func (rc *renderCtx) renderRelativeTimeNode(node *ComponentNode) {
	ot := rc.ot
	now := nowFunc()
	if cur := ui.Current(); cur != nil {
		if ctxNow := cur.Now(); !ctxNow.IsZero() {
			now = ctxNow
		}
	}
	txt := formatRelativeTimeText(rc.t, node.Props["timestamp"], now)
	kit.TabularText(txt, ot.sansAttrs(ot.captionSize, s.Regular, ot.mutedInk)...)
}

func (rc *renderCtx) renderEmptyStateNode(node *ComponentNode, formName string) {
	ot := rc.ot
	ui.Column().Style(
		rc.nestedSurfaceAttrs(s.Width(s.Fill), s.Padding(16), s.Align(s.Center), s.Gap(6))...,
	).Children(func() {
		ui.Text(propString(node, "title")).Style(ot.sansAttrs(ot.bodySize, s.Semibold, ot.strongInk)...)
		if msg := propString(node, "message"); msg != "" {
			ui.Text(msg).Style(ot.sansAttrs(ot.uiSize, s.Regular, ot.mutedInk)...)
		}
		if actNode, ok := node.Props["action"].(*ComponentNode); ok && actNode != nil {
			rc.renderNodeSafe(actNode, formName)
		}
	})
}

func (rc *renderCtx) renderSkeletonNode(node *ComponentNode) {
	ot := rc.ot
	lines := int(propFloat32(node, "lines", 3))
	if lines < 1 {
		lines = 1
	}
	if lines > 8 {
		lines = 8
	}
	ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
		for i := range lines {
			w := s.Percent(100)
			if i == lines-1 && lines > 1 {
				w = s.Percent(65)
			}
			ui.Box().Style(s.Width(w), s.Height(12), s.Radius(4), s.Background(ot.subtleFill))
		}
	})
}

func (rc *renderCtx) renderSpinnerNode(node *ComponentNode) {
	ot := rc.ot
	ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
		ui.Spinner()
		if lbl := propString(node, "label"); lbl != "" {
			ui.Text(lbl).Style(ot.sansAttrs(ot.captionSize, s.Regular, ot.mutedInk)...)
		}
	})
}

func isExternalImageURL(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme == "http" || scheme == "https") && strings.TrimSpace(u.Host) != "" {
		return u.Host, true
	}
	return "", false
}

func (rc *renderCtx) renderImageNode(node *ComponentNode) {
	ot := rc.ot
	t := rc.t
	src := strings.TrimSpace(propString(node, "src"))
	alt := propString(node, "alt")
	if alt == "" {
		alt = src
	}
	if host, external := isExternalImageURL(src); external {
		allowedSig := getOrCreateWidgetState(rc.rt, rc.widgetKey(node, src), func() *ui.Signal[bool] {
			return ui.NewSignal(false)
		})
		ui.Show(allowedSig, func() {
			ui.Row().Style(
				openuiCardAttrs(ot, ot.subtleFill, s.Width(s.Fill), s.Padding(10, 12), s.Align(s.Center), s.Gap(8))...,
			).Children(func() {
				ui.Box().Style(s.TextColor(ot.infoInk)).Children(func() { icons.Render(icons.Image, 16) })
				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
					ui.Text(alt).Style(ot.sansAttrs(ot.uiSize, s.Medium, ot.strongInk)...)
					ui.Text(src).Style(ot.sansAttrs(ot.captionSize, s.Regular, ot.mutedInk)...)
				})
				if safeURL, ok := SafeOpenURL(src); ok {
					kit.Button(kit.ButtonProps{
						Tokens:  t,
						Text:    host,
						Variant: kit.ButtonGhost,
						Compact: true,
						OnClick: func() {
							rc.rt.DispatchAction(&ActionPlan{
								Actions: []ActionStep{{Action: "OpenUrl", Args: []any{safeURL}}},
							}, "", rc.onAction)
						},
					})
				}
			})
		}, func() {
			ui.Row().Role(ui.RoleGroup).Label("Held external image").Style(
				openuiCardAttrs(ot, ot.cardBG, s.Width(s.Fill), s.Padding(10, 12), s.Align(s.Center), s.Gap(10))...,
			).Children(func() {
				ui.Box().Style(s.TextColor(ot.warnInk), s.NoShrink(true)).Children(func() {
					icons.Render(icons.ShieldAlert, 16)
				})
				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
					ui.Text(t.T(i18n.KeyChatOpenuiExternalImageBlocked)).Style(
						ot.sansAttrs(ot.uiSize, s.Medium, ot.strongInk)...,
					)
					ui.Text(alt + " (" + host + ")").Style(ot.sansAttrs(ot.captionSize, s.Regular, ot.mutedInk)...)
				})
				kit.Button(kit.ButtonProps{
					Tokens:  t,
					Text:    t.T(i18n.KeyChatOpenuiLoadExternalImage),
					Variant: kit.ButtonSecondary,
					Compact: true,
					OnClick: func() { allowedSig.Set(true) },
				})
			})
		})
		return
	}
	ui.Row().Style(
		openuiCardAttrs(ot, ot.subtleFill, s.Width(s.Fill), s.Padding(10, 12), s.Align(s.Center), s.Gap(8))...,
	).Children(func() {
		ui.Box().Style(s.TextColor(ot.mutedInk)).Children(func() { icons.Render(icons.Image, 16) })
		ui.Text(alt).Style(ot.sansAttrs(ot.uiSize, s.Regular, ot.bodyInk)...)
	})
}

func (rc *renderCtx) renderCarouselNode(node *ComponentNode, formName string) {
	ot := rc.ot
	t := rc.t
	items := toNodeSlice(node.Props["items"])
	if len(items) == 0 {
		return
	}
	carouselKey := rc.widgetKey(node, "")
	idxSig := getOrCreateWidgetState(rc.rt, carouselKey, func() *ui.Signal[int] {
		return ui.NewSignal(0)
	})
	n := len(items)
	slideDepth := rc.surfaceDepth + 1
	ui.Column().Role(ui.RoleGroup).Label("Carousel").Style(
		rc.nestedSurfaceAttrs(s.Width(s.Fill), s.Padding(10), s.Gap(8))...,
	).Children(func() {
		ui.Dynamic(func() {
			cur := min(max(idxSig.Get(), 0), n-1)
			rc.runScopedPassAt(fmt.Sprintf("%s/slide:%d", carouselKey, cur), slideDepth, func() {
				rc.renderNodeSafe(items[cur], formName)
			})
		})
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyDeclarativePrev),
				Variant: kit.ButtonSecondary,
				Compact: true,
				OnClick: func() {
					cur := idxSig.Peek()
					if cur > 0 {
						idxSig.Set(cur - 1)
					} else {
						idxSig.Set(n - 1)
					}
				},
			})
			kit.TabularText(func() string {
				return fmt.Sprintf("%d / %d", idxSig.Get()+1, n)
			}, ot.sansAttrs(ot.captionSize, s.Medium, ot.mutedInk)...)
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyDeclarativeNext),
				Variant: kit.ButtonSecondary,
				Compact: true,
				OnClick: func() {
					idxSig.Set((idxSig.Peek() + 1) % n)
				},
			})
		})
	})
}

func (rc *renderCtx) renderAccordionNode(node *ComponentNode, formName string) {
	items := toNodeSlice(node.Props["items"])
	if len(items) == 0 {
		return
	}
	ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
		for _, it := range items {
			if !rc.claimRenderNode() {
				break
			}
			rc.renderCollapsibleNode(it, formName)
		}
	})
}

func (rc *renderCtx) renderModalNode(node *ComponentNode, formName string) {
	ot := rc.ot
	title := propString(node, "title")
	modalScope := rc.widgetKey(node, title) + "/modal"
	openSig, writeOpen := bindPropSignal(rc.rt, node.Props["open"], toBool)
	ui.Dialog(openSig, func(panel ui.Element) {
		rc.runScopedPassAt(modalScope, 1, func() {
			panel.Style(openuiCardAttrs(ot, ot.cardBG, s.MinWidth(320), s.MaxWidth(560), s.Padding(14), s.Gap(10))...)
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
				ui.Text(title).Style(ot.sansAttrs(ot.bodySize+1, s.Semibold, ot.strongInk)...)
				closeBtn := ui.Box().Role(ui.RoleButton).Label("Close modal").Focusable().Style(
					s.Padding(4), s.Radius(openuiRadiusControl), s.TextColor(ot.mutedInk), s.Cursor(s.CursorPointer),
				)
				closeBtn.OnClick(func() {
					openSig.Set(false)
					writeOpen(false)
				})
				closeBtn.Children(func() { icons.Render(icons.Close, 14) })
			})
			rc.renderChildrenProp(node, "children", formName, false)
		})
	})
}

func (rc *renderCtx) renderPopoverNode(node *ComponentNode, formName string) {
	ot := rc.ot
	popoverScope := rc.widgetKey(node, "") + "/popover"
	openSig, writeOpen := bindPropSignal(rc.rt, node.Props["open"], toBool)
	anchor := ui.Box().Role(ui.RoleButton).Label("Popover trigger").Focusable().Style(
		s.AlignSelf(s.Start), s.Cursor(s.CursorPointer),
	)
	anchor.OnClick(func() {
		next := !openSig.Peek()
		openSig.Set(next)
		writeOpen(next)
	})
	anchor.Children(func() {
		if trig, ok := node.Props["trigger"].(*ComponentNode); ok && trig != nil {
			rc.renderNodeSafe(trig, formName)
		} else {
			ui.Text(toStringJS(node.Props["trigger"])).Style(ot.sansAttrs(ot.uiSize, s.Medium, ot.strongInk)...)
		}
	})
	ui.Popover(anchor, openSig, func(panel ui.Element) {
		rc.runScopedPassAt(popoverScope, 1, func() {
			panel.Style(openuiCardAttrs(ot, ot.cardBG, s.Padding(10), s.Gap(6), s.MinWidth(200))...)
			rc.renderChildrenProp(node, "children", formName, false)
		})
	})
}

func (rc *renderCtx) renderDetailsNode(node *ComponentNode, formName string) {
	ot := rc.ot
	summary := propString(node, "summary")
	var openSig *ui.Signal[bool]
	var writeOpen func(bool)
	if boundVarName(node.Props["open"]) != "" {
		openSig, writeOpen = bindPropSignal(rc.rt, node.Props["open"], toBool)
	} else {
		openSig = getOrCreateWidgetState(rc.rt, rc.widgetKey(node, summary), func() *ui.Signal[bool] {
			return ui.NewSignal(toBool(resolveBoundVal(rc.rt, node.Props["open"])))
		})
		writeOpen = func(bool) {}
	}

	ui.Column().Role(ui.RoleGroup).Label("Details " + summary).Style(
		rc.nestedSurfaceAttrs(s.Width(s.Fill), s.Padding(8, 10), s.Gap(4))...,
	).Children(func() {
		trig := ui.Row().Role(ui.RoleButton).Label(summary).Focusable().Style(
			s.Width(s.Fill), s.Align(s.Center), s.Gap(6), s.Padding(2, 4),
			s.Radius(openuiRadiusControl), s.Cursor(s.CursorPointer), s.Hover(s.Background(ot.hoverBG)),
			ot.focusRingAttr(),
		)
		trig.OnClick(func() {
			if rc.onBeforeToggle != nil {
				rc.onBeforeToggle()
			}
			next := !openSig.Peek()
			openSig.Set(next)
			writeOpen(next)
		})
		trig.Children(func() {
			ui.Box().Style(
				s.TextColor(ot.mutedInk), s.NoShrink(true),
				s.Dynamic(func() s.Attr {
					if openSig.Get() {
						return s.Rotate(90)
					}
					return s.Rotate(0)
				}),
			).Children(func() { icons.Render(icons.ChevronRight, 13) })
			ui.Text(summary).Style(ot.sansAttrs(ot.uiSize, s.Medium, ot.strongInk)...)
		})
		ui.Column().Style(
			s.Width(s.Fill),
			s.Gap(6),
			s.Dynamic(func() s.Attr {
				if openSig.Get() {
					return s.Of(s.Height(s.Auto), s.Padding(6, 0, 2, 14), s.Opacity(1))
				}
				return s.Of(s.Height(0), s.Overflow(s.Clip), s.Padding(0), s.Opacity(0))
			}),
		).Children(func() {
			rc.withSurfaceDepth(rc.surfaceDepth+1, func() {
				rc.renderChildrenProp(node, "children", formName, false)
			})
		})
	})
}

func (rc *renderCtx) renderFollowUpBlockNode(node *ComponentNode, formName string) {
	items := asAnySlice(node.Props["items"])
	if len(items) == 0 {
		return
	}
	ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(6)).Children(func() {
		for _, el := range items {
			if !rc.claimRenderNode() {
				break
			}
			label, prompt := "", ""
			switch x := el.(type) {
			case string:
				label, prompt = x, x
			case map[string]any:
				label = concatStringJS(x["label"])
				prompt = concatStringJS(x["prompt"])
				if prompt == "" {
					prompt = label
				}
				if label == "" {
					label = prompt
				}
			}
			if label == "" {
				continue
			}
			p := prompt
			rc.renderChoiceChip(label, label, func() bool { return false }, func() {
				rc.rt.DispatchAction(&ActionPlan{
					Actions: []ActionStep{{Action: "ToAssistant", Args: []any{p}}},
				}, formName, rc.onAction)
			})
		}
	})
}

type timerWidgetState struct {
	secSig     *ui.Signal[int]
	runningSig *ui.Signal[bool]
}

func (rc *renderCtx) renderTimerNode(node *ComponentNode) {
	ot := rc.ot
	label := propString(node, "label")
	initSec := max(int(math.Round(toNumber(resolveBoundVal(rc.rt, node.Props["seconds"])))), 0)
	bvar := boundVarName(node.Props["seconds"])
	st := getOrCreateWidgetState(rc.rt, rc.widgetKey(node, label), func() *timerWidgetState {
		return &timerWidgetState{
			secSig:     ui.NewSignal(initSec),
			runningSig: ui.NewSignal(toBool(node.Props["autoStart"])),
		}
	})
	secSig := st.secSig
	runningSig := st.runningSig

	if bvar != "" {
		stateSig := rc.rt.Signal(bvar)
		ui.Watch(
			func() int { return max(int(math.Round(toNumber(stateSig.Get()))), 0) },
			func(v, _ int) {
				if secSig.Peek() != v {
					secSig.Set(v)
				}
			},
		)
	} else if secExpr := rc.propExpr(node, "seconds"); secExpr != nil {
		if deps := rc.depsFor(secExpr); !deps.empty() {
			stmtID, locals := node.StatementID, node.Locals()
			ui.Watch(
				func() int {
					rc.trackDeps(deps)
					return max(int(math.Round(toNumber(rc.evalLive(secExpr, stmtID, locals)))), 0)
				},
				func(v, _ int) {
					if secSig.Peek() != v {
						secSig.Set(v)
					}
				},
			)
		}
	}

	c := ui.Current()
	var disposed atomic.Bool
	var cancel func()
	stop := func() {
		if cancel != nil {
			cancel()
			cancel = nil
		}
	}
	isPaused := func() bool {
		if rc.rt != nil && rc.rt.LivePaused() != nil && rc.rt.LivePaused().Peek() {
			return true
		}
		if rc.hostPaused != nil && rc.hostPaused.Peek() {
			return true
		}
		return false
	}
	var scheduleTick func()
	scheduleTick = func() {
		stop()
		if disposed.Load() || c == nil || !runningSig.Peek() || isPaused() {
			return
		}
		cancel = c.After(time.Second, func() {
			if disposed.Load() || !runningSig.Peek() || isPaused() {
				return
			}
			cur := secSig.Peek()
			if cur <= 0 {
				runningSig.Set(false)
				return
			}
			next := cur - 1
			secSig.Set(next)
			if bvar != "" {
				rc.rt.SetState(bvar, float64(next))
			}
			if next > 0 {
				scheduleTick()
			} else {
				runningSig.Set(false)
			}
		})
	}
	ui.Watch(
		func() bool {
			liveP := rc.rt != nil && rc.rt.LivePaused() != nil && rc.rt.LivePaused().Get()
			hostP := rc.hostPaused != nil && rc.hostPaused.Get()
			return liveP || hostP
		},
		func(paused, _ bool) {
			if disposed.Load() {
				return
			}
			if paused {
				stop()
			} else if runningSig.Peek() && secSig.Peek() > 0 {
				scheduleTick()
			}
		},
	)
	ui.OnCleanup(func() {
		disposed.Store(true)
		stop()
	})
	if runningSig.Peek() && secSig.Peek() > 0 && c != nil && !isPaused() {
		scheduleTick()
	}

	ui.Row().Role(ui.RoleTimer).Label(label).Style(
		rc.nestedSurfaceAttrs(s.Padding(8, 12), s.Align(s.Center), s.Gap(10))...,
	).Children(func() {
		if label != "" {
			ui.Text(label).Style(ot.sansAttrs(ot.captionSize, s.Medium, ot.mutedInk)...)
		}
		kit.TabularText(func() string {
			v := secSig.Get()
			return fmt.Sprintf("%d:%02d", v/60, v%60)
		}, ot.sansAttrs(ot.bodySize+2, s.Semibold, ot.strongInk)...)
		ui.Spacer()
		rc.renderChoiceChip(rc.t.T(i18n.KeyChatOpenuiStartPause), rc.t.T(i18n.KeyChatOpenuiStartPause), runningSig.Get, func() {
			next := !runningSig.Peek()
			runningSig.Set(next)
			if next {
				scheduleTick()
			} else {
				stop()
			}
		})
	})
}

type flashcardWidgetState struct {
	flipped  *ui.Signal[bool]
	showHint *ui.Signal[bool]
}

func (rc *renderCtx) renderFlashcardNode(node *ComponentNode) {
	ot := rc.ot
	front := propString(node, "front")
	back := propString(node, "back")
	hint := propString(node, "hint")
	fcState := getOrCreateWidgetState(rc.rt, rc.widgetKey(node, front), func() *flashcardWidgetState {
		return &flashcardWidgetState{
			flipped:  ui.NewSignal(false),
			showHint: ui.NewSignal(false),
		}
	})
	flipped := fcState.flipped
	showHint := fcState.showHint

	card := ui.Column().Role(ui.RoleButton).Label("Flashcard").Focusable().Style(
		rc.nestedSurfaceAttrs(s.Width(s.Fill), s.Padding(14), s.Gap(6), s.Cursor(s.CursorPointer), ot.focusRingAttr())...,
	)
	card.OnClick(func() { flipped.Set(!flipped.Peek()) })
	card.Children(func() {
		ui.Show(flipped, func() {
			ui.Text(back).Style(ot.sansAttrs(ot.bodySize, s.Medium, ot.strongInk)...)
		}, func() {
			ui.Text(front).Style(ot.sansAttrs(ot.bodySize+1, s.Semibold, ot.strongInk)...)
			if hint != "" {
				ui.Show(showHint, func() {
					ui.Text(hint).Style(ot.sansAttrs(ot.captionSize, s.Regular, ot.mutedInk)...)
				}, func() {
					hintLabel := rc.t.T(i18n.KeyChatOpenuiHint)
					hb := ui.Box().Role(ui.RoleButton).Label(hintLabel).Focusable().Style(s.Cursor(s.CursorPointer))
					hb.OnClick(func() { showHint.Set(true) })
					hb.Children(func() {
						ui.Text(hintLabel).Style(ot.sansAttrs(ot.captionSize, s.Medium, ot.infoInk)...)
					})
				})
			}
		})
	})
}

func (rc *renderCtx) renderSourceNoteNode(node *ComponentNode, formName string) {
	ot := rc.ot
	source := propString(node, "source")
	dateRange := propString(node, "dateRange")
	asOf := propString(node, "asOf")
	basis := strings.ToLower(strings.TrimSpace(propString(node, "basis")))
	rawURL := propString(node, "url")

	parts := []string{}
	if source != "" {
		parts = append(parts, source)
	}
	if dateRange != "" {
		parts = append(parts, dateRange)
	}
	if asOf != "" {
		parts = append(parts, asOf)
	}
	summary := strings.Join(parts, " · ")

	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Wrap(true), s.Gap(6), s.Padding(2, 0)).Children(func() {
		if basis == "own-knowledge" {
			kit.Badge(kit.BadgeProps{
				Tokens: rc.t,
				Text:   rc.t.T(i18n.KeyChatOpenuiOwnKnowledge),
				Tone:   kit.BadgeWarning,
			})
		}
		if summary != "" {
			ui.Text(summary).Style(ot.sansAttrs(ot.microSize, s.Regular, ot.mutedInk)...)
		}
		if safeURL, ok := SafeOpenURL(rawURL); ok {
			lnk := ui.Box().Role(ui.RoleLink).Label(safeURL).Focusable().Style(s.Cursor(s.CursorPointer))
			lnk.OnClick(func() {
				rc.rt.DispatchAction(&ActionPlan{
					Actions: []ActionStep{{Action: "OpenUrl", Args: []any{safeURL}}},
				}, formName, rc.onAction)
			})
			lnk.Children(func() {
				ui.Text(safeURL).Style(ot.sansAttrs(ot.microSize, s.Medium, ot.infoInk)...)
			})
		}
	})
}

func (rc *renderCtx) renderSmartKPINode(node *ComponentNode) {
	if rc.renderMemoComponent(node, rc.renderSmartKPIStatic) {
		return
	}
	rc.renderSmartKPIStatic(node)
}

func (rc *renderCtx) renderSmartKPIStatic(node *ComponentNode) {
	ot := rc.ot
	rawVal := node.Props["value"]
	if rc.doc != nil && rc.doc.Streaming {
		if settled := SettleStreamingValue(rawVal, true); settled != nil {
			rawVal = settled
		}
	}
	valText := toStringJS(rawVal)
	fmtKind := strings.ToLower(strings.TrimSpace(propString(node, "format")))
	unit := strings.TrimSpace(propString(node, "unit"))
	if num, ok := stdNum(rawVal); ok && fmtKind != "" {
		if formatted, err := coreopenui.FormatValue(num, fmtKind); err == nil {
			valText = toStringJS(formatted)
		}
	}
	if unit != "" && !strings.HasSuffix(valText, unit) {
		if strings.HasPrefix(unit, "%") || strings.HasPrefix(unit, "\u00b0") {
			valText += unit
		} else {
			valText += " " + unit
		}
	}

	deltaText := propString(node, "delta")
	deltaSign := 0
	if deltaText == "" {
		if cur, okC := stdNum(rawVal); okC {
			if prev, okP := stdNum(node.Props["previous"]); okP && prev != 0 {
				pct := ((cur - prev) / math.Abs(prev)) * 100
				if pct > 0 {
					deltaSign = 1
					deltaText = fmt.Sprintf("+%.1f%%", pct)
				} else if pct < 0 {
					deltaSign = -1
					deltaText = fmt.Sprintf("%.1f%%", pct)
				} else {
					deltaText = "0.0%"
				}
			}
		}
	} else if strings.HasPrefix(strings.TrimSpace(deltaText), "-") {
		deltaSign = -1
	} else if strings.HasPrefix(strings.TrimSpace(deltaText), "+") {
		deltaSign = 1
	}

	goodWhen := strings.ToLower(strings.TrimSpace(propString(node, "goodWhen")))
	deltaCol := ot.successInk
	switch {
	case goodWhen == "neutral" || deltaSign == 0:
		deltaCol = ot.mutedInk
	case goodWhen == "down":
		if deltaSign < 0 {
			deltaCol = ot.successInk
		} else {
			deltaCol = ot.errorInk
		}
	default:
		if deltaSign < 0 {
			deltaCol = ot.errorInk
		}
	}

	var historyVals []float64
	for _, el := range asAnySlice(node.Props["history"]) {
		if n, ok := stdNum(el); ok {
			historyVals = append(historyVals, n)
		}
	}

	ui.Column().Role(ui.RoleGroup).Style(
		rc.nestedSurfaceAttrs(s.Width(s.Fill), s.MinWidth(0), s.Overflow(s.Clip), s.Padding(10, 12), s.Gap(4))...,
	).Children(func() {
		ui.Text(propString(node, "label")).Style(
			ot.sansAttrs(ot.captionSize, s.Medium, ot.mutedInk, s.SingleLine(true), s.Ellipsis("\u2026"))...,
		)
		ui.Row().Style(s.Width(s.Fill), s.MinWidth(0), s.Wrap(true), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
			valMinW := float32(72)
			if len(historyVals) >= 2 {
				valMinW = 128
			}
			ui.Box().Style(s.Grow(1), s.MinWidth(valMinW), s.Overflow(s.Clip)).Children(func() {
				kit.TabularText(
					valText,
					ot.sansAttrs(ot.bodySize+4, s.Semibold, ot.strongInk, s.SingleLine(true), s.Ellipsis("\u2026"))...,
				)
			})
			if len(historyVals) >= 2 {
				chart.RenderSparkline(chart.SparklineProps{
					Tokens:   rc.t,
					Values:   historyVals,
					Width:    68,
					Height:   22,
					ShowArea: true,
					ShowDot:  true,
				})
			}
		})
		if deltaText != "" {
			ui.Text(deltaText).Style(
				ot.sansAttrs(ot.captionSize, s.Medium, deltaCol, s.FontFeatures(kit.TabularFeature))...,
			)
		}
	})
}

func (rc *renderCtx) renderGoalNode(node *ComponentNode) {
	ot := rc.ot
	label := propString(node, "label")
	val := toNumber(node.Props["value"])
	target := toNumber(node.Props["target"])
	if target <= 0 {
		target = 100
	}
	unit := propString(node, "unit")
	ratio := min(1.0, max(0.0, val/target))
	fillCol := rc.toneColor(propString(node, "tone"))
	if ratio >= 1.0 {
		fillCol = ot.successInk
	} else if propString(node, "tone") == "" {
		fillCol = ot.primaryFill
	}
	var historyVals []float64
	for _, el := range asAnySlice(node.Props["history"]) {
		if n, ok := stdNum(el); ok {
			historyVals = append(historyVals, n)
		}
	}

	ui.Column().Role(ui.RoleGroup).Label("Goal " + label).Style(
		rc.nestedSurfaceAttrs(s.Width(s.Fill), s.Padding(10, 12), s.Gap(6))...,
	).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
			ui.Text(label).Style(ot.sansAttrs(ot.captionSize, s.Medium, ot.mutedInk)...)
			kit.TabularText(
				fmt.Sprintf("%s / %s%s", formatGroupedNumber(val, 0, 1), formatGroupedNumber(target, 0, 1), unit),
				ot.sansAttrs(ot.uiSize, s.Semibold, ot.strongInk)...,
			)
		})
		ui.Box().Style(s.Width(s.Fill), s.Height(7), s.Radius(4), s.Background(ot.subtleFill), s.Overflow(s.Clip)).Children(func() {
			ui.Box().Style(s.Width(s.Percent(float32(ratio*100))), s.Height(7), s.Radius(4), s.Background(fillCol))
		})
		if len(historyVals) >= 2 {
			chart.RenderSparkline(chart.SparklineProps{
				Tokens: rc.t, Values: historyVals, Width: 96, Height: 20, ShowArea: true,
			})
		}
	})
}

func (rc *renderCtx) renderBreakdownNode(node *ComponentNode, formName string) {
	if itemsExpr := rc.propExpr(node, "items"); itemsExpr != nil {
		if deps := rc.depsFor(itemsExpr); !deps.empty() {
			lastRaw := getOrCreateWidgetState(rc.rt, rc.widgetKey(node, "bd"), func() map[string]float64 {
				return make(map[string]float64)
			})
			call, stmtID, locals := node.RawExpr(), node.StatementID, node.Locals()
			rc.renderDynamicDeps(deps, func() {
				cur := node
				if call != nil {
					if fresh := rc.evalComponentLive(call, stmtID, locals); fresh != nil {
						cur = fresh
					}
				}
				rc.renderBreakdownStatic(cur, formName, lastRaw)
			})
			return
		}
	}
	rc.renderBreakdownStatic(node, formName, nil)
}

func (rc *renderCtx) renderBreakdownStatic(node *ComponentNode, formName string, lastRaw map[string]float64) {
	ot := rc.ot
	rawItems := asAnySlice(node.Props["items"])
	if len(rawItems) == 0 {
		return
	}
	if len(rawItems) > 6 {
		rawItems = rawItems[:6]
	}
	unit := propString(node, "unit")
	maxVal := toNumber(node.Props["max"])
	title := propString(node, "title")

	type bdItem struct {
		label    string
		sig      *ui.Signal[float64]
		writeVal func(float64)
	}
	items := make([]bdItem, 0, len(rawItems))
	var rawSum, maxHydrated float64
	for i, el := range rawItems {
		lbl := fmt.Sprintf("Item %d", i+1)
		var rawVal any
		switch x := el.(type) {
		case *ComponentNode:
			if l := propString(x, "label"); l != "" {
				lbl = l
			}
			rawVal = x.Props["value"]
		case map[string]any:
			if l := concatStringJS(x["label"]); l != "" {
				lbl = l
			}
			rawVal = x["value"]
		}
		rawNum := max(toNumber(resolveBoundVal(rc.rt, rawVal)), 0)
		rawSum += rawNum
		bvar := boundVarName(rawVal)
		var sig *ui.Signal[float64]
		var writeVal func(float64)
		reactiveChanged := false
		if lastRaw != nil && bvar == "" {
			if prev, ok := lastRaw[lbl]; ok && prev != rawNum {
				reactiveChanged = true
			}
			lastRaw[lbl] = rawNum
		}
		if reactiveChanged {
			sig = ui.NewSignal(rawNum)
			writeVal = func(float64) {}
			rc.rt.syncFormFieldQuiet(formName, lbl, rawNum, "breakdown")
		} else {
			sig, writeVal = bindFormPropSignal(rc.rt, formName, lbl, rawVal, func(raw any) float64 {
				return max(toNumber(raw), 0)
			}, func(nv float64) {
				rc.rt.syncFormFieldQuiet(formName, lbl, nv, "breakdown")
			})
			rc.rt.SeedFormField(formName, lbl, sig.Peek(), "breakdown", bvar)
		}
		if cur := sig.Peek(); cur > maxHydrated {
			maxHydrated = cur
		}
		items = append(items, bdItem{
			label:    lbl,
			sig:      sig,
			writeVal: writeVal,
		})
	}
	if maxVal <= 0 {
		maxVal = max(rawSum, maxHydrated, 100)
	}

	computeShares := func() []float64 {
		weights := make([]any, len(items))
		for i, it := range items {
			weights[i] = it.sig.Get()
		}
		res, err := coreopenui.AllocateShares(100.0, weights, 1.0)
		shares := make([]float64, len(items))
		if err == nil {
			if arr, ok := res.([]any); ok {
				for i := range min(len(arr), len(shares)) {
					shares[i] = toNumber(arr[i])
				}
			}
		}
		return shares
	}

	ui.Column().Role(ui.RoleGroup).Label("Breakdown " + title).Style(
		rc.nestedSurfaceAttrs(s.Width(s.Fill), s.Padding(12), s.Gap(8))...,
	).Children(func() {
		if title != "" {
			ui.Text(title).Style(ot.sansAttrs(ot.bodySize, s.Semibold, ot.strongInk)...)
		}
		ui.Dynamic(func() {
			shares := computeShares()
			ui.Row().Style(s.Width(s.Fill), s.Height(10), s.Radius(5), s.Overflow(s.Clip), s.Gap(1), s.Background(ot.subtleFill)).Children(func() {
				for i, pct := range shares {
					if pct <= 0 {
						continue
					}
					col := kit.Color(chart.ResolveSeriesColor(rc.t.Palette, "", i))
					ui.Box().Style(s.Width(s.Percent(float32(pct))), s.Height(10), s.Background(col))
				}
			})
		})
		for i := range items {
			idx := i
			it := items[idx]
			swatch := kit.Color(chart.ResolveSeriesColor(rc.t.Palette, "", idx))
			ui.Column().Style(s.Width(s.Fill), s.Gap(3)).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)).Children(func() {
					ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
						ui.Box().Style(s.Size(8), s.Radius(4), s.Background(swatch), s.NoShrink(true))
						ui.Text(it.label).Style(ot.sansAttrs(ot.uiSize, s.Medium, ot.strongInk)...)
					})
					kit.TabularText(func() string {
						shares := computeShares()
						valStr := formatGroupedNumber(it.sig.Get(), 0, 1)
						if unit != "" {
							valStr += unit
						}
						return fmt.Sprintf("%s (%.1f%%)", valStr, shares[idx])
					}, ot.sansAttrs(ot.captionSize, s.Medium, ot.mutedInk)...)
				})
				ui.Box().Style(
					openuiSurfaceAttrs(
						ot, ot.secondaryFill, ot.hairlineSubtle, openuiRadiusControl,
						s.Width(s.Fill), s.Padding(2, 6),
					)...,
				).Children(func() {
					sl := ui.StepSlider(it.sig, 0, maxVal, 1).Label(it.label)
					sl.Style(s.Width(s.Fill))
					sl.OnChange(func() {
						v := it.sig.Peek()
						it.writeVal(v)
						rc.rt.SetFormField(formName, it.label, v, "breakdown")
					})
				})
			})
		}
	})
}

func (rc *renderCtx) renderFilterBarNode(node *ComponentNode, formName string) {
	ot := rc.ot
	var attrs []s.Attr
	if rc.surfaceDepth > 0 {
		attrs = []s.Attr{
			s.Radius(openuiRadiusNested),
			s.Background(ot.nestedBG),
			s.Width(s.Fill), s.Wrap(true), s.Align(s.Center), s.Padding(8, 10), s.Gap(8),
		}
	} else {
		attrs = openuiSurfaceAttrs(
			ot, ot.subtleFill, ot.hairlineSubtle, openuiRadiusCard,
			s.Width(s.Fill), s.Wrap(true), s.Align(s.Center), s.Padding(8, 10), s.Gap(8),
		)
	}
	ui.Row().Role(ui.RoleGroup).Label("FilterBar").Style(attrs...).Children(func() {
		rc.renderChildrenProp(node, "filters", formName, true)
	})
}

func (rc *renderCtx) renderWireframeNode(node *ComponentNode, formName string) {
	ot := rc.ot
	title := propString(node, "title")
	isPhone := node.Type == "Phone" || strings.EqualFold(propString(node, "variant"), "phone")
	attrs := openuiCardAttrs(ot, ot.cardBG, s.Overflow(s.Clip), s.Gap(0))
	if isPhone {
		attrs = append(attrs, s.Width(320), s.Radius(18))
	} else {
		attrs = append(attrs, s.Width(s.Fill))
	}
	ui.Column().Role(ui.RoleGroup).Label(node.Type + " " + title).Style(attrs...).Children(func() {
		ui.Row().Style(
			s.Width(s.Fill), s.Align(s.Center), s.Gap(6), s.Padding(6, 10),
			s.Background(ot.headerBG), s.BorderWidth(0, 0, ot.borderW, 0), s.BorderColor(ot.hairlineSubtle),
		).Children(func() {
			for range 3 {
				ui.Box().Style(s.Size(7), s.Radius(4), s.Background(ot.hairlineDefault))
			}
			headerTitle := title
			if u := propString(node, "url"); u != "" {
				headerTitle = u
			}
			ui.Text(headerTitle).Style(ot.sansAttrs(ot.microSize, s.Medium, ot.mutedInk, s.SingleLine(true))...)
		})
		ui.Column().Style(s.Width(s.Fill), s.Padding(12), s.Gap(8)).Children(func() {
			rc.withSurfaceDepth(rc.surfaceDepth+1, func() {
				rc.renderChildrenProp(node, "children", formName, false)
			})
		})
	})
}

func (rc *renderCtx) refreshExprDeps(doc *Document) reactiveDeps {
	if doc == nil || len(doc.Queries) == 0 {
		return reactiveDeps{}
	}
	varSet := make(map[string]bool)
	hasQM := false
	for _, qd := range doc.Queries {
		if qd == nil || qd.RefreshExpr == nil {
			continue
		}
		d := rc.depsFor(qd.RefreshExpr)
		for _, v := range d.vars {
			varSet[v] = true
		}
		if d.hasQueryOrMut {
			hasQM = true
		}
	}
	var vars []string
	if len(varSet) > 0 {
		vars = slices.Sorted(maps.Keys(varSet))
	}
	return reactiveDeps{vars: vars, hasQueryOrMut: hasQM}
}

func (rc *renderCtx) renderLiveStatusStrip(refreshDeps reactiveDeps) {
	t := rc.t
	ot := rc.ot
	ui.Dynamic(func() {
		_ = rc.rt.QueryRevision().Get()
		rc.trackDeps(refreshDeps)
		userPaused := rc.rt.LivePaused().Get()
		curPolicy := rc.rt.Policy()
		if rc.policy != nil {
			curPolicy = rc.policy.Get().Normalize()
		}
		hostPaused := false
		if rc.hostPaused != nil {
			hostPaused = rc.hostPaused.Get()
		}
		summary := rc.rt.LiveSummary(curPolicy)
		effPaused := userPaused || (curPolicy.AutoPauseInactive && hostPaused)
		if effPaused {
			summary.Status = "paused"
			summary.Paused = true
		}

		dotCol := ot.successInk
		textCol := ot.mutedInk
		statusLabel := t.T(i18n.KeyChatOpenuiLive)
		switch summary.Status {
		case "paused":
			dotCol = ot.mutedInk
			statusLabel = t.T(i18n.KeyChatOpenuiPaused)
		case "stopped":
			dotCol = ot.mutedInk
			statusLabel = t.T(i18n.KeyBoardFeedIdle)
		case "finished":
			dotCol = ot.infoInk
			statusLabel = t.T(i18n.KeyChatOpenuiFinished)
		case "error":
			dotCol = ot.errorInk
			textCol = ot.errorInk
			statusLabel = t.T(i18n.KeyChatOpenuiError)
		case "idle":
			dotCol = ot.mutedInk
			statusLabel = t.T(i18n.KeyChatOpenuiLive)
		}

		parts := []string{statusLabel}
		if summary.IntervalSec > 0 && summary.Status != "paused" && summary.Status != "finished" && summary.Status != "stopped" {
			parts = append(parts, fmt.Sprintf("%ds", summary.IntervalSec))
		}
		if summary.LastUpdated != "" {
			parts = append(parts, summary.LastUpdated)
		}
		statusText := strings.Join(parts, " · ")

		pauseText := t.T(i18n.KeyChatOpenuiPause)
		pauseIcon := icons.Stop
		if userPaused {
			pauseText = t.T(i18n.KeyChatOpenuiResume)
			pauseIcon = icons.Play
		}

		ui.Row().Role(ui.RoleStatus).Label(statusText).Style(
			s.Align(s.Center), s.Wrap(true), s.Gap(6),
		).Children(func() {
			ui.Row().Style(
				openuiSurfaceAttrs(
					ot, ot.subtleFill, ot.hairlineSubtle, openuiRadiusControl,
					s.Align(s.Center), s.Padding(2, 7), s.Gap(6),
				)...,
			).Children(func() {
				ui.Box().Style(s.Size(6), s.Radius(3), s.NoShrink(true), s.Background(dotCol))
				kit.TabularText(statusText, ot.sansAttrs(ot.microSize, s.Medium, textCol, s.NoWrap(true))...)
			})
			if !effPaused || userPaused {
				kit.Button(kit.ButtonProps{
					Tokens:  t,
					Text:    pauseText,
					Icon:    pauseIcon,
					Variant: kit.ButtonGhost,
					Compact: true,
					OnClick: func() { rc.rt.SetLivePaused(!rc.rt.LivePaused().Peek()) },
				})
			}
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyChatOpenuiRefreshNow),
				Icon:    icons.Refresh,
				Variant: kit.ButtonGhost,
				Compact: true,
				OnClick: func() { rc.rt.RefreshAllNowAsync(rc.postUI) },
			})
		})
	})
}

func (rc *renderCtx) renderDocumentToolbar(doc *Document) {
	if doc == nil {
		return
	}
	t := rc.t
	ot := rc.ot
	prov := TraceDataSources(doc)
	rootProv := prov[doc.EntryName]
	refreshDeps := rc.refreshExprDeps(doc)
	hasSources := len(rootProv.Queries) > 0 || len(rootProv.StateVars) > 0 || len(rootProv.Formulas) > 0
	hasCanvas := rc.onOpenCanvas != nil && strings.TrimSpace(rc.currentSourceText()) != ""
	hasAnnotate := rc.onQuoteAnnotate != nil
	hasRight := hasSources || hasCanvas || hasAnnotate
	staticLive := refreshDeps.empty() && len(rc.rt.RefreshScheduleSeconds()) > 0
	if refreshDeps.empty() && !staticLive && !hasRight {
		return
	}

	sourcesOpen := ui.NewSignal(false)
	annotateOpen := ui.NewSignal(false)
	noteSig := ui.NewSignal("")

	renderRight := func() {
		if !hasRight {
			return
		}
		ui.Row().Style(s.Align(s.Center), s.Wrap(true), s.Gap(6)).Children(func() {
			if hasSources {
				anchor := kit.Button(kit.ButtonProps{
					Tokens:  t,
					Text:    t.T(i18n.KeyChatOpenuiInspectSources),
					Icon:    icons.Info,
					Variant: kit.ButtonGhost,
					Compact: true,
					OnClick: func() { sourcesOpen.Set(!sourcesOpen.Peek()) },
				})
				ui.Popover(anchor, sourcesOpen, func(panel ui.Element) {
					panel.Style(openuiCardAttrs(ot, ot.cardBG, s.Padding(10), s.Gap(6), s.MinWidth(240), s.MaxWidth(380))...)
					ui.Text(t.T(i18n.KeyChatOpenuiInspectSources)).Style(ot.sansAttrs(ot.uiSize, s.Semibold, ot.strongInk)...)
					if len(rootProv.Queries) > 0 {
						ui.Text("Queries: " + strings.Join(rootProv.Queries, ", ")).Style(ot.sansAttrs(ot.captionSize, s.Regular, ot.bodyInk)...)
					}
					if len(rootProv.StateVars) > 0 {
						ui.Text("State: " + strings.Join(rootProv.StateVars, ", ")).Style(ot.sansAttrs(ot.captionSize, s.Regular, ot.bodyInk)...)
					}
					if len(rootProv.Formulas) > 0 {
						ui.Text("Formulas: " + strings.Join(rootProv.Formulas, ", ")).Style(ot.sansAttrs(ot.captionSize, s.Regular, ot.mutedInk)...)
					}
				})
			}
			if hasAnnotate {
				anchor := kit.Button(kit.ButtonProps{
					Tokens:  t,
					Text:    t.T(i18n.KeyChatOpenuiQuoteAnnotate),
					Icon:    icons.Reply,
					Variant: kit.ButtonGhost,
					Compact: true,
					OnClick: func() { annotateOpen.Set(!annotateOpen.Peek()) },
				})
				ui.Popover(anchor, annotateOpen, func(panel ui.Element) {
					panel.Style(openuiCardAttrs(ot, ot.cardBG, s.Padding(10), s.Gap(6), s.MinWidth(260))...)
					in := ui.TextInput(noteSig).Placeholder(t.T(i18n.KeyChatOpenuiAddNote)).Label("Annotate note")
					in.Style(openuiSurfaceAttrs(
						ot, ot.inputBG, ot.hairlineDefault, openuiRadiusInput,
						kit.ApplyUIFont(t.UIFont), s.FontSize(ot.captionSize), s.Width(s.Fill), s.Padding(5, 8), s.TextColor(ot.bodyInk),
					)...)
					kit.Button(kit.ButtonProps{
						Tokens:  t,
						Text:    t.T(i18n.KeyChatOpenuiQuoteAnnotate),
						Variant: kit.ButtonPrimary,
						Compact: true,
						OnClick: func() {
							anchorID := rc.surfaceID
							if anchorID == "" {
								anchorID = doc.EntryName
							}
							snippet := doc.EntryName
							if doc.Root != nil {
								snippet = doc.Root.Type
							}
							rc.onQuoteAnnotate(anchorID, snippet, strings.TrimSpace(noteSig.Peek()))
							noteSig.Set("")
							annotateOpen.Set(false)
						},
					})
				})
			}
			if hasCanvas {
				kit.Button(kit.ButtonProps{
					Tokens:  t,
					Text:    t.T(i18n.KeyChatCanvasOpen),
					Icon:    icons.ExpandAll,
					Variant: kit.ButtonGhost,
					Compact: true,
					OnClick: func() {
						sid := rc.surfaceID
						if sid == "" {
							sid = "openui-canvas"
						}
						rc.onOpenCanvas(sid, t.T(i18n.KeyChatCanvasTitle), rc.currentSourceText())
					},
				})
			}
		})
	}

	if refreshDeps.empty() {
		justify := s.End
		if staticLive {
			justify = s.SpaceBetween
		}
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(justify), s.Wrap(true), s.Gap(6)).Children(func() {
			if staticLive {
				rc.renderLiveStatusStrip(refreshDeps)
			}
			renderRight()
		})
		return
	}

	hasLiveMemo := ui.NewMemo(func() bool {
		rc.trackDeps(refreshDeps)
		return len(rc.rt.RefreshScheduleSeconds()) > 0
	})
	if !hasRight {
		ui.Show(hasLiveMemo, func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(6)).Children(func() {
				rc.renderLiveStatusStrip(refreshDeps)
			})
		})
		return
	}
	ui.Row().Style(
		s.Width(s.Fill), s.Align(s.Center), s.Wrap(true), s.Gap(6),
		s.Dynamic(func() s.Attr {
			if hasLiveMemo.Get() {
				return s.Justify(s.SpaceBetween)
			}
			return s.Justify(s.End)
		}),
	).Children(func() {
		ui.Show(hasLiveMemo, func() {
			rc.renderLiveStatusStrip(refreshDeps)
		})
		renderRight()
	})
}
