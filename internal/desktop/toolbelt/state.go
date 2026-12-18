package toolbelt

import (
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/workspace"
	"github.com/Rycen7822/NeoWarp/internal/workspace/sessions"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

// AgentSession identifies the external CLI Agent detected in the active terminal.
type AgentSession struct {
	Active    bool
	Provider  domain.Provider
	Title     string
	Directory string
	Host      domain.Host
}

// DisplayName returns the user-facing agent badge title.
func (a AgentSession) DisplayName() string {
	if strings.TrimSpace(a.Title) != "" {
		return a.Title
	}
	if a.Provider.Valid() {
		return a.Provider.DisplayName()
	}
	return "CLI"
}

// GitSummary is the compact status representation shown in the toolbelt footer.
type GitSummary struct {
	Branch      string
	Ahead       int
	Behind      int
	DirtyCount  int
	StagedCount int
	Untracked   int
	Clean       bool
}

// SummarizeGitStatus computes a compact GitSummary from workspace.RepoStatus.
func SummarizeGitStatus(st workspace.RepoStatus) GitSummary {
	branch := strings.TrimSpace(st.Branch)
	if branch == "" {
		branch = "detached"
	}
	staged := 0
	untracked := 0
	for _, ent := range st.Entries {
		if ent.Index == '?' && ent.Worktree == '?' {
			untracked++
			continue
		}
		if ent.Index != ' ' && ent.Index != 0 && ent.Index != '?' {
			staged++
		}
	}
	dirty := len(st.Entries)
	return GitSummary{
		Branch:      branch,
		Ahead:       max(st.Ahead, 0),
		Behind:      max(st.Behind, 0),
		DirtyCount:  dirty,
		StagedCount: staged,
		Untracked:   untracked,
		Clean:       dirty == 0,
	}
}

// FormatAheadBehind formats compact ahead/behind counters (e.g. "↑2 ↓1").
func (g GitSummary) FormatAheadBehind() string {
	var parts []string
	if g.Ahead > 0 {
		parts = append(parts, fmt.Sprintf("\u2191%d", g.Ahead))
	}
	if g.Behind > 0 {
		parts = append(parts, fmt.Sprintf("\u2193%d", g.Behind))
	}
	return strings.Join(parts, " ")
}

// DirtyBadgeText returns the concise dirty/clean status label.
func (g GitSummary) DirtyBadgeText() string {
	if g.Clean {
		return "Clean"
	}
	if g.DirtyCount == 1 {
		return "1 dirty"
	}
	return fmt.Sprintf("%d dirty", g.DirtyCount)
}

// IsRichInputShortcut reports whether (mods, key) is Ctrl+G.
func IsRichInputShortcut(mods ui.Modifiers, key ui.Key) bool {
	return key == ui.KeyG && mods == ui.Ctrl
}

// IsSendShortcut reports whether (mods, key) is Ctrl+Enter or Cmd+Enter.
func IsSendShortcut(mods ui.Modifiers, key ui.Key) bool {
	return key == ui.KeyEnter && (mods == ui.Ctrl || mods == ui.Cmd)
}

// State owns the reactive state of the bottom CLI Agent Toolbelt & Rich Input panel.
type State struct {
	Agent         *ui.Signal[AgentSession]
	RichInputOpen *ui.Signal[bool]
	GitStatus     *ui.Signal[workspace.RepoStatus]
	HasGitStatus  *ui.Signal[bool]
	Editor        *editor.State
}

func newDraftEditorState() *editor.State {
	return &editor.State{
		Buffer:          editor.NewBuffer(""),
		SoftWrap:        true,
		LineNumbers:     editor.LineNumbersOff,
		NoFolding:       true,
		NoIndentGuides:  true,
		NoScrollPastEnd: true,
		NoActiveLine:    true,
		Label:           "Rich input draft",
	}
}

// NewState constructs an inactive Toolbelt State with an empty native ui/editor buffer.
func NewState() *State {
	return &State{
		Agent:         ui.NewSignal(AgentSession{}),
		RichInputOpen: ui.NewSignal(false),
		GitStatus:     ui.NewSignalFunc(workspace.RepoStatus{}, nil),
		HasGitStatus:  ui.NewSignal(false),
		Editor:        newDraftEditorState(),
	}
}

// IsAgentActive reports whether an external CLI Agent is currently active.
func (st *State) IsAgentActive() bool {
	return st != nil && st.Agent != nil && st.Agent.Peek().Active
}

// Activate shows the bottom Toolbelt for the given external CLI Agent.
func (st *State) Activate(agent AgentSession) {
	if st == nil || st.Agent == nil {
		return
	}
	agent.Active = true
	st.Agent.Set(agent)
}

// DetectCommand parses command using sessions.ParseCommand; if an external CLI
// Agent is recognized, Activate is called and true is returned. Otherwise the
// toolbelt is deactivated and false is returned.
func (st *State) DetectCommand(
	command string,
	shell domain.ShellKind,
	host domain.Host,
	directory string,
) bool {
	parsed, ok := sessions.ParseCommand(command, shell)
	if !ok {
		st.Deactivate()
		return false
	}
	st.Activate(AgentSession{
		Active:    true,
		Provider:  parsed.Provider,
		Title:     parsed.Provider.DisplayName(),
		Directory: directory,
		Host:      host,
	})
	return true
}

// Deactivate hides the Toolbelt and Rich Input drawer cleanly so all mounted
// UI elements and layout space are reclaimed.
func (st *State) Deactivate() {
	if st == nil {
		return
	}
	if st.RichInputOpen != nil {
		st.RichInputOpen.Set(false)
	}
	if st.Agent != nil {
		st.Agent.Set(AgentSession{})
	}
}

// IsRichInputOpen reports whether the multiline Rich Input drawer is expanded.
func (st *State) IsRichInputOpen() bool {
	return st != nil && st.IsAgentActive() && st.RichInputOpen != nil && st.RichInputOpen.Peek()
}

// OpenRichInput expands the Rich Input drawer when an external CLI Agent is active.
func (st *State) OpenRichInput() bool {
	if !st.IsAgentActive() || st.RichInputOpen == nil {
		return false
	}
	st.RichInputOpen.Set(true)
	return true
}

// CloseRichInput collapses the Rich Input drawer while keeping the compact toolbelt bar.
func (st *State) CloseRichInput() {
	if st != nil && st.RichInputOpen != nil {
		st.RichInputOpen.Set(false)
	}
}

// ToggleRichInput toggles the Rich Input drawer when an agent is active.
func (st *State) ToggleRichInput() bool {
	if !st.IsAgentActive() || st.RichInputOpen == nil {
		return false
	}
	next := !st.RichInputOpen.Peek()
	st.RichInputOpen.Set(next)
	return next
}

// SetGitStatus updates the compact Git branch/dirty status bar.
func (st *State) SetGitStatus(status workspace.RepoStatus) {
	if st == nil {
		return
	}
	if st.GitStatus != nil {
		cp := status
		cp.Entries = append([]workspace.StatusEntry(nil), status.Entries...)
		st.GitStatus.Set(cp)
	}
	if st.HasGitStatus != nil {
		st.HasGitStatus.Set(true)
	}
}

// ClearGitStatus hides the Git status chip (e.g. outside a Git repository).
func (st *State) ClearGitStatus() {
	if st == nil {
		return
	}
	if st.HasGitStatus != nil {
		st.HasGitStatus.Set(false)
	}
	if st.GitStatus != nil {
		st.GitStatus.Set(workspace.RepoStatus{})
	}
}

// DraftText returns the current multiline draft contents from the ui/editor buffer.
func (st *State) DraftText() string {
	if st == nil || st.Editor == nil || st.Editor.Buffer == nil {
		return ""
	}
	return st.Editor.Buffer.String()
}

// SetDraftText replaces the ui/editor draft buffer text.
func (st *State) SetDraftText(text string) {
	if st == nil || st.Editor == nil {
		return
	}
	if st.Editor.Buffer == nil {
		st.Editor.Buffer = editor.NewBuffer(text)
		return
	}
	st.Editor.Buffer.Set(text)
}

// ClearDraft empties the ui/editor draft buffer.
func (st *State) ClearDraft() {
	if st == nil || st.Editor == nil || st.Editor.Buffer == nil {
		return
	}
	st.Editor.Buffer.Reset("")
}

// SendDraft dispatches the non-empty multiline draft via onSend and clears the
// editor buffer. Empty or whitespace-only drafts are ignored and return false.
func (st *State) SendDraft(onSend func(string)) bool {
	text := st.DraftText()
	if strings.TrimSpace(text) == "" {
		return false
	}
	if onSend != nil {
		onSend(text)
	}
	st.ClearDraft()
	return true
}
