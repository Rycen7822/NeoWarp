package home

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

const (
	FeedModePull = "pull"
	FeedModeRPC  = "rpc"

	FeedActivationVisible   = "visible"
	FeedActivationOnStartup = "on_startup"

	DefaultFeedIntervalMS = 2000
	MinFeedIntervalMS     = 250
	MaxFeedIntervalMS     = 300000

	DefaultFeedMemoryMB = 128
	MaxFeedMemoryMB     = 512

	DefaultFeedCPUPct = 10
	MaxFeedCPUPct     = 25

	DefaultFeedActiveProcs = 8
	MaxFeedActiveProcs     = 16

	maxScopedSurfaceIDLen = 192
)

var (
	ErrInvalidFeedSpec = errors.New("bots/home: invalid feed spec")
)

type FeedSpec struct {
	ID             string            `json:"id"`
	Slug           string            `json:"slug"`
	OwnerSessionID string            `json:"owner_session_id,omitempty"`
	ClonedFrom     string            `json:"cloned_from,omitempty"`
	Mode           string            `json:"mode"`
	EnvID          string            `json:"env_id,omitempty"`
	WorkingDir     string            `json:"working_dir,omitempty"`
	ScriptDir      string            `json:"script_dir,omitempty"`
	BundleHash     string            `json:"bundle_hash,omitempty"`
	RuntimeEnv     string            `json:"runtime_env,omitempty"`
	Command        []string          `json:"command"`
	IntervalMS     int               `json:"interval_ms,omitempty"`
	Activation     string            `json:"activation,omitempty"`
	MemoryMB       int               `json:"memory_mb,omitempty"`
	CPUPct         int               `json:"cpu_pct,omitempty"`
	EnvVars        map[string]string `json:"env_vars,omitempty"`
}

func ScopedSessionToken(sessionID string) string {
	clean := strings.TrimSpace(sessionID)
	if clean == "" {
		return ""
	}
	var sb strings.Builder
	sb.Grow(len(clean))
	changed := false
	for i := 0; i < len(clean); i++ {
		c := clean[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			sb.WriteByte(c)
		} else {
			sb.WriteByte('_')
			changed = true
		}
	}
	tok := strings.Trim(sb.String(), "_")
	if tok == "" {
		tok = "s"
		changed = true
	}
	if len(tok) > 40 {
		tok = tok[:40]
		changed = true
	}
	if changed {
		sum := sha256.Sum256([]byte(clean))
		tok += "-" + hex.EncodeToString(sum[:])[:8]
	}
	return tok
}

func ScopedSessionKey(sessionID, slug string) string {
	tok := ScopedSessionToken(sessionID)
	cleanSlug := strings.TrimSpace(slug)
	if tok == "" || cleanSlug == "" {
		return cleanSlug
	}
	return "s:" + tok + ":" + cleanSlug
}

func ScopedBoardKey(boardID, slug string) string {
	cleanBoard := strings.TrimSpace(boardID)
	cleanSlug := strings.TrimSpace(slug)
	if cleanBoard == "" || cleanSlug == "" {
		return cleanSlug
	}
	return "b:" + cleanBoard + ":" + cleanSlug
}

func ParseScopedKey(id string) (kind, ownerToken, slug string, scoped bool) {
	clean := strings.TrimSpace(id)
	if !strings.HasPrefix(clean, "s:") && !strings.HasPrefix(clean, "b:") {
		return "", "", clean, false
	}
	parts := strings.SplitN(clean, ":", 3)
	if len(parts) != 3 || parts[1] == "" || parts[2] == "" {
		return "", "", clean, false
	}
	return parts[0], parts[1], parts[2], true
}

func ValidateScopedSurfaceID(id string) error {
	clean := strings.TrimSpace(id)
	if clean == "" || len(clean) > maxScopedSurfaceIDLen {
		return fmt.Errorf("%w: %q", ErrInvalidSlug, id)
	}
	if kind, ownerTok, slug, ok := ParseScopedKey(clean); ok {
		if kind != "s" && kind != "b" {
			return fmt.Errorf("%w: %q", ErrInvalidSlug, id)
		}
		if !isSafeScopeToken(ownerTok) {
			return fmt.Errorf("%w: %q", ErrInvalidSlug, id)
		}
		return validateSurfaceID(slug)
	}
	return validateSurfaceID(clean)
}

func isSafeScopeToken(tok string) bool {
	if tok == "" || len(tok) > 80 {
		return false
	}
	for i := 0; i < len(tok); i++ {
		c := tok[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '-' || c == '_'
		if !ok {
			return false
		}
	}
	return true
}

func NormalizeFeedSpec(spec FeedSpec) (FeedSpec, error) {
	spec.ID = strings.TrimSpace(spec.ID)
	spec.Slug = strings.TrimSpace(spec.Slug)
	spec.OwnerSessionID = strings.TrimSpace(spec.OwnerSessionID)
	spec.ClonedFrom = strings.TrimSpace(spec.ClonedFrom)
	spec.Mode = strings.ToLower(strings.TrimSpace(spec.Mode))
	spec.EnvID = strings.TrimSpace(spec.EnvID)
	spec.WorkingDir = strings.TrimSpace(spec.WorkingDir)
	spec.ScriptDir = strings.TrimSpace(spec.ScriptDir)
	spec.BundleHash = strings.TrimSpace(spec.BundleHash)
	spec.RuntimeEnv = strings.TrimSpace(spec.RuntimeEnv)
	spec.Activation = strings.ToLower(strings.TrimSpace(spec.Activation))

	if spec.Slug == "" && spec.ID != "" {
		_, _, slug, _ := ParseScopedKey(spec.ID)
		spec.Slug = slug
	}
	if spec.ID == "" && spec.Slug != "" {
		if spec.OwnerSessionID != "" {
			spec.ID = ScopedSessionKey(spec.OwnerSessionID, spec.Slug)
		} else {
			spec.ID = spec.Slug
		}
	}
	if spec.ID == "" || spec.Slug == "" {
		return FeedSpec{}, fmt.Errorf("%w: feed id and slug are required", ErrInvalidFeedSpec)
	}
	if err := ValidateScopedSurfaceID(spec.ID); err != nil {
		return FeedSpec{}, fmt.Errorf("%w: invalid id %q: %v", ErrInvalidFeedSpec, spec.ID, err)
	}
	if err := validateSurfaceID(spec.Slug); err != nil {
		return FeedSpec{}, fmt.Errorf("%w: invalid slug %q: %v", ErrInvalidFeedSpec, spec.Slug, err)
	}
	if spec.Mode == "" {
		spec.Mode = FeedModeRPC
	}
	if spec.Mode != FeedModePull && spec.Mode != FeedModeRPC {
		return FeedSpec{}, fmt.Errorf("%w: unsupported mode %q", ErrInvalidFeedSpec, spec.Mode)
	}
	if len(spec.Command) == 0 || strings.TrimSpace(spec.Command[0]) == "" {
		return FeedSpec{}, fmt.Errorf("%w: command argv is required", ErrInvalidFeedSpec)
	}
	cleanedCmd := make([]string, len(spec.Command))
	for i, arg := range spec.Command {
		if strings.ContainsRune(arg, '\x00') {
			return FeedSpec{}, fmt.Errorf("%w: command contains NUL byte", ErrInvalidFeedSpec)
		}
		cleanedCmd[i] = arg
	}
	spec.Command = cleanedCmd

	if spec.IntervalMS <= 0 {
		spec.IntervalMS = DefaultFeedIntervalMS
	}
	if spec.IntervalMS < MinFeedIntervalMS {
		spec.IntervalMS = MinFeedIntervalMS
	}
	if spec.IntervalMS > MaxFeedIntervalMS {
		spec.IntervalMS = MaxFeedIntervalMS
	}
	if spec.Activation == "" {
		spec.Activation = FeedActivationVisible
	}
	if spec.Activation != FeedActivationVisible && spec.Activation != FeedActivationOnStartup {
		return FeedSpec{}, fmt.Errorf("%w: unsupported activation %q", ErrInvalidFeedSpec, spec.Activation)
	}
	if spec.MemoryMB <= 0 {
		spec.MemoryMB = DefaultFeedMemoryMB
	}
	if spec.MemoryMB > MaxFeedMemoryMB {
		spec.MemoryMB = MaxFeedMemoryMB
	}
	if spec.CPUPct <= 0 {
		spec.CPUPct = DefaultFeedCPUPct
	}
	if spec.CPUPct > MaxFeedCPUPct {
		spec.CPUPct = MaxFeedCPUPct
	}
	if len(spec.EnvVars) > 0 {
		cleanEnv := make(map[string]string, len(spec.EnvVars))
		for k, v := range spec.EnvVars {
			ck := strings.TrimSpace(k)
			if ck == "" || strings.ContainsAny(ck, "=\x00\r\n") || strings.ContainsRune(v, '\x00') {
				return FeedSpec{}, fmt.Errorf("%w: invalid env var %q", ErrInvalidFeedSpec, k)
			}
			cleanEnv[ck] = v
		}
		spec.EnvVars = cleanEnv
	} else {
		spec.EnvVars = nil
	}
	return spec, nil
}

func CloneFeedSpecs(in []FeedSpec) []FeedSpec {
	if len(in) == 0 {
		return nil
	}
	out := make([]FeedSpec, len(in))
	for i, f := range in {
		f.Command = slices.Clone(f.Command)
		if len(f.EnvVars) > 0 {
			f.EnvVars = maps.Clone(f.EnvVars)
		}
		out[i] = f
	}
	return out
}
