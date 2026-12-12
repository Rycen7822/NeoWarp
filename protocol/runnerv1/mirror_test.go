package runnerv1

import (
	"bytes"
	"errors"
	"testing"
)

func TestMirrorRoundTrip(t *testing.T) {
	m := MirrorFrame{SessionID: "s-1", Epoch: 3, Sequence: 42, Cols: 120, Rows: 40, Full: true}
	payload, err := AppendMirror(nil, m, []byte("state"))
	if err != nil {
		t.Fatal(err)
	}
	got, state, err := DecodeMirror(payload)
	if err != nil || got != m || !bytes.Equal(state, []byte("state")) {
		t.Fatalf("DecodeMirror = %+v %q %v", got, state, err)
	}
	if _, _, err := DecodeMirror(payload[:mirrorFixedBytes+1]); !errors.Is(err, ErrTruncated) {
		t.Errorf("truncated session id: %v", err)
	}
	if _, err := AppendMirror(nil, MirrorFrame{SessionID: "s", Epoch: 1, Cols: 1, Rows: 1}, make([]byte, MaxFrameBytes)); !errors.Is(err, ErrOversize) {
		t.Errorf("oversize state: %v", err)
	}
	for _, bad := range []MirrorFrame{{Epoch: 1, Cols: 1, Rows: 1}, {SessionID: "s", Cols: 1, Rows: 1}, {SessionID: "s", Epoch: 1}} {
		if _, err := AppendMirror(nil, bad, nil); !errors.Is(err, ErrMirrorInvalid) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
}

func TestMirrorCursorOrdering(t *testing.T) {
	c := MirrorCursor{SessionID: "s"}
	f := func(epoch, seq uint64, cols uint16, full bool) MirrorFrame {
		return MirrorFrame{SessionID: "s", Epoch: epoch, Sequence: seq, Cols: cols, Rows: 24, Full: full}
	}
	steps := []struct {
		frame MirrorFrame
		want  error
	}{
		{f(1, 0, 80, false), ErrMirrorGap},  // epoch must open with a full frame
		{f(1, 0, 80, true), nil},            // attach
		{f(1, 1, 80, false), nil},           // increment
		{f(1, 2, 100, false), nil},          // resize takes effect in-stream
		{f(1, 4, 100, false), ErrMirrorGap}, // gap
		{f(1, 3, 100, true), nil},           // mid-epoch full frame
		{f(2, 5, 100, true), ErrMirrorGap},  // new epoch restarts at 0
		{f(2, 0, 100, true), nil},           // Reset / resync
		{f(1, 4, 100, false), ErrMirrorStale},
		{MirrorFrame{SessionID: "other", Epoch: 2, Sequence: 1, Cols: 1, Rows: 1}, ErrMirrorInvalid},
		{f(2, 1, 100, false), nil},
	}
	for i, s := range steps {
		if err := c.Accept(s.frame); !errors.Is(err, s.want) {
			t.Fatalf("step %d: Accept(%+v) = %v, want %v", i, s.frame, err, s.want)
		}
	}
	if c.Epoch() != 2 {
		t.Fatalf("epoch = %d", c.Epoch())
	}
}
