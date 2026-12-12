package integrationsv1

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"
)

// Browser verification worker hard invariants.
const (
	BrowserRequiredIdleWorkers = 0
	BrowserDefaultSessionTTL   = 5 * time.Minute
	BrowserHardMaxSessionTTL   = 30 * time.Minute
	BrowserDefaultMaxMemoryMB  = 1024
	BrowserHardMaxWorkers      = 2
)

// Browser verification contract sentinel errors.
var (
	ErrInvalidBrowserIdlePolicy = errors.New("integrationsv1: browser worker must have 0 idle processes and on-demand teardown")
	ErrInvalidBrowserIsolation  = errors.New("integrationsv1: browser worker must use ephemeral isolated profile with file:// blocked")
	ErrInvalidBrowserRequest    = errors.New("integrationsv1: invalid browser verification request")
	ErrForbiddenBrowserURL      = errors.New("integrationsv1: browser target URL must use http or https scheme")
)

// BrowserIdlePolicy enforces zero idle browser processes between runs.
type BrowserIdlePolicy struct {
	MaxIdleProcesses  int           `json:"max_idle_processes"`
	SpawnOnDemandOnly bool          `json:"spawn_on_demand_only"`
	ShutdownAfterTask bool          `json:"shutdown_after_task"`
	MaxSessionTTL     time.Duration `json:"max_session_ttl"`
}

// DefaultBrowserIdlePolicy returns the mandatory zero-idle policy.
func DefaultBrowserIdlePolicy() BrowserIdlePolicy {
	return BrowserIdlePolicy{
		MaxIdleProcesses:  BrowserRequiredIdleWorkers,
		SpawnOnDemandOnly: true,
		ShutdownAfterTask: true,
		MaxSessionTTL:     BrowserDefaultSessionTTL,
	}
}

// Validate enforces the zero-idle-process and bounded-TTL invariants.
func (p BrowserIdlePolicy) Validate() error {
	if p.MaxIdleProcesses != BrowserRequiredIdleWorkers ||
		!p.SpawnOnDemandOnly || !p.ShutdownAfterTask {
		return ErrInvalidBrowserIdlePolicy
	}
	if p.MaxSessionTTL <= 0 || p.MaxSessionTTL > BrowserHardMaxSessionTTL {
		return ErrInvalidBrowserIdlePolicy
	}
	return nil
}

// BrowserIsolationProfile defines process and storage isolation for a browser
// verification worker. Workers never touch the user's personal browser profile.
type BrowserIsolationProfile struct {
	EphemeralUserDataDir bool     `json:"ephemeral_user_data_dir"`
	DisableExtensions    bool     `json:"disable_extensions"`
	DisableSharedCookies bool     `json:"disable_shared_cookies"`
	BlockFileURLs        bool     `json:"block_file_urls"`
	Headless             bool     `json:"headless"`
	AllowedOrigins       []string `json:"allowed_origins,omitempty"`
	MaxMemoryMB          int      `json:"max_memory_mb"`
	MaxConcurrentWorkers int      `json:"max_concurrent_workers"`
}

// DefaultBrowserIsolationProfile returns the hardened default isolation profile.
func DefaultBrowserIsolationProfile() BrowserIsolationProfile {
	return BrowserIsolationProfile{
		EphemeralUserDataDir: true,
		DisableExtensions:    true,
		DisableSharedCookies: true,
		BlockFileURLs:        true,
		Headless:             true,
		MaxMemoryMB:          BrowserDefaultMaxMemoryMB,
		MaxConcurrentWorkers: 1,
	}
}

// Validate checks mandatory isolation requirements.
func (p BrowserIsolationProfile) Validate() error {
	if !p.EphemeralUserDataDir || !p.DisableExtensions ||
		!p.DisableSharedCookies || !p.BlockFileURLs {
		return ErrInvalidBrowserIsolation
	}
	if p.MaxMemoryMB <= 0 || p.MaxConcurrentWorkers <= 0 || p.MaxConcurrentWorkers > BrowserHardMaxWorkers {
		return ErrInvalidBrowserIsolation
	}
	for _, origin := range p.AllowedOrigins {
		if !isAllowedBrowserURL(origin) {
			return ErrForbiddenBrowserURL
		}
	}
	return nil
}

// BrowserActionKind enumerates declarative browser verification actions.
type BrowserActionKind string

const (
	BrowserActionNavigate       BrowserActionKind = "navigate"
	BrowserActionClick          BrowserActionKind = "click"
	BrowserActionFill           BrowserActionKind = "fill"
	BrowserActionAssertText     BrowserActionKind = "assert_text"
	BrowserActionAssertSelector BrowserActionKind = "assert_selector"
	BrowserActionScreenshot     BrowserActionKind = "screenshot"
	BrowserActionConsoleCheck   BrowserActionKind = "console_check"
	BrowserActionNetworkCheck   BrowserActionKind = "network_check"
)

// Valid reports whether k is a supported browser verification action.
func (k BrowserActionKind) Valid() bool {
	switch k {
	case BrowserActionNavigate, BrowserActionClick, BrowserActionFill,
		BrowserActionAssertText, BrowserActionAssertSelector, BrowserActionScreenshot,
		BrowserActionConsoleCheck, BrowserActionNetworkCheck:
		return true
	}
	return false
}

// BrowserVerifyStep is one bounded verification step executed by the worker.
type BrowserVerifyStep struct {
	Kind    BrowserActionKind `json:"kind"`
	Target  string            `json:"target,omitempty"`
	Value   string            `json:"value,omitempty"`
	Timeout time.Duration     `json:"timeout,omitempty"`
}

// BrowserVerifyRequest launches one isolated on-demand verification session.
type BrowserVerifyRequest struct {
	RunID       string                  `json:"run_id"`
	OperationID string                  `json:"operation_id"`
	WorktreeID  string                  `json:"worktree_id"`
	BaseURL     string                  `json:"base_url"`
	IdlePolicy  BrowserIdlePolicy       `json:"idle_policy"`
	Isolation   BrowserIsolationProfile `json:"isolation"`
	Steps       []BrowserVerifyStep     `json:"steps"`
	ArtifactDir string                  `json:"artifact_dir,omitempty"`
	Timeout     time.Duration           `json:"timeout"`
}

// Validate checks request safety, URL scheme restrictions, idle policy, and isolation.
func (r BrowserVerifyRequest) Validate() error {
	if strings.TrimSpace(r.RunID) == "" || strings.TrimSpace(r.OperationID) == "" ||
		strings.TrimSpace(r.WorktreeID) == "" || len(r.Steps) == 0 {
		return ErrInvalidBrowserRequest
	}
	if !isAllowedBrowserURL(r.BaseURL) {
		return ErrForbiddenBrowserURL
	}
	if err := r.IdlePolicy.Validate(); err != nil {
		return err
	}
	if err := r.Isolation.Validate(); err != nil {
		return err
	}
	if !originAllowed(r.BaseURL, r.Isolation.AllowedOrigins) {
		return ErrForbiddenBrowserURL
	}
	if r.Timeout <= 0 || r.Timeout > r.IdlePolicy.MaxSessionTTL {
		return ErrInvalidBrowserRequest
	}
	baseParsed, _ := url.Parse(strings.TrimSpace(r.BaseURL))
	for _, step := range r.Steps {
		if !step.Kind.Valid() || step.Timeout < 0 {
			return ErrInvalidBrowserRequest
		}
		if step.Kind == BrowserActionNavigate && strings.TrimSpace(step.Target) != "" {
			resolved, ok := resolveAllowedNavigateTarget(baseParsed, step.Target)
			if !ok || !originAllowed(resolved, r.Isolation.AllowedOrigins) {
				return ErrForbiddenBrowserURL
			}
		}
	}
	return nil
}

// BrowserVerifyResult summarizes one completed isolated browser verification run.
type BrowserVerifyResult struct {
	RunID             string        `json:"run_id"`
	Passed            bool          `json:"passed"`
	ProcessPID        int           `json:"process_pid,omitempty"`
	ProcessTerminated bool          `json:"process_terminated"`
	ActiveIdleWorkers int           `json:"active_idle_workers"`
	Screenshots       []string      `json:"screenshots,omitempty"`
	ConsoleErrors     []string      `json:"console_errors,omitempty"`
	FailedStepIndex   int           `json:"failed_step_index"`
	ErrorMessage      string        `json:"error_message,omitempty"`
	Duration          time.Duration `json:"duration"`
}

// Validate checks post-run zero-idle teardown invariants.
func (r BrowserVerifyResult) Validate() error {
	if strings.TrimSpace(r.RunID) == "" || !r.ProcessTerminated ||
		r.ActiveIdleWorkers != BrowserRequiredIdleWorkers {
		return ErrInvalidBrowserIdlePolicy
	}
	return nil
}

// BrowserWorker runs isolated verification tasks strictly on demand.
type BrowserWorker interface {
	Verify(ctx context.Context, req BrowserVerifyRequest) (BrowserVerifyResult, error)
	ActiveWorkers() int
}

func isAllowedBrowserURL(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || hasForbiddenURLChars(trimmed) {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	return scheme == "http" || scheme == "https"
}

func resolveAllowedNavigateTarget(base *url.URL, raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || hasForbiddenURLChars(trimmed) {
		return "", false
	}
	if strings.HasPrefix(trimmed, "/") {
		if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, `/\`) {
			return "", false
		}
		ref, err := url.Parse(trimmed)
		if err != nil || ref.Scheme != "" || ref.Host != "" {
			return "", false
		}
		if base == nil {
			return "", false
		}
		resolved := base.ResolveReference(ref).String()
		return resolved, isAllowedBrowserURL(resolved)
	}
	if !isAllowedBrowserURL(trimmed) {
		return "", false
	}
	return trimmed, true
}

func hasForbiddenURLChars(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' || c < 0x20 || c == 0x7f {
			return true
		}
	}
	return false
}

func originAllowed(rawURL string, allowedOrigins []string) bool {
	if len(allowedOrigins) == 0 {
		return true
	}
	got, ok := canonicalOrigin(rawURL)
	if !ok {
		return false
	}
	for _, allowed := range allowedOrigins {
		want, ok := canonicalOrigin(allowed)
		if ok && got == want {
			return true
		}
	}
	return false
}

func canonicalOrigin(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	return scheme + "://" + strings.ToLower(u.Host), true
}
