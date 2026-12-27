package edge

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/core/workspace"
	wslsp "github.com/Rycen7822/NeoWarp/core/workspace/lsp"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

// RemoteLSP exposes out-of-process LSP management via neowarp-edge while matching
// the workspace.LSPManager and workbench capability APIs used by desktop/workbench.go.
type RemoteLSP struct {
	mgr      *Manager
	fallback *wslsp.Manager

	mu           sync.Mutex
	capabilities map[workspace.WorkspaceID][]wslsp.LanguageCapability
	activeLeases map[string]rpcv1.LSPTarget
}

var _ workspace.LSPManager = (*RemoteLSP)(nil)

// NewRemoteLSP constructs a lazy RemoteLSP client; fallback is used when neowarp-edge
// is unavailable in unit tests or headless environments.
func NewRemoteLSP(mgr *Manager, fallback *wslsp.Manager) *RemoteLSP {
	return &RemoteLSP{
		mgr:          mgr,
		fallback:     fallback,
		capabilities: make(map[workspace.WorkspaceID][]wslsp.LanguageCapability),
		activeLeases: make(map[string]rpcv1.LSPTarget),
	}
}

func (r *RemoteLSP) useEdge() bool {
	return r != nil && r.mgr != nil && r.mgr.Available()
}

// AnnotateWorkspace detects static root-marker capabilities without spawning neowarp-edge.
func (r *RemoteLSP) AnnotateWorkspace(wsID workspace.WorkspaceID, rootDir string) []wslsp.LanguageCapability {
	caps := wslsp.DetectCapabilities(rootDir)
	if r.fallback != nil {
		caps = r.fallback.AnnotateWorkspace(wsID, rootDir)
	}
	r.storeCapabilities(wsID, caps)
	if r.mgr != nil && r.mgr.Connected() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = r.mgr.Call(ctx, rpcv1.MethodLSPAnnotate, rpcv1.LSPAnnotateParams{
			WorkspaceID: string(wsID),
			RootDir:     rootDir,
		}, nil)
	}
	return r.Capabilities(wsID)
}

// AnnotateWorkspaceFromNames records root-marker capabilities from pre-read filenames.
func (r *RemoteLSP) AnnotateWorkspaceFromNames(wsID workspace.WorkspaceID, names []string) []wslsp.LanguageCapability {
	caps := wslsp.DetectCapabilitiesFromNames(names)
	if r.fallback != nil {
		caps = r.fallback.AnnotateWorkspaceFromNames(wsID, names)
	}
	r.storeCapabilities(wsID, caps)
	if r.mgr != nil && r.mgr.Connected() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = r.mgr.Call(ctx, rpcv1.MethodLSPAnnotate, rpcv1.LSPAnnotateParams{
			WorkspaceID: string(wsID),
			EntryNames:  names,
		}, nil)
	}
	return r.Capabilities(wsID)
}

func (r *RemoteLSP) storeCapabilities(wsID workspace.WorkspaceID, caps []wslsp.LanguageCapability) {
	if wsID == "" {
		return
	}
	cp := make([]wslsp.LanguageCapability, len(caps))
	for i, c := range caps {
		c.Markers = append([]string(nil), c.Markers...)
		cp[i] = c
	}
	r.mu.Lock()
	r.capabilities[wsID] = cp
	r.mu.Unlock()
}

// Capabilities returns annotated language capabilities for wsID without forcing process startup.
func (r *RemoteLSP) Capabilities(wsID workspace.WorkspaceID) []wslsp.LanguageCapability {
	r.mu.Lock()
	base := r.capabilities[wsID]
	activeLangs := make(map[string]bool)
	for _, t := range r.activeLeases {
		if t.WorkspaceID == string(wsID) {
			activeLangs[wslsp.NormalizeLanguage(t.Language)] = true
		}
	}
	r.mu.Unlock()
	if len(base) == 0 && r.fallback != nil {
		return r.fallback.Capabilities(wsID)
	}
	out := make([]wslsp.LanguageCapability, len(base))
	for i, c := range base {
		c.Markers = append([]string(nil), c.Markers...)
		c.Active = activeLangs[wslsp.NormalizeLanguage(c.Language)]
		out[i] = c
	}
	return out
}

// ActiveCount reports live LSP servers without spawning neowarp-edge while idle.
func (r *RemoteLSP) ActiveCount() int {
	if r == nil {
		return 0
	}
	if r.mgr != nil && r.mgr.Connected() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if st, err := r.Status(ctx); err == nil {
			return st.ActiveCount
		}
	}
	if r.fallback != nil {
		return r.fallback.ActiveCount()
	}
	r.mu.Lock()
	n := len(r.activeLeases)
	r.mu.Unlock()
	return n
}

// Acquire returns a shared ref-counted remote LSPConn over neowarp-edge, falling back
// to the local wslsp.Manager when neowarp-edge is absent.
func (r *RemoteLSP) Acquire(
	ctx context.Context,
	lang string,
	ws workspace.Workspace,
) (workspace.LSPConn, func(), error) {
	if !r.useEdge() {
		if r.fallback != nil {
			return r.fallback.Acquire(ctx, lang, ws)
		}
		return nil, nil, ErrBinaryNotFound
	}
	target := rpcv1.LSPTarget{
		Language:    wslsp.NormalizeLanguage(lang),
		WorkspaceID: string(ws.ID),
		HostKind:    string(ws.Host.Kind),
		HostID:      string(ws.Host.ID),
		Distro:      ws.Host.Distro,
		RootURI:     ws.RootURI,
	}
	var res rpcv1.LSPAcquireResult
	if err := r.mgr.Call(ctx, rpcv1.MethodLSPAcquire, rpcv1.LSPAcquireParams{LSPTarget: target}, &res); err != nil {
		if errors.Is(err, ErrBinaryNotFound) && r.fallback != nil {
			return r.fallback.Acquire(ctx, lang, ws)
		}
		return nil, nil, err
	}
	r.mu.Lock()
	r.activeLeases[res.LeaseID] = target
	r.mu.Unlock()

	conn := &remoteLSPConn{
		mgr:     r.mgr,
		leaseID: res.LeaseID,
		target:  target,
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			r.mu.Lock()
			delete(r.activeLeases, res.LeaseID)
			r.mu.Unlock()
			relCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = r.mgr.Call(relCtx, rpcv1.MethodLSPRelease, rpcv1.LSPReleaseParams{LeaseID: res.LeaseID}, nil)
		})
	}
	return conn, release, nil
}

func (r *RemoteLSP) Open(ctx context.Context, params rpcv1.LSPOpenParams) error {
	return r.mgr.Call(ctx, rpcv1.MethodLSPOpen, params, nil)
}

func (r *RemoteLSP) Change(ctx context.Context, params rpcv1.LSPChangeParams) error {
	return r.mgr.Call(ctx, rpcv1.MethodLSPChange, params, nil)
}

func (r *RemoteLSP) CloseDocument(ctx context.Context, params rpcv1.LSPCloseParams) error {
	return r.mgr.Call(ctx, rpcv1.MethodLSPClose, params, nil)
}

func (r *RemoteLSP) Hover(ctx context.Context, params rpcv1.LSPPositionParams) (json.RawMessage, error) {
	var res rpcv1.LSPCallResult
	if err := r.mgr.Call(ctx, rpcv1.MethodLSPHover, params, &res); err != nil {
		return nil, err
	}
	return res.Result, nil
}

func (r *RemoteLSP) Definition(ctx context.Context, params rpcv1.LSPPositionParams) (json.RawMessage, error) {
	var res rpcv1.LSPCallResult
	if err := r.mgr.Call(ctx, rpcv1.MethodLSPDefinition, params, &res); err != nil {
		return nil, err
	}
	return res.Result, nil
}

func (r *RemoteLSP) Completion(ctx context.Context, params rpcv1.LSPPositionParams) (json.RawMessage, error) {
	var res rpcv1.LSPCallResult
	if err := r.mgr.Call(ctx, rpcv1.MethodLSPCompletion, params, &res); err != nil {
		return nil, err
	}
	return res.Result, nil
}

func (r *RemoteLSP) Diagnostics(
	ctx context.Context,
	params rpcv1.LSPDiagnosticsParams,
) (rpcv1.LSPDiagnosticsResult, error) {
	var res rpcv1.LSPDiagnosticsResult
	err := r.mgr.Call(ctx, rpcv1.MethodLSPDiagnostics, params, &res)
	return res, err
}

func (r *RemoteLSP) Status(ctx context.Context) (rpcv1.LSPStatusResult, error) {
	var res rpcv1.LSPStatusResult
	err := r.mgr.Call(ctx, rpcv1.MethodLSPStatus, nil, &res)
	return res, err
}

func (r *RemoteLSP) Shutdown(
	ctx context.Context,
	params rpcv1.LSPShutdownParams,
) (rpcv1.LSPShutdownResult, error) {
	var res rpcv1.LSPShutdownResult
	err := r.mgr.Call(ctx, rpcv1.MethodLSPShutdown, params, &res)
	return res, err
}

// Close closes any local fallback manager without terminating persistent edge LSP servers.
func (r *RemoteLSP) Close() error {
	if r == nil {
		return nil
	}
	if r.fallback != nil {
		return r.fallback.Close()
	}
	return nil
}

type remoteLSPConn struct {
	mgr     *Manager
	leaseID string
	target  rpcv1.LSPTarget
}

func (c *remoteLSPConn) Call(ctx context.Context, method string, params, result any) error {
	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		rawParams = b
	}
	var out rpcv1.LSPCallResult
	err := c.mgr.Call(ctx, rpcv1.MethodLSPCall, rpcv1.LSPCallParams{
		LSPTarget: c.target,
		LeaseID:   c.leaseID,
		Method:    strings.TrimSpace(method),
		Params:    rawParams,
	}, &out)
	if err != nil {
		return err
	}
	if result != nil && len(out.Result) > 0 && string(out.Result) != "null" {
		return json.Unmarshal(out.Result, result)
	}
	return nil
}

func (c *remoteLSPConn) Notify(ctx context.Context, method string, params any) error {
	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		rawParams = b
	}
	return c.mgr.Call(ctx, rpcv1.MethodLSPNotify, rpcv1.LSPNotifyParams{
		LSPTarget: c.target,
		LeaseID:   c.leaseID,
		Method:    strings.TrimSpace(method),
		Params:    rawParams,
	}, nil)
}
