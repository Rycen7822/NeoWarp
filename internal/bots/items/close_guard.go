package items

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/procutil"
)

const (
	// CloseGuardPRTimeout bounds each live `gh api` PR state check.
	CloseGuardPRTimeout = 8 * time.Second
	// CloseGuardMaxPRRefreshes caps live PR checks per close attempt.
	CloseGuardMaxPRRefreshes = 10
)

// LivePRInfo holds the live GitHub pull request state inspected by CloseGuard.
type LivePRInfo struct {
	Ref     string `json:"ref"`
	Repo    string `json:"repo"`
	Number  int    `json:"number"`
	State   string `json:"state"`
	Draft   *bool  `json:"draft,omitempty"`
	HeadSHA string `json:"head_sha,omitempty"`
	URL     string `json:"url,omitempty"`
	Title   string `json:"title,omitempty"`
}

// PRStateFetcher retrieves live GitHub PR state; returning an error or nil fails closed.
type PRStateFetcher interface {
	FetchPRState(ctx context.Context, prRef string) (*LivePRInfo, error)
}

// PRStateFetcherFunc adapts a plain function to PRStateFetcher.
type PRStateFetcherFunc func(ctx context.Context, prRef string) (*LivePRInfo, error)

// FetchPRState calls f(ctx, prRef).
func (f PRStateFetcherFunc) FetchPRState(ctx context.Context, prRef string) (*LivePRInfo, error) {
	return f(ctx, prRef)
}

// GHPRStateFetcher invokes `gh api repos/<owner>/<repo>/pulls/<n>` with
// procutil.HideWindow and an 8-second timeout, failing closed on any error/404.
type GHPRStateFetcher struct {
	GHBinary string
	Timeout  time.Duration
}

// FetchPRState queries GitHub via `gh api` for live PR state and head SHA.
func (g *GHPRStateFetcher) FetchPRState(ctx context.Context, prRef string) (*LivePRInfo, error) {
	canonical, repo, num, ok := ParsePRRef(prRef)
	if !ok {
		return nil, fmt.Errorf("%w: invalid PR ref %q", ErrInvalidArgument, prRef)
	}
	bin := strings.TrimSpace(g.GHBinary)
	if bin == "" {
		bin = "gh"
	}
	timeout := g.Timeout
	if timeout <= 0 {
		timeout = CloseGuardPRTimeout
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	endpoint := fmt.Sprintf("repos/%s/pulls/%d", repo, num)
	cmd := exec.CommandContext(callCtx, bin, "api", endpoint)
	procutil.HideWindow(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("bots/items: gh api %s failed: %w (%s)", endpoint, err, strings.TrimSpace(stderr.String()))
	}

	var doc struct {
		Merged   *bool  `json:"merged"`
		MergedAt string `json:"merged_at"`
		State    string `json:"state"`
		Draft    *bool  `json:"draft"`
		HTMLURL  string `json:"html_url"`
		Title    string `json:"title"`
		Head     struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &doc); err != nil {
		return nil, fmt.Errorf("bots/items: parse gh api response: %w", err)
	}
	state := "open"
	switch {
	case (doc.Merged != nil && *doc.Merged) || strings.TrimSpace(doc.MergedAt) != "":
		state = "merged"
	case strings.EqualFold(strings.TrimSpace(doc.State), "closed"):
		state = "closed"
	case doc.Draft != nil && *doc.Draft:
		state = "draft"
	}
	url := strings.TrimSpace(doc.HTMLURL)
	if url == "" {
		url = fmt.Sprintf("https://github.com/%s/pull/%d", repo, num)
	}
	return &LivePRInfo{
		Ref:     canonical,
		Repo:    repo,
		Number:  num,
		State:   state,
		Draft:   doc.Draft,
		HeadSHA: strings.TrimSpace(doc.Head.SHA),
		URL:     url,
		Title:   strings.TrimSpace(doc.Title),
	}, nil
}

// OpenWorkReport lists open PRs, live workers, and active wait schedules blocking item close.
type OpenWorkReport struct {
	OpenPRs         []string `json:"open_prs,omitempty"`
	LiveWorkers     []string `json:"live_workers,omitempty"`
	ActiveSchedules []string `json:"active_schedules,omitempty"`
}

// Empty reports whether no open work blocks closing the item.
func (r OpenWorkReport) Empty() bool {
	return len(r.OpenPRs) == 0 && len(r.LiveWorkers) == 0 && len(r.ActiveSchedules) == 0
}

// OpenWorkError wraps ErrOpenWorkBlocked with the detailed OpenWorkReport.
type OpenWorkError struct {
	ItemNumber int
	Target     ItemStatus
	Report     OpenWorkReport
}

// Error formats the actionable close refusal message.
func (e *OpenWorkError) Error() string {
	lines := []string{fmt.Sprintf("item #%d still has open work attached:", e.ItemNumber)}
	for _, pr := range e.Report.OpenPRs {
		lines = append(lines, "- Open PR: "+pr)
	}
	for _, w := range e.Report.LiveWorkers {
		lines = append(lines, "- Live worker: dispatch:"+w)
	}
	for _, s := range e.Report.ActiveSchedules {
		lines = append(lines, "- Active wait: schedule:"+s)
	}
	lines = append(lines, "Finish open work first or pass --force --reason '...' to close intentionally.")
	return strings.Join(lines, "\n")
}

// Unwrap allows errors.Is(err, ErrOpenWorkBlocked).
func (e *OpenWorkError) Unwrap() error {
	return ErrOpenWorkBlocked
}

type inflightPRCheck struct {
	done chan struct{}
	info *LivePRInfo
	err  error
}

// CloseGuard checks linked PRs, live workers, and active wait schedules before
// closing a Bot Work Item, failing closed whenever a live PR cannot be verified.
type CloseGuard struct {
	db      *sql.DB
	fetcher PRStateFetcher
	nowFn   func() time.Time

	mu       sync.Mutex
	inflight map[string]*inflightPRCheck
}

// NewCloseGuard builds a CloseGuard backed by db and optional live PRStateFetcher.
func NewCloseGuard(db *sql.DB, fetcher PRStateFetcher, nowFn func() time.Time) *CloseGuard {
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &CloseGuard{
		db:       db,
		fetcher:  fetcher,
		nowFn:    nowFn,
		inflight: make(map[string]*inflightPRCheck),
	}
}

// Inspect gathers all open PRs, live workers, and active wait schedules for itemUID.
func (g *CloseGuard) Inspect(ctx context.Context, itemUID string) (OpenWorkReport, error) {
	var rep OpenWorkReport

	prRefs, err := g.collectLinkedRefs(ctx, itemUID, LinkKindPR)
	if err != nil {
		return rep, err
	}
	if len(prRefs) > CloseGuardMaxPRRefreshes {
		for _, extra := range prRefs[CloseGuardMaxPRRefreshes:] {
			rep.OpenPRs = append(rep.OpenPRs, extra+" (unchecked)")
		}
		prRefs = prRefs[:CloseGuardMaxPRRefreshes]
	}
	for _, ref := range prRefs {
		if g.fetcher == nil {
			rep.OpenPRs = append(rep.OpenPRs, ref+" (unverified)")
			continue
		}
		info, ferr := g.coalescedFetchPR(ctx, ref)
		if ferr != nil || info == nil {
			rep.OpenPRs = append(rep.OpenPRs, ref+" (check failed)")
			continue
		}
		if info.State != "merged" && info.State != "closed" {
			rep.OpenPRs = append(rep.OpenPRs, fmt.Sprintf("%s (%s)", info.Ref, info.State))
		}
	}

	liveWorkers, err := g.collectLiveWorkers(ctx, itemUID)
	if err != nil {
		return rep, err
	}
	rep.LiveWorkers = liveWorkers

	activeSchedules, err := g.collectActiveSchedules(ctx, itemUID)
	if err != nil {
		return rep, err
	}
	rep.ActiveSchedules = activeSchedules
	return rep, nil
}

// AssertCloseAllowed refuses closing item into to when open work remains.
func (g *CloseGuard) AssertCloseAllowed(ctx context.Context, item Item, to ItemStatus) error {
	rep, err := g.Inspect(ctx, item.UID)
	if err != nil {
		return err
	}
	if rep.Empty() {
		return nil
	}
	return &OpenWorkError{
		ItemNumber: item.Number,
		Target:     to,
		Report:     rep,
	}
}

func (g *CloseGuard) coalescedFetchPR(ctx context.Context, ref string) (*LivePRInfo, error) {
	key := strings.ToLower(strings.TrimSpace(ref))
	g.mu.Lock()
	if call, ok := g.inflight[key]; ok {
		g.mu.Unlock()
		select {
		case <-call.done:
			return call.info, call.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	call := &inflightPRCheck{done: make(chan struct{})}
	g.inflight[key] = call
	g.mu.Unlock()

	defer func() {
		g.mu.Lock()
		delete(g.inflight, key)
		g.mu.Unlock()
		close(call.done)
	}()

	call.info, call.err = g.fetcher.FetchPRState(ctx, ref)
	return call.info, call.err
}

func (g *CloseGuard) collectLinkedRefs(ctx context.Context, itemUID string, kind LinkKind) ([]string, error) {
	rows, err := g.db.QueryContext(ctx, `
		SELECT ref FROM bot_item_links WHERE item_uid = ? AND kind = ? ORDER BY created_at ASC, ref ASC`,
		itemUID, string(kind),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var refs []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			return nil, err
		}
		refs = append(refs, r)
	}
	return refs, rows.Err()
}

func (g *CloseGuard) collectLiveWorkers(ctx context.Context, itemUID string) ([]string, error) {
	rows, err := g.db.QueryContext(ctx, `
		SELECT DISTINCT d.dispatch_id
		FROM bot_worker_dispatches d
		WHERE (
			d.item_uid = ?
			OR d.dispatch_id IN (
				SELECT ref FROM bot_item_links WHERE item_uid = ? AND kind = 'worker'
			)
		)
		AND d.state IN ('starting', 'ready', 'start_unknown', 'stopping', 'stop_unknown')
		ORDER BY d.dispatch_id ASC`, itemUID, itemUID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := make(map[string]struct{})
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	linked, err := g.collectLinkedRefs(ctx, itemUID, LinkKindWorker)
	if err != nil {
		return nil, err
	}
	for _, ref := range linked {
		if _, ok := seen[ref]; ok {
			continue
		}
		var state string
		err := g.db.QueryRowContext(ctx, `SELECT state FROM bot_worker_dispatches WHERE dispatch_id = ?`, ref).Scan(&state)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			out = append(out, ref)
		}
	}
	return out, nil
}

func (g *CloseGuard) collectActiveSchedules(ctx context.Context, itemUID string) ([]string, error) {
	rows, err := g.db.QueryContext(ctx, `
		SELECT DISTINCT s.id
		FROM bot_schedules s
		WHERE (
			s.item_uid = ?
			OR s.id IN (
				SELECT ref FROM bot_item_links WHERE item_uid = ? AND kind = 'schedule'
			)
		)
		AND s.enabled = 1
		ORDER BY s.id ASC`, itemUID, itemUID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
