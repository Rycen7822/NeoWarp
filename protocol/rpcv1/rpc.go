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
	"sync"
)

const maxPooledWriteBufCap = 256 << 10

var writeBufPool = sync.Pool{
	New: func() any {
		return bytes.NewBuffer(make([]byte, 0, 4096))
	},
}

const (
	JSONRPCVersion = "2.0"
	APIVersion     = "1"

	MaxControlMessageBytes = 4 << 20

	DefaultConcurrentRequests = 4
	MaxConcurrentRequests     = 64
)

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

var (
	ErrMessageTooLarge = errors.New("rpcv1: message exceeds max control bytes")
	ErrInvalidEnvelope = errors.New("rpcv1: invalid json-rpc envelope")
	ErrInvalidID       = errors.New("rpcv1: invalid json-rpc id")
)

// ID is a JSON-RPC 2.0 uint64 or string identifier; zero value represents null/absent.
type ID struct {
	set    bool
	isStr  bool
	numVal uint64
	strVal string
}

func IntID(v uint64) ID {
	return ID{set: true, numVal: v}
}

func StringID(v string) ID {
	return ID{set: true, isStr: true, strVal: v}
}

func (id ID) IsSet() bool { return id.set }

func (id ID) IsString() bool { return id.set && id.isStr }

func (id ID) Uint64() (uint64, bool) {
	if !id.set || id.isStr {
		return 0, false
	}
	return id.numVal, true
}

func (id ID) String() string {
	if !id.set {
		return ""
	}
	if id.isStr {
		return id.strVal
	}
	return strconv.FormatUint(id.numVal, 10)
}

func (id ID) MarshalJSON() ([]byte, error) {
	if !id.set {
		return []byte("null"), nil
	}
	if id.isStr {
		return json.Marshal(id.strVal)
	}
	return []byte(strconv.FormatUint(id.numVal, 10)), nil
}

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

func (r Request) IsNotification() bool {
	return r.ID == nil || !r.ID.IsSet()
}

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

func NewResultResponse(id ID, result any) (Response, error) {
	var raw json.RawMessage
	if r, ok := result.(json.RawMessage); ok {
		raw = r
	} else {
		var err error
		raw, err = json.Marshal(result)
		if err != nil {
			return Response{}, err
		}
	}
	return Response{
		JSONRPC: JSONRPCVersion,
		ID:      &id,
		Result:  raw,
	}, nil
}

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

type wireRequestNoParams struct {
	JSONRPC string `json:"jsonrpc"`
	ID      *ID    `json:"id,omitempty"`
	Method  string `json:"method"`
}

type wireRequestWithParams struct {
	JSONRPC string `json:"jsonrpc"`
	ID      *ID    `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

type wireResultResponse struct {
	JSONRPC string `json:"jsonrpc"`
	ID      *ID    `json:"id"`
	Result  any    `json:"result"`
}

type wireErrorNoData struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type wireErrorWithData struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data"`
}

type wireErrorResponse struct {
	JSONRPC string `json:"jsonrpc"`
	ID      *ID    `json:"id"`
	Error   any    `json:"error"`
}

func isAbsentRaw(v any) bool {
	if v == nil {
		return true
	}
	if raw, ok := v.(json.RawMessage); ok && len(raw) == 0 {
		return true
	}
	return false
}

func buildWireRequest(id *ID, method string, params any) (any, error) {
	if strings.TrimSpace(method) == "" {
		return nil, fmt.Errorf("%w: empty method", ErrInvalidEnvelope)
	}
	if isAbsentRaw(params) {
		return wireRequestNoParams{JSONRPC: JSONRPCVersion, ID: id, Method: method}, nil
	}
	return wireRequestWithParams{JSONRPC: JSONRPCVersion, ID: id, Method: method, Params: params}, nil
}

func getWriteBuf() *bytes.Buffer {
	buf := writeBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	return buf
}

func putWriteBuf(buf *bytes.Buffer) {
	if buf.Cap() <= maxPooledWriteBufCap {
		buf.Reset()
		writeBufPool.Put(buf)
	}
}

func encodeMessageToBuf(buf *bytes.Buffer, msg any, maxBytes int) error {
	if maxBytes <= 0 {
		maxBytes = MaxControlMessageBytes
	}
	buf.Reset()
	if err := json.NewEncoder(buf).Encode(msg); err != nil {
		return err
	}
	payloadLen := buf.Len()
	if payloadLen > 0 && buf.Bytes()[payloadLen-1] == '\n' {
		payloadLen--
	}
	if payloadLen > maxBytes {
		return fmt.Errorf("%w: %d > %d", ErrMessageTooLarge, payloadLen, maxBytes)
	}
	return nil
}

// WriteMessage writes one newline-delimited JSON-RPC frame bounded by MaxControlMessageBytes.
func WriteMessage(w io.Writer, msg any) error {
	return WriteMessageBounded(w, msg, MaxControlMessageBytes)
}

func WriteMessageBounded(w io.Writer, msg any, maxBytes int) error {
	buf := getWriteBuf()
	defer putWriteBuf(buf)
	if err := encodeMessageToBuf(buf, msg, maxBytes); err != nil {
		return err
	}
	_, err := w.Write(buf.Bytes())
	return err
}

// EncodeNotificationBounded encodes a JSON-RPC 2.0 notification frame in one pass.
func EncodeNotificationBounded(method string, params any, maxBytes int) ([]byte, error) {
	msg, err := buildWireRequest(nil, method, params)
	if err != nil {
		return nil, err
	}
	buf := getWriteBuf()
	defer putWriteBuf(buf)
	if err := encodeMessageToBuf(buf, msg, maxBytes); err != nil {
		return nil, err
	}
	out := make([]byte, buf.Len())
	copy(out, buf.Bytes())
	return out, nil
}

// WriteRequestBounded encodes and writes a JSON-RPC 2.0 request frame in one pass.
func WriteRequestBounded(w io.Writer, id ID, method string, params any, maxBytes int) error {
	if !id.IsSet() {
		return fmt.Errorf("%w: request requires id", ErrInvalidID)
	}
	msg, err := buildWireRequest(&id, method, params)
	if err != nil {
		return err
	}
	return WriteMessageBounded(w, msg, maxBytes)
}

// WriteNotificationBounded encodes and writes a JSON-RPC 2.0 notification frame in one pass.
func WriteNotificationBounded(w io.Writer, method string, params any, maxBytes int) error {
	msg, err := buildWireRequest(nil, method, params)
	if err != nil {
		return err
	}
	return WriteMessageBounded(w, msg, maxBytes)
}

// WriteResultResponseBounded encodes and writes a JSON-RPC 2.0 result response in one pass.
func WriteResultResponseBounded(w io.Writer, id ID, result any, maxBytes int) error {
	if isAbsentRaw(result) {
		result = nil
	}
	return WriteMessageBounded(w, wireResultResponse{
		JSONRPC: JSONRPCVersion,
		ID:      &id,
		Result:  result,
	}, maxBytes)
}

// WriteErrorResponseBounded encodes and writes a JSON-RPC 2.0 error response in one pass.
func WriteErrorResponseBounded(w io.Writer, id *ID, code int, message string, data any, maxBytes int) error {
	buf := getWriteBuf()
	defer putWriteBuf(buf)
	var errObj any
	hasData := !isAbsentRaw(data)
	if hasData {
		errObj = wireErrorWithData{Code: code, Message: message, Data: data}
	} else {
		errObj = wireErrorNoData{Code: code, Message: message}
	}
	err := encodeMessageToBuf(buf, wireErrorResponse{
		JSONRPC: JSONRPCVersion,
		ID:      id,
		Error:   errObj,
	}, maxBytes)
	if err != nil && hasData && !errors.Is(err, ErrMessageTooLarge) {
		err = encodeMessageToBuf(buf, wireErrorResponse{
			JSONRPC: JSONRPCVersion,
			ID:      id,
			Error:   wireErrorNoData{Code: code, Message: message},
		}, maxBytes)
	}
	if err != nil {
		return err
	}
	_, err = w.Write(buf.Bytes())
	return err
}

// ReadMessage reads one newline-delimited JSON frame up to maxBytes (default MaxControlMessageBytes).
// Oversized lines are drained and rejected without unbounded allocation.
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
			if buf == nil {
				initCap := len(frag) * 2
				if initCap > maxBytes {
					initCap = maxBytes
				}
				buf = make([]byte, 0, initCap)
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
		if len(buf) == 0 {
			if errors.Is(err, io.EOF) && len(trimmed) == 0 {
				return nil, io.EOF
			}
			if len(bytes.TrimSpace(trimmed)) == 0 {
				if errors.Is(err, io.EOF) {
					return nil, io.EOF
				}
				continue
			}
			out := make([]byte, len(trimmed))
			copy(out, trimmed)
			return out, nil
		}
		buf = append(buf, trimmed...)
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
