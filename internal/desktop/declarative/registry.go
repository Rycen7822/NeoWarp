package declarative

import (
	"fmt"
	"sort"
	"sync"

	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// RenderContext bundles the immutable snapshot, design tokens, and controller
// passed to every registered declarative view renderer.
type RenderContext struct {
	Controller *ViewController
	Tokens     kit.Tokens
	Envelope   viewsv1.ViewEnvelope
	Spec       any
	Status     viewsv1.ViewStatus
	Frozen     bool
}

// Renderer renders one declarative view kind into a native MyGo ui.Element.
type Renderer interface {
	Render(rc RenderContext) ui.Element
}

// RendererFunc adapts a plain function to the Renderer interface.
type RendererFunc func(rc RenderContext) ui.Element

// Render calls f(rc).
func (f RendererFunc) Render(rc RenderContext) ui.Element {
	return f(rc)
}

// ChartRendererFunc is the extension hook used by P4 research-ui to plug a
// full interactive native chart renderer into KindChart without modifying the
// declarative host package.
type ChartRendererFunc func(rc RenderContext, spec viewsv1.ChartSpec) ui.Element

// Registry maps each protocol/viewsv1.ViewKind to a native MyGo Renderer and
// exposes an explicit Chart renderer extension hook.
type Registry struct {
	mu            sync.RWMutex
	renderers     map[viewsv1.ViewKind]Renderer
	chartRenderer ChartRendererFunc
}

// NewRegistry creates an empty renderer registry.
func NewRegistry() *Registry {
	return &Registry{
		renderers: make(map[viewsv1.ViewKind]Renderer, 8),
	}
}

// DefaultRegistry creates a Registry pre-populated with all 8 built-in native
// declarative renderers (Tree, Table, Form, Markdown, Diff, Editor, Chart,
// Artifact).
func DefaultRegistry() *Registry {
	reg := NewRegistry()
	reg.RegisterFunc(viewsv1.KindTree, renderTreeView)
	reg.RegisterFunc(viewsv1.KindTable, renderTableView)
	reg.RegisterFunc(viewsv1.KindForm, renderFormView)
	reg.RegisterFunc(viewsv1.KindMarkdown, renderMarkdownView)
	reg.RegisterFunc(viewsv1.KindDiff, renderDiffView)
	reg.RegisterFunc(viewsv1.KindEditor, renderEditorView)
	reg.RegisterFunc(viewsv1.KindChart, func(rc RenderContext) ui.Element {
		return renderChartView(rc, reg.ChartRenderer())
	})
	reg.RegisterFunc(viewsv1.KindArtifact, renderArtifactView)
	return reg
}

// Register binds a Renderer to a valid viewsv1.ViewKind.
func (r *Registry) Register(kind viewsv1.ViewKind, renderer Renderer) error {
	if !kind.Valid() {
		return fmt.Errorf("%w: %q", viewsv1.ErrInvalidViewKind, kind)
	}
	if renderer == nil {
		return fmt.Errorf("%w: nil renderer for %q", ErrRendererNotFound, kind)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.renderers[kind] = renderer
	return nil
}

// RegisterFunc binds a RendererFunc to a valid viewsv1.ViewKind.
func (r *Registry) RegisterFunc(kind viewsv1.ViewKind, fn RendererFunc) error {
	if fn == nil {
		return fmt.Errorf("%w: nil renderer func for %q", ErrRendererNotFound, kind)
	}
	return r.Register(kind, fn)
}

// RegisterChartRenderer installs or clears (when fn == nil) the extensible
// Chart renderer hook used by KindChart before falling back to the built-in
// native summary card.
func (r *Registry) RegisterChartRenderer(fn ChartRendererFunc) {
	r.mu.Lock()
	r.chartRenderer = fn
	r.mu.Unlock()
}

// ChartRenderer returns the currently installed custom ChartRendererFunc, if any.
func (r *Registry) ChartRenderer() ChartRendererFunc {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.chartRenderer
}

// Lookup returns the Renderer registered for kind.
func (r *Registry) Lookup(kind viewsv1.ViewKind) (Renderer, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ren, ok := r.renderers[kind]
	return ren, ok
}

// Has reports whether kind has a registered renderer.
func (r *Registry) Has(kind viewsv1.ViewKind) bool {
	_, ok := r.Lookup(kind)
	return ok
}

// Kinds returns all registered ViewKinds in deterministic sorted order.
func (r *Registry) Kinds() []viewsv1.ViewKind {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]viewsv1.ViewKind, 0, len(r.renderers))
	for k := range r.renderers {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// Render dispatches rc to the registered renderer for rc.Envelope.Kind, or
// renders a safe semantic-token error notice when no renderer is registered.
func (r *Registry) Render(rc RenderContext) ui.Element {
	if r == nil {
		return renderMissingNotice(rc.Tokens, "No declarative renderer registry configured")
	}
	ren, ok := r.Lookup(rc.Envelope.Kind)
	if !ok {
		return renderMissingNotice(
			rc.Tokens,
			fmt.Sprintf("No native renderer registered for view kind %q", rc.Envelope.Kind),
		)
	}
	return ren.Render(rc)
}

func renderMissingNotice(tokens kit.Tokens, msg string) ui.Element {
	t := kit.ResolveTokens(tokens)
	p := t.Palette
	r := t.Ruler
	pad := float32(r.PanelRadius) * 2
	box := ui.Column().Label("Declarative view notice").Style(
		s.Width(s.Fill),
		s.Padding(pad),
		s.Gap(float32(r.PanelRadius)),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(p.Outline)),
		s.Radius(float32(r.ControlRadius)),
	)
	box.Children(func() {
		ui.Text(msg).Style(
			kit.ApplyUIFont(t.UIFont),
			s.TextColor(kit.Color(p.TextSub)),
		)
	})
	return box
}
