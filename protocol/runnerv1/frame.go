package runnerv1

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Version1 is the only protocol version defined by this package.
const Version1 uint8 = 1

// HeaderSize is the encoded header length in bytes.
const HeaderSize = 8

// MaxFrameBytes is the largest payload accepted in a single frame.
const MaxFrameBytes = 1 << 20

// Channel numbering.
const (
	ChannelControl      uint16 = 0
	ChannelFirstDynamic uint16 = 16
)

// Kind is the frame type.
type Kind uint8

const (
	// KindControl carries one JSON-RPC 2.0 message; only valid on ChannelControl.
	KindControl Kind = iota + 1
	// KindData carries raw stream bytes on a dynamic channel.
	KindData
	// KindMirror carries one encoded MirrorFrame on a session channel.
	KindMirror
	// KindClose ends the producer's stream on a dynamic channel.
	KindClose
)

// Valid reports whether k is a defined kind.
func (k Kind) Valid() bool { return k >= KindControl && k <= KindClose }

// String returns the kind name.
func (k Kind) String() string {
	switch k {
	case KindControl:
		return "control"
	case KindData:
		return "data"
	case KindMirror:
		return "mirror"
	case KindClose:
		return "close"
	}
	return fmt.Sprintf("Kind(%d)", uint8(k))
}

// Header is the fixed frame header.
type Header struct {
	Version uint8
	Kind    Kind
	Channel uint16
	Length  uint32
}

// Frame is a decoded frame. Payload aliases the decode input.
type Frame struct {
	Channel uint16
	Kind    Kind
	Payload []byte
}

// Decode and encode errors.
var (
	ErrVersion   = errors.New("runnerv1: unsupported frame version")
	ErrKind      = errors.New("runnerv1: invalid frame kind")
	ErrChannel   = errors.New("runnerv1: frame kind not allowed on channel")
	ErrOversize  = errors.New("runnerv1: frame exceeds MaxFrameBytes")
	ErrTruncated = errors.New("runnerv1: truncated frame")
)

// Validate checks the header invariants.
func (h Header) Validate() error {
	if h.Version != Version1 {
		return fmt.Errorf("%w: %d", ErrVersion, h.Version)
	}
	if !h.Kind.Valid() {
		return fmt.Errorf("%w: %d", ErrKind, uint8(h.Kind))
	}
	if (h.Kind == KindControl) != (h.Channel == ChannelControl) || (h.Channel > ChannelControl && h.Channel < ChannelFirstDynamic) {
		return fmt.Errorf("%w: %s on %d", ErrChannel, h.Kind, h.Channel)
	}
	if h.Length > MaxFrameBytes {
		return fmt.Errorf("%w: %d", ErrOversize, h.Length)
	}
	return nil
}

// DecodeHeader parses and validates a header from the first HeaderSize bytes of src.
func DecodeHeader(src []byte) (Header, error) {
	if len(src) < HeaderSize {
		return Header{}, ErrTruncated
	}
	h := Header{
		Version: src[0],
		Kind:    Kind(src[1]),
		Channel: binary.BigEndian.Uint16(src[2:4]),
		Length:  binary.BigEndian.Uint32(src[4:8]),
	}
	return h, h.Validate()
}

// Encode appends the encoded frame f to dst.
func Encode(dst []byte, f Frame) ([]byte, error) {
	if len(f.Payload) > MaxFrameBytes {
		return dst, fmt.Errorf("%w: %d", ErrOversize, len(f.Payload))
	}
	h := Header{Version: Version1, Kind: f.Kind, Channel: f.Channel, Length: uint32(len(f.Payload))}
	if err := h.Validate(); err != nil {
		return dst, err
	}
	dst = append(dst, h.Version, byte(h.Kind))
	dst = binary.BigEndian.AppendUint16(dst, h.Channel)
	dst = binary.BigEndian.AppendUint32(dst, h.Length)
	return append(dst, f.Payload...), nil
}

// Decode parses one frame from the start of src and returns it with the number
// of bytes consumed. Incomplete input returns ErrTruncated and n == 0.
func Decode(src []byte) (f Frame, n int, err error) {
	h, err := DecodeHeader(src)
	if err != nil {
		return Frame{}, 0, err
	}
	end := HeaderSize + int(h.Length)
	if len(src) < end {
		return Frame{}, 0, ErrTruncated
	}
	return Frame{Channel: h.Channel, Kind: h.Kind, Payload: src[HeaderSize:end:end]}, end, nil
}

// ReadFrame reads exactly one frame from r. The header is validated before the
// payload is allocated. EOF before any byte returns io.EOF; EOF mid-frame
// returns ErrTruncated.
func ReadFrame(r io.Reader) (Frame, error) {
	var hdr [HeaderSize]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return Frame{}, ErrTruncated
		}
		return Frame{}, err
	}
	h, err := DecodeHeader(hdr[:])
	if err != nil {
		return Frame{}, err
	}
	payload := make([]byte, h.Length)
	if _, err := io.ReadFull(r, payload); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return Frame{}, ErrTruncated
		}
		return Frame{}, err
	}
	return Frame{Channel: h.Channel, Kind: h.Kind, Payload: payload}, nil
}

// WriteFrame encodes f and writes it with a single Write call. Callers sharing
// w must serialize WriteFrame calls.
func WriteFrame(w io.Writer, f Frame) error {
	buf, err := Encode(make([]byte, 0, HeaderSize+len(f.Payload)), f)
	if err != nil {
		return err
	}
	_, err = w.Write(buf)
	return err
}
