package declarative

import (
	"fmt"
	"sort"
	"sync"

	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type RenderContext struct {
	Controller *ViewController
	Tokens     kit.Tokens
	Envelope   viewsv1.ViewEnvelope
	Spec       any
	Status     viewsv1.ViewStatus
	Frozen     bool
}

type Renderer interface {
	Render(rc RenderContext) ui.Element
}

type RendererFunc func(rc RenderContext) ui.Element

func (f RendererFunc) Render(rc RenderContext) ui.Element {
	return f(rc)
}

type ChartRendererFunc func(rc RenderContext, spec viewsv1.ChartSpec) ui.Element

type Registry struct {
	mu            sync.RWMutex
	renderers     map[viewsv1.ViewKind]Renderer
	chartRenderer ChartRendererFunc
}

func NewRegistry() *Registry {
	return &Registry{
		renderers: make(map[viewsv1.ViewKind]Renderer, 8),
	}
}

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

func (r *Registry) RegisterFunc(kind viewsv1.ViewKind, fn RendererFunc) error {
	if fn == nil {
		return fmt.Errorf("%w: nil renderer func for %q", ErrRendererNotFound, kind)
	}
	return r.Register(kind, fn)
}

// RegisterChartRenderer installs or clears (nil) the KindChart hook before summary-card fallback.
func (r *Registry) RegisterChartRenderer(fn ChartRendererFunc) {
	r.mu.Lock()
	r.chartRenderer = fn
	r.mu.Unlock()
}

func (r *Registry) ChartRenderer() ChartRendererFunc {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.chartRenderer
}

func (r *Registry) Lookup(kind viewsv1.ViewKind) (Renderer, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ren, ok := r.renderers[kind]
	return ren, ok
}

func (r *Registry) Has(kind viewsv1.ViewKind) bool {
	_, ok := r.Lookup(kind)
	return ok
}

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

func (r *Registry) Render(rc RenderContext) ui.Element {
	t := kit.ResolveTokens(rc.Tokens)
	if r == nil {
		return renderMissingNotice(rc.Tokens, t.T(i18n.KeyDeclarativeNoDeclarativeRendererRegistryConfigured))
	}
	ren, ok := r.Lookup(rc.Envelope.Kind)
	if !ok {
		return renderMissingNotice(
			rc.Tokens,
			t.Tf(i18n.KeyDeclarativeNoNativeRendererRegisteredFor, rc.Envelope.Kind),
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
		s.Radius(kit.RadiusMD),
	)
	box.Children(func() {
		ui.Text(msg).Style(
			kit.ApplyUIFont(t.UIFont),
			s.TextColor(kit.Color(p.TextSub)),
		)
	})
	return box
}
