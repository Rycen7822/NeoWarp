package projects

import (
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/workspace/sessions"
	"github.com/egoist/mygo/ui"
)

// RowKind differentiates project header rows from session leaf rows in the
// virtualized Projects list.
type RowKind uint8

const (
	RowProject RowKind = iota + 1
	RowSession
)

// Row is a comparable, flattened virtualized list entry rendered by ui.List.
type Row struct {
	Kind           RowKind
	Key            string
	ProjectID      string
	SessionID      string
	Title          string
	Subtitle       string
	Directory      string
	Host           domain.Host
	Provider       domain.Provider
	Pinned         bool
	Collapsed      bool
	Running        bool
	NeedsSessionID bool
	SessionCount   int
	RelativeAge    string
}

// ResumeRequest carries the resolved exact resume command and launch script
// produced when the user activates a saved session.
type ResumeRequest struct {
	Project domain.Project
	Session domain.Session
	Command string
	Script  string
	Err     error
}

// State owns the reactive UI state of the Projects sidebar.
type State struct {
	Catalog         *ui.Signal[domain.Catalog]
	ShowHistory     *ui.Signal[bool]
	Collapsed       *ui.Set[string]
	ActiveSessions  *ui.Signal[map[string]bool]
	SelectedSession *ui.Signal[string]
	Error           *ui.Signal[string]

	// Now overrides the current wall clock for 72h filtering and relative ages.
	Now func() time.Time
}

// NewState initializes a Projects State with catalog and initial showHistory setting.
func NewState(catalog domain.Catalog, showHistory bool) *State {
	return &State{
		Catalog:         ui.NewSignalFunc(cloneCatalog(catalog), nil),
		ShowHistory:     ui.NewSignal(showHistory),
		Collapsed:       ui.NewSet[string](),
		ActiveSessions:  ui.NewSignalFunc(map[string]bool(nil), nil),
		SelectedSession: ui.NewSignal(""),
		Error:           ui.NewSignal(""),
	}
}

func (st *State) now() time.Time {
	if st != nil && st.Now != nil {
		return st.Now().UTC()
	}
	return time.Now().UTC()
}

// SetCatalog replaces the displayed catalog snapshot.
func (st *State) SetCatalog(catalog domain.Catalog) {
	if st == nil || st.Catalog == nil {
		return
	}
	st.Catalog.Set(cloneCatalog(catalog))
}

// SetActiveSessions updates the set of currently running session IDs.
func (st *State) SetActiveSessions(active map[string]bool) {
	if st == nil || st.ActiveSessions == nil {
		return
	}
	cp := make(map[string]bool, len(active))
	for k, v := range active {
		if v {
			cp[k] = true
		}
	}
	st.ActiveSessions.Set(cp)
}

// SetShowHistory toggles whether sessions older than 72h are visible.
func (st *State) SetShowHistory(show bool) {
	if st == nil || st.ShowHistory == nil {
		return
	}
	st.ShowHistory.Set(show)
}

// ToggleShowHistory flips ShowHistory and returns the new value.
func (st *State) ToggleShowHistory() bool {
	if st == nil || st.ShowHistory == nil {
		return false
	}
	next := !st.ShowHistory.Peek()
	st.ShowHistory.Set(next)
	return next
}

// ToggleCollapsed collapses or expands projectID in the virtualized list.
func (st *State) ToggleCollapsed(projectID string) {
	if st == nil || st.Collapsed == nil || projectID == "" {
		return
	}
	st.Collapsed.Toggle(projectID)
}

// ToggleProjectPin flips Pinned on projectID inside State.Catalog and returns the new pin value.
func (st *State) ToggleProjectPin(projectID string) (bool, bool) {
	if st == nil || st.Catalog == nil {
		return false, false
	}
	cat := cloneCatalog(st.Catalog.Peek())
	for i := range cat.Projects {
		if cat.Projects[i].ID == projectID {
			cat.Projects[i].Pinned = !cat.Projects[i].Pinned
			pinned := cat.Projects[i].Pinned
			st.Catalog.Set(cat)
			return pinned, true
		}
	}
	return false, false
}

// ToggleSessionPin flips Pinned on sessionID inside projectID and returns the new pin value.
func (st *State) ToggleSessionPin(projectID, sessionID string) (bool, bool) {
	if st == nil || st.Catalog == nil {
		return false, false
	}
	cat := cloneCatalog(st.Catalog.Peek())
	for pi := range cat.Projects {
		if cat.Projects[pi].ID != projectID {
			continue
		}
		for si := range cat.Projects[pi].Sessions {
			if cat.Projects[pi].Sessions[si].ID == sessionID {
				cat.Projects[pi].Sessions[si].Pinned = !cat.Projects[pi].Sessions[si].Pinned
				pinned := cat.Projects[pi].Sessions[si].Pinned
				st.Catalog.Set(cat)
				return pinned, true
			}
		}
	}
	return false, false
}

// ResolveResume builds the exact ResumeRequest for (projectID, sessionID) using
// sessions.BuildResumeCommand and sessions.BuildLaunchScript. It never falls
// back to the latest session.
func (st *State) ResolveResume(projectID, sessionID string) ResumeRequest {
	cat := st.Catalog.Peek()
	for _, proj := range cat.Projects {
		if proj.ID != projectID {
			continue
		}
		for _, sess := range proj.Sessions {
			if sess.ID != sessionID {
				continue
			}
			cmd, err := sessions.BuildResumeCommand(sess)
			if err != nil {
				return ResumeRequest{Project: proj, Session: sess, Err: err}
			}
			script, err := sessions.BuildLaunchScript(proj, sess, sessions.LaunchResume)
			return ResumeRequest{
				Project: proj,
				Session: sess,
				Command: cmd,
				Script:  script,
				Err:     err,
			}
		}
	}
	return ResumeRequest{
		Err: fmt.Errorf("projects: session %q not found in project %q", sessionID, projectID),
	}
}

// VisibleRows computes the current flattened virtualized rows from State signals.
// Calling it inside a MyGo reactive getter tracks Catalog, ShowHistory,
// ActiveSessions, and Collapsed cleanly.
func (st *State) VisibleRows() []Row {
	if st == nil || st.Catalog == nil {
		return nil
	}
	cat := st.Catalog.Get()
	showHistory := st.ShowHistory != nil && st.ShowHistory.Get()
	var active map[string]bool
	if st.ActiveSessions != nil {
		active = st.ActiveSessions.Get()
	}
	now := st.now()
	filtered := sessions.FilterCatalog(cat, sessions.FilterOptions{
		Now:            now,
		ShowHistory:    showHistory,
		ActiveSessions: active,
	})

	rows := make([]Row, 0, len(filtered)*2)
	for _, vp := range filtered {
		proj := vp.Project
		collapsed := st.Collapsed != nil && st.Collapsed.Has(proj.ID)
		rows = append(rows, Row{
			Kind:         RowProject,
			Key:          "project:" + proj.ID,
			ProjectID:    proj.ID,
			Title:        ProjectDisplayName(proj.Directory),
			Directory:    proj.Directory,
			Host:         proj.Host,
			Pinned:       proj.Pinned,
			Collapsed:    collapsed,
			SessionCount: len(vp.Sessions),
		})
		if collapsed {
			continue
		}
		for _, sess := range vp.Sessions {
			running := active[sess.ID]
			needsID := !running && sess.Identity == nil && strings.TrimSpace(sess.ResumeCommand) == ""
			subtitle := sessionSubtitle(sess, needsID)
			age := RelativeTime(sess.LastUsed, now)
			if running {
				age = "Running"
			}
			rows = append(rows, Row{
				Kind:           RowSession,
				Key:            "session:" + proj.ID + ":" + sess.ID,
				ProjectID:      proj.ID,
				SessionID:      sess.ID,
				Title:          sess.Title,
				Subtitle:       subtitle,
				Directory:      proj.Directory,
				Host:           proj.Host,
				Provider:       sess.Provider,
				Pinned:         sess.Pinned,
				Running:        running,
				NeedsSessionID: needsID,
				RelativeAge:    age,
			})
		}
	}
	return rows
}

// HiddenCount returns the count of sessions hidden by the 72h rule (reactive).
func (st *State) HiddenCount() int {
	if st == nil || st.Catalog == nil {
		return 0
	}
	cat := st.Catalog.Get()
	var active map[string]bool
	if st.ActiveSessions != nil {
		active = st.ActiveSessions.Get()
	}
	return sessions.HiddenSessionCount(cat, st.now(), active)
}

// ProjectDisplayName returns the concise project folder name from a Windows or POSIX path.
func ProjectDisplayName(dir string) string {
	slash := strings.TrimRight(strings.ReplaceAll(dir, `\`, "/"), "/")
	if slash == "" {
		return dir
	}
	base := path.Base(slash)
	if base == "." || base == "/" {
		return dir
	}
	return base
}

// HostBadgeText returns the badge label for a Local or WSL host.
func HostBadgeText(host domain.Host) string {
	if host.IsLocal() {
		return "Local"
	}
	return "WSL · " + host.Distro
}

// RelativeTime formats an elapsed duration compactly matching 0.2.0 ("Just now", "5m", "3h", "4d").
func RelativeTime(lastUsed, now time.Time) string {
	if lastUsed.IsZero() {
		return ""
	}
	diff := now.Sub(lastUsed)
	if diff < 0 {
		diff = 0
	}
	mins := int(diff / time.Minute)
	switch {
	case mins < 1:
		return "Just now"
	case mins < 60:
		return fmt.Sprintf("%dm ago", mins)
	case mins < 1440:
		return fmt.Sprintf("%dh ago", mins/60)
	default:
		return fmt.Sprintf("%dd ago", mins/1440)
	}
}

func sessionSubtitle(sess domain.Session, needsID bool) string {
	provName := sess.Provider.DisplayName()
	if needsID {
		return provName + " · Needs session ID"
	}
	if strings.EqualFold(sess.Title, provName) && sess.Shell.Kind != "" {
		return string(sess.Shell.Kind)
	}
	return provName
}

func cloneCatalog(in domain.Catalog) domain.Catalog {
	out := domain.Catalog{
		ManualOrder: in.ManualOrder,
		Projects:    make([]domain.Project, len(in.Projects)),
	}
	for i, p := range in.Projects {
		cp := p
		cp.Sessions = make([]domain.Session, len(p.Sessions))
		for j, s := range p.Sessions {
			cs := s
			if s.Identity != nil {
				idCopy := *s.Identity
				cs.Identity = &idCopy
			}
			if len(s.Environment) > 0 {
				envCopy := make(map[string]string, len(s.Environment))
				for k, v := range s.Environment {
					envCopy[k] = v
				}
				cs.Environment = envCopy
			}
			cp.Sessions[j] = cs
		}
		out.Projects[i] = cp
	}
	return out
}
