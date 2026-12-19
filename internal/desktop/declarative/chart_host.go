package declarative

import (
	"bytes"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative/chart"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
	"github.com/egoist/mygo/ui"
)

// DeclarativeHost wraps Registry and ViewController with the native vector
// chart renderer registered on KindChart.
type DeclarativeHost struct {
	applyMu          sync.Mutex
	mu               sync.RWMutex
	tokens           kit.Tokens
	callbacks        HostCallbacks
	registry         *Registry
	controller       *ViewController
	chartState       *chart.ChartState
	chartViewID      string
	chartRevision    uint64
	stagedChart      *chart.ChartState
	stagedViewID     string
	stagedRevision   uint64
	stagedPayload    []byte
	chartRenderCount atomic.Int64
	active           bool
	viewRev          *ui.Signal[uint64]
}

// NewDeclarativeHost constructs a native DeclarativeHost with all 8 protocol
// view kinds plus the native vector chart renderer registered on KindChart.
func NewDeclarativeHost(tokens kit.Tokens, callbacks HostCallbacks) *DeclarativeHost {
	reg := DefaultRegistry()
	ctrl := NewViewController(tokens, callbacks)
	resolved := ctrl.Tokens()
	dh := &DeclarativeHost{
		tokens:     resolved,
		callbacks:  callbacks,
		registry:   reg,
		controller: ctrl,
		chartState: chart.NewChartState(resolved),
		viewRev:    ui.NewSignal[uint64](1),
	}
	reg.RegisterChartRenderer(dh.renderNativeChart)
	return dh
}

func (dh *DeclarativeHost) Registry() *Registry { return dh.registry }

func (dh *DeclarativeHost) Controller() *ViewController {
	dh.mu.RLock()
	defer dh.mu.RUnlock()
	return dh.controller
}

func (dh *DeclarativeHost) ChartState() *chart.ChartState {
	dh.mu.RLock()
	defer dh.mu.RUnlock()
	return dh.chartState
}

func (dh *DeclarativeHost) NativeChartRenderCount() int64 {
	return dh.chartRenderCount.Load()
}

// Active reports whether a declarative snapshot or stream is currently loaded.
func (dh *DeclarativeHost) Active() bool {
	dh.mu.RLock()
	defer dh.mu.RUnlock()
	return dh.active
}

// HasActiveStream reports whether an open declarative Markdown stream exists.
func (dh *DeclarativeHost) HasActiveStream() bool {
	dh.mu.RLock()
	ctrl := dh.controller
	dh.mu.RUnlock()
	if ctrl == nil {
		return false
	}
	return ctrl.StreamBuffer() != nil
}

// SetTokens propagates updated theme tokens to the declarative controller and
// native chart state.
func (dh *DeclarativeHost) SetTokens(tokens kit.Tokens) {
	dh.mu.Lock()
	dh.tokens = tokens
	ctrl := dh.controller
	cs := dh.chartState
	dh.mu.Unlock()
	if cs != nil {
		cs.SetTokens(tokens)
	}
	if ctrl != nil {
		ctrl.SetTokens(tokens)
	}
}

// ApplyEnvelope validates and applies a ViewEnvelope, committing the native
// chart state only after the ViewController accepts the snapshot so rejected
// envelopes leave existing chart state untouched.
func (dh *DeclarativeHost) ApplyEnvelope(env viewsv1.ViewEnvelope) error {
	if err := env.Validate(); err != nil {
		return err
	}
	return dh.applyWithStagedChart(
		env.Kind, env.ViewID, env.Revision, env.Payload,
		func(ctrl *ViewController) error { return ctrl.ApplyEnvelope(env) },
		func(promoted bool) {
			dh.mu.Lock()
			if !promoted {
				dh.chartViewID = ""
				dh.chartRevision = 0
			}
			dh.active = true
			dh.mu.Unlock()
		},
	)
}

func (dh *DeclarativeHost) ApplyEnvelopeJSON(raw []byte) error {
	env, err := DecodeEnvelopeJSON(raw)
	if err != nil {
		return err
	}
	return dh.ApplyEnvelope(env)
}

// ApplyPatch applies an optimistic ViewPatch and commits native chart state
// only after ViewController accepts the patch, ensuring stale, frozen, or
// mismatched patches never overwrite the rendered chart.
func (dh *DeclarativeHost) ApplyPatch(patch viewsv1.ViewPatch) error {
	return dh.applyWithStagedChart(
		patch.Kind, patch.ViewID, patch.Revision, patch.Payload,
		func(ctrl *ViewController) error { return ctrl.ApplyPatch(patch) },
		nil,
	)
}

func (dh *DeclarativeHost) applyWithStagedChart(
	kind viewsv1.ViewKind,
	viewID string,
	rev uint64,
	payload []byte,
	apply func(*ViewController) error,
	afterCommit func(promoted bool),
) error {
	dh.applyMu.Lock()
	defer dh.applyMu.Unlock()

	var staged *chart.ChartState
	if kind == viewsv1.KindChart {
		cs, err := dh.buildStagedChartState(viewID, payload)
		if err != nil {
			return err
		}
		staged = cs
		dh.mu.Lock()
		dh.stagedChart = staged
		dh.stagedViewID = viewID
		dh.stagedRevision = rev
		dh.stagedPayload = append([]byte(nil), payload...)
		dh.mu.Unlock()
		defer func() {
			if staged != nil {
				dh.mu.Lock()
				dh.clearStagedChartLocked()
				dh.mu.Unlock()
				staged.Close()
			}
		}()
	}

	dh.mu.RLock()
	ctrl := dh.controller
	dh.mu.RUnlock()
	if err := apply(ctrl); err != nil {
		return err
	}

	promoted := staged != nil
	if promoted {
		dh.promoteStagedChart(staged, viewID, rev)
		staged = nil
	}
	if afterCommit != nil {
		afterCommit(promoted)
	}
	return nil
}

// AppendStreamChunk appends an incremental stream chunk to the active
// declarative Markdown view.
func (dh *DeclarativeHost) AppendStreamChunk(chunk viewsv1.StreamChunk) error {
	dh.mu.RLock()
	ctrl := dh.controller
	dh.mu.RUnlock()
	if err := ctrl.AppendStreamChunk(chunk); err != nil {
		return err
	}
	dh.mu.Lock()
	dh.active = true
	dh.mu.Unlock()
	return nil
}

// ClearStreams releases active declarative streams, snapshots, and cached
// chart fallback buffers, returning the declarative host to baseline.
func (dh *DeclarativeHost) ClearStreams() {
	dh.applyMu.Lock()
	defer dh.applyMu.Unlock()

	dh.mu.Lock()
	oldChart := dh.chartState
	toks := dh.tokens
	cbs := dh.callbacks
	dh.chartState = chart.NewChartState(toks)
	dh.chartViewID = ""
	dh.chartRevision = 0
	dh.controller = NewViewController(toks, cbs)
	dh.active = false
	dh.mu.Unlock()

	if oldChart != nil {
		oldChart.Close()
	}
	dh.viewRev.Update(func(v uint64) uint64 { return v + 1 })
}

func (dh *DeclarativeHost) View(onClose func()) ui.Element {
	return ui.Box().Label("ADE Declarative Host").Children(func() {
		ui.Dynamic(func() {
			_ = dh.viewRev.Get()
			dh.mu.RLock()
			ctrl := dh.controller
			reg := dh.registry
			dh.mu.RUnlock()
			ui.Untrack(func() struct{} {
				HostView(HostViewProps{
					Controller: ctrl,
					Registry:   reg,
					Label:      "ADE Declarative View",
					OnClose:    onClose,
				})
				return struct{}{}
			})
		})
	})
}

func (dh *DeclarativeHost) buildStagedChartState(viewID string, payload []byte) (*chart.ChartState, error) {
	decoded, err := DecodeViewSpec(viewsv1.KindChart, payload)
	if err != nil {
		return nil, err
	}
	vSpec, ok := decoded.(viewsv1.ChartSpec)
	if !ok {
		return nil, fmt.Errorf("declarative: unexpected chart spec type %T", decoded)
	}
	rSpec, err := chart.FromViewsChartSpec(viewID, vSpec)
	if err != nil {
		return nil, err
	}
	dh.mu.RLock()
	toks := dh.tokens
	dh.mu.RUnlock()
	cs := chart.NewChartState(toks)
	if err := cs.SetSpec(rSpec, chart.LayoutOptions{}); err != nil {
		cs.Close()
		return nil, err
	}
	return cs, nil
}

func (dh *DeclarativeHost) clearStagedChartLocked() {
	dh.stagedChart = nil
	dh.stagedViewID = ""
	dh.stagedRevision = 0
	dh.stagedPayload = nil
}

func (dh *DeclarativeHost) promoteStagedChart(cs *chart.ChartState, viewID string, rev uint64) {
	dh.mu.Lock()
	old := dh.chartState
	dh.chartState = cs
	dh.chartViewID = viewID
	dh.chartRevision = rev
	dh.clearStagedChartLocked()
	dh.mu.Unlock()
	if old != nil && old != cs {
		old.Close()
	}
}

func (dh *DeclarativeHost) renderNativeChart(
	rc RenderContext,
	spec viewsv1.ChartSpec,
) ui.Element {
	dh.chartRenderCount.Add(1)

	dh.mu.RLock()
	var selected *chart.ChartState
	if dh.stagedChart != nil &&
		dh.stagedViewID == rc.Envelope.ViewID &&
		dh.stagedRevision == rc.Envelope.Revision &&
		bytes.Equal(dh.stagedPayload, rc.Envelope.Payload) {
		selected = dh.stagedChart
	} else if dh.chartState != nil &&
		dh.chartViewID == rc.Envelope.ViewID &&
		dh.chartRevision == rc.Envelope.Revision {
		selected = dh.chartState
	}
	dh.mu.RUnlock()

	if selected != nil {
		return chart.View(chart.Props{
			State: selected,
			Label: "Native P4 Chart",
		})
	}

	var ephemeral *chart.ChartState
	ui.Untrack(func() struct{} {
		ephemeral = chart.NewChartState(rc.Tokens)
		if rSpec, err := chart.FromViewsChartSpec(rc.Envelope.ViewID, spec); err == nil {
			_ = ephemeral.SetSpec(rSpec, chart.LayoutOptions{})
		}
		return struct{}{}
	})
	return chart.View(chart.Props{
		State: ephemeral,
		Label: "Native P4 Chart",
	})
}
