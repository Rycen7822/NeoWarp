// Package gpu implements cross-host Windows and WSL2 NVIDIA GPU UUID discovery
// via nvidia-smi/NVML probing, unifying identical physical GPUs onto one
// canonical broker resource_id with explicit single-slot degraded fallback.
package gpu

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/Rycen7822/NeoWarp/internal/procutil"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/broker"
)

const (
	defaultNvidiaSMI    = "nvidia-smi"
	defaultWSLExe       = "wsl.exe"
	defaultProbeTimeout = 10 * time.Second
	maxProbeOutputBytes = 1 << 20
	maxDistroNameLen    = 128
	bytesPerMiB         = 1024 * 1024
)

var nvidiaSMIQueryArgs = []string{
	"--query-gpu=uuid,name,memory.total",
	"--format=csv,noheader,nounits",
}

// Sentinel errors returned by GPU discovery helpers.
var (
	ErrInvalidDistroName = errors.New("gpu: invalid wsl distro name")
	ErrEmptyProbeOutput  = errors.New("gpu: nvidia-smi returned empty output")
	ErrOutputTooLarge    = errors.New("gpu: probe command output exceeded limit")
)

// CommandRunner executes a read-only external probe command and returns stdout.
type CommandRunner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

type limitedBuffer struct {
	buf      bytes.Buffer
	limit    int
	overflow bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > b.limit {
		remaining := b.limit - b.buf.Len()
		if remaining > 0 {
			_, _ = b.buf.Write(p[:remaining])
		}
		b.overflow = true
		return len(p), nil
	}
	return b.buf.Write(p)
}

type execCommandRunner struct {
	timeout time.Duration
}

func (r execCommandRunner) Run(
	ctx context.Context,
	name string,
	args ...string,
) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		timeout := r.timeout
		if timeout <= 0 {
			timeout = defaultProbeTimeout
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	cmd := exec.CommandContext(ctx, name, args...)
	procutil.HideWindow(cmd)
	if isWSLExecutable(name) {
		cmd.Env = append(os.Environ(), "WSL_UTF8=1")
	}
	stdout := &limitedBuffer{limit: maxProbeOutputBytes}
	stderr := &limitedBuffer{limit: maxProbeOutputBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	if err := cmd.Run(); err != nil {
		errText := strings.TrimSpace(DecodeCommandOutput(stderr.buf.Bytes()))
		if errText != "" {
			return nil, fmt.Errorf("%s %s: %w (%s)", name, strings.Join(args, " "), err, errText)
		}
		return nil, fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	if stdout.overflow {
		return nil, fmt.Errorf("%s: %w", name, ErrOutputTooLarge)
	}
	return stdout.buf.Bytes(), nil
}

// Option configures a Discoverer.
type Option func(*Discoverer)

// WithCommandRunner injects a deterministic CommandRunner for testing.
func WithCommandRunner(runner CommandRunner) Option {
	return func(d *Discoverer) {
		if runner != nil {
			d.cmd = runner
		}
	}
}

// WithNvidiaSMIPath overrides the host nvidia-smi executable path.
func WithNvidiaSMIPath(path string) Option {
	return func(d *Discoverer) {
		if strings.TrimSpace(path) != "" {
			d.nvidiaSMI = strings.TrimSpace(path)
		}
	}
}

// WithWSLExePath overrides the Windows wsl.exe executable path.
func WithWSLExePath(path string) Option {
	return func(d *Discoverer) {
		if strings.TrimSpace(path) != "" {
			d.wslExe = strings.TrimSpace(path)
		}
	}
}

// WithWSLNvidiaSMIPath overrides the nvidia-smi command run inside WSL2.
func WithWSLNvidiaSMIPath(path string) Option {
	return func(d *Discoverer) {
		if strings.TrimSpace(path) != "" {
			d.wslNvidiaSMI = strings.TrimSpace(path)
		}
	}
}

// WithProbeTimeout overrides the default per-command timeout when ctx lacks one.
func WithProbeTimeout(timeout time.Duration) Option {
	return func(d *Discoverer) {
		if timeout > 0 {
			d.probeTimeout = timeout
		}
	}
}

// Discoverer probes Windows and WSL2 hosts for NVIDIA GPUs via nvidia-smi/NVML
// and maps identical physical UUIDs onto a single canonical broker resource_id.
type Discoverer struct {
	cmd          CommandRunner
	nvidiaSMI    string
	wslExe       string
	wslNvidiaSMI string
	probeTimeout time.Duration
}

// NewDiscoverer creates a Discoverer with optional command runner overrides.
func NewDiscoverer(opts ...Option) *Discoverer {
	d := &Discoverer{
		nvidiaSMI:    defaultNvidiaSMI,
		wslExe:       defaultWSLExe,
		wslNvidiaSMI: defaultNvidiaSMI,
		probeTimeout: defaultProbeTimeout,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(d)
		}
	}
	if d.cmd == nil {
		d.cmd = execCommandRunner{timeout: d.probeTimeout}
	}
	return d
}

// DiscoverOptions controls which host domains are probed during Discover.
type DiscoverOptions struct {
	// HostID identifies the shared physical workstation across Windows and WSL2.
	// Empty defaults to broker.DefaultLocalHostID.
	HostID string
	// SkipWindows skips probing Windows nvidia-smi directly.
	SkipWindows bool
	// WSLDistros explicitly lists WSL2 distros to probe via wsl.exe -d <distro>.
	WSLDistros []string
	// AutoDiscoverWSLDistros queries `wsl.exe --list --running --quiet` (never
	// starting stopped distros) and probes all currently running distros.
	AutoDiscoverWSLDistros bool
}

// HostDeviceBinding links a unified GPU resource back to one host-specific
// device index and optional WSL distro name.
type HostDeviceBinding struct {
	HostDomain  broker.HostDomain `json:"host_domain"`
	Distro      string            `json:"distro,omitempty"`
	DeviceIndex int               `json:"device_index"`
	DeviceName  string            `json:"device_name,omitempty"`
	VRAMBytes   uint64            `json:"vram_bytes,omitempty"`
}

// DiscoveredGPU describes one canonical physical GPU resource (or the single
// degraded host-level shared GPU slot) unified across Windows and WSL2.
type DiscoveredGPU struct {
	Mapping    broker.GPUResourceMapping `json:"mapping"`
	DeviceName string                    `json:"device_name,omitempty"`
	VRAMBytes  uint64                    `json:"vram_bytes,omitempty"`
	Bindings   []HostDeviceBinding       `json:"bindings,omitempty"`
}

// DiscoveryResult captures the unified cross-host GPU mapping and any degraded
// fallback warning flags.
type DiscoveryResult struct {
	HostID           string                       `json:"host_id"`
	GPUs             []DiscoveredGPU              `json:"gpus"`
	DegradedMode     bool                         `json:"degraded_mode"`
	UIWarningFlag    bool                         `json:"ui_warning_flag"`
	UIWarningCode    string                       `json:"ui_warning_code,omitempty"`
	UIWarningMessage string                       `json:"ui_warning_message,omitempty"`
	DegradedReasons  []string                     `json:"degraded_reasons,omitempty"`
	Observations     []broker.GPUProbeObservation `json:"observations,omitempty"`
}

// ResourceIDFor resolves a host domain, optional WSL distro, and device index
// to its canonical scheduler resource_id. In DegradedMode every host resolves
// to the single shared host slot to prevent cross-host GPU collisions.
func (r DiscoveryResult) ResourceIDFor(
	domain broker.HostDomain,
	distro string,
	deviceIndex int,
) (string, bool) {
	if r.DegradedMode {
		if len(r.GPUs) > 0 {
			return r.GPUs[0].Mapping.ResourceID, true
		}
		return "", false
	}
	for _, g := range r.GPUs {
		for _, b := range g.Bindings {
			if b.HostDomain != domain || b.DeviceIndex != deviceIndex {
				continue
			}
			if domain == broker.HostDomainWSL2 && !strings.EqualFold(b.Distro, distro) {
				continue
			}
			return g.Mapping.ResourceID, true
		}
	}
	return "", false
}

// MappingByResourceID looks up a GPUResourceMapping by canonical resource_id.
func (r DiscoveryResult) MappingByResourceID(
	resourceID string,
) (broker.GPUResourceMapping, bool) {
	target := strings.TrimSpace(resourceID)
	for _, g := range r.GPUs {
		if g.Mapping.ResourceID == target {
			return g.Mapping, true
		}
	}
	return broker.GPUResourceMapping{}, false
}

// AllMappings returns all canonical GPUResourceMappings in deterministic order.
func (r DiscoveryResult) AllMappings() []broker.GPUResourceMapping {
	out := make([]broker.GPUResourceMapping, len(r.GPUs))
	for i, g := range r.GPUs {
		out[i] = g.Mapping
	}
	return out
}

// ProbeWindows probes the Windows host via `nvidia-smi --query-gpu=...`.
func (d *Discoverer) ProbeWindows(
	ctx context.Context,
	hostID string,
) ([]broker.GPUProbeObservation, error) {
	raw, err := d.cmd.Run(ctx, d.nvidiaSMI, nvidiaSMIQueryArgs...)
	if err != nil {
		return nil, err
	}
	obs, ok := ParseNvidiaSMICSV(raw, broker.HostDomainWindows, hostID, "")
	if len(obs) == 0 {
		return nil, ErrEmptyProbeOutput
	}
	if !ok {
		return obs, errors.New("gpu: windows nvidia-smi returned unavailable or invalid NVML UUID")
	}
	return obs, nil
}

// ProbeWSL2 probes one WSL2 distro via
// `wsl.exe -d <distro> -- nvidia-smi --query-gpu=...`.
func (d *Discoverer) ProbeWSL2(
	ctx context.Context,
	hostID, distro string,
) ([]broker.GPUProbeObservation, error) {
	if err := ValidateDistroName(distro); err != nil {
		return nil, err
	}
	args := make([]string, 0, 4+len(nvidiaSMIQueryArgs))
	args = append(args, "-d", distro, "--", d.wslNvidiaSMI)
	args = append(args, nvidiaSMIQueryArgs...)
	raw, err := d.cmd.Run(ctx, d.wslExe, args...)
	if err != nil {
		return nil, err
	}
	obs, ok := ParseNvidiaSMICSV(raw, broker.HostDomainWSL2, hostID, distro)
	if len(obs) == 0 {
		return nil, ErrEmptyProbeOutput
	}
	if !ok {
		return obs, fmt.Errorf(
			"gpu: wsl2 distro %q nvidia-smi returned unavailable or invalid NVML UUID",
			distro,
		)
	}
	return obs, nil
}

// ListRunningWSLDistros queries `wsl.exe --list --running --quiet` without
// starting any stopped distribution.
func (d *Discoverer) ListRunningWSLDistros(ctx context.Context) ([]string, error) {
	raw, err := d.cmd.Run(ctx, d.wslExe, "--list", "--running", "--quiet")
	if err != nil {
		return nil, err
	}
	text := strings.ReplaceAll(DecodeCommandOutput(raw), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	var distros []string
	seen := make(map[string]struct{})
	for _, line := range lines {
		name := strings.TrimSpace(line)
		if name == "" || ValidateDistroName(name) != nil {
			continue
		}
		key := strings.ToLower(name)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		distros = append(distros, name)
	}
	return distros, nil
}

// Discover probes Windows and configured/running WSL2 distros and unifies
// observations into a canonical DiscoveryResult. If NVML UUID is unavailable,
// empty, or unparseable on ANY probed host, Discover explicitly degrades the
// entire host to a single shared GPU slot with DegradedMode=true and UIWarning
// metadata so Windows and WSL2 jobs cannot collide on the same physical GPU.
func (d *Discoverer) Discover(ctx context.Context, opts DiscoverOptions) DiscoveryResult {
	var observations []broker.GPUProbeObservation
	var reasons []string

	if !opts.SkipWindows {
		winObs, err := d.ProbeWindows(ctx, opts.HostID)
		if len(winObs) > 0 {
			observations = append(observations, winObs...)
		} else if err != nil {
			observations = append(observations, broker.GPUProbeObservation{
				HostID:     opts.HostID,
				HostDomain: broker.HostDomainWindows,
				ProbeError: err.Error(),
			})
		}
		if err != nil {
			reasons = append(reasons, fmt.Sprintf("windows: %v", err))
		}
	}

	distros := collectUniqueDistros(opts.WSLDistros)
	if opts.AutoDiscoverWSLDistros {
		running, err := d.ListRunningWSLDistros(ctx)
		if err != nil {
			reasons = append(reasons, fmt.Sprintf("wsl2-list: %v", err))
			observations = append(observations, broker.GPUProbeObservation{
				HostID:     opts.HostID,
				HostDomain: broker.HostDomainWSL2,
				ProbeError: err.Error(),
			})
		} else {
			distros = mergeUniqueDistros(distros, running)
		}
	}

	for _, distro := range distros {
		wslObs, err := d.ProbeWSL2(ctx, opts.HostID, distro)
		if len(wslObs) > 0 {
			observations = append(observations, wslObs...)
		} else if err != nil {
			observations = append(observations, broker.GPUProbeObservation{
				HostID:     opts.HostID,
				HostDomain: broker.HostDomainWSL2,
				Distro:     distro,
				ProbeError: err.Error(),
			})
		}
		if err != nil {
			reasons = append(reasons, fmt.Sprintf("wsl2(%s): %v", distro, err))
		}
	}

	return MergeObservations(opts.HostID, observations, reasons)
}

// MergeObservations unifies cross-host GPU probe observations into canonical
// broker resource mappings. If observations is empty or ANY observation
// degrades (missing/invalid UUID or probe error), the entire host degrades to
// one shared host-level GPU slot to prevent cross-host collisions.
func MergeObservations(
	hostID string,
	observations []broker.GPUProbeObservation,
	reasons []string,
) DiscoveryResult {
	degraded := len(observations) == 0
	var allDomains []broker.HostDomain
	var allBindings []HostDeviceBinding
	var degradedReasons []string
	degradedReasons = append(degradedReasons, reasons...)

	type bucket struct {
		mapping    broker.GPUResourceMapping
		deviceName string
		vramBytes  uint64
		domains    []broker.HostDomain
		bindings   []HostDeviceBinding
	}
	byResource := make(map[string]*bucket)
	resolvedHostID := ""

	for _, obs := range observations {
		if obs.HostID == "" && hostID != "" {
			obs.HostID = hostID
		}
		mapping := broker.MapGPUResource(obs)
		if resolvedHostID == "" {
			resolvedHostID = mapping.HostID
		}
		if obs.HostDomain.Valid() {
			allDomains = appendUniqueDomain(allDomains, obs.HostDomain)
		}
		binding := HostDeviceBinding{
			HostDomain:  obs.HostDomain,
			Distro:      obs.Distro,
			DeviceIndex: obs.DeviceIndex,
			DeviceName:  obs.DeviceName,
			VRAMBytes:   obs.VRAMBytes,
		}
		allBindings = append(allBindings, binding)

		if mapping.DegradedMode {
			degraded = true
			if strings.TrimSpace(obs.ProbeError) != "" && len(reasons) == 0 {
				degradedReasons = append(degradedReasons, obs.ProbeError)
			} else if len(reasons) == 0 {
				degradedReasons = append(
					degradedReasons,
					fmt.Sprintf("%s: invalid or empty NVML UUID %q", obs.HostDomain, obs.NVMLUUID),
				)
			}
			continue
		}

		b, exists := byResource[mapping.ResourceID]
		if !exists {
			b = &bucket{
				mapping:    mapping,
				deviceName: obs.DeviceName,
				vramBytes:  obs.VRAMBytes,
			}
			byResource[mapping.ResourceID] = b
		}
		if obs.HostDomain.Valid() {
			b.domains = appendUniqueDomain(b.domains, obs.HostDomain)
		}
		if b.deviceName == "" && obs.DeviceName != "" {
			b.deviceName = obs.DeviceName
		}
		if obs.VRAMBytes > b.vramBytes {
			b.vramBytes = obs.VRAMBytes
		}
		b.bindings = append(b.bindings, binding)
	}

	if degraded {
		fallbackHost := resolvedHostID
		if fallbackHost == "" {
			fallbackHost = hostID
		}
		fallback := broker.MapGPUResource(broker.GPUProbeObservation{
			HostID:     fallbackHost,
			ProbeError: "nvml_uuid_unavailable",
		})
		sortDomains(allDomains)
		fallback.ObservedDomains = allDomains
		if len(degradedReasons) == 0 {
			degradedReasons = []string{"no valid NVML GPU observations available"}
		}
		return DiscoveryResult{
			HostID:           fallback.HostID,
			DegradedMode:     true,
			UIWarningFlag:    fallback.UIWarningFlag,
			UIWarningCode:    fallback.UIWarningCode,
			UIWarningMessage: fallback.UIWarningMessage,
			DegradedReasons:  degradedReasons,
			Observations:     cloneObservations(observations),
			GPUs: []DiscoveredGPU{
				{
					Mapping:  fallback,
					Bindings: allBindings,
				},
			},
		}
	}

	gpus := make([]DiscoveredGPU, 0, len(byResource))
	for _, b := range byResource {
		sortDomains(b.domains)
		b.mapping.ObservedDomains = b.domains
		gpus = append(gpus, DiscoveredGPU{
			Mapping:    b.mapping,
			DeviceName: b.deviceName,
			VRAMBytes:  b.vramBytes,
			Bindings:   b.bindings,
		})
	}
	slices.SortFunc(gpus, func(a, c DiscoveredGPU) int {
		return strings.Compare(a.Mapping.ResourceID, c.Mapping.ResourceID)
	})
	if resolvedHostID == "" {
		resolvedHostID = broker.DefaultLocalHostID
	}
	return DiscoveryResult{
		HostID:       resolvedHostID,
		GPUs:         gpus,
		DegradedMode: false,
		Observations: cloneObservations(observations),
	}
}

// ParseNvidiaSMICSV parses the output of
// `nvidia-smi --query-gpu=uuid,name,memory.total --format=csv,noheader,nounits`.
// The boolean return is true only when at least one row was parsed AND every
// row carried a valid NVML GPU or MIG UUID.
func ParseNvidiaSMICSV(
	raw []byte,
	domain broker.HostDomain,
	hostID, distro string,
) ([]broker.GPUProbeObservation, bool) {
	text := strings.ReplaceAll(DecodeCommandOutput(raw), "\r\n", "\n")
	lines := strings.Split(text, "\n")

	var out []broker.GPUProbeObservation
	allValid := true
	idx := 0
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		uuidRaw, name, vram := splitNvidiaSMIRow(trimmed)
		obs := broker.GPUProbeObservation{
			HostID:      hostID,
			HostDomain:  domain,
			Distro:      distro,
			DeviceIndex: idx,
			DeviceName:  name,
			VRAMBytes:   vram,
		}
		if canonical, ok := broker.NormalizeNVMLUUID(uuidRaw); ok {
			obs.NVMLUUID = canonical
		} else {
			obs.NVMLUUID = uuidRaw
			obs.ProbeError = fmt.Sprintf("unparseable NVML UUID %q", uuidRaw)
			allValid = false
		}
		out = append(out, obs)
		idx++
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, allValid
}

// ValidateDistroName rejects empty, flag-like, control-character, or overly
// long WSL distribution names before passing them to wsl.exe.
func ValidateDistroName(distro string) error {
	trimmed := strings.TrimSpace(distro)
	if trimmed == "" || trimmed != distro || len(distro) > maxDistroNameLen {
		return ErrInvalidDistroName
	}
	if strings.HasPrefix(distro, "-") {
		return ErrInvalidDistroName
	}
	if strings.ContainsAny(distro, "\x00\r\n\t") {
		return ErrInvalidDistroName
	}
	for i := 0; i < len(distro); i++ {
		if distro[i] < 0x20 || distro[i] == 0x7f {
			return ErrInvalidDistroName
		}
	}
	return nil
}

// DecodeCommandOutput decodes UTF-16LE (with or without BOM) or UTF-8 (with or
// without BOM) bytes emitted by Windows or wsl.exe commands.
func DecodeCommandOutput(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	if len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE {
		return decodeUTF16LE(raw[2:])
	}
	if len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF {
		return string(raw[3:])
	}
	if looksLikeUTF16LE(raw) {
		return decodeUTF16LE(raw)
	}
	return string(raw)
}

func splitNvidiaSMIRow(line string) (uuidRaw, deviceName string, vramBytes uint64) {
	parts := strings.Split(line, ",")
	if len(parts) == 0 {
		return "", "", 0
	}
	uuidRaw = strings.TrimSpace(parts[0])
	switch {
	case len(parts) >= 3:
		deviceName = strings.TrimSpace(strings.Join(parts[1:len(parts)-1], ","))
		vramBytes = parseMiBToBytes(parts[len(parts)-1])
	case len(parts) == 2:
		deviceName = strings.TrimSpace(parts[1])
	}
	return uuidRaw, deviceName, vramBytes
}

func parseMiBToBytes(raw string) uint64 {
	s := strings.TrimSpace(raw)
	if s == "" || strings.HasPrefix(s, "[") || strings.EqualFold(s, "N/A") {
		return 0
	}
	if mib, err := strconv.ParseUint(s, 10, 64); err == nil {
		if mib > math.MaxUint64/bytesPerMiB {
			return 0
		}
		return mib * bytesPerMiB
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 {
		return 0
	}
	mib := uint64(math.Round(f))
	if mib > math.MaxUint64/bytesPerMiB {
		return 0
	}
	return mib * bytesPerMiB
}

func isWSLExecutable(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	return lower == "wsl" || lower == "wsl.exe" ||
		strings.HasSuffix(lower, `\wsl.exe`) || strings.HasSuffix(lower, "/wsl.exe")
}

func looksLikeUTF16LE(raw []byte) bool {
	if len(raw) < 2 || len(raw)%2 != 0 {
		return false
	}
	n := len(raw)
	if n > 64 {
		n = 64
	}
	oddZero := 0
	evenZero := 0
	pairs := n / 2
	for i := 0; i < n; i += 2 {
		if raw[i] == 0 {
			evenZero++
		}
		if raw[i+1] == 0 {
			oddZero++
		}
	}
	return oddZero > pairs/2 && evenZero == 0
}

func decodeUTF16LE(raw []byte) string {
	n := len(raw) / 2
	u16 := make([]uint16, 0, n)
	for i := 0; i+1 < len(raw); i += 2 {
		v := binary.LittleEndian.Uint16(raw[i : i+2])
		if v == 0 {
			continue
		}
		u16 = append(u16, v)
	}
	return string(utf16.Decode(u16))
}

func collectUniqueDistros(in []string) []string {
	var out []string
	seen := make(map[string]struct{}, len(in))
	for _, d := range in {
		key := strings.ToLower(d)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, d)
	}
	return out
}

func mergeUniqueDistros(base, extra []string) []string {
	out := append([]string(nil), base...)
	seen := make(map[string]struct{}, len(base))
	for _, d := range base {
		seen[strings.ToLower(d)] = struct{}{}
	}
	for _, d := range extra {
		key := strings.ToLower(d)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, d)
	}
	return out
}

func appendUniqueDomain(domains []broker.HostDomain, d broker.HostDomain) []broker.HostDomain {
	if slices.Contains(domains, d) {
		return domains
	}
	return append(domains, d)
}

func sortDomains(domains []broker.HostDomain) {
	order := map[broker.HostDomain]int{
		broker.HostDomainWindows: 0,
		broker.HostDomainWSL2:    1,
		broker.HostDomainLinux:   2,
		broker.HostDomainDarwin:  3,
		broker.HostDomainRemote:  4,
	}
	slices.SortFunc(domains, func(a, b broker.HostDomain) int {
		oa, okA := order[a]
		ob, okB := order[b]
		if okA && okB && oa != ob {
			return oa - ob
		}
		return strings.Compare(string(a), string(b))
	})
}

func cloneObservations(in []broker.GPUProbeObservation) []broker.GPUProbeObservation {
	if len(in) == 0 {
		return nil
	}
	out := make([]broker.GPUProbeObservation, len(in))
	copy(out, in)
	return out
}
