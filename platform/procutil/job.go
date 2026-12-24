package procutil

import (
	"errors"
	"os/exec"
	"sort"
	"strings"
)

var (
	// ErrInvalidPID is returned for a non-positive PID or zero process handle.
	ErrInvalidPID = errors.New("procutil: invalid process id")
	ErrJobClosed  = errors.New("procutil: job is closed")
	ErrNilCmd     = errors.New("procutil: nil exec.Cmd")
)

type JobLimits struct {
	MemoryBytes         uint64
	CPUPct              int
	ActiveProcessLimit  uint32
	BelowNormalPriority bool
}

type JobStartOptions struct {
	// Job reuses a caller-owned Job; when non-nil, JobProcess.Close leaves it open.
	Job *Job
	// BreakawayFromParentJob sets CREATE_BREAKAWAY_FROM_JOB on Windows when permitted.
	BreakawayFromParentJob bool
	Limits                 JobLimits
}

type JobProcess struct {
	Cmd               *exec.Cmd
	Job               *Job
	AssignedBeforeRun bool
	ownsJob           bool
}

func (p *JobProcess) PID() int {
	if p == nil || p.Cmd == nil || p.Cmd.Process == nil {
		return 0
	}
	return p.Cmd.Process.Pid
}

func (p *JobProcess) Wait() error {
	if p == nil || p.Cmd == nil {
		return ErrNilCmd
	}
	return p.Cmd.Wait()
}

func SealEnv(base []string, extra map[string]string) []string {
	merged := make(map[string]string, len(base)+len(extra))
	canon := make(map[string]string, len(base)+len(extra))
	for _, entry := range base {
		k, v, ok := strings.Cut(entry, "=")
		if !ok || strings.TrimSpace(k) == "" {
			continue
		}
		if isSealedSecretEnvKey(k) {
			continue
		}
		upper := strings.ToUpper(k)
		canon[upper] = k
		merged[upper] = v
	}
	for k, v := range extra {
		clean := strings.TrimSpace(k)
		if clean == "" {
			continue
		}
		upper := strings.ToUpper(clean)
		canon[upper] = clean
		merged[upper] = v
	}
	keys := make([]string, 0, len(merged))
	for upper := range merged {
		keys = append(keys, upper)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, upper := range keys {
		out = append(out, canon[upper]+"="+merged[upper])
	}
	return out
}

func isSealedSecretEnvKey(raw string) bool {
	u := strings.ToUpper(strings.TrimSpace(raw))
	if u == "" {
		return false
	}
	for _, prefix := range []string{
		"OPENAI_", "ANTHROPIC_", "CLAUDE_", "GEMINI_", "GOOGLE_API_",
		"AWS_", "AZURE_", "GH_TOKEN", "GITHUB_TOKEN", "GITLAB_TOKEN",
		"AGUI_AUTH_", "MOONSHOT_", "KIMI_", "DEEPSEEK_", "HF_TOKEN",
		"HUGGING_FACE_", "NPM_TOKEN", "PYPI_TOKEN", "DOCKER_PASSWORD",
	} {
		if strings.HasPrefix(u, prefix) {
			return true
		}
	}
	for _, suffix := range []string{
		"_KEY", "_TOKEN", "_SECRET", "_PASSWORD", "_PASSWD",
		"_CREDENTIAL", "_CREDENTIALS", "_AUTH", "_COOKIE",
	} {
		if strings.HasSuffix(u, suffix) {
			return true
		}
	}
	return false
}
