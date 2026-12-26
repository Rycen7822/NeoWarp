package ipc

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/platform/procutil"
)

const activeHostsRelDir = "active-hosts"

type HostLease struct {
	PID             int    `json:"pid"`
	Role            string `json:"role"`
	Version         string `json:"version,omitempty"`
	BinaryHash      string `json:"binary_hash,omitempty"`
	ProtocolVersion int    `json:"protocol_version,omitempty"`
	EndpointKind    string `json:"endpoint_kind,omitempty"`
	EndpointAddress string `json:"endpoint_address,omitempty"`
	Draining        bool   `json:"draining,omitempty"`
	StartedAt       string `json:"started_at,omitempty"`
}

func HostLeaseDir(dataDir string) (string, error) {
	clean, err := resolveCleanDataDir(dataDir)
	if err != nil {
		return "", err
	}
	return filepath.Join(clean, "run", activeHostsRelDir), nil
}

func WriteHostLease(dataDir string, lease HostLease) (string, error) {
	role, err := sanitizeEndpointName(lease.Role)
	if err != nil {
		return "", err
	}
	if lease.PID <= 0 {
		lease.PID = os.Getpid()
	}
	if strings.TrimSpace(lease.StartedAt) == "" {
		lease.StartedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	lease.Role = role
	dir, err := HostLeaseDir(dataDir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("ipc: mkdir host lease dir: %w", err)
	}
	raw, err := json.Marshal(lease)
	if err != nil {
		return "", err
	}
	target := filepath.Join(dir, fmt.Sprintf("%s-%d.json", role, lease.PID))
	tmp := fmt.Sprintf("%s.%d.tmp", target, time.Now().UnixNano())
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		if werr := os.WriteFile(target, raw, 0o600); werr != nil {
			return "", werr
		}
	}
	return target, nil
}

func RemoveHostLease(path string) {
	if strings.TrimSpace(path) != "" {
		_ = os.Remove(path)
	}
}

func ListLiveHostLeases(dataDir, roleFilter string) []HostLease {
	dir, err := HostLeaseDir(dataDir)
	if err != nil {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	wantRole := strings.ToLower(strings.TrimSpace(roleFilter))
	var out []HostLease
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		full := filepath.Join(dir, entry.Name())
		raw, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		var lease HostLease
		if json.Unmarshal(raw, &lease) != nil || lease.PID <= 0 {
			_ = os.Remove(full)
			continue
		}
		if !procutil.IsProcessAlive(lease.PID) {
			_ = os.Remove(full)
			continue
		}
		if wantRole != "" && !strings.EqualFold(lease.Role, wantRole) {
			continue
		}
		out = append(out, lease)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].StartedAt != out[j].StartedAt {
			return out[i].StartedAt < out[j].StartedAt
		}
		return out[i].PID < out[j].PID
	})
	return out
}
