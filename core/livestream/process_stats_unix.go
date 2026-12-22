//go:build !windows

package livestream

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const linuxClockTicksPerSec = 100.0

func collectProcessTree(
	ctx context.Context,
	pid int,
	name string,
	includeChildren bool,
	_ time.Time,
) (rawProcessSample, []rawProcessSample, bool) {
	var all []rawProcessSample
	if runtime.GOOS == "linux" {
		if pid > 0 && !includeChildren {
			if s, ok := readLinuxProcSample(pid, readLinuxSystemUptime()); ok {
				return s, nil, true
			}
			return rawProcessSample{}, nil, false
		}
		all = snapshotLinuxProcesses()
	} else {
		all = snapshotPSProcesses(ctx)
	}

	byPID := make(map[int]rawProcessSample, len(all))
	ppidMap := make(map[int][]int, len(all))
	for _, s := range all {
		byPID[s.pid] = s
		ppidMap[s.ppid] = append(ppidMap[s.ppid], s.pid)
	}

	targetPID := pid
	if targetPID <= 0 {
		resolved, ok := selectProcessByName(all, name)
		if !ok {
			return rawProcessSample{}, nil, false
		}
		targetPID = resolved
	}

	target, ok := byPID[targetPID]
	if !ok {
		return rawProcessSample{}, nil, false
	}
	if !includeChildren {
		return target, nil, true
	}

	descPIDs := collectDescendantPIDs(targetPID, ppidMap)
	children := make([]rawProcessSample, 0, len(descPIDs))
	for _, cpid := range descPIDs {
		if ch, exists := byPID[cpid]; exists {
			children = append(children, ch)
		}
	}
	return target, children, true
}

func snapshotLinuxProcesses() []rawProcessSample {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	sysUptime := readLinuxSystemUptime()
	out := make([]rawProcessSample, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		if s, ok := readLinuxProcSample(pid, sysUptime); ok {
			out = append(out, s)
		}
	}
	return out
}

func readLinuxSystemUptime() float64 {
	raw, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(fields[0], 64)
	return v
}

func readLinuxProcSample(pid int, sysUptime float64) (rawProcessSample, bool) {
	pidStr := strconv.Itoa(pid)
	raw, err := os.ReadFile("/proc/" + pidStr + "/stat")
	if err != nil {
		return rawProcessSample{}, false
	}
	text := string(raw)
	openIdx := strings.IndexByte(text, '(')
	closeIdx := strings.LastIndexByte(text, ')')
	if openIdx < 0 || closeIdx <= openIdx || closeIdx+2 >= len(text) {
		return rawProcessSample{}, false
	}
	comm := text[openIdx+1 : closeIdx]
	fields := strings.Fields(text[closeIdx+2:])
	if len(fields) < 22 {
		return rawProcessSample{}, false
	}
	ppid, _ := strconv.Atoi(fields[1])
	utime, _ := strconv.ParseUint(fields[11], 10, 64)
	stime, _ := strconv.ParseUint(fields[12], 10, 64)
	startTicks, _ := strconv.ParseUint(fields[19], 10, 64)
	rssPages, _ := strconv.ParseInt(fields[21], 10, 64)

	pageSize := float64(os.Getpagesize())
	rssMB := (float64(rssPages) * pageSize) / (1024 * 1024)
	if rssMB < 0 {
		rssMB = 0
	}
	privMB := readLinuxPrivateMB(pidStr, pageSize)
	cpuTime := time.Duration(float64(utime+stime) / linuxClockTicksPerSec * float64(time.Second))
	uptime := sysUptime - float64(startTicks)/linuxClockTicksPerSec
	if uptime < 0 {
		uptime = 0
	}

	return rawProcessSample{
		pid:           pid,
		ppid:          ppid,
		name:          comm,
		cpuTime:       cpuTime,
		rssMB:         rssMB,
		privateMB:     privMB,
		uptimeSeconds: uptime,
	}, true
}

func readLinuxPrivateMB(pidStr string, pageSize float64) float64 {
	raw, err := os.ReadFile("/proc/" + pidStr + "/statm")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(raw))
	if len(fields) < 3 {
		return 0
	}
	resident, err1 := strconv.ParseInt(fields[1], 10, 64)
	shared, err2 := strconv.ParseInt(fields[2], 10, 64)
	if err1 != nil || err2 != nil || resident <= shared {
		return 0
	}
	return (float64(resident-shared) * pageSize) / (1024 * 1024)
}

func snapshotPSProcesses(ctx context.Context) []rawProcessSample {
	runCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	cmd := exec.CommandContext(runCtx, "ps", "-axo", "pid=,ppid=,rss=,etime=,cputime=,comm=")
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return nil
	}

	lines := strings.Split(stdout.String(), "\n")
	out := make([]rawProcessSample, 0, len(lines))
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 6 {
			continue
		}
		pid, err1 := strconv.Atoi(fields[0])
		ppid, err2 := strconv.Atoi(fields[1])
		rssKB, err3 := strconv.ParseFloat(fields[2], 64)
		if err1 != nil || err2 != nil || err3 != nil || pid <= 0 {
			continue
		}
		etimeSec := parsePSTimeSeconds(fields[3])
		cpuSec := parsePSTimeSeconds(fields[4])
		comm := filepath.Base(strings.Join(fields[5:], " "))
		out = append(out, rawProcessSample{
			pid:           pid,
			ppid:          ppid,
			name:          comm,
			cpuTime:       time.Duration(cpuSec * float64(time.Second)),
			rssMB:         rssKB / 1024.0,
			privateMB:     0,
			uptimeSeconds: etimeSec,
		})
	}
	return out
}

func parsePSTimeSeconds(raw string) float64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	days := 0.0
	if dash := strings.IndexByte(s, '-'); dash >= 0 {
		if d, err := strconv.ParseFloat(s[:dash], 64); err == nil {
			days = d
		}
		s = s[dash+1:]
	}
	parts := strings.Split(s, ":")
	switch len(parts) {
	case 2:
		m, _ := strconv.ParseFloat(parts[0], 64)
		sec, _ := strconv.ParseFloat(parts[1], 64)
		return days*86400 + m*60 + sec
	case 3:
		h, _ := strconv.ParseFloat(parts[0], 64)
		m, _ := strconv.ParseFloat(parts[1], 64)
		sec, _ := strconv.ParseFloat(parts[2], 64)
		return days*86400 + h*3600 + m*60 + sec
	default:
		sec, _ := strconv.ParseFloat(s, 64)
		return days*86400 + sec
	}
}
