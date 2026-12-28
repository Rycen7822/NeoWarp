package rpcv1

import (
	"encoding/json"
	"testing"
)

func TestScanEnvelopeValidAndFallbackCases(t *testing.T) {
	reqRaw := []byte(`{"jsonrpc":"2.0","id":42,"method":"agent.attach","params":{"hosted_id":"ah-1","text":"a\"b}c"}}`)
	env, ok := ScanEnvelope(reqRaw)
	if !ok {
		t.Fatal("ScanEnvelope rejected valid request")
	}
	if env.JSONRPC != JSONRPCVersion || env.Method != "agent.attach" || env.ID == nil {
		t.Fatalf("unexpected envelope header: %+v", env)
	}
	if n, ok := env.ID.Uint64(); !ok || n != 42 {
		t.Fatalf("unexpected id: %+v", env.ID)
	}
	if string(env.Params) != `{"hosted_id":"ah-1","text":"a\"b}c"}` {
		t.Fatalf("unexpected params slice: %q", string(env.Params))
	}

	errRaw := []byte(`{"jsonrpc":"2.0","id":"req-1","error":{"code":-32601,"message":"not found"}}`)
	errEnv, ok := ScanEnvelope(errRaw)
	if !ok || errEnv.ID == nil || errEnv.ID.String() != "req-1" || len(errEnv.Error) == 0 {
		t.Fatalf("unexpected error envelope: ok=%v env=%+v", ok, errEnv)
	}
	rpcErr, err := ParseErrorBytes(errEnv.Error)
	if err != nil || rpcErr == nil || rpcErr.Code != CodeMethodNotFound {
		t.Fatalf("ParseErrorBytes = (%+v, %v)", rpcErr, err)
	}

	if _, ok := ScanEnvelope([]byte(`{"jsonrpc":"2.0","method":"a\nb"}`)); ok {
		t.Fatal("escaped method must fall back to json.Unmarshal")
	}
	if _, ok := ScanEnvelope([]byte(`{"jsonrpc":"2.0"} trailing`)); ok {
		t.Fatal("trailing garbage must be rejected")
	}
	if _, ok := ScanEnvelope([]byte(`{"jsonrpc":"2.0","id":01,"method":"rpc.ping"}`)); ok {
		t.Fatal("leading-zero integer id must be rejected")
	}
}

func TestEncodeResultResponseFrameRawJSONResult(t *testing.T) {
	raw := RawJSONResult(`{"hosted_id":"ah-1","events":[{"seq":1},{"seq":2}]}`)
	frame, err := EncodeResultResponseFrame(IntID(7), raw, MaxControlMessageBytes)
	if err != nil {
		t.Fatalf("EncodeResultResponseFrame: %v", err)
	}
	defer frame.Release()

	var resp Response
	if err := json.Unmarshal(frame.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v (%s)", err, string(frame.Bytes()))
	}
	if resp.JSONRPC != JSONRPCVersion || resp.ID == nil || resp.ID.String() != "7" {
		t.Fatalf("unexpected response header: %+v", resp)
	}
	if string(resp.Result) != string(raw) {
		t.Fatalf("result mismatch:\ngot:  %s\nwant: %s", string(resp.Result), string(raw))
	}
}
