package runnerv1

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"testing"
)

func TestFrameRoundTrip(t *testing.T) {
	frames := []Frame{
		{Channel: ChannelControl, Kind: KindControl, Payload: []byte(`{"jsonrpc":"2.0","id":1,"method":"runner.hello"}`)},
		{Channel: ChannelFirstDynamic, Kind: KindData, Payload: bytes.Repeat([]byte{0xAB}, MaxFrameBytes)},
		{Channel: 0xFFFF, Kind: KindClose},
	}
	var stream []byte
	for _, f := range frames {
		var err error
		if stream, err = Encode(stream, f); err != nil {
			t.Fatalf("Encode(%s): %v", f.Kind, err)
		}
	}
	rest := stream
	for i, want := range frames {
		got, n, err := Decode(rest)
		if err != nil {
			t.Fatalf("Decode #%d: %v", i, err)
		}
		if got.Channel != want.Channel || got.Kind != want.Kind || !bytes.Equal(got.Payload, want.Payload) {
			t.Fatalf("Decode #%d mismatch: channel %d kind %s len %d", i, got.Channel, got.Kind, len(got.Payload))
		}
		rest = rest[n:]
	}
	if len(rest) != 0 {
		t.Fatalf("%d trailing bytes", len(rest))
	}
	r := bytes.NewReader(stream)
	for i := range frames {
		if _, err := ReadFrame(r); err != nil {
			t.Fatalf("ReadFrame #%d: %v", i, err)
		}
	}
	if _, err := ReadFrame(r); err != io.EOF {
		t.Fatalf("ReadFrame at end = %v, want io.EOF", err)
	}
}

func TestFrameRejections(t *testing.T) {
	if _, err := Encode(nil, Frame{Channel: 20, Kind: KindData, Payload: make([]byte, MaxFrameBytes+1)}); !errors.Is(err, ErrOversize) {
		t.Errorf("oversize encode: %v", err)
	}
	if _, err := Encode(nil, Frame{Channel: 20, Kind: KindControl}); !errors.Is(err, ErrChannel) {
		t.Errorf("control off channel 0: %v", err)
	}
	if _, err := Encode(nil, Frame{Channel: ChannelControl, Kind: KindData}); !errors.Is(err, ErrChannel) {
		t.Errorf("data on channel 0: %v", err)
	}
	if _, err := Encode(nil, Frame{Channel: ChannelFirstDynamic - 1, Kind: KindData}); !errors.Is(err, ErrChannel) {
		t.Errorf("data on reserved channel: %v", err)
	}
	good, err := Encode(nil, Frame{Channel: 20, Kind: KindData, Payload: []byte("hello")})
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]struct {
		in   []byte
		want error
	}{
		"short header":     {good[:HeaderSize-1], ErrTruncated},
		"short payload":    {good[:len(good)-1], ErrTruncated},
		"bad version":      {patch(good, 0, 2), ErrVersion},
		"bad kind":         {patch(good, 1, 9), ErrKind},
		"reserved channel": {patch(patch(good, 2, 0), 3, 5), ErrChannel},
		"oversize length":  {append(append([]byte{}, good[:4]...), 0x00, 0x10, 0x00, 0x01), ErrOversize},
	}
	for name, tc := range cases {
		if _, n, err := Decode(tc.in); !errors.Is(err, tc.want) || n != 0 {
			t.Errorf("%s: Decode = (n=%d, %v), want %v", name, n, err, tc.want)
		}
		if _, err := ReadFrame(bytes.NewReader(tc.in)); !errors.Is(err, tc.want) {
			t.Errorf("%s: ReadFrame = %v, want %v", name, err, tc.want)
		}
	}
}

func patch(b []byte, i int, v byte) []byte {
	out := append([]byte{}, b...)
	out[i] = v
	return out
}

func TestControlEnvelopeOmitsNotificationID(t *testing.T) {
	b, err := json.Marshal(Request{JSONRPC: JSONRPCVersion, Method: MethodJobExited})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte(`"id"`)) {
		t.Fatalf("notification carries id: %s", b)
	}
}
