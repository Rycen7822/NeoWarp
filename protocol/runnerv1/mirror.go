package runnerv1

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// MirrorFrame is the envelope of one terminal mirror update.
//
// Ordering rules, enforced by MirrorCursor:
//   - Epoch starts at 1. Attach, resync, and slow-consumer Reset start a new,
//     larger epoch whose first frame is Full with Sequence 0.
//   - Within an epoch Sequence increases by exactly 1 per frame. Full frames may
//     also appear mid-epoch (e.g. after a reflowing resize).
//   - Resize and Mirror frames share one ordered channel per session: Cols/Rows
//     in each header are authoritative for that frame and every later frame
//     until a header carries different dimensions.
type MirrorFrame struct {
	SessionID string
	Epoch     uint64
	Sequence  uint64
	Cols      uint16
	Rows      uint16
	// Full marks State as the complete terminal state rather than an increment.
	Full bool
}

// Mirror envelope layout limits.
const (
	MirrorFrameFixedBytes = 22
	mirrorFixedBytes      = MirrorFrameFixedBytes
	MaxSessionIDBytes     = 255
	MaxMirrorStateSize    = MaxFrameBytes - MirrorFrameFixedBytes - MaxSessionIDBytes
)

const mirrorFlagFull = 1 << 0

// Mirror errors.
var (
	ErrMirrorInvalid = errors.New("runnerv1: invalid mirror frame")
	ErrMirrorStale   = errors.New("runnerv1: stale mirror epoch")
	ErrMirrorGap     = errors.New("runnerv1: mirror sequence gap")
)

// Validate checks per-frame invariants.
func (m MirrorFrame) Validate() error {
	switch {
	case m.SessionID == "" || len(m.SessionID) > MaxSessionIDBytes:
		return fmt.Errorf("%w: session id length %d", ErrMirrorInvalid, len(m.SessionID))
	case m.Epoch == 0:
		return fmt.Errorf("%w: zero epoch", ErrMirrorInvalid)
	case m.Cols == 0 || m.Rows == 0:
		return fmt.Errorf("%w: dimensions %dx%d", ErrMirrorInvalid, m.Cols, m.Rows)
	}
	return nil
}

// AppendMirror appends the Mirror frame payload (envelope followed by state) to dst.
//
//	offset 0   uint8   flags (bit 0 = Full)
//	offset 1   uint64  Epoch
//	offset 9   uint64  Sequence
//	offset 17  uint16  Cols
//	offset 19  uint16  Rows
//	offset 21  uint8   len(SessionID)
//	offset 22  SessionID bytes, then state bytes
func AppendMirror(dst []byte, m MirrorFrame, state []byte) ([]byte, error) {
	if err := m.Validate(); err != nil {
		return dst, err
	}
	if mirrorFixedBytes+len(m.SessionID)+len(state) > MaxFrameBytes {
		return dst, fmt.Errorf("%w: mirror payload", ErrOversize)
	}
	var flags byte
	if m.Full {
		flags |= mirrorFlagFull
	}
	dst = append(dst, flags)
	dst = binary.BigEndian.AppendUint64(dst, m.Epoch)
	dst = binary.BigEndian.AppendUint64(dst, m.Sequence)
	dst = binary.BigEndian.AppendUint16(dst, m.Cols)
	dst = binary.BigEndian.AppendUint16(dst, m.Rows)
	dst = append(dst, byte(len(m.SessionID)))
	dst = append(dst, m.SessionID...)
	return append(dst, state...), nil
}

// DecodeMirror parses a Mirror frame payload. state aliases payload.
func DecodeMirror(payload []byte) (m MirrorFrame, state []byte, err error) {
	if len(payload) < mirrorFixedBytes {
		return MirrorFrame{}, nil, ErrTruncated
	}
	flags := payload[0]
	if flags&^mirrorFlagFull != 0 {
		return MirrorFrame{}, nil, fmt.Errorf("%w: flags %#x", ErrMirrorInvalid, flags)
	}
	idEnd := mirrorFixedBytes + int(payload[21])
	if len(payload) < idEnd {
		return MirrorFrame{}, nil, ErrTruncated
	}
	m = MirrorFrame{
		SessionID: string(payload[mirrorFixedBytes:idEnd]),
		Epoch:     binary.BigEndian.Uint64(payload[1:9]),
		Sequence:  binary.BigEndian.Uint64(payload[9:17]),
		Cols:      binary.BigEndian.Uint16(payload[17:19]),
		Rows:      binary.BigEndian.Uint16(payload[19:21]),
		Full:      flags&mirrorFlagFull != 0,
	}
	if err := m.Validate(); err != nil {
		return MirrorFrame{}, nil, err
	}
	return m, payload[idEnd:], nil
}

// MirrorCursor tracks the expected position of one session channel. Its zero
// value with SessionID set accepts the first Full frame of any epoch.
type MirrorCursor struct {
	SessionID string
	epoch     uint64
	next      uint64
}

// Accept validates m against the ordering rules and advances the cursor. A
// rejected frame leaves the cursor unchanged; on ErrMirrorGap the client
// requests a resync (new epoch).
func (c *MirrorCursor) Accept(m MirrorFrame) error {
	if err := m.Validate(); err != nil {
		return err
	}
	if m.SessionID != c.SessionID {
		return fmt.Errorf("%w: session %q on channel of %q", ErrMirrorInvalid, m.SessionID, c.SessionID)
	}
	switch {
	case m.Epoch < c.epoch:
		return fmt.Errorf("%w: epoch %d < %d", ErrMirrorStale, m.Epoch, c.epoch)
	case m.Epoch > c.epoch:
		if !m.Full || m.Sequence != 0 {
			return fmt.Errorf("%w: epoch %d must open with full frame 0", ErrMirrorGap, m.Epoch)
		}
	case m.Sequence != c.next:
		return fmt.Errorf("%w: sequence %d, want %d", ErrMirrorGap, m.Sequence, c.next)
	}
	c.epoch, c.next = m.Epoch, m.Sequence+1
	return nil
}

// Epoch returns the current epoch, or 0 before the first accepted frame.
func (c *MirrorCursor) Epoch() uint64 { return c.epoch }
