package rpcv1

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Protocol version and bounded control-plane limits (ADE §5.1, §9.3).
const (
	JSONRPCVersion = "2.0"
	APIVersion     = "1"

	// MaxControlMessageBytes bounds any single JSON-RPC 2.0 control frame.
	MaxControlMessageBytes = 4 << 20 // 4 MiB

	DefaultIdleTimeoutMs      = 30_000
	DefaultConcurrentRequests = 4
	DefaultQueueBytes         = 4 << 20 // 4 MiB

	MaxConcurrentRequests = 64
	MaxQueueBytes         = 32 << 20 // 32 MiB
	MaxCapabilities       = 32
	MaxActivationEvents   = 64
)

// Standard JSON-RPC 2.0 and NeoWarp ADE application error codes.
const (
	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternalError  = -32603

	CodeMessageTooLarge        = -32001
	CodeCapabilityDenied       = -32002
	CodePluginUnavailable      = -32003
	CodePluginDraining         = -32004
	CodeVersionMismatch        = -32005
	CodeStaleRevision          = -32006
	CodeStaleFence             = -32007
	CodeOperationConflict      = -32008
	CodeInvalidStateTransition = -32009
	CodeNotFound               = -32010
	CodeCancelled              = -32011
	CodeTimeout                = -32012
	CodeResourceExhausted      = -32013
	CodeUnsupportedCapability  = -32014
)

// Sentinel errors returned by local framing and validation helpers.
var (
	ErrMessageTooLarge = errors.New("rpcv1: message exceeds max control bytes")
	ErrInvalidEnvelope = errors.New("rpcv1: invalid json-rpc envelope")
	ErrInvalidID       = errors.New("rpcv1: invalid json-rpc id")
)

// ID is a JSON-RPC 2.0 request identifier (integer or string).
// The zero value represents an absent/null ID (used by notifications).
type ID struct {
	set    bool
	isStr  bool
	numVal uint64
	strVal string
}

// IntID constructs a numeric JSON-RPC request ID.
func IntID(v uint64) ID {
	return ID{set: true, numVal: v}
}

// StringID constructs a string JSON-RPC request ID.
func StringID(v string) ID {
	return ID{set: true, isStr: true, strVal: v}
}

// IsSet reports whether the ID is present (non-null).
func (id ID) IsSet() bool { return id.set }

// IsString reports whether the ID is a string identifier.
func (id ID) IsString() bool { return id.set && id.isStr }

// Uint64 returns the numeric value and true if id is a numeric ID.
func (id ID) Uint64() (uint64, bool) {
	if !id.set || id.isStr {
		return 0, false
	}
	return id.numVal, true
}

// String returns a human-readable representation of id.
func (id ID) String() string {
	if !id.set {
		return ""
	}
	if id.isStr {
		return id.strVal
	}
	return strconv.FormatUint(id.numVal, 10)
}

// MarshalJSON encodes id as a JSON number, string, or null.
func (id ID) MarshalJSON() ([]byte, error) {
	if !id.set {
		return []byte("null"), nil
	}
	if id.isStr {
		return json.Marshal(id.strVal)
	}
	return []byte(strconv.FormatUint(id.numVal, 10)), nil
}

// UnmarshalJSON decodes a JSON integer, string, or null into id.
func (id *ID) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*id = ID{}
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidID, err)
		}
		if s == "" {
			return fmt.Errorf("%w: empty string id", ErrInvalidID)
		}
		*id = StringID(s)
		return nil
	}
	n, err := strconv.ParseUint(string(trimmed), 10, 64)
	if err != nil {
		return fmt.Errorf("%w: expected uint64 or string, got %s", ErrInvalidID, string(trimmed))
	}
	*id = IntID(n)
	return nil
}

// Request is a JSON-RPC 2.0 request, or a notification when ID is nil/unset.
type Request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *ID             `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// IsNotification reports whether r has no request ID.
func (r Request) IsNotification() bool {
	return r.ID == nil || !r.ID.IsSet()
}

// Validate checks JSON-RPC 2.0 request invariants.
func (r Request) Validate() error {
	if r.JSONRPC != JSONRPCVersion {
		return fmt.Errorf("%w: jsonrpc=%q, want %q", ErrInvalidEnvelope, r.JSONRPC, JSONRPCVersion)
	}
	if strings.TrimSpace(r.Method) == "" {
		return fmt.Errorf("%w: empty method", ErrInvalidEnvelope)
	}
	return nil
}

// Response is a JSON-RPC 2.0 response; exactly one of Result or Error is set.
type Response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *ID             `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

// Validate checks JSON-RPC 2.0 response invariants.
func (r Response) Validate() error {
	if r.JSONRPC != JSONRPCVersion {
		return fmt.Errorf("%w: jsonrpc=%q, want %q", ErrInvalidEnvelope, r.JSONRPC, JSONRPCVersion)
	}
	hasResult := len(bytes.TrimSpace(r.Result)) > 0
	hasErr := r.Error != nil
	if hasResult == hasErr {
		return fmt.Errorf("%w: exactly one of result or error must be set", ErrInvalidEnvelope)
	}
	return nil
}

// Error is a JSON-RPC 2.0 error object.
type Error struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	return fmt.Sprintf("rpc error %d: %s", e.Code, e.Message)
}

// NewRequest constructs a JSON-RPC 2.0 request with marshaled params.
func NewRequest(id ID, method string, params any) (Request, error) {
	if !id.IsSet() {
		return Request{}, fmt.Errorf("%w: request requires id", ErrInvalidID)
	}
	raw, err := marshalOptionalParams(params)
	if err != nil {
		return Request{}, err
	}
	req := Request{
		JSONRPC: JSONRPCVersion,
		ID:      &id,
		Method:  method,
		Params:  raw,
	}
	if err := req.Validate(); err != nil {
		return Request{}, err
	}
	return req, nil
}

// NewNotification constructs a JSON-RPC 2.0 notification (no ID).
func NewNotification(method string, params any) (Request, error) {
	raw, err := marshalOptionalParams(params)
	if err != nil {
		return Request{}, err
	}
	req := Request{
		JSONRPC: JSONRPCVersion,
		Method:  method,
		Params:  raw,
	}
	if err := req.Validate(); err != nil {
		return Request{}, err
	}
	return req, nil
}

// NewResultResponse constructs a success JSON-RPC 2.0 response.
func NewResultResponse(id ID, result any) (Response, error) {
	raw, err := json.Marshal(result)
	if err != nil {
		return Response{}, err
	}
	return Response{
		JSONRPC: JSONRPCVersion,
		ID:      &id,
		Result:  raw,
	}, nil
}

// NewErrorResponse constructs an error JSON-RPC 2.0 response.
func NewErrorResponse(id *ID, code int, message string, data any) (Response, error) {
	var raw json.RawMessage
	if data != nil {
		b, err := json.Marshal(data)
		if err != nil {
			return Response{}, err
		}
		raw = b
	}
	return Response{
		JSONRPC: JSONRPCVersion,
		ID:      id,
		Error: &Error{
			Code:    code,
			Message: message,
			Data:    raw,
		},
	}, nil
}

// WriteMessage writes a single newline-delimited JSON-RPC message bounded by
// MaxControlMessageBytes.
func WriteMessage(w io.Writer, msg any) error {
	return WriteMessageBounded(w, msg, MaxControlMessageBytes)
}

// WriteMessageBounded writes a single NDJSON message if its encoded length
// does not exceed maxBytes.
func WriteMessageBounded(w io.Writer, msg any, maxBytes int) error {
	if maxBytes <= 0 {
		maxBytes = MaxControlMessageBytes
	}
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	if len(data) > maxBytes {
		return fmt.Errorf("%w: %d > %d", ErrMessageTooLarge, len(data), maxBytes)
	}
	data = append(data, '\n')
	_, err = w.Write(data)
	return err
}

// ReadMessage reads one newline-delimited JSON message up to maxBytes
// (defaulting to MaxControlMessageBytes when <= 0). Oversized lines are
// rejected without unbounded allocation.
func ReadMessage(r *bufio.Reader, maxBytes int) ([]byte, error) {
	if maxBytes <= 0 {
		maxBytes = MaxControlMessageBytes
	}
	var buf []byte
	for {
		frag, err := r.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			if len(buf)+len(frag) > maxBytes {
				drainLine(r)
				return nil, fmt.Errorf("%w: exceeds %d bytes", ErrMessageTooLarge, maxBytes)
			}
			buf = append(buf, frag...)
			continue
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		trimmed := bytes.TrimRight(frag, "\r\n")
		if len(buf)+len(trimmed) > maxBytes {
			return nil, fmt.Errorf("%w: exceeds %d bytes", ErrMessageTooLarge, maxBytes)
		}
		buf = append(buf, trimmed...)
		if errors.Is(err, io.EOF) && len(buf) == 0 {
			return nil, io.EOF
		}
		if len(bytes.TrimSpace(buf)) == 0 {
			if errors.Is(err, io.EOF) {
				return nil, io.EOF
			}
			buf = buf[:0]
			continue
		}
		return buf, nil
	}
}

func drainLine(r *bufio.Reader) {
	for {
		_, err := r.ReadSlice('\n')
		if !errors.Is(err, bufio.ErrBufferFull) {
			return
		}
	}
}

func marshalOptionalParams(params any) (json.RawMessage, error) {
	if params == nil {
		return nil, nil
	}
	if raw, ok := params.(json.RawMessage); ok {
		return raw, nil
	}
	return json.Marshal(params)
}
