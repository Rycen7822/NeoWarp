package livestream

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/platform/procutil"
)

const gpuStatsTimeout = 2 * time.Second

var nvidiaSMIArgs = []string{
	"--query-gpu=index,name,utilization.gpu,utilization.memory,memory.used,memory.total,temperature.gpu,power.draw",
	"--format=csv,noheader,nounits",
}

func (r *Registry) executeGPUStats(ctx context.Context, args map[string]any, policy Policy) (any, error) {
	distro, err := argString(args, "distro", false)
	if err != nil {
		return nil, err
	}
	distro = strings.TrimSpace(distro)
	if distro != "" {
		if !isValidWSLDistroName(distro) {
			return nil, fmt.Errorf("livestream: invalid wsl distro name %q", distro)
		}
		if r.isWSLRunning == nil || !r.isWSLRunning(ctx, distro) {
			return nil, fmt.Errorf("%w: %q", ErrWSLDistroStopped, distro)
		}
	}

	var out []byte
	if distro != "" {
		cmdArgs := append([]string{"nvidia-smi"}, nvidiaSMIArgs...)
		out, err = r.wslExec(ctx, distro, cmdArgs...)
	} else {
		out, err = runLocalNvidiaSMI(ctx)
	}
	if err != nil {
		return nil, fmt.Errorf("livestream: gpu.stats: %w", err)
	}

	gpus := parseNvidiaSMICSV(out)
	now := r.now()
	latest := map[string]any{}
	if len(gpus) > 0 {
		latest = gpus[0]
	}
	res := map[string]any{
		"status":     "live",
		"distro":     distro,
		"gpu_count":  float64(len(gpus)),
		"gpus":       gpus,
		"latest":     latest,
		"updated_at": now.Format("15:04:05"),
	}
	r.recordGPUSeries(res, distro, gpus, now, policy.DefaultMaxPoints)
	return res, nil
}

func runLocalNvidiaSMI(ctx context.Context) ([]byte, error) {
	runCtx, cancel := context.WithTimeout(ctx, gpuStatsTimeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "nvidia-smi", nvidiaSMIArgs...)
	procutil.HideWindow(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("%w (%s)", err, msg)
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}

func parseNvidiaSMICSV(raw []byte) []map[string]any {
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	out := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		parts := strings.Split(trimmed, ",")
		if len(parts) < 8 {
			continue
		}
		out = append(out, map[string]any{
			"index":        parseCSVFloat(parts[0]),
			"name":         strings.TrimSpace(parts[1]),
			"gpu_util_pct": parseCSVFloat(parts[2]),
			"mem_util_pct": parseCSVFloat(parts[3]),
			"mem_used_mb":  parseCSVFloat(parts[4]),
			"mem_total_mb": parseCSVFloat(parts[5]),
			"temp_c":       parseCSVFloat(parts[6]),
			"power_w":      parseCSVFloat(parts[7]),
		})
	}
	return out
}

func parseCSVFloat(raw string) float64 {
	s := strings.TrimSpace(raw)
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return v
}

func (r *Registry) recordGPUSeries(
	res map[string]any,
	distro string,
	gpus []map[string]any,
	now time.Time,
	maxPoints int,
) {
	if len(gpus) == 0 {
		return
	}
	key := "gpu\x00" + distro
	entry, err := r.getOrCreateEntry(key, func() (*cachedEntry, error) {
		return &cachedEntry{httpSeries: newSeriesBuffer("__ts", nil, "", nil)}, nil
	})
	if err != nil {
		return
	}
	point := map[string]any{
		"__ts":         now.Format("15:04:05"),
		"gpu_util_pct": gpus[0]["gpu_util_pct"],
		"mem_used_mb":  gpus[0]["mem_used_mb"],
		"temp_c":       gpus[0]["temp_c"],
		"power_w":      gpus[0]["power_w"],
	}
	entry.mu.Lock()
	entry.httpSeries.AddPoint(point, now)
	snap := entry.httpSeries.Snapshot("live", "gpu", now, maxPoints, 0)
	entry.mu.Unlock()
	res["labels"] = snap["labels"]
	res["columns"] = snap["columns"]
}
