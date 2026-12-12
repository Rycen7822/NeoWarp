package gpu

import (
	"context"
	"encoding/binary"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/Rycen7822/NeoWarp/internal/scheduler/broker"
)

type fakeCmdRunner struct {
	fn func(ctx context.Context, name string, args ...string) ([]byte, error)
}

func (f fakeCmdRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	return f.fn(ctx, name, args...)
}

func encodeUTF16LEWithBOM(s string) []byte {
	u16 := utf16.Encode([]rune(s))
	out := make([]byte, 2+len(u16)*2)
	out[0] = 0xFF
	out[1] = 0xFE
	for i, v := range u16 {
		binary.LittleEndian.PutUint16(out[2+i*2:], v)
	}
	return out
}

func TestDiscoverCrossHostWindowsAndWSL2SamePhysicalUUID(t *testing.T) {
	const (
		winOut  = "GPU-92B27FBC-268C-C3A6-B2DE-FF15CAF8B2A1, NVIDIA GeForce RTX 5090, 32607\r\n"
		wslOut1 = "  gpu-92b27fbc-268c-c3a6-b2de-ff15caf8b2a1 , NVIDIA GeForce RTX 5090 , 32607 \n"
		wslOut2 = "GPU-92b27fbc-268c-c3a6-b2de-ff15caf8b2a1, NVIDIA GeForce RTX 5090, 32607\n"
	)

	var calls []string
	runner := fakeCmdRunner{
		fn: func(_ context.Context, name string, args ...string) ([]byte, error) {
			calls = append(calls, name+" "+strings.Join(args, " "))
			if name == "nvidia-smi" {
				return []byte(winOut), nil
			}
			if name == "wsl.exe" && len(args) >= 4 && args[0] == "-d" && args[2] == "--" {
				switch args[1] {
				case "Ubuntu-24.04":
					return []byte(wslOut1), nil
				case "Debian":
					return encodeUTF16LEWithBOM(wslOut2), nil
				}
			}
			return nil, errors.New("unexpected command: " + name)
		},
	}

	disc := NewDiscoverer(WithCommandRunner(runner))
	res := disc.Discover(context.Background(), DiscoverOptions{
		HostID:     "workstation-alpha",
		WSLDistros: []string{"Ubuntu-24.04", "Debian"},
	})

	if res.DegradedMode || res.UIWarningFlag {
		t.Fatalf("expected non-degraded cross-host discovery, got %+v", res)
	}
	if len(res.GPUs) != 1 {
		t.Fatalf("expected 1 unified physical GPU, got %d: %+v", len(res.GPUs), res.GPUs)
	}

	g := res.GPUs[0]
	wantResID := "gpu:nvml:gpu-92b27fbc-268c-c3a6-b2de-ff15caf8b2a1"
	if g.Mapping.ResourceID != wantResID {
		t.Fatalf("ResourceID = %q, want %q", g.Mapping.ResourceID, wantResID)
	}
	if g.Mapping.CanonicalNVMLUUID != "GPU-92b27fbc-268c-c3a6-b2de-ff15caf8b2a1" {
		t.Fatalf("CanonicalNVMLUUID = %q", g.Mapping.CanonicalNVMLUUID)
	}
	if g.DeviceName != "NVIDIA GeForce RTX 5090" {
		t.Fatalf("DeviceName = %q", g.DeviceName)
	}
	if wantBytes := uint64(32607) * 1024 * 1024; g.VRAMBytes != wantBytes {
		t.Fatalf("VRAMBytes = %d, want %d", g.VRAMBytes, wantBytes)
	}
	if len(g.Mapping.ObservedDomains) != 2 ||
		g.Mapping.ObservedDomains[0] != broker.HostDomainWindows ||
		g.Mapping.ObservedDomains[1] != broker.HostDomainWSL2 {
		t.Fatalf("unexpected ObservedDomains: %v", g.Mapping.ObservedDomains)
	}

	winID, okWin := res.ResourceIDFor(broker.HostDomainWindows, "", 0)
	wslID1, okW1 := res.ResourceIDFor(broker.HostDomainWSL2, "Ubuntu-24.04", 0)
	wslID2, okW2 := res.ResourceIDFor(broker.HostDomainWSL2, "Debian", 0)
	if !okWin || !okW1 || !okW2 {
		t.Fatalf("expected all host bindings to resolve: win=%v w1=%v w2=%v", okWin, okW1, okW2)
	}
	if winID != wantResID || wslID1 != wantResID || wslID2 != wantResID {
		t.Fatalf("cross-host resource IDs must match: win=%q w1=%q w2=%q", winID, wslID1, wslID2)
	}
	if len(calls) != 3 {
		t.Fatalf("expected 3 probe calls, got %d: %v", len(calls), calls)
	}
}

func TestDiscoverMultiGPUReversedIndicesAcrossWindowsAndWSL2(t *testing.T) {
	const (
		uuidA = "GPU-11111111-2222-3333-4444-555555555555"
		uuidB = "GPU-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	)
	runner := fakeCmdRunner{
		fn: func(_ context.Context, name string, args ...string) ([]byte, error) {
			if name == "nvidia-smi" {
				return []byte(uuidA + ", RTX 5090, 32607\n" + uuidB + ", RTX 4090, 24564\n"), nil
			}
			// WSL2 enumerates GPUs in reverse order.
			return []byte(uuidB + ", RTX 4090, [N/A]\n" + uuidA + ", RTX 5090, 32607\n"), nil
		},
	}

	disc := NewDiscoverer(WithCommandRunner(runner))
	res := disc.Discover(context.Background(), DiscoverOptions{
		HostID:     "dual-gpu",
		WSLDistros: []string{"Ubuntu"},
	})
	if res.DegradedMode || len(res.GPUs) != 2 {
		t.Fatalf("expected 2 non-degraded GPUs, got %+v", res)
	}

	win0, _ := res.ResourceIDFor(broker.HostDomainWindows, "", 0)
	wsl1, _ := res.ResourceIDFor(broker.HostDomainWSL2, "Ubuntu", 1)
	if win0 != wsl1 {
		t.Fatalf("Windows GPU 0 and WSL2 GPU 1 share UUID A and must match: %q != %q", win0, wsl1)
	}
	win1, _ := res.ResourceIDFor(broker.HostDomainWindows, "", 1)
	wsl0, _ := res.ResourceIDFor(broker.HostDomainWSL2, "Ubuntu", 0)
	if win1 != wsl0 {
		t.Fatalf("Windows GPU 1 and WSL2 GPU 0 share UUID B and must match: %q != %q", win1, wsl0)
	}
	if win0 == win1 {
		t.Fatalf("distinct physical GPUs must have distinct resource IDs: %q", win0)
	}
}

func TestDiscoverDegradedFallbackPreventsCrossHostCollision(t *testing.T) {
	validCSV := "GPU-92b27fbc-268c-c3a6-b2de-ff15caf8b2a1, NVIDIA GeForce RTX 5090, 32607\n"

	cases := []struct {
		name   string
		winOut []byte
		winErr error
		wslOut []byte
		wslErr error
	}{
		{
			name:   "windows_ok_wsl2_command_error",
			winOut: []byte(validCSV),
			wslErr: errors.New("nvidia-smi: not found"),
		},
		{
			name:   "windows_ok_wsl2_empty_output",
			winOut: []byte(validCSV),
			wslOut: []byte("   \r\n"),
		},
		{
			name:   "windows_ok_wsl2_na_uuid",
			winOut: []byte(validCSV),
			wslOut: []byte("[N/A], NVIDIA GeForce RTX 5090, 32607\n"),
		},
		{
			name:   "windows_all_zero_uuid_wsl2_ok",
			winOut: []byte("GPU-00000000-0000-0000-0000-000000000000, RTX 5090, 32607\n"),
			wslOut: []byte(validCSV),
		},
		{
			name:   "windows_injection_uuid_wsl2_ok",
			winOut: []byte("../evil:gpu, RTX 5090, 32607\n"),
			wslOut: []byte(validCSV),
		},
		{
			name:   "both_hosts_unavailable",
			winErr: errors.New("nvml library not found"),
			wslErr: errors.New("wsl nvidia-smi failed"),
		},
		{
			name:   "partial_multi_gpu_bad_second_line",
			winOut: []byte(validCSV + "N/A, Broken GPU, 0\n"),
			wslOut: []byte(validCSV),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := fakeCmdRunner{
				fn: func(_ context.Context, name string, _ ...string) ([]byte, error) {
					if name == "nvidia-smi" {
						return tc.winOut, tc.winErr
					}
					return tc.wslOut, tc.wslErr
				},
			}
			disc := NewDiscoverer(WithCommandRunner(runner))
			res := disc.Discover(context.Background(), DiscoverOptions{
				HostID:     "box-1",
				WSLDistros: []string{"Ubuntu-24.04"},
			})

			if !res.DegradedMode {
				t.Fatalf("expected DegradedMode=true, got %+v", res)
			}
			if !res.UIWarningFlag || res.UIWarningCode != broker.UIWarningNVMLUnavailable ||
				res.UIWarningMessage == "" {
				t.Fatalf("expected explicit UI warning metadata, got %+v", res)
			}
			if len(res.GPUs) != 1 {
				t.Fatalf("expected exactly 1 shared host GPU slot, got %d", len(res.GPUs))
			}
			wantSlot := "gpu:host:box-1:shared-slot-0"
			if res.GPUs[0].Mapping.ResourceID != wantSlot {
				t.Fatalf("ResourceID = %q, want %q", res.GPUs[0].Mapping.ResourceID, wantSlot)
			}

			winID, okWin := res.ResourceIDFor(broker.HostDomainWindows, "", 0)
			wslID, okWSL := res.ResourceIDFor(broker.HostDomainWSL2, "Ubuntu-24.04", 0)
			if !okWin || !okWSL || winID != wantSlot || wslID != wantSlot {
				t.Fatalf("both hosts must resolve to single shared slot %q: win=(%q,%v) wsl=(%q,%v)",
					wantSlot, winID, okWin, wslID, okWSL)
			}
		})
	}
}

func TestAutoDiscoverRunningWSLDistrosUTF16(t *testing.T) {
	const uuid = "GPU-92b27fbc-268c-c3a6-b2de-ff15caf8b2a1"
	runner := fakeCmdRunner{
		fn: func(_ context.Context, name string, args ...string) ([]byte, error) {
			if name == "nvidia-smi" {
				return []byte(uuid + ", RTX 5090, 32607\n"), nil
			}
			if name == "wsl.exe" && len(args) == 3 &&
				args[0] == "--list" && args[1] == "--running" && args[2] == "--quiet" {
				return encodeUTF16LEWithBOM("Ubuntu-24.04\r\n\r\nArch\r\n"), nil
			}
			if name == "wsl.exe" && len(args) >= 4 && args[0] == "-d" {
				return []byte(uuid + ", RTX 5090, 32607\n"), nil
			}
			return nil, errors.New("unexpected call")
		},
	}

	disc := NewDiscoverer(WithCommandRunner(runner))
	res := disc.Discover(context.Background(), DiscoverOptions{
		AutoDiscoverWSLDistros: true,
	})
	if res.DegradedMode || len(res.GPUs) != 1 {
		t.Fatalf("expected 1 unified GPU from Windows + auto-discovered running WSL distros, got %+v", res)
	}
	if _, ok := res.ResourceIDFor(broker.HostDomainWSL2, "Arch", 0); !ok {
		t.Fatalf("expected Arch WSL distro binding in result: %+v", res.GPUs[0].Bindings)
	}
}

func TestValidateDistroNameRejectsUnsafeInputs(t *testing.T) {
	bad := []string{
		"",
		"   ",
		"-d",
		"--shutdown",
		"Ubuntu\x00",
		"Ubuntu\nrm",
		"Ubuntu\r",
		" Ubuntu",
		strings.Repeat("a", maxDistroNameLen+1),
	}
	for _, name := range bad {
		if err := ValidateDistroName(name); !errors.Is(err, ErrInvalidDistroName) {
			t.Errorf("ValidateDistroName(%q) = %v, want ErrInvalidDistroName", name, err)
		}
	}
	for _, good := range []string{"Ubuntu-24.04", "Debian", "docker-desktop", "Ubuntu 22.04"} {
		if err := ValidateDistroName(good); err != nil {
			t.Errorf("ValidateDistroName(%q) unexpected error: %v", good, err)
		}
	}
}

func TestDiscoverAndBrokerCrossHostMutualExclusion(t *testing.T) {
	const uuid = "GPU-92b27fbc-268c-c3a6-b2de-ff15caf8b2a1"
	runner := fakeCmdRunner{
		fn: func(_ context.Context, name string, _ ...string) ([]byte, error) {
			if name == "nvidia-smi" {
				return []byte(strings.ToUpper(uuid) + ", RTX 5090, 32607\n"), nil
			}
			return []byte(strings.ToLower(uuid) + ", RTX 5090, 32607\n"), nil
		},
	}

	res := NewDiscoverer(WithCommandRunner(runner)).Discover(context.Background(), DiscoverOptions{
		WSLDistros: []string{"Ubuntu-24.04"},
	})
	winResID, okWin := res.ResourceIDFor(broker.HostDomainWindows, "", 0)
	wslResID, okWSL := res.ResourceIDFor(broker.HostDomainWSL2, "Ubuntu-24.04", 0)
	if !okWin || !okWSL || winResID != wslResID {
		t.Fatalf("expected identical Windows/WSL2 resource_id, got %q vs %q", winResID, wslResID)
	}

	b, err := broker.NewBroker()
	if err != nil {
		t.Fatalf("NewBroker: %v", err)
	}
	ctx := context.Background()

	winLease, err := b.Acquire(ctx, broker.LeaseAcquireRequest{
		ResourceID:       winResID,
		RunID:            "run-win",
		JobID:            "job-win",
		HolderDomain:     broker.HostDomainWindows,
		HolderPID:        1001,
		ProcessStartTime: 11111,
		TTL:              time.Minute,
	})
	if err != nil {
		t.Fatalf("Windows acquire failed: %v", err)
	}

	wslDone := make(chan broker.GPULease, 1)
	wslErr := make(chan error, 1)
	go func() {
		l, aErr := b.Acquire(ctx, broker.LeaseAcquireRequest{
			ResourceID:       wslResID,
			RunID:            "run-wsl",
			JobID:            "job-wsl",
			HolderDomain:     broker.HostDomainWSL2,
			HolderPID:        2002,
			ProcessStartTime: 22222,
			TTL:              time.Minute,
		})
		if aErr != nil {
			wslErr <- aErr
			return
		}
		wslDone <- l
	}()

	select {
	case l := <-wslDone:
		t.Fatalf("WSL2 acquired same physical GPU while Windows still holds lease: %+v", l)
	case err := <-wslErr:
		t.Fatalf("unexpected WSL2 acquire error: %v", err)
	case <-time.After(40 * time.Millisecond):
	}

	if err := b.Release(ctx, broker.LeaseReleaseRequest{
		LeaseID:    winLease.LeaseID,
		FenceToken: winLease.FenceToken,
	}); err != nil {
		t.Fatalf("Windows release failed: %v", err)
	}

	select {
	case wslLease := <-wslDone:
		if wslLease.FenceToken <= winLease.FenceToken {
			t.Fatalf("expected strictly increasing fence token: win=%d wsl=%d",
				winLease.FenceToken, wslLease.FenceToken)
		}
		_ = b.Release(ctx, broker.LeaseReleaseRequest{
			LeaseID:    wslLease.LeaseID,
			FenceToken: wslLease.FenceToken,
		})
	case err := <-wslErr:
		t.Fatalf("WSL2 acquire failed after Windows release: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for WSL2 lease after Windows release")
	}
}

func TestReadOnlyLocalNvidiaSMIProbeWhenAvailable(t *testing.T) {
	if _, err := exec.LookPath("nvidia-smi"); err != nil {
		t.Skip("nvidia-smi not available on host; skipping read-only live probe")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	disc := NewDiscoverer(WithProbeTimeout(5 * time.Second))
	res := disc.Discover(ctx, DiscoverOptions{
		HostID: "local-host-probe",
	})

	if len(res.GPUs) == 0 {
		t.Fatalf("expected at least 1 GPU or degraded host slot, got %+v", res)
	}
	if res.DegradedMode {
		if !res.UIWarningFlag || res.UIWarningCode != broker.UIWarningNVMLUnavailable {
			t.Fatalf("degraded live probe missing UI warning: %+v", res)
		}
		t.Logf("live nvidia-smi degraded cleanly: reasons=%v resource=%s",
			res.DegradedReasons, res.GPUs[0].Mapping.ResourceID)
		return
	}

	for _, g := range res.GPUs {
		if !broker.IsValidNVMLUUID(g.Mapping.CanonicalNVMLUUID) {
			t.Errorf("invalid parsed NVML UUID from live nvidia-smi: %+v", g)
		}
		if !strings.HasPrefix(g.Mapping.ResourceID, broker.NVMLResourcePrefix) {
			t.Errorf("unexpected resource_id prefix: %q", g.Mapping.ResourceID)
		}
		t.Logf("live GPU discovered: resource_id=%s uuid=%s name=%q vram_mib=%d",
			g.Mapping.ResourceID, g.Mapping.CanonicalNVMLUUID, g.DeviceName, g.VRAMBytes/bytesPerMiB)
	}
}
