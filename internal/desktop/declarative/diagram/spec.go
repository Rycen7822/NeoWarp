package diagram

import (
	"errors"
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
)

const (
	// MaxNodes caps the number of nodes accepted in a single DiagramSpec.
	MaxNodes = 64
	// MaxEdges caps the number of edges accepted in a single DiagramSpec.
	MaxEdges = 160
	// MaxGroups caps the number of container groups accepted in a DiagramSpec.
	MaxGroups = 16

	// MinNodeWidth bounds the minimum laid-out node width in DIPs.
	MinNodeWidth float32 = 116
	// MaxNodeWidth bounds the maximum laid-out node width in DIPs.
	MaxNodeWidth float32 = 220
	// MinNodeHeight bounds the minimum laid-out node height in DIPs.
	MinNodeHeight float32 = 48
	// MaxNodeHeight bounds the maximum laid-out node height in DIPs.
	MaxNodeHeight float32 = 76
)

var (
	// ErrEmptyDiagram reports a DiagramSpec containing zero nodes.
	ErrEmptyDiagram = errors.New("diagram: specification has no nodes")
	// ErrInvalidDiagramSpec reports invalid or duplicate node/group identifiers.
	ErrInvalidDiagramSpec = errors.New("diagram: invalid specification")
	// ErrDiagramBudgetExceeded reports a diagram exceeding MaxNodes, MaxEdges, or MaxGroups.
	ErrDiagramBudgetExceeded = errors.New("diagram: specification exceeds safety budget")
)

// Direction controls primary layered flow orientation.
type Direction string

const (
	DirectionTB Direction = "TB"
	DirectionLR Direction = "LR"
)

// ParseDirection normalizes a raw direction token into DirectionTB or DirectionLR.
func ParseDirection(raw string) Direction {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "LR", "LEFT-RIGHT", "LEFT_RIGHT", "HORIZONTAL", "H":
		return DirectionLR
	default:
		return DirectionTB
	}
}

// NodeShape selects the rendered vector silhouette of a diagram node.
type NodeShape string

const (
	ShapeBox      NodeShape = "box"
	ShapeRounded  NodeShape = "rounded"
	ShapePill     NodeShape = "pill"
	ShapeDatabase NodeShape = "database"
	ShapeDiamond  NodeShape = "diamond"
)

// ParseNodeShape normalizes a raw shape string, defaulting to ShapeRounded.
func ParseNodeShape(raw string) NodeShape {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "box", "rect", "rectangle", "square":
		return ShapeBox
	case "pill", "stadium", "capsule":
		return ShapePill
	case "database", "db", "cylinder", "store", "storage":
		return ShapeDatabase
	case "diamond", "decision", "rhombus", "branch":
		return ShapeDiamond
	default:
		return ShapeRounded
	}
}

// NodeTone selects a semantic theme color bank for a node, group, or edge.
type NodeTone string

const (
	ToneNeutral NodeTone = "neutral"
	ToneAccent  NodeTone = "accent"
	ToneInfo    NodeTone = "info"
	ToneSuccess NodeTone = "success"
	ToneWarning NodeTone = "warning"
	ToneError   NodeTone = "error"
)

// ParseNodeTone normalizes a raw tone token, defaulting to ToneNeutral.
func ParseNodeTone(raw string) NodeTone {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "accent", "primary", "brand":
		return ToneAccent
	case "info", "cyan", "blue":
		return ToneInfo
	case "success", "green", "ok":
		return ToneSuccess
	case "warning", "warn", "amber", "yellow":
		return ToneWarning
	case "error", "danger", "red", "critical":
		return ToneError
	default:
		return ToneNeutral
	}
}

// EdgeStyle selects solid or dashed stroke presentation for an edge.
type EdgeStyle string

const (
	EdgeSolid  EdgeStyle = "solid"
	EdgeDashed EdgeStyle = "dashed"
)

// ParseEdgeStyle normalizes a raw edge style token, defaulting to EdgeSolid.
func ParseEdgeStyle(raw string) EdgeStyle {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "dashed", "dotted", "async", "back":
		return EdgeDashed
	default:
		return EdgeSolid
	}
}

// NodeSpec describes a single architectural node in a DiagramSpec.
type NodeSpec struct {
	ID       string
	Label    string
	Subtitle string
	Group    string
	Shape    NodeShape
	Tone     NodeTone
	Badge    string
}

// EdgeSpec describes a directed connection between two nodes.
type EdgeSpec struct {
	From  string
	To    string
	Label string
	Style EdgeStyle
	Tone  NodeTone
}

// GroupSpec describes an optional labeled architectural container around nodes.
type GroupSpec struct {
	ID    string
	Label string
	Tone  NodeTone
}

// DiagramSpec is the immutable input model for ComputeLayout and DiagramState.
type DiagramSpec struct {
	ID        string
	Title     string
	Subtitle  string
	Direction Direction
	Nodes     []NodeSpec
	Edges     []EdgeSpec
	Groups    []GroupSpec
}

// Validate enforces structural invariants and safety budgets while tolerating
// dangling edges referencing unseen nodes for streaming resilience.
func (s DiagramSpec) Validate() error {
	if len(s.Nodes) == 0 {
		return ErrEmptyDiagram
	}
	if len(s.Nodes) > MaxNodes {
		return fmt.Errorf("%w: %d nodes exceeds max %d", ErrDiagramBudgetExceeded, len(s.Nodes), MaxNodes)
	}
	if len(s.Edges) > MaxEdges {
		return fmt.Errorf("%w: %d edges exceeds max %d", ErrDiagramBudgetExceeded, len(s.Edges), MaxEdges)
	}
	if len(s.Groups) > MaxGroups {
		return fmt.Errorf("%w: %d groups exceeds max %d", ErrDiagramBudgetExceeded, len(s.Groups), MaxGroups)
	}

	nodeIDs := make(map[string]struct{}, len(s.Nodes))
	for i, n := range s.Nodes {
		id := strings.TrimSpace(n.ID)
		if id == "" {
			return fmt.Errorf("%w: node[%d] has empty id", ErrInvalidDiagramSpec, i)
		}
		if _, dup := nodeIDs[id]; dup {
			return fmt.Errorf("%w: duplicate node id %q", ErrInvalidDiagramSpec, id)
		}
		nodeIDs[id] = struct{}{}
	}

	groupIDs := make(map[string]struct{}, len(s.Groups))
	for i, g := range s.Groups {
		id := strings.TrimSpace(g.ID)
		if id == "" {
			return fmt.Errorf("%w: group[%d] has empty id", ErrInvalidDiagramSpec, i)
		}
		if _, dup := groupIDs[id]; dup {
			return fmt.Errorf("%w: duplicate group id %q", ErrInvalidDiagramSpec, id)
		}
		groupIDs[id] = struct{}{}
	}
	return nil
}

// DiagramColors holds global chrome and edge palette tokens resolved strictly
// from theme.DerivedPalette.
type DiagramColors struct {
	CardBg          theme.RGBA
	CanvasBg        theme.RGBA
	Border          theme.RGBA
	TitleText       theme.RGBA
	SubText         theme.RGBA
	EdgeDefault     theme.RGBA
	EdgeHighlight   theme.RGBA
	EdgeLabelBg     theme.RGBA
	EdgeLabelBorder theme.RGBA
	EdgeLabelText   theme.RGBA
	HoverRing       theme.RGBA
	SelectedRing    theme.RGBA
}

// ToneColors holds fill, stroke, text, and group container colors for one NodeTone.
type ToneColors struct {
	Fill        theme.RGBA
	Border      theme.RGBA
	Text        theme.RGBA
	SubText     theme.RGBA
	GroupBg     theme.RGBA
	GroupBorder theme.RGBA
	GroupTitle  theme.RGBA
	AccentBar   theme.RGBA
}

func resolvePalette(p theme.DerivedPalette) theme.DerivedPalette {
	if p.Raw.Background.A == 0 && p.Raw.Foreground.A == 0 {
		return theme.EnhanceDarkUIText(theme.Campbell().Palette())
	}
	return p
}

// ResolveDiagramColors derives all diagram canvas and chrome colors from p.
func ResolveDiagramColors(p theme.DerivedPalette) DiagramColors {
	p = resolvePalette(p)
	cardBg := p.Surface1
	canvasBg := p.Raw.Background.Solid()
	labelBg := p.Surface2
	if !p.Raw.IsLight {
		cardBg = p.Surface3
		canvasBg = p.Surface2
		labelBg = p.Surface3
	}
	accent := p.UIAccentFill()
	edgeDefault := p.Neutral5.Solid()
	if !p.Raw.IsLight {
		edgeDefault = p.Neutral6.Solid()
	}
	return DiagramColors{
		CardBg:          cardBg,
		CanvasBg:        canvasBg,
		Border:          p.Outline,
		TitleText:       p.TextMain,
		SubText:         p.TextSub,
		EdgeDefault:     edgeDefault,
		EdgeHighlight:   accent,
		EdgeLabelBg:     labelBg,
		EdgeLabelBorder: p.SplitPaneBorder,
		EdgeLabelText:   p.TextMain,
		HoverRing:       accent,
		SelectedRing:    accent,
	}
}

// ResolveToneColors derives WCAG-legible fill, border, text, and group colors
// for tone strictly from p.
func ResolveToneColors(p theme.DerivedPalette, tone NodeTone) ToneColors {
	p = resolvePalette(p)
	colors := ResolveDiagramColors(p)
	canvas := colors.CanvasBg

	if tone == ToneNeutral || tone == "" {
		nodeFill := p.UIElevatedSurface()
		if !p.Raw.IsLight {
			nodeFill = p.Surface3
		}
		groupBg := theme.Blend(canvas, theme.WithOpacity(p.Raw.Foreground.Solid(), 4))
		return ToneColors{
			Fill:        nodeFill,
			Border:      p.SplitPaneBorder,
			Text:        p.TextMain,
			SubText:     p.TextSub,
			GroupBg:     groupBg,
			GroupBorder: p.SplitPaneBorder,
			GroupTitle:  p.TextSub,
			AccentBar:   p.Neutral5.Solid(),
		}
	}

	var anchor theme.RGBA
	switch tone {
	case ToneAccent:
		anchor = p.UIAccentFill()
	case ToneInfo:
		if p.Raw.IsLight {
			anchor = p.Raw.ANSI.Normal.Blue.Solid()
		} else {
			anchor = p.Raw.ANSI.Bright.Cyan.Solid()
		}
	case ToneSuccess:
		anchor = p.StatusGreen.Solid()
	case ToneWarning:
		anchor = p.StatusWarning.Solid()
	case ToneError:
		anchor = p.StatusError.Solid()
	default:
		anchor = p.UIAccentFill()
	}

	fillPct := uint8(14)
	groupPct := uint8(7)
	borderPct := uint8(58)
	if p.Raw.IsLight {
		fillPct = 10
		groupPct = 6
		borderPct = 52
	}
	fill := theme.Blend(canvas, theme.WithOpacity(anchor, fillPct))
	border := theme.Blend(canvas, theme.WithOpacity(anchor, borderPct))
	groupBg := theme.Blend(canvas, theme.WithOpacity(anchor, groupPct))
	groupBorder := theme.Blend(canvas, theme.WithOpacity(anchor, 42))
	groupTitle := theme.ForegroundColorWithMinimumContrast(anchor, groupBg, theme.MinContrastText)
	titleText := theme.PickBestForegroundColor(fill, p.Raw.Background, p.Raw.Foreground, theme.MinContrastText)
	subText := theme.Blend(fill, theme.WithOpacity(titleText, 72))

	return ToneColors{
		Fill:        fill,
		Border:      border,
		Text:        titleText,
		SubText:     subText,
		GroupBg:     groupBg,
		GroupBorder: groupBorder,
		GroupTitle:  groupTitle,
		AccentBar:   anchor,
	}
}
