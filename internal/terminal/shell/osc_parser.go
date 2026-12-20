package shell

import (
	"bytes"
	"encoding/base64"
	"strconv"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/terminal"
)

const (
	// DefaultMaxOSCPayloadBytes caps buffered bytes for a single OSC sequence so
	// malformed or unterminated sequences cannot allocate unbounded memory.
	DefaultMaxOSCPayloadBytes  = 64 << 10
	osc1337EnvPrefix           = "NeoWarpEnv="
	osc1337CompPrefix          = "NeoWarpComp="
	maxOSC1337EnvDecodedBytes  = 8 << 10
	maxOSC1337CompDecodedBytes = 48 << 10
	maxOSC1337CompCandidates   = 120
)

var allowedLiveEnvKeys = map[string]struct{}{
	"HOME":                   {},
	"NEOWARP_SHELL":          {},
	"NEOWARP_GIT_BRANCH":     {},
	"CONDA_DEFAULT_ENV":      {},
	"CONDA_PREFIX":           {},
	"CONDA_SHLVL":            {},
	"CONDA_PROMPT_MODIFIER":  {},
	"VIRTUAL_ENV":            {},
	"UV_PROJECT_ENVIRONMENT": {},
	"UV_PYTHON":              {},
	"NVM_BIN":                {},
	"NVM_DIR":                {},
	"NODE_ENV":               {},
	"NPM_CONFIG_PREFIX":      {},
	"NPM_CONFIG_CACHE":       {},
	"PNPM_HOME":              {},
	"FNM_MULTISHELL_PATH":    {},
	"VOLTA_HOME":             {},
	"PYENV_VERSION":          {},
	"GOROOT":                 {},
	"GOPATH":                 {},
	"RUSTUP_TOOLCHAIN":       {},
}

type oscState uint8

const (
	oscStateGround oscState = iota
	oscStateESC
	oscStatePayload
	oscStatePayloadESC
	oscStateDrop
	oscStateDropESC
)

type OSCParserOption func(*OSCParser)

func WithSessionID(sessionID string) OSCParserOption {
	return func(p *OSCParser) {
		p.sessionID = sessionID
	}
}

// WithHostTarget selects how OSC 7 paths are normalized (local vs WSL).
func WithHostTarget(host terminal.HostTarget) OSCParserOption {
	return func(p *OSCParser) {
		p.hostTarget = host
	}
}

func WithClock(now func() time.Time) OSCParserOption {
	return func(p *OSCParser) {
		if now != nil {
			p.now = now
		}
	}
}

func WithMaxPayloadBytes(limit int) OSCParserOption {
	return func(p *OSCParser) {
		if limit > 0 {
			p.maxPayload = limit
		}
	}
}

// OSCParser is a streaming VT OSC parser implementing terminal.OSCStreamParser.
// It parses OSC 7 (working directory), OSC 133 (semantic prompt/command marks),
// and OSC 0/2 (window title) across arbitrary chunk boundaries using either
// BEL (\x07) or ST (\x1b\\) terminators.
type OSCParser struct {
	sessionID  string
	hostTarget terminal.HostTarget
	now        func() time.Time
	maxPayload int

	state oscState
	buf   []byte
}

var _ terminal.OSCStreamParser = (*OSCParser)(nil)

func NewOSCParser(opts ...OSCParserOption) *OSCParser {
	p := &OSCParser{
		now:        time.Now,
		maxPayload: DefaultMaxOSCPayloadBytes,
		state:      oscStateGround,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(p)
		}
	}
	return p
}

// Reset clears any partially buffered OSC sequence state.
func (p *OSCParser) Reset() {
	p.state = oscStateGround
	p.buf = p.buf[:0]
}

func (p *OSCParser) Feed(chunk []byte, hooks terminal.ShellIntegrationHooks) {
	for i := 0; i < len(chunk); i++ {
		if p.state == oscStateGround {
			idx := bytes.IndexByte(chunk[i:], 0x1b)
			if idx < 0 {
				return
			}
			i += idx
			p.state = oscStateESC
			continue
		}
		b := chunk[i]
		switch p.state {
		case oscStateESC:
			switch b {
			case ']':
				p.buf = p.buf[:0]
				p.state = oscStatePayload
			case 0x1b:
				p.state = oscStateESC
			default:
				p.state = oscStateGround
			}

		case oscStatePayload:
			switch b {
			case 0x07:
				p.dispatch(string(p.buf), hooks)
				p.buf = p.buf[:0]
				p.state = oscStateGround
			case 0x1b:
				p.state = oscStatePayloadESC
			case 0x18, 0x1a: // CAN / SUB aborts escape sequence
				p.buf = p.buf[:0]
				p.state = oscStateGround
			default:
				if len(p.buf) < p.maxPayload {
					p.buf = append(p.buf, b)
				} else {
					p.buf = p.buf[:0]
					p.state = oscStateDrop
				}
			}

		case oscStatePayloadESC:
			switch b {
			case '\\':
				p.dispatch(string(p.buf), hooks)
				p.buf = p.buf[:0]
				p.state = oscStateGround
			case ']':
				p.buf = p.buf[:0]
				p.state = oscStatePayload
			case 0x1b:
				p.state = oscStatePayloadESC
			default:
				p.buf = p.buf[:0]
				p.state = oscStateGround
			}

		case oscStateDrop:
			switch b {
			case 0x07, 0x18, 0x1a:
				p.state = oscStateGround
			case 0x1b:
				p.state = oscStateDropESC
			}

		case oscStateDropESC:
			switch b {
			case '\\':
				p.state = oscStateGround
			case ']':
				p.buf = p.buf[:0]
				p.state = oscStatePayload
			case 0x1b:
				p.state = oscStateDropESC
			default:
				p.state = oscStateGround
			}
		}
	}
}

func (p *OSCParser) dispatch(payload string, hooks terminal.ShellIntegrationHooks) {
	sep := strings.IndexByte(payload, ';')
	if sep <= 0 {
		return
	}
	code := payload[:sep]
	body := payload[sep+1:]

	switch code {
	case "0", "2":
		if hooks.OnTitle != nil {
			hooks.OnTitle(body)
		}
	case "7":
		if hooks.OnOSC7 == nil {
			return
		}
		host, cleanPath, ok := NormalizeOSC7Path(body, p.hostTarget)
		if !ok {
			return
		}
		hooks.OnOSC7(terminal.OSC7Event{
			SessionID: p.sessionID,
			Host:      host,
			RawURI:    body,
			Path:      cleanPath,
			Timestamp: p.now(),
		})
	case "133":
		if hooks.OnOSC133 == nil {
			return
		}
		ev, ok := parseOSC133(body, p.sessionID, p.now())
		if ok {
			hooks.OnOSC133(ev)
		}
	case "1337":
		if strings.HasPrefix(body, osc1337CompPrefix) {
			if hooks.OnComp == nil {
				return
			}
			if resp, ok := parseOSC1337Comp(body); ok {
				hooks.OnComp(resp)
			}
			return
		}
		if hooks.OnEnv == nil {
			return
		}
		env, ok := parseOSC1337Env(body)
		if ok {
			hooks.OnEnv(env)
		}
	}
}

func parseOSC1337Comp(body string) (terminal.NativeCompletionResponse, bool) {
	if !strings.HasPrefix(body, osc1337CompPrefix) {
		return terminal.NativeCompletionResponse{}, false
	}
	encoded := body[len(osc1337CompPrefix):]
	if encoded == "" {
		return terminal.NativeCompletionResponse{}, false
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(decoded) == 0 || len(decoded) > maxOSC1337CompDecodedBytes {
		return terminal.NativeCompletionResponse{}, false
	}
	lines := strings.Split(string(decoded), "\n")
	if len(lines) == 0 {
		return terminal.NativeCompletionResponse{}, false
	}
	header := strings.TrimSuffix(lines[0], "\r")
	resp := terminal.NativeCompletionResponse{
		ReplaceStart:  -1,
		ReplaceLength: 0,
	}
	hasID := false
	for _, field := range strings.Split(header, "\t") {
		k, v, ok := strings.Cut(field, "=")
		if !ok {
			continue
		}
		switch k {
		case "ID":
			id, pErr := strconv.ParseUint(strings.TrimSpace(v), 10, 64)
			if pErr != nil || id == 0 {
				return terminal.NativeCompletionResponse{}, false
			}
			resp.RequestID = id
			hasID = true
		case "START":
			if start, pErr := strconv.Atoi(strings.TrimSpace(v)); pErr == nil {
				resp.ReplaceStart = start
			}
		case "LEN":
			if n, pErr := strconv.Atoi(strings.TrimSpace(v)); pErr == nil && n >= 0 {
				resp.ReplaceLength = n
			}
		}
	}
	if !hasID {
		return terminal.NativeCompletionResponse{}, false
	}
	for _, rawLine := range lines[1:] {
		line := strings.TrimSuffix(rawLine, "\r")
		if !strings.HasPrefix(line, "C\t") {
			continue
		}
		parts := strings.Split(line[2:], "\t")
		if len(parts) == 0 || parts[0] == "" {
			continue
		}
		cand := terminal.NativeCompletionCandidate{
			InsertText: parts[0],
		}
		if len(parts) > 1 {
			cand.Label = parts[1]
		}
		if len(parts) > 2 {
			cand.Detail = parts[2]
		}
		if len(parts) > 3 {
			cand.Kind = parts[3]
		}
		resp.Candidates = append(resp.Candidates, cand)
		if len(resp.Candidates) >= maxOSC1337CompCandidates {
			break
		}
	}
	return resp, true
}

func parseOSC1337Env(body string) (map[string]string, bool) {
	if !strings.HasPrefix(body, osc1337EnvPrefix) {
		return nil, false
	}
	encoded := body[len(osc1337EnvPrefix):]
	if encoded == "" {
		return map[string]string{}, true
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(decoded) > maxOSC1337EnvDecodedBytes {
		return nil, false
	}
	env := make(map[string]string)
	for _, rawLine := range strings.Split(string(decoded), "\n") {
		line := strings.TrimSuffix(rawLine, "\r")
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || k == "" || v == "" || strings.IndexByte(v, 0) >= 0 {
			continue
		}
		if _, allowed := allowedLiveEnvKeys[k]; !allowed {
			continue
		}
		env[k] = v
	}
	return env, true
}

func parseOSC133(body, sessionID string, ts time.Time) (terminal.OSC133Event, bool) {
	if body == "" {
		return terminal.OSC133Event{}, false
	}
	parts := strings.Split(body, ";")
	var kind terminal.OSC133Kind
	switch parts[0] {
	case "A":
		kind = terminal.OSC133PromptStart
	case "B":
		kind = terminal.OSC133CommandStart
	case "C":
		kind = terminal.OSC133CommandExecuted
	case "D":
		kind = terminal.OSC133CommandFinished
	default:
		return terminal.OSC133Event{}, false
	}

	ev := terminal.OSC133Event{
		SessionID: sessionID,
		Kind:      kind,
		Timestamp: ts,
	}

	paramStart := 1
	if kind == terminal.OSC133CommandFinished && len(parts) > 1 {
		token := parts[1]
		if token == "" {
			paramStart = 2
		} else if strings.IndexByte(token, '=') < 0 {
			if code, err := strconv.Atoi(token); err == nil {
				ev.ExitCode = &code
			}
			paramStart = 2
		}
	}

	for i := paramStart; i < len(parts); i++ {
		kv := parts[i]
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			continue
		}
		if ev.Params == nil {
			ev.Params = make(map[string]string)
		}
		ev.Params[kv[:eq]] = kv[eq+1:]
	}

	return ev, true
}
