package research

import (
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/domain"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// EvidenceEntry resolves an EvidenceLink together with its opposite endpoint
// summary for bidirectional provenance and literature navigation.
type EvidenceEntry struct {
	Link       domain.EvidenceLink
	Peer       domain.NodeRef
	PeerLabel  string
	Literature *domain.LiteratureRef
}

// ObservationPanelModel is the strictly separated view model for empirical
// ExperimentalObservations (never mixed with speculative model reasoning).
type ObservationPanelModel struct {
	Title        string
	Observations []domain.ExperimentalObservation
}

// InterpretationPanelModel is the strictly separated view model for
// ModelInterpretations grounded in cited ObservationIDs.
type InterpretationPanelModel struct {
	Title           string
	Interpretations []domain.ModelInterpretation
}

// ProvenanceSelection captures the bidirectional neighborhood of any selected
// node in ResearchQuestion <-> Hypothesis <-> ExperimentSpec <-> Run <->
// Metrics/Artifacts <-> Conclusion <-> LiteratureRef.
type ProvenanceSelection struct {
	Selected         domain.NodeRef
	Title            string
	Detail           string
	Upstream         []domain.NodeRef
	Downstream       []domain.NodeRef
	HypothesisChain  []domain.ProvenanceHypothesis
	OutgoingEvidence []EvidenceEntry
	IncomingEvidence []EvidenceEntry
	Trace            *domain.ProvenanceTrace
	ObservationPanel ObservationPanelModel
	InterpretPanel   InterpretationPanelModel
}

// ProvenanceNavState wraps an immutable domain.ProvenanceGraph and maintains
// bidirectional UI lookup indices for navigation across the full research chain.
type ProvenanceNavState struct {
	mu          sync.Mutex
	tokens      kit.Tokens
	graph       *domain.ProvenanceGraph
	questions   map[string]domain.ProvenanceQuestion
	hypotheses  map[string]domain.ProvenanceHypothesis
	specs       map[string]domain.ProvenanceExperimentSpec
	runs        map[string]domain.ProvenanceRun
	metrics     map[string]domain.MetricRecord
	artifacts   map[string]domain.ArtifactRecord
	conclusions map[string]domain.ProvenanceConclusion
	literature  map[string]domain.LiteratureRef
	hypsByQ     map[string][]string
	specsByHyp  map[string][]string
	runsBySpec  map[string][]string
	concsByHyp  map[string][]string
	concsByRun  map[string][]string
	selection   *ProvenanceSelection
	notice      string
	noticeIsErr bool
	closed      bool

	revision *ui.Signal[uint64]
}

// NewProvenanceNavState initializes a bidirectional provenance navigator backed
// by a fresh immutable domain.ProvenanceGraph.
func NewProvenanceNavState(tokens kit.Tokens) *ProvenanceNavState {
	return &ProvenanceNavState{
		tokens:      resolveTokensOrDefault(tokens),
		graph:       domain.NewProvenanceGraph(),
		questions:   make(map[string]domain.ProvenanceQuestion),
		hypotheses:  make(map[string]domain.ProvenanceHypothesis),
		specs:       make(map[string]domain.ProvenanceExperimentSpec),
		runs:        make(map[string]domain.ProvenanceRun),
		metrics:     make(map[string]domain.MetricRecord),
		artifacts:   make(map[string]domain.ArtifactRecord),
		conclusions: make(map[string]domain.ProvenanceConclusion),
		literature:  make(map[string]domain.LiteratureRef),
		hypsByQ:     make(map[string][]string),
		specsByHyp:  make(map[string][]string),
		runsBySpec:  make(map[string][]string),
		concsByHyp:  make(map[string][]string),
		concsByRun:  make(map[string][]string),
		revision:    ui.NewSignal[uint64](1),
	}
}

// Graph returns the underlying immutable domain.ProvenanceGraph.
func (pn *ProvenanceNavState) Graph() *domain.ProvenanceGraph {
	pn.mu.Lock()
	defer pn.mu.Unlock()
	return pn.graph
}

// SetTokens updates the theme tokens for the provenance navigator.
func (pn *ProvenanceNavState) SetTokens(tokens kit.Tokens) {
	pn.mu.Lock()
	if pn.closed {
		pn.mu.Unlock()
		return
	}
	pn.tokens = resolveTokensOrDefault(tokens)
	pn.mu.Unlock()
	pn.bump()
}

// AddQuestion appends an immutable ResearchQuestion root node.
func (pn *ProvenanceNavState) AddQuestion(q domain.ProvenanceQuestion) error {
	pn.mu.Lock()
	if pn.closed {
		pn.mu.Unlock()
		return nil
	}
	if err := pn.graph.AddQuestion(q); err != nil {
		pn.mu.Unlock()
		return err
	}
	pn.questions[q.ID] = q
	pn.mu.Unlock()
	pn.bump()
	return nil
}

// AddHypothesis appends an immutable ProvenanceHypothesis with frozen
// AcceptanceCriteria.
func (pn *ProvenanceNavState) AddHypothesis(h domain.ProvenanceHypothesis) error {
	pn.mu.Lock()
	if pn.closed {
		pn.mu.Unlock()
		return nil
	}
	if err := pn.graph.AddHypothesis(h); err != nil {
		pn.mu.Unlock()
		return err
	}
	stored, _ := pn.graph.Hypothesis(h.ID)
	pn.hypotheses[h.ID] = stored
	pn.hypsByQ[h.QuestionID] = appendUniqueSorted(pn.hypsByQ[h.QuestionID], h.ID)
	pn.mu.Unlock()
	pn.bump()
	return nil
}

// AttemptMutateAcceptanceCriteria enforces the Vibe Research contract: original
// acceptance criteria are strictly immutable and cannot be modified in place.
// It always returns domain.ErrAcceptanceCriteriaImmutable (or NotFound) and
// records a user-facing notice directing the user to open a child hypothesis.
func (pn *ProvenanceNavState) AttemptMutateAcceptanceCriteria(
	hypothesisID string,
	newCriteria []domain.AcceptanceCriterion,
) error {
	pn.mu.Lock()
	if pn.closed {
		pn.mu.Unlock()
		return nil
	}
	err := pn.graph.UpdateAcceptanceCriteria(hypothesisID, newCriteria)
	if err != nil {
		pn.notice = fmt.Sprintf(
			"Blocked: %s acceptance criteria are immutable — open a child hypothesis for new discoveries",
			hypothesisID,
		)
		pn.noticeIsErr = true
	}
	pn.mu.Unlock()
	pn.bump()
	return err
}

// OpenChildHypothesisFromDiscovery branches a new child ProvenanceHypothesis
// from parentID when a new discovery occurs, preserving parentID and its
// original AcceptanceCriteria completely untouched.
func (pn *ProvenanceNavState) OpenChildHypothesisFromDiscovery(
	parentID string,
	newID string,
	statement string,
	newCriteria []domain.AcceptanceCriterion,
	discoveryRunID string,
	discoveryNote string,
	createdAt time.Time,
) (domain.ProvenanceHypothesis, error) {
	pn.mu.Lock()
	if pn.closed {
		pn.mu.Unlock()
		return domain.ProvenanceHypothesis{}, nil
	}
	parent, ok := pn.graph.Hypothesis(parentID)
	if !ok {
		pn.mu.Unlock()
		return domain.ProvenanceHypothesis{}, fmt.Errorf("%w: parent hypothesis %q", domain.ErrProvenanceNotFound, parentID)
	}
	child, err := domain.BranchProvenanceHypothesis(
		parent, newID, statement, newCriteria, discoveryRunID, discoveryNote, createdAt,
	)
	if err != nil {
		pn.notice = err.Error()
		pn.noticeIsErr = true
		pn.mu.Unlock()
		pn.bump()
		return domain.ProvenanceHypothesis{}, err
	}
	if err := pn.graph.AddHypothesis(child); err != nil {
		pn.notice = err.Error()
		pn.noticeIsErr = true
		pn.mu.Unlock()
		pn.bump()
		return domain.ProvenanceHypothesis{}, err
	}
	stored, _ := pn.graph.Hypothesis(child.ID)
	pn.hypotheses[child.ID] = stored
	pn.hypsByQ[child.QuestionID] = appendUniqueSorted(pn.hypsByQ[child.QuestionID], child.ID)
	pn.notice = fmt.Sprintf("Opened child hypothesis %s from %s (parent criteria preserved)", child.ID, parentID)
	pn.noticeIsErr = false
	pn.mu.Unlock()
	pn.bump()
	return stored, nil
}

// AddExperimentSpec appends an immutable ProvenanceExperimentSpec.
func (pn *ProvenanceNavState) AddExperimentSpec(spec domain.ProvenanceExperimentSpec) error {
	pn.mu.Lock()
	if pn.closed {
		pn.mu.Unlock()
		return nil
	}
	if err := pn.graph.AddExperimentSpec(spec); err != nil {
		pn.mu.Unlock()
		return err
	}
	pn.specs[spec.ID] = spec
	pn.specsByHyp[spec.HypothesisID] = appendUniqueSorted(pn.specsByHyp[spec.HypothesisID], spec.ID)
	pn.mu.Unlock()
	pn.bump()
	return nil
}

// AddRun appends an immutable ProvenanceRun (preserving failed, negative, and
// interrupted runs permanently) along with its metrics and artifacts.
func (pn *ProvenanceNavState) AddRun(run domain.ProvenanceRun) error {
	pn.mu.Lock()
	if pn.closed {
		pn.mu.Unlock()
		return nil
	}
	if err := pn.graph.AddRun(run); err != nil {
		pn.mu.Unlock()
		return err
	}
	stored, _ := pn.graph.Run(run.ID)
	pn.runs[stored.ID] = stored
	pn.runsBySpec[stored.ExperimentSpecID] = appendUniqueSorted(pn.runsBySpec[stored.ExperimentSpecID], stored.ID)
	for _, m := range stored.Metrics {
		pn.metrics[m.ID] = m
	}
	for _, a := range stored.Artifacts {
		pn.artifacts[a.ID] = a
	}
	pn.mu.Unlock()
	pn.bump()
	return nil
}

// AttemptDeleteRun always fails with domain.ErrRunPreservedPermanently.
func (pn *ProvenanceNavState) AttemptDeleteRun(runID string) error {
	pn.mu.Lock()
	if pn.closed {
		pn.mu.Unlock()
		return nil
	}
	err := pn.graph.DeleteRun(runID)
	if err != nil {
		pn.notice = fmt.Sprintf("Blocked: run %s is preserved permanently in provenance history", runID)
		pn.noticeIsErr = true
	}
	pn.mu.Unlock()
	pn.bump()
	return err
}

// AddConclusion appends an immutable ProvenanceConclusion maintaining strict
// separation of ExperimentalObservations and ModelInterpretations.
func (pn *ProvenanceNavState) AddConclusion(c domain.ProvenanceConclusion) error {
	pn.mu.Lock()
	if pn.closed {
		pn.mu.Unlock()
		return nil
	}
	if err := pn.graph.AddConclusion(c); err != nil {
		pn.mu.Unlock()
		return err
	}
	pn.conclusions[c.ID] = c
	pn.concsByHyp[c.HypothesisID] = appendUniqueSorted(pn.concsByHyp[c.HypothesisID], c.ID)
	for _, rid := range c.RunIDs {
		pn.concsByRun[rid] = appendUniqueSorted(pn.concsByRun[rid], c.ID)
	}
	pn.mu.Unlock()
	pn.bump()
	return nil
}

// AddLiterature appends an immutable LiteratureRef node.
func (pn *ProvenanceNavState) AddLiterature(lit domain.LiteratureRef) error {
	pn.mu.Lock()
	if pn.closed {
		pn.mu.Unlock()
		return nil
	}
	if err := pn.graph.AddLiterature(lit); err != nil {
		pn.mu.Unlock()
		return err
	}
	pn.literature[lit.ID] = lit
	pn.mu.Unlock()
	pn.bump()
	return nil
}

// AddEvidenceLink appends a bidirectional EvidenceLink between any two nodes.
func (pn *ProvenanceNavState) AddEvidenceLink(link domain.EvidenceLink) error {
	pn.mu.Lock()
	if pn.closed {
		pn.mu.Unlock()
		return nil
	}
	if err := pn.graph.AddEvidenceLink(link); err != nil {
		pn.mu.Unlock()
		return err
	}
	pn.mu.Unlock()
	pn.bump()
	return nil
}

// Select focuses any node in the provenance/evidence graph and computes its
// bidirectional upstream, downstream, literature evidence, and separated
// observation/interpretation panels.
func (pn *ProvenanceNavState) Select(ref domain.NodeRef) (ProvenanceSelection, error) {
	pn.mu.Lock()
	if pn.closed {
		pn.mu.Unlock()
		return ProvenanceSelection{}, nil
	}
	sel, err := pn.buildSelectionLocked(ref)
	if err != nil {
		pn.mu.Unlock()
		return ProvenanceSelection{}, err
	}
	selCopy := sel
	pn.selection = &selCopy
	pn.mu.Unlock()
	pn.bump()
	return sel, nil
}

// Selection returns the currently selected provenance node view, if any.
func (pn *ProvenanceNavState) Selection() (ProvenanceSelection, bool) {
	pn.mu.Lock()
	defer pn.mu.Unlock()
	if pn.selection == nil {
		return ProvenanceSelection{}, false
	}
	return *pn.selection, true
}

// Notice returns the latest provenance guard notice and whether it is an error.
func (pn *ProvenanceNavState) Notice() (string, bool) {
	pn.mu.Lock()
	defer pn.mu.Unlock()
	return pn.notice, pn.noticeIsErr
}

// Release drops cached UI selection state; when permanent is true, it also
// clears in-memory lookup maps for clean teardown.
func (pn *ProvenanceNavState) Release(permanent bool) {
	pn.mu.Lock()
	pn.selection = nil
	pn.notice = ""
	pn.noticeIsErr = false
	if permanent {
		pn.closed = true
		pn.questions = nil
		pn.hypotheses = nil
		pn.specs = nil
		pn.runs = nil
		pn.metrics = nil
		pn.artifacts = nil
		pn.conclusions = nil
		pn.literature = nil
		pn.hypsByQ = nil
		pn.specsByHyp = nil
		pn.runsBySpec = nil
		pn.concsByHyp = nil
		pn.concsByRun = nil
	}
	pn.mu.Unlock()
}

func (pn *ProvenanceNavState) buildSelectionLocked(ref domain.NodeRef) (ProvenanceSelection, error) {
	sel := ProvenanceSelection{
		Selected: ref,
		ObservationPanel: ObservationPanelModel{
			Title: "Experimental Observations (Empirical Facts)",
		},
		InterpretPanel: InterpretationPanelModel{
			Title: "Model Interpretations (Reasoning & Claims)",
		},
	}

	switch ref.Kind {
	case domain.NodeQuestion:
		q, ok := pn.questions[ref.ID]
		if !ok {
			return ProvenanceSelection{}, fmt.Errorf("%w: question %q", domain.ErrProvenanceNotFound, ref.ID)
		}
		sel.Title = q.Title
		sel.Detail = q.Statement
		for _, hid := range pn.hypsByQ[q.ID] {
			sel.Downstream = append(sel.Downstream, domain.NodeRef{Kind: domain.NodeHypothesis, ID: hid})
		}

	case domain.NodeHypothesis:
		h, ok := pn.hypotheses[ref.ID]
		if !ok {
			return ProvenanceSelection{}, fmt.Errorf("%w: hypothesis %q", domain.ErrProvenanceNotFound, ref.ID)
		}
		sel.Title = h.ID
		sel.Detail = h.Statement
		sel.Upstream = append(sel.Upstream, domain.NodeRef{Kind: domain.NodeQuestion, ID: h.QuestionID})
		if h.ParentHypothesisID != "" {
			sel.Upstream = append(sel.Upstream, domain.NodeRef{Kind: domain.NodeHypothesis, ID: h.ParentHypothesisID})
		}
		if h.DerivedFromRunID != "" {
			sel.Upstream = append(sel.Upstream, domain.NodeRef{Kind: domain.NodeRun, ID: h.DerivedFromRunID})
		}
		sel.HypothesisChain = pn.hypothesisChainLocked(h.ID)
		for _, ch := range pn.graph.ChildHypotheses(h.ID) {
			sel.Downstream = append(sel.Downstream, domain.NodeRef{Kind: domain.NodeHypothesis, ID: ch.ID})
		}
		for _, sid := range pn.specsByHyp[h.ID] {
			sel.Downstream = append(sel.Downstream, domain.NodeRef{Kind: domain.NodeExperimentSpec, ID: sid})
		}
		for _, cid := range pn.concsByHyp[h.ID] {
			sel.Downstream = append(sel.Downstream, domain.NodeRef{Kind: domain.NodeConclusion, ID: cid})
		}

	case domain.NodeExperimentSpec:
		sp, ok := pn.specs[ref.ID]
		if !ok {
			return ProvenanceSelection{}, fmt.Errorf("%w: experiment spec %q", domain.ErrProvenanceNotFound, ref.ID)
		}
		sel.Title = sp.Title
		sel.Detail = fmt.Sprintf("Code rev: %s", sp.CodeRevision)
		sel.Upstream = append(sel.Upstream, domain.NodeRef{Kind: domain.NodeHypothesis, ID: sp.HypothesisID})
		sel.HypothesisChain = pn.hypothesisChainLocked(sp.HypothesisID)
		for _, rid := range pn.runsBySpec[sp.ID] {
			sel.Downstream = append(sel.Downstream, domain.NodeRef{Kind: domain.NodeRun, ID: rid})
		}

	case domain.NodeRun:
		run, ok := pn.runs[ref.ID]
		if !ok {
			return ProvenanceSelection{}, fmt.Errorf("%w: run %q", domain.ErrProvenanceNotFound, ref.ID)
		}
		sel.Title = fmt.Sprintf("Run %s (%s)", run.ID, run.Outcome)
		sel.Detail = run.FailureReason
		sel.Upstream = append(sel.Upstream,
			domain.NodeRef{Kind: domain.NodeExperimentSpec, ID: run.ExperimentSpecID},
			domain.NodeRef{Kind: domain.NodeHypothesis, ID: run.HypothesisID},
		)
		sel.HypothesisChain = pn.hypothesisChainLocked(run.HypothesisID)
		for _, m := range run.Metrics {
			sel.Downstream = append(sel.Downstream, domain.NodeRef{Kind: domain.NodeMetric, ID: m.ID})
		}
		for _, a := range run.Artifacts {
			sel.Downstream = append(sel.Downstream, domain.NodeRef{Kind: domain.NodeArtifact, ID: a.ID})
		}
		for _, cid := range pn.concsByRun[run.ID] {
			sel.Downstream = append(sel.Downstream, domain.NodeRef{Kind: domain.NodeConclusion, ID: cid})
			c := pn.conclusions[cid]
			for _, obs := range c.Observations {
				if obs.RunID == run.ID {
					sel.ObservationPanel.Observations = append(sel.ObservationPanel.Observations, obs)
				}
			}
			sel.InterpretPanel.Interpretations = append(sel.InterpretPanel.Interpretations, c.Interpretations...)
		}

	case domain.NodeMetric:
		m, ok := pn.metrics[ref.ID]
		if !ok {
			return ProvenanceSelection{}, fmt.Errorf("%w: metric %q", domain.ErrProvenanceNotFound, ref.ID)
		}
		sel.Title = fmt.Sprintf("Metric %s (%s)", m.Name, m.ID)
		if m.NonFinite {
			sel.Detail = "NonFinite (NaN/Inf)"
		} else if m.Value != nil {
			sel.Detail = formatTabularNumber(*m.Value, m.Unit)
		}
		sel.Upstream = append(sel.Upstream, domain.NodeRef{Kind: domain.NodeRun, ID: m.RunID})

	case domain.NodeArtifact:
		a, ok := pn.artifacts[ref.ID]
		if !ok {
			return ProvenanceSelection{}, fmt.Errorf("%w: artifact %q", domain.ErrProvenanceNotFound, ref.ID)
		}
		sel.Title = fmt.Sprintf("Artifact %s (%s)", a.ID, a.Kind)
		sel.Detail = a.Path
		sel.Upstream = append(sel.Upstream, domain.NodeRef{Kind: domain.NodeRun, ID: a.RunID})

	case domain.NodeConclusion:
		c, ok := pn.conclusions[ref.ID]
		if !ok {
			return ProvenanceSelection{}, fmt.Errorf("%w: conclusion %q", domain.ErrProvenanceNotFound, ref.ID)
		}
		trace, err := pn.graph.TraceConclusion(c.ID)
		if err != nil {
			return ProvenanceSelection{}, err
		}
		sel.Title = fmt.Sprintf("Conclusion %s (%s)", c.ID, c.Verdict)
		sel.Detail = fmt.Sprintf("Question: %s | Hypothesis: %s", c.QuestionID, c.HypothesisID)
		sel.Trace = &trace
		sel.HypothesisChain = trace.HypothesisChain
		sel.Upstream = append(sel.Upstream,
			domain.NodeRef{Kind: domain.NodeQuestion, ID: c.QuestionID},
			domain.NodeRef{Kind: domain.NodeHypothesis, ID: c.HypothesisID},
		)
		for _, rid := range c.RunIDs {
			sel.Upstream = append(sel.Upstream, domain.NodeRef{Kind: domain.NodeRun, ID: rid})
		}
		sel.ObservationPanel.Observations = append([]domain.ExperimentalObservation(nil), trace.Conclusion.Observations...)
		sel.InterpretPanel.Interpretations = append([]domain.ModelInterpretation(nil), trace.Conclusion.Interpretations...)

	case domain.NodeLiterature:
		lit, ok := pn.literature[ref.ID]
		if !ok {
			return ProvenanceSelection{}, fmt.Errorf("%w: literature %q", domain.ErrProvenanceNotFound, ref.ID)
		}
		sel.Title = lit.Title
		sel.Detail = fmt.Sprintf("%s (%d)", lit.ID, lit.Year)

	default:
		return ProvenanceSelection{}, fmt.Errorf("%w: unknown node kind %q", domain.ErrInvalidProvenance, ref.Kind)
	}

	for _, lk := range pn.graph.OutgoingEvidence(ref) {
		sel.OutgoingEvidence = append(sel.OutgoingEvidence, pn.resolveEvidenceEntryLocked(lk, lk.To))
	}
	for _, lk := range pn.graph.IncomingEvidence(ref) {
		sel.IncomingEvidence = append(sel.IncomingEvidence, pn.resolveEvidenceEntryLocked(lk, lk.From))
	}
	return sel, nil
}

func (pn *ProvenanceNavState) hypothesisChainLocked(leafID string) []domain.ProvenanceHypothesis {
	var chain []domain.ProvenanceHypothesis
	cur := leafID
	for cur != "" {
		h, ok := pn.hypotheses[cur]
		if !ok {
			break
		}
		chain = append(chain, h)
		cur = h.ParentHypothesisID
	}
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}
	return chain
}

func (pn *ProvenanceNavState) resolveEvidenceEntryLocked(lk domain.EvidenceLink, peer domain.NodeRef) EvidenceEntry {
	entry := EvidenceEntry{
		Link:      lk,
		Peer:      peer,
		PeerLabel: fmt.Sprintf("%s:%s", peer.Kind, peer.ID),
	}
	if peer.Kind == domain.NodeLiterature {
		if lit, ok := pn.literature[peer.ID]; ok {
			litCopy := lit
			entry.Literature = &litCopy
			entry.PeerLabel = lit.Title
		}
	}
	return entry
}

func (pn *ProvenanceNavState) bump() {
	pn.revision.Update(func(v uint64) uint64 { return v + 1 })
}

// RenderProvenanceNavigator renders the bidirectional provenance graph
// navigator with strictly separated ExperimentalObservation and
// ModelInterpretation panels.
func RenderProvenanceNavigator(state *ProvenanceNavState) ui.Element {
	if state == nil {
		state = NewProvenanceNavState(kit.Tokens{})
	}

	root := ui.Column().Label("Provenance & Evidence Navigator").Style(s.Dynamic(func() s.Attr {
		_ = state.revision.Get()
		state.mu.Lock()
		t := state.tokens
		state.mu.Unlock()
		r := t.Ruler
		p := t.Palette
		return s.Of(
			s.Width(s.Fill),
			s.Gap(float32(r.PanelRadius)),
			s.Padding(float32(r.PanelRadius)),
			s.Radius(float32(r.PanelRadius)),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
		)
	}))

	root.Children(func() {
		ui.Dynamic(func() {
			_ = state.revision.Get()
			state.mu.Lock()
			t := state.tokens
			var sel *ProvenanceSelection
			if state.selection != nil {
				cp := *state.selection
				sel = &cp
			}
			notice := state.notice
			noticeErr := state.noticeIsErr
			state.mu.Unlock()

			r := t.Ruler
			p := t.Palette

			ui.Text("Provenance & Literature Navigator").Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextMain)),
			)

			if notice != "" {
				tone := kit.BadgeSuccess
				if noticeErr {
					tone = kit.BadgeWarning
				}
				kit.Badge(kit.BadgeProps{
					Tokens: t,
					Text:   notice,
					Tone:   tone,
				})
			}

			if sel == nil {
				ui.Text("Select a ResearchQuestion, Hypothesis, ExperimentSpec, Run, or Conclusion").Style(
					kit.ApplyUIFont(t.UIFont),
					s.TextColor(kit.Color(p.TextSub)),
				)
				return
			}

			// Active node breadcrumb & details.
			ui.Row().Style(s.Align(s.Center), s.Gap(float32(r.ControlRadius))).Children(func() {
				kit.Badge(kit.BadgeProps{
					Tokens: t,
					Text:   string(sel.Selected.Kind),
					Tone:   kit.BadgeAccent,
				})
				ui.Text(sel.Title).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(p.TextMain)),
				)
			})
			if sel.Detail != "" {
				ui.Text(sel.Detail).Style(
					kit.ApplyUIFont(t.UIFont),
					s.TextColor(kit.Color(p.TextSub)),
				)
			}

			// Bidirectional Upstream & Downstream links.
			renderLinkStrip(state, t, "Upstream Lineage", sel.Upstream)
			renderLinkStrip(state, t, "Downstream Links", sel.Downstream)

			// Hypothesis ancestry & frozen acceptance criteria.
			if len(sel.HypothesisChain) > 0 {
				ui.Column().Label("Hypothesis Lineage").Style(
					s.Width(s.Fill),
					s.Gap(float32(r.ControlRadius)),
					s.Padding(float32(r.PanelRadius)),
					s.Radius(float32(r.ControlRadius)),
					s.Background(kit.Color(p.Surface2)),
				).Children(func() {
					ui.Text("Hypothesis Ancestry (Frozen Criteria)").Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontWeight(s.Semibold),
						s.TextColor(kit.Color(p.TextMain)),
					)
					for _, hyp := range sel.HypothesisChain {
						h := hyp
						ui.Text(fmt.Sprintf("%s: %s (%d frozen criteria)",
							h.ID, h.Statement, len(h.AcceptanceCriteria))).Style(
							kit.ApplyUIFont(t.UIFont),
							s.TextColor(kit.Color(p.TextSub)),
						)
					}
				})
			}

			// Bidirectional Evidence / Literature links.
			if len(sel.OutgoingEvidence) > 0 || len(sel.IncomingEvidence) > 0 {
				ui.Column().Label("Literature & Evidence Links").Style(
					s.Width(s.Fill),
					s.Gap(float32(r.ControlRadius)),
					s.Padding(float32(r.PanelRadius)),
					s.Radius(float32(r.ControlRadius)),
					s.Background(kit.Color(p.Surface2)),
				).Children(func() {
					ui.Text("Bidirectional Evidence & Literature").Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontWeight(s.Semibold),
						s.TextColor(kit.Color(p.TextMain)),
					)
					for _, e := range sel.OutgoingEvidence {
						ui.Text(fmt.Sprintf("-> [%s] %s", e.Link.Relation, e.PeerLabel)).Style(
							kit.ApplyUIFont(t.UIFont),
							s.TextColor(kit.Color(p.TextMain)),
						)
					}
					for _, e := range sel.IncomingEvidence {
						ui.Text(fmt.Sprintf("<- [%s] %s", e.Link.Relation, e.PeerLabel)).Style(
							kit.ApplyUIFont(t.UIFont),
							s.TextColor(kit.Color(p.TextSub)),
						)
					}
				})
			}

			// STRICTLY SEPARATED ExperimentalObservation vs ModelInterpretation panels.
			if len(sel.ObservationPanel.Observations) > 0 || len(sel.InterpretPanel.Interpretations) > 0 {
				ui.Row().Style(s.Width(s.Fill), s.Gap(float32(r.PanelRadius))).Children(func() {
					renderObservationPanel(t, sel.ObservationPanel)
					renderInterpretationPanel(t, sel.InterpretPanel)
				})
			}
		})
	})

	return root
}

func renderLinkStrip(state *ProvenanceNavState, t kit.Tokens, title string, refs []domain.NodeRef) {
	if len(refs) == 0 {
		return
	}
	r := t.Ruler
	p := t.Palette
	ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Align(s.Center), s.Gap(float32(r.ControlRadius))).Children(func() {
		ui.Text(title+":").Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontWeight(s.Semibold),
			s.TextColor(kit.Color(p.TextSub)),
		)
		for _, node := range refs {
			target := node
			ui.Button(fmt.Sprintf("%s:%s", target.Kind, target.ID)).OnClick(func() {
				_, _ = state.Select(target)
			})
		}
	})
}

func renderObservationPanel(t kit.Tokens, model ObservationPanelModel) {
	r := t.Ruler
	p := t.Palette
	ui.Column().Label("ExperimentalObservation Panel").Style(
		s.Grow(1),
		s.MinWidth(0),
		s.Gap(float32(r.ControlRadius)),
		s.Padding(float32(r.PanelRadius)),
		s.Radius(float32(r.ControlRadius)),
		s.Background(kit.Color(p.Raw.Background)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(p.StatusGreen)),
	).Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(float32(r.ControlRadius))).Children(func() {
			kit.Badge(kit.BadgeProps{Tokens: t, Text: "EMPIRICAL FACT", Tone: kit.BadgeSuccess})
			ui.Text(model.Title).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextMain)),
			)
		})
		for _, obs := range model.Observations {
			ui.Text(fmt.Sprintf("[%s | %s | run=%s] %s", obs.ID, obs.SourceKind, obs.RunID, obs.Fact)).Style(
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(p.TextMain)),
			)
		}
	})
}

func renderInterpretationPanel(t kit.Tokens, model InterpretationPanelModel) {
	r := t.Ruler
	p := t.Palette
	ui.Column().Label("ModelInterpretation Panel").Style(
		s.Grow(1),
		s.MinWidth(0),
		s.Gap(float32(r.ControlRadius)),
		s.Padding(float32(r.PanelRadius)),
		s.Radius(float32(r.ControlRadius)),
		s.Background(kit.Color(p.Raw.Background)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(p.Raw.Accent)),
	).Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(float32(r.ControlRadius))).Children(func() {
			kit.Badge(kit.BadgeProps{Tokens: t, Text: "MODEL INTERPRETATION", Tone: kit.BadgeAccent})
			ui.Text(model.Title).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextMain)),
			)
		})
		for _, interp := range model.Interpretations {
			kit.TabularText(
				fmt.Sprintf("[%s | %s | conf=%.0f%%] %s",
					interp.ID, interp.Author, interp.Confidence*100, interp.Claim),
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(p.TextMain)),
			)
			ui.Text(interp.Reasoning).Style(
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(p.TextSub)),
			)
		}
	})
}

func appendUniqueSorted(slice []string, item string) []string {
	for _, existing := range slice {
		if existing == item {
			return slice
		}
	}
	slice = append(slice, item)
	sort.Strings(slice)
	return slice
}
