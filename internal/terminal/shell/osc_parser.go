package shell

import (
	"bytes"
	"strconv"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/terminal"
)

const (
	// DefaultMaxOSCPayloadBytes caps buffered bytes for a single OSC sequence so
	// malformed or unterminated sequences cannot allocate unbounded memory.
	DefaultMaxOSCPayloadBytes = 16 << 10
)

type oscState uint8

const (
	oscStateGround oscState = iota
	oscStateESC
	oscStatePayload
	oscStatePayloadESC
	oscStateDrop
	oscStateDropESC
)

// OSCParserOption configures an OSCParser instance.
type OSCParserOption func(*OSCParser)

// WithSessionID tags emitted OSC events with sessionID.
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

// WithClock overrides the timestamp source for emitted events.
func WithClock(now func() time.Time) OSCParserOption {
	return func(p *OSCParser) {
		if now != nil {
			p.now = now
		}
	}
}

// WithMaxPayloadBytes configures the maximum buffered OSC payload length.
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

// NewOSCParser creates a new streaming OSCParser with optional configuration.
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

// Feed incrementally processes chunk bytes and dispatches complete OSC events.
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
			case 0x07: // BEL terminator
				p.dispatch(string(p.buf), hooks)
				p.buf = p.buf[:0]
				p.state = oscStateGround
			case 0x1b: // Potential ST (\x1b\\) or new OSC (\x1b])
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
			case '\\': // ST terminator
				p.dispatch(string(p.buf), hooks)
				p.buf = p.buf[:0]
				p.state = oscStateGround
			case ']': // Interrupted by a new OSC introducer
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
	}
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
