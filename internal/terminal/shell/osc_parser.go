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
	DefaultMaxOSCPayloadBytes  = (64 << 10) + 64
	osc1337EnvPrefix           = "NeoWarpEnv="
	osc1337CompPrefix          = "NeoWarpComp="
	maxOSC1337EnvDecodedBytes  = 8 << 10
	maxOSC1337CompDecodedBytes = 48 << 10
	maxOSC1337CompCandidates   = 120
)

var osc133ExitCodes = func() [256]int {
	var a [256]int
	for i := range a {
		a[i] = i
	}
	return a
}()

var allowedLiveEnvKeys = map[string]string{
	"HOME":                   "HOME",
	"NEOWARP_SHELL":          "NEOWARP_SHELL",
	"NEOWARP_GIT_BRANCH":     "NEOWARP_GIT_BRANCH",
	"CONDA_DEFAULT_ENV":      "CONDA_DEFAULT_ENV",
	"CONDA_PREFIX":           "CONDA_PREFIX",
	"CONDA_SHLVL":            "CONDA_SHLVL",
	"CONDA_PROMPT_MODIFIER":  "CONDA_PROMPT_MODIFIER",
	"VIRTUAL_ENV":            "VIRTUAL_ENV",
	"UV_PROJECT_ENVIRONMENT": "UV_PROJECT_ENVIRONMENT",
	"UV_PYTHON":              "UV_PYTHON",
	"NVM_BIN":                "NVM_BIN",
	"NVM_DIR":                "NVM_DIR",
	"NODE_ENV":               "NODE_ENV",
	"NPM_CONFIG_PREFIX":      "NPM_CONFIG_PREFIX",
	"NPM_CONFIG_CACHE":       "NPM_CONFIG_CACHE",
	"PNPM_HOME":              "PNPM_HOME",
	"FNM_MULTISHELL_PATH":    "FNM_MULTISHELL_PATH",
	"VOLTA_HOME":             "VOLTA_HOME",
	"PYENV_VERSION":          "PYENV_VERSION",
	"GOROOT":                 "GOROOT",
	"GOPATH":                 "GOPATH",
	"RUSTUP_TOOLCHAIN":       "RUSTUP_TOOLCHAIN",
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

	state   oscState
	buf     []byte
	scratch []byte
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

func findOSCTerminator(b []byte) int {
	for i, c := range b {
		if c <= 0x1b && (c == 0x07 || c == 0x1b || c == 0x18 || c == 0x1a) {
			return i
		}
	}
	return -1
}

func (p *OSCParser) Feed(chunk []byte, hooks terminal.ShellIntegrationHooks) {
	n := len(chunk)
	for i := 0; i < n; {
		switch p.state {
		case oscStateGround:
			idx := bytes.IndexByte(chunk[i:], 0x1b)
			if idx < 0 {
				return
			}
			i += idx + 1
			p.state = oscStateESC

		case oscStateESC:
			b := chunk[i]
			i++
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
			rem := chunk[i:]
			termOff := findOSCTerminator(rem)
			if termOff < 0 {
				if len(p.buf)+len(rem) <= p.maxPayload {
					p.buf = append(p.buf, rem...)
				} else {
					p.buf = p.buf[:0]
					p.state = oscStateDrop
				}
				return
			}
			seg := rem[:termOff]
			termByte := rem[termOff]
			i += termOff + 1

			if len(p.buf) == 0 {
				if len(seg) > p.maxPayload {
					switch termByte {
					case 0x07, 0x18, 0x1a:
						p.state = oscStateGround
					case 0x1b:
						p.state = oscStateDropESC
					}
					continue
				}
				switch termByte {
				case 0x07:
					p.dispatchBytes(seg, hooks)
					p.state = oscStateGround
				case 0x1b:
					if i < n && chunk[i] == '\\' {
						i++
						p.dispatchBytes(seg, hooks)
						p.state = oscStateGround
					} else {
						p.buf = append(p.buf[:0], seg...)
						p.state = oscStatePayloadESC
					}
				case 0x18, 0x1a:
					p.state = oscStateGround
				}
				continue
			}

			if len(p.buf)+len(seg) > p.maxPayload {
				p.buf = p.buf[:0]
				switch termByte {
				case 0x07, 0x18, 0x1a:
					p.state = oscStateGround
				case 0x1b:
					p.state = oscStateDropESC
				}
				continue
			}
			p.buf = append(p.buf, seg...)
			switch termByte {
			case 0x07:
				p.dispatchBytes(p.buf, hooks)
				p.buf = p.buf[:0]
				p.state = oscStateGround
			case 0x1b:
				p.state = oscStatePayloadESC
			case 0x18, 0x1a:
				p.buf = p.buf[:0]
				p.state = oscStateGround
			}

		case oscStatePayloadESC:
			b := chunk[i]
			i++
			switch b {
			case '\\':
				p.dispatchBytes(p.buf, hooks)
				p.buf = p.buf[:0]
				p.state = oscStateGround
			case ']':
				p.buf = p.buf[:0]
				p.state = oscStatePayload
			case 0x1b:
				p.buf = p.buf[:0]
				p.state = oscStateESC
			default:
				p.buf = p.buf[:0]
				p.state = oscStateGround
			}

		case oscStateDrop:
			termOff := findOSCTerminator(chunk[i:])
			if termOff < 0 {
				return
			}
			termByte := chunk[i+termOff]
			i += termOff + 1
			if termByte == 0x1b {
				p.state = oscStateDropESC
			} else {
				p.state = oscStateGround
			}

		case oscStateDropESC:
			b := chunk[i]
			i++
			switch b {
			case '\\':
				p.state = oscStateGround
			case ']':
				p.buf = p.buf[:0]
				p.state = oscStatePayload
			case 0x1b:
				p.state = oscStateESC
			default:
				p.state = oscStateGround
			}
		}
	}
}

func (p *OSCParser) dispatchBytes(payload []byte, hooks terminal.ShellIntegrationHooks) {
	sep := bytes.IndexByte(payload, ';')
	if sep <= 0 {
		return
	}
	code := payload[:sep]
	body := payload[sep+1:]

	switch string(code) {
	case "0", "2":
		if hooks.OnTitle != nil {
			hooks.OnTitle(string(body))
		}
	case "7":
		if hooks.OnOSC7 == nil {
			return
		}
		rawURI := string(body)
		host, cleanPath, ok := NormalizeOSC7Path(rawURI, p.hostTarget)
		if !ok {
			return
		}
		hooks.OnOSC7(terminal.OSC7Event{
			SessionID: p.sessionID,
			Host:      host,
			RawURI:    rawURI,
			Path:      cleanPath,
			Timestamp: p.now(),
		})
	case "133":
		if hooks.OnOSC133 == nil {
			return
		}
		ev, ok := parseOSC133Bytes(body, p.sessionID, p.now())
		if ok {
			hooks.OnOSC133(ev)
		}
	case "1337":
		if len(body) >= len(osc1337CompPrefix) && string(body[:len(osc1337CompPrefix)]) == osc1337CompPrefix {
			if hooks.OnComp == nil {
				return
			}
			if resp, ok := p.parseOSC1337CompBytes(body[len(osc1337CompPrefix):]); ok {
				hooks.OnComp(resp)
			}
			return
		}
		if hooks.OnEnv == nil {
			return
		}
		if len(body) >= len(osc1337EnvPrefix) && string(body[:len(osc1337EnvPrefix)]) == osc1337EnvPrefix {
			if env, ok := p.parseOSC1337EnvBytes(body[len(osc1337EnvPrefix):]); ok {
				hooks.OnEnv(env)
			}
		}
	}
}

func (p *OSCParser) decodeBase64Scratch(encoded []byte, maxDecoded int) ([]byte, bool) {
	need := base64.StdEncoding.DecodedLen(len(encoded))
	if need > maxDecoded+3 {
		return nil, false
	}
	if cap(p.scratch) < need {
		p.scratch = make([]byte, need)
	}
	dst := p.scratch[:need]
	n, err := base64.StdEncoding.Decode(dst, encoded)
	if err != nil || n > maxDecoded {
		return nil, false
	}
	return dst[:n], true
}

func (p *OSCParser) parseOSC1337CompBytes(encoded []byte) (terminal.NativeCompletionResponse, bool) {
	if len(encoded) == 0 {
		return terminal.NativeCompletionResponse{}, false
	}
	decoded, ok := p.decodeBase64Scratch(encoded, maxOSC1337CompDecodedBytes)
	if !ok || len(decoded) == 0 {
		return terminal.NativeCompletionResponse{}, false
	}
	text := string(decoded)

	var header, rest string
	if nl := strings.IndexByte(text, '\n'); nl >= 0 {
		header = text[:nl]
		rest = text[nl+1:]
	} else {
		header = text
	}
	header = strings.TrimSuffix(header, "\r")

	resp := terminal.NativeCompletionResponse{
		ReplaceStart:  -1,
		ReplaceLength: 0,
	}
	hasID := false
	for hRem := header; hRem != ""; {
		var field string
		if tab := strings.IndexByte(hRem, '\t'); tab >= 0 {
			field = hRem[:tab]
			hRem = hRem[tab+1:]
		} else {
			field = hRem
			hRem = ""
		}
		k, v, hasEq := strings.Cut(field, "=")
		if !hasEq {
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
	if rest == "" {
		return resp, true
	}

	est := strings.Count(rest, "\n") + 1
	if est > maxOSC1337CompCandidates {
		est = maxOSC1337CompCandidates
	}
	resp.Candidates = make([]terminal.NativeCompletionCandidate, 0, est)

	for rest != "" {
		var rawLine string
		if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
			rawLine = rest[:nl]
			rest = rest[nl+1:]
		} else {
			rawLine = rest
			rest = ""
		}
		line := strings.TrimSuffix(rawLine, "\r")
		if len(line) <= 2 || line[0] != 'C' || line[1] != '\t' {
			continue
		}
		fields := line[2:]
		var cand terminal.NativeCompletionCandidate
		if t1 := strings.IndexByte(fields, '\t'); t1 < 0 {
			if fields == "" {
				continue
			}
			cand.InsertText = fields
		} else {
			if t1 == 0 {
				continue
			}
			cand.InsertText = fields[:t1]
			f2 := fields[t1+1:]
			if t2 := strings.IndexByte(f2, '\t'); t2 < 0 {
				cand.Label = f2
			} else {
				cand.Label = f2[:t2]
				f3 := f2[t2+1:]
				if t3 := strings.IndexByte(f3, '\t'); t3 < 0 {
					cand.Detail = f3
				} else {
					cand.Detail = f3[:t3]
					f4 := f3[t3+1:]
					if t4 := strings.IndexByte(f4, '\t'); t4 < 0 {
						cand.Kind = f4
					} else {
						cand.Kind = f4[:t4]
					}
				}
			}
		}
		resp.Candidates = append(resp.Candidates, cand)
		if len(resp.Candidates) >= maxOSC1337CompCandidates {
			break
		}
	}
	return resp, true
}

func (p *OSCParser) parseOSC1337EnvBytes(encoded []byte) (map[string]string, bool) {
	if len(encoded) == 0 {
		return map[string]string{}, true
	}
	decoded, ok := p.decodeBase64Scratch(encoded, maxOSC1337EnvDecodedBytes)
	if !ok {
		return nil, false
	}
	text := string(decoded)
	env := make(map[string]string, 12)
	for rem := text; rem != ""; {
		var line string
		if nl := strings.IndexByte(rem, '\n'); nl >= 0 {
			line = rem[:nl]
			rem = rem[nl+1:]
		} else {
			line = rem
			rem = ""
		}
		if len(line) > 0 && line[len(line)-1] == '\r' {
			line = line[:len(line)-1]
		}
		if line == "" {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 || eq+1 >= len(line) {
			continue
		}
		val := line[eq+1:]
		if strings.IndexByte(val, 0) >= 0 {
			continue
		}
		canonKey, allowed := allowedLiveEnvKeys[line[:eq]]
		if !allowed {
			continue
		}
		env[canonKey] = val
	}
	return env, true
}

func parseASCIIInt(b []byte) (int, bool) {
	if len(b) == 0 {
		return 0, false
	}
	neg := false
	i := 0
	if b[0] == '-' {
		neg = true
		i = 1
	} else if b[0] == '+' {
		i = 1
	}
	if i >= len(b) {
		return 0, false
	}
	val := 0
	for ; i < len(b); i++ {
		c := b[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		val = val*10 + int(c-'0')
		if val > 1<<30 {
			n, err := strconv.Atoi(string(b))
			return n, err == nil
		}
	}
	if neg {
		val = -val
	}
	return val, true
}

func parseOSC133Bytes(body []byte, sessionID string, ts time.Time) (terminal.OSC133Event, bool) {
	if len(body) == 0 {
		return terminal.OSC133Event{}, false
	}
	var head, rest []byte
	if semi := bytes.IndexByte(body, ';'); semi >= 0 {
		head = body[:semi]
		rest = body[semi+1:]
	} else {
		head = body
	}
	if len(head) != 1 {
		return terminal.OSC133Event{}, false
	}

	var kind terminal.OSC133Kind
	switch head[0] {
	case 'A':
		kind = terminal.OSC133PromptStart
	case 'B':
		kind = terminal.OSC133CommandStart
	case 'C':
		kind = terminal.OSC133CommandExecuted
	case 'D':
		kind = terminal.OSC133CommandFinished
	default:
		return terminal.OSC133Event{}, false
	}

	ev := terminal.OSC133Event{
		SessionID: sessionID,
		Kind:      kind,
		Timestamp: ts,
	}

	if kind == terminal.OSC133CommandFinished && len(rest) > 0 {
		var tok []byte
		var after []byte
		hasMore := false
		if semi := bytes.IndexByte(rest, ';'); semi >= 0 {
			tok = rest[:semi]
			after = rest[semi+1:]
			hasMore = true
		} else {
			tok = rest
		}
		if len(tok) == 0 {
			if hasMore {
				rest = after
			} else {
				rest = nil
			}
		} else if bytes.IndexByte(tok, '=') < 0 {
			if code, ok := parseASCIIInt(tok); ok {
				if code >= 0 && code < len(osc133ExitCodes) {
					ev.ExitCode = &osc133ExitCodes[code]
				} else {
					c := code
					ev.ExitCode = &c
				}
			}
			if hasMore {
				rest = after
			} else {
				rest = nil
			}
		}
	}

	for len(rest) > 0 {
		var kv []byte
		if semi := bytes.IndexByte(rest, ';'); semi >= 0 {
			kv = rest[:semi]
			rest = rest[semi+1:]
		} else {
			kv = rest
			rest = nil
		}
		eq := bytes.IndexByte(kv, '=')
		if eq <= 0 {
			continue
		}
		if ev.Params == nil {
			ev.Params = make(map[string]string, 2)
		}
		ev.Params[string(kv[:eq])] = string(kv[eq+1:])
	}

	return ev, true
}
