package projects_test

import (
	"context"
	"encoding/binary"
	"strings"
	"sync"
	"testing"
	"unicode/utf16"

	"github.com/Rycen7822/NeoWarp/core/projects"
)

func encodeUTF16LE(s string, withBOM bool) []byte {
	u16 := utf16.Encode([]rune(s))
	out := make([]byte, 0, len(u16)*2+2)
	if withBOM {
		out = append(out, 0xFF, 0xFE)
	}
	for _, v := range u16 {
		out = binary.LittleEndian.AppendUint16(out, v)
	}
	return out
}

type fakeProbeCmdRunner struct {
	mu      sync.Mutex
	calls   [][]string
	outputs map[string][]byte
	errs    map[string]error
}

func (f *fakeProbeCmdRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	call := append([]string{name}, args...)
	f.calls = append(f.calls, call)
	key := strings.Join(args, " ")
	if err, ok := f.errs[key]; ok {
		return nil, err
	}
	return f.outputs[key], nil
}

func TestWSLProbeUTF16AndLocalizedFallback(t *testing.T) {
	verbose := "  NAME                   STATE           VERSION\r\n" +
		"* Ubuntu-22.04           Running         2\r\n" +
		"  Debian                 Stopped         2\r\n" +
		"  My Distro              Running         2\r\n"

	for _, tc := range []struct {
		name string
		raw  []byte
	}{
		{"utf16le_bom", encodeUTF16LE(verbose, true)},
		{"utf16le_nobom", encodeUTF16LE(verbose, false)},
		{"utf8", []byte(verbose)},
		{"utf8_bom", append([]byte{0xEF, 0xBB, 0xBF}, []byte(verbose)...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeProbeCmdRunner{outputs: map[string][]byte{"--list --verbose": tc.raw}}
			p := projects.NewWSLProbe("wsl.exe", fake)

			rows, err := p.ListDistros(context.Background())
			if err != nil || len(rows) != 3 {
				t.Fatalf("ListDistros = (%+v, %v), want 3 rows", rows, err)
			}
			if !rows[0].Default || rows[0].Name != "Ubuntu-22.04" || rows[0].Version != "2" {
				t.Fatalf("rows[0] = %+v, want default Ubuntu-22.04 v2", rows[0])
			}

			st, err := p.DistroState(context.Background(), "ubuntu-22.04")
			if err != nil || st != projects.DistroRunning {
				t.Fatalf("Ubuntu-22.04 = (%q, %v), want running", st, err)
			}
			st, err = p.DistroState(context.Background(), "Debian")
			if err != nil || st != projects.DistroStopped {
				t.Fatalf("Debian = (%q, %v), want stopped", st, err)
			}
			st, err = p.DistroState(context.Background(), "My Distro")
			if err != nil || st != projects.DistroRunning {
				t.Fatalf("My Distro = (%q, %v), want running", st, err)
			}
			st, err = p.DistroState(context.Background(), "Missing")
			if err != nil || st != projects.DistroUnknown {
				t.Fatalf("Missing = (%q, %v), want unknown", st, err)
			}
			for _, call := range fake.calls {
				joined := strings.Join(call, " ")
				if strings.Contains(joined, "shutdown") || strings.Contains(joined, "terminate") {
					t.Fatalf("forbidden WSL lifecycle flag in probe call: %v", call)
				}
			}
		})
	}

	localized := "  NAME      STATE   VERSION\r\n* Ubuntu    运行中  2\r\n  Debian    已停止  2\r\n"
	fakeLoc := &fakeProbeCmdRunner{
		outputs: map[string][]byte{
			"--list --verbose":         encodeUTF16LE(localized, false),
			"--list --running --quiet": encodeUTF16LE("Ubuntu\r\n", false),
			"--list --quiet":           encodeUTF16LE("Ubuntu\r\nDebian\r\n", false),
		},
	}
	pLoc := projects.NewWSLProbe("wsl.exe", fakeLoc)
	if st, err := pLoc.DistroState(context.Background(), "Ubuntu"); err != nil || st != projects.DistroRunning {
		t.Fatalf("localized Ubuntu = (%q, %v), want running", st, err)
	}
	if st, err := pLoc.DistroState(context.Background(), "Debian"); err != nil || st != projects.DistroStopped {
		t.Fatalf("localized Debian = (%q, %v), want stopped", st, err)
	}
}
