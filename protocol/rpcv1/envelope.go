package rpcv1

import (
	"bytes"
	"encoding/json"
	"strconv"
)

// EnvelopeView holds zero-copy slices into a validated top-level JSON-RPC 2.0 frame.
type EnvelopeView struct {
	JSONRPC string
	ID      *ID
	idBuf   ID
	Method  string
	Params  []byte
	Result  []byte
	Error   []byte
}

// ScanEnvelope scans a JSON-RPC 2.0 object frame without copying params/result/error bytes.
// Returns ok=false for non-standard/escaped keys or malformed JSON so callers can fall back to json.Unmarshal.
func ScanEnvelope(raw []byte) (EnvelopeView, bool) {
	var env EnvelopeView
	n := len(raw)
	i := skipJSONSpace(raw, 0)
	if i >= n || raw[i] != '{' {
		return env, false
	}
	i = skipJSONSpace(raw, i+1)
	if i >= n {
		return env, false
	}
	if raw[i] == '}' {
		if skipJSONSpace(raw, i+1) != n {
			return env, false
		}
		return env, true
	}

	for {
		if i >= n || raw[i] != '"' {
			return env, false
		}
		keyStart := i + 1
		keyEnd := keyStart
		for keyEnd < n && raw[keyEnd] != '"' {
			if raw[keyEnd] == '\\' || raw[keyEnd] < 0x20 {
				return env, false
			}
			keyEnd++
		}
		if keyEnd >= n {
			return env, false
		}
		key := raw[keyStart:keyEnd]
		i = skipJSONSpace(raw, keyEnd+1)
		if i >= n || raw[i] != ':' {
			return env, false
		}
		valStart := skipJSONSpace(raw, i+1)
		valEnd, ok := scanJSONValueEnd(raw, valStart)
		if !ok {
			return env, false
		}
		val := raw[valStart:valEnd]

		switch string(key) {
		case "jsonrpc":
			if bytes.Equal(val, jsonrpcVersionQuoted) {
				env.JSONRPC = JSONRPCVersion
			} else if s, sok := scanSimpleJSONString(val); sok {
				env.JSONRPC = s
			} else {
				return env, false
			}
		case "method":
			s, sok := scanSimpleJSONString(val)
			if !sok {
				return env, false
			}
			env.Method = s
		case "id":
			if bytes.Equal(val, jsonNullBytes) {
				env.ID = nil
			} else if len(val) > 0 && val[0] == '"' {
				s, sok := scanSimpleJSONString(val)
				if !sok || s == "" {
					return env, false
				}
				env.idBuf = StringID(s)
				env.ID = &env.idBuf
			} else if u, uok := parseStrictUint64(val); uok {
				env.idBuf = IntID(u)
				env.ID = &env.idBuf
			} else {
				return env, false
			}
		case "params":
			env.Params = val
		case "result":
			env.Result = val
		case "error":
			if !bytes.Equal(val, jsonNullBytes) {
				env.Error = val
			}
		}

		i = skipJSONSpace(raw, valEnd)
		if i >= n {
			return env, false
		}
		if raw[i] == ',' {
			i = skipJSONSpace(raw, i+1)
			continue
		}
		if raw[i] == '}' {
			if skipJSONSpace(raw, i+1) != n {
				return env, false
			}
			return env, true
		}
		return env, false
	}
}

// ParseErrorBytes decodes a raw JSON-RPC error object slice.
func ParseErrorBytes(raw []byte) (*Error, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var e Error
	if err := json.Unmarshal(raw, &e); err != nil {
		return nil, err
	}
	return &e, nil
}

var (
	jsonrpcVersionQuoted = []byte(`"2.0"`)
	jsonNullBytes        = []byte("null")
	jsonTrueBytes        = []byte("true")
	jsonFalseBytes       = []byte("false")
)

func skipJSONSpace(b []byte, i int) int {
	for i < len(b) {
		switch b[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
}

func scanSimpleJSONString(val []byte) (string, bool) {
	if len(val) < 2 || val[0] != '"' || val[len(val)-1] != '"' {
		return "", false
	}
	inner := val[1 : len(val)-1]
	if bytes.IndexByte(inner, '\\') >= 0 {
		return "", false
	}
	return internMethodString(inner), true
}

func internMethodString(b []byte) string {
	switch len(b) {
	case 4:
		if string(b) == "echo" {
			return "echo"
		}
	case 8:
		if string(b) == "rpc.ping" {
			return MethodPing
		}
		if string(b) == "rev.echo" {
			return "rev.echo"
		}
	case 9:
		if string(b) == "rpc.hello" {
			return MethodHello
		}
		if string(b) == "pty.frame" {
			return "pty.frame"
		}
	case 10:
		if string(b) == "chat.event" {
			return MethodChatEvent
		}
	case 11:
		if string(b) == "agent.event" {
			return "agent.event"
		}
	case 12:
		if string(b) == "event.notify" {
			return MethodEventNotify
		}
		if string(b) == "agent.attach" {
			return "agent.attach"
		}
		if string(b) == "agent.detach" {
			return "agent.detach"
		}
	case 15:
		if string(b) == "$/cancelRequest" {
			return MethodCancelRequest
		}
	}
	return string(b)
}

func parseStrictUint64(val []byte) (uint64, bool) {
	if len(val) == 0 {
		return 0, false
	}
	if len(val) > 1 && val[0] == '0' {
		return 0, false
	}
	var n uint64
	for _, c := range val {
		if c < '0' || c > '9' {
			return 0, false
		}
		d := uint64(c - '0')
		if n > (1<<64-1-d)/10 {
			u, err := strconv.ParseUint(string(val), 10, 64)
			return u, err == nil
		}
		n = n*10 + d
	}
	return n, true
}

func scanJSONStringEnd(b []byte, i int) (int, bool) {
	n := len(b)
	if i >= n || b[i] != '"' {
		return 0, false
	}
	i++
	for i < n {
		c := b[i]
		if c == '"' {
			return i + 1, true
		}
		if c == '\\' {
			i += 2
			if i > n {
				return 0, false
			}
			continue
		}
		if c < 0x20 {
			return 0, false
		}
		i++
	}
	return 0, false
}

func scanJSONValueEnd(b []byte, i int) (int, bool) {
	n := len(b)
	if i >= n {
		return 0, false
	}
	switch b[i] {
	case '"':
		return scanJSONStringEnd(b, i)
	case '{', '[':
		depth := 0
		for i < n {
			switch b[i] {
			case '"':
				next, ok := scanJSONStringEnd(b, i)
				if !ok {
					return 0, false
				}
				i = next
				continue
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					return i + 1, true
				}
			}
			i++
		}
		return 0, false
	case 't':
		if i+4 <= n && bytes.Equal(b[i:i+4], jsonTrueBytes) {
			return i + 4, true
		}
		return 0, false
	case 'f':
		if i+5 <= n && bytes.Equal(b[i:i+5], jsonFalseBytes) {
			return i + 5, true
		}
		return 0, false
	case 'n':
		if i+4 <= n && bytes.Equal(b[i:i+4], jsonNullBytes) {
			return i + 4, true
		}
		return 0, false
	default:
		start := i
		if b[i] == '-' {
			i++
		}
		digits := 0
		for i < n && b[i] >= '0' && b[i] <= '9' {
			i++
			digits++
		}
		if digits == 0 {
			return 0, false
		}
		if i < n && b[i] == '.' {
			i++
			frac := 0
			for i < n && b[i] >= '0' && b[i] <= '9' {
				i++
				frac++
			}
			if frac == 0 {
				return 0, false
			}
		}
		if i < n && (b[i] == 'e' || b[i] == 'E') {
			i++
			if i < n && (b[i] == '+' || b[i] == '-') {
				i++
			}
			exp := 0
			for i < n && b[i] >= '0' && b[i] <= '9' {
				i++
				exp++
			}
			if exp == 0 {
				return 0, false
			}
		}
		if i == start {
			return 0, false
		}
		return i, true
	}
}
