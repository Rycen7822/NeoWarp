//go:build windows

package core_test

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal/core"
)

// TestCoreConPTYHelperChild runs deterministic console workloads inside ConPTY
// when NEOWARP_CORE_CONPTY_CHILD is set, avoiding external shell jitter.
func TestCoreConPTYHelperChild(t *testing.T) {
	mode := os.Getenv("NEOWARP_CORE_CONPTY_CHILD")
	if mode == "" {
		return
	}
	switch mode {
	case "exitorder":
		for i := range 20 {
			fmt.Printf("EXIT_BURST_%02d_PAYLOAD_0123456789\r\n", i)
		}
		fmt.Print("FINAL_EXIT_SENTINEL_42\r\n")
		os.Exit(7)
	case "resize":
		fmt.Print("RESIZE_BEGIN\r\n")
		for i := range 60 {
			fmt.Printf("R%02d:ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789\r\n", i)
			time.Sleep(15 * time.Millisecond)
		}
		fmt.Print("RESIZE_END_SENTINEL\r\n")
		os.Exit(0)
	case "clearscreen":
		for i := range 8 {
			fmt.Printf("PRE_CLEAR_%02d\r\n", i)
		}
		fmt.Print("READY_FOR_CLEAR\r\n")
		time.Sleep(350 * time.Millisecond)
		fmt.Print("POST_CLEAR_SENTINEL\r\n")
		time.Sleep(100 * time.Millisecond)
		os.Exit(0)
	case "unicode":
		fmt.Print("CJK_ZH:你好世界中文测试\r\n")
		fmt.Print("EMOJI:😀🚀🎉\r\n")
		fmt.Print("UNICODE_DONE\r\n")
		time.Sleep(80 * time.Millisecond)
		os.Exit(0)
	default:
		os.Exit(2)
	}
}

func repoBundledConPTYDLL(t *testing.T) string {
	t.Helper()
	// Walk upward from package directory to repo root holding assets/windows/x64/conpty.dll.
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		cand := filepath.Join(dir, "assets", "windows", "x64", "conpty.dll")
		if info, statErr := os.Stat(cand); statErr == nil && !info.IsDir() {
			return cand
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("assets/windows/x64/conpty.dll not found above %s", dir)
		}
		dir = parent
	}
}

func helperChildOpts(t *testing.T, mode, conptyDLL string) core.PTYOptions {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	env := append(os.Environ(), "NEOWARP_CORE_CONPTY_CHILD="+mode)
	return core.PTYOptions{
		Path:      exe,
		Args:      []string{exe, "-test.run=^TestCoreConPTYHelperChild$"},
		Env:       env,
		Cols:      80,
		Rows:      24,
		ConPTYDLL: conptyDLL,
	}
}

func readAllPTYAsync(p *core.PTY) <-chan []byte {
	ch := make(chan []byte, 1)
	go func() {
		var buf bytes.Buffer
		tmp := make([]byte, 4096)
		for {
			n, err := p.Read(tmp)
			if n > 0 {
				buf.Write(tmp[:n])
			}
			if err != nil {
				break
			}
		}
		ch <- buf.Bytes()
	}()
	return ch
}

func TestConPTYExplicitMissingPathFailsStrictly(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nonexistent-conpty.dll")
	_, err := core.StartPTY(helperChildOpts(t, "unicode", missing))
	if err == nil {
		t.Fatal("expected error for missing explicit ConPTYDLL; must not silently fall back")
	}
	t.Setenv(core.ConPTYEnvVar, missing)
	_, err = core.StartPTY(helperChildOpts(t, "unicode", ""))
	if err == nil {
		t.Fatal("expected error for missing NEOWARP_CONPTY_DLL; must not silently fall back")
	}
}

func TestConPTYABNaturalEOFResizeAndClearScreen(t *testing.T) {
	requireVTLoaded(t)
	bundledDLL := repoBundledConPTYDLL(t)

	// 1. Natural EOF exit order (5/5) on bundled MIT conpty.dll via ConptyReleasePseudoConsole.
	const rounds = 5
	bundledNaturalEOF := 0
	bundledSentinels := 0
	for round := range rounds {
		p, err := core.StartPTY(helperChildOpts(t, "exitorder", bundledDLL))
		if err != nil {
			t.Fatalf("round %d bundled StartPTY: %v", round, err)
		}
		if !p.IsBundledConPTY() || !p.Released() || !p.SupportsClearScreen() {
			_ = p.Close()
			t.Fatalf("round %d unexpected bundled caps: backend=%s bundled=%v released=%v clear=%v",
				round, p.Backend(), p.IsBundledConPTY(), p.Released(), p.SupportsClearScreen())
		}
		rawCh := readAllPTYAsync(p)
		select {
		case <-p.Exited():
		case <-time.After(8 * time.Second):
			_ = p.Close()
			t.Fatalf("round %d child did not exit", round)
		}
		code, werr := p.Wait()
		if werr != nil || code != 7 {
			_ = p.Close()
			t.Fatalf("round %d exit=(%d, %v), want (7, nil)", round, code, werr)
		}
		var out []byte
		select {
		case out = <-rawCh:
			bundledNaturalEOF++
		case <-time.After(1500 * time.Millisecond):
			_ = p.Close()
			out = <-rawCh
		}
		_ = p.Close()
		if bytes.Contains(out, []byte("FINAL_EXIT_SENTINEL_42")) {
			bundledSentinels++
		}
	}
	t.Logf("Bundled conpty.dll exit order: natural_eof=%d/%d sentinel=%d/%d",
		bundledNaturalEOF, rounds, bundledSentinels, rounds)
	if bundledNaturalEOF != rounds || bundledSentinels != rounds {
		t.Fatalf("bundled ConPTY natural EOF=%d/%d sentinel=%d/%d, want %d/%d",
			bundledNaturalEOF, rounds, bundledSentinels, rounds, rounds, rounds)
	}

	// 2. Rapid resize A/B comparison (24 resizes across 6 geometries): bundled vs kernel32.dll.
	runResize := func(name, dll string) (rawBytes int) {
		p, err := core.StartPTY(helperChildOpts(t, "resize", dll))
		if err != nil {
			t.Fatalf("%s StartPTY: %v", name, err)
		}
		defer p.Close()
		rawCh := readAllPTYAsync(p)
		sizes := [][2]int{{100, 30}, {60, 20}, {120, 40}, {40, 15}, {90, 28}, {80, 24}}
		for i := range 24 {
			sz := sizes[i%len(sizes)]
			if err := p.Resize(sz[0], sz[1], 0, 0); err != nil {
				t.Fatalf("%s resize[%d] %dx%d: %v", name, i, sz[0], sz[1], err)
			}
			time.Sleep(25 * time.Millisecond)
		}
		select {
		case <-p.Exited():
		case <-time.After(10 * time.Second):
			t.Fatalf("%s resize child did not exit", name)
		}
		if code, werr := p.Wait(); werr != nil || code != 0 {
			t.Fatalf("%s resize exit=(%d, %v)", name, code, werr)
		}
		if !p.Released() {
			time.Sleep(150 * time.Millisecond)
			_ = p.Close()
		}
		var out []byte
		select {
		case out = <-rawCh:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s resize output EOF timed out", name)
		}
		if !bytes.Contains(out, []byte("RESIZE_END_SENTINEL")) {
			t.Fatalf("%s missing RESIZE_END_SENTINEL (%d bytes)", name, len(out))
		}
		vtSess, err := core.NewSession(core.SessionOptions{Offline: true, Cols: 80, Rows: 24, NoExitMessage: true})
		if err != nil {
			t.Fatalf("offline VT session: %v", err)
		}
		defer vtSess.Close()
		vtSess.Feed(out)
		if !strings.Contains(vtSess.Text(), "RESIZE_END_SENTINEL") {
			t.Fatalf("%s VT screen missing RESIZE_END_SENTINEL:\n%s", name, vtSess.Text())
		}
		return len(out)
	}

	k32Bytes := runResize("kernel32.dll", "kernel32.dll")
	bunBytes := runResize("bundled-conpty.dll", bundledDLL)
	t.Logf("RapidResize A/B churn: kernel32.dll=%dB vs bundled conpty.dll=%dB", k32Bytes, bunBytes)
	if bunBytes >= k32Bytes {
		t.Errorf("expected bundled conpty.dll resize churn (%dB) < kernel32.dll (%dB)", bunBytes, k32Bytes)
	}

	// 3. Official ClearScreen A/B: bundled succeeds via official ClearPseudoConsole;
	// kernel32.dll returns errors.ErrUnsupported (no undocumented HPCON pointer hack!).
	checkClear := func(name, dll string, expectUnsupported bool) {
		p, err := core.StartPTY(helperChildOpts(t, "clearscreen", dll))
		if err != nil {
			t.Fatalf("%s StartPTY: %v", name, err)
		}
		defer p.Close()
		rawCh := readAllPTYAsync(p)
		time.Sleep(150 * time.Millisecond)
		clearErr := p.ClearScreen()
		if expectUnsupported {
			if !errors.Is(clearErr, errors.ErrUnsupported) {
				t.Fatalf("%s ClearScreen err = %v, want ErrUnsupported (no HPCON hack)", name, clearErr)
			}
		} else if clearErr != nil {
			t.Fatalf("%s official ClearPseudoConsole failed: %v", name, clearErr)
		}
		select {
		case <-p.Exited():
		case <-time.After(10 * time.Second):
			t.Fatalf("%s clearscreen child did not exit", name)
		}
		if !p.Released() {
			time.Sleep(150 * time.Millisecond)
			_ = p.Close()
		}
		out := <-rawCh
		if !bytes.Contains(out, []byte("POST_CLEAR_SENTINEL")) {
			t.Fatalf("%s missing POST_CLEAR_SENTINEL", name)
		}
	}
	checkClear("kernel32.dll", "kernel32.dll", true)
	checkClear("bundled-conpty.dll", bundledDLL, false)
}

func TestHeadlessSessionWithBundledConPTYAndMirror(t *testing.T) {
	requireVTLoaded(t)
	bundledDLL := repoBundledConPTYDLL(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	t.Setenv(core.ConPTYEnvVar, bundledDLL)

	exitCh := make(chan int, 1)
	sess, err := core.NewSession(core.SessionOptions{
		ID:            "bundled-session",
		Command:       []string{exe, "-test.run=^TestCoreConPTYHelperChild$"},
		Env:           []string{"NEOWARP_CORE_CONPTY_CHILD=unicode"},
		Cols:          80,
		Rows:          24,
		NoExitMessage: true,
		OnExit:        func(code int) { exitCh <- code },
	})
	if err != nil {
		t.Fatalf("NewSession(bundled): %v", err)
	}
	defer sess.Close()

	if !strings.EqualFold(sess.PTYBackend(), bundledDLL) {
		t.Fatalf("PTYBackend = %q, want %q", sess.PTYBackend(), bundledDLL)
	}

	m, err := sess.NewMirror(core.MirrorOptions{})
	if err != nil {
		t.Fatalf("NewMirror: %v", err)
	}
	defer m.Close()

	select {
	case code := <-exitCh:
		if code != 0 {
			t.Fatalf("OnExit code = %d, want 0", code)
		}
	case <-time.After(8 * time.Second):
		t.Fatalf("timed out waiting for bundled ConPTY session exit")
	}

	client, err := core.NewSession(core.SessionOptions{Offline: true, Cols: 80, Rows: 24, NoExitMessage: true})
	if err != nil {
		t.Fatalf("client session: %v", err)
	}
	defer client.Close()

	for _, f := range m.DrainFrames() {
		if len(f.Payload) > 0 {
			client.Feed(f.Payload)
		}
	}
	text := client.Text()
	for _, want := range []string{"CJK_ZH:你好世界中文测试", "EMOJI:😀🚀🎉", "UNICODE_DONE"} {
		if !strings.Contains(text, want) {
			t.Fatalf("mirrored bundled ConPTY screen missing %q:\n%s", want, text)
		}
	}
}
