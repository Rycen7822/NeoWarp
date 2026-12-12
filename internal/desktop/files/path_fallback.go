package files

import (
	"path"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/workspace"
	wspath "github.com/Rycen7822/NeoWarp/internal/workspace/path"
)

// DefaultPathMapper returns a lightweight workspace.PathMapper fallback for host
// when no concrete internal/workspace/path mapper is injected.
func DefaultPathMapper(host workspace.Host) workspace.PathMapper {
	return fallbackPathMapper{host: host}
}

type fallbackPathMapper struct {
	host workspace.Host
}

func (m fallbackPathMapper) ToNative(p string) (string, error) {
	switch m.host.Kind {
	case workspace.HostLocal, "":
		return p, nil
	case workspace.HostWSL:
		if m.host.Distro == "" {
			return "", workspace.ErrInvalidHost
		}
		linuxPath, err := m.ToLinux(p)
		if err != nil {
			return "", err
		}
		trimmed := strings.TrimPrefix(linuxPath, "/")
		if trimmed == "" {
			return `\\wsl.localhost\` + m.host.Distro, nil
		}
		return `\\wsl.localhost\` + m.host.Distro + `\` + strings.ReplaceAll(trimmed, "/", `\`), nil
	case workspace.HostRemote:
		return "", workspace.ErrForeignPath
	default:
		return "", workspace.ErrInvalidHost
	}
}

func (m fallbackPathMapper) ToLinux(p string) (string, error) {
	switch m.host.Kind {
	case workspace.HostLocal, "":
		return "", workspace.ErrForeignPath
	case workspace.HostRemote:
		if workspace.ClassifyPath(p) != workspace.PathLinux {
			return "", workspace.ErrForeignPath
		}
		return path.Clean(p), nil
	case workspace.HostWSL:
		if m.host.Distro == "" {
			return "", workspace.ErrInvalidHost
		}
		switch workspace.ClassifyPath(p) {
		case workspace.PathLinux:
			return path.Clean(p), nil
		case workspace.PathWindowsUNC, workspace.PathWindowsExtendedUNC:
			distro, linuxPath, ok := parseWSLUNC(p)
			if !ok || !strings.EqualFold(distro, m.host.Distro) {
				return "", workspace.ErrForeignPath
			}
			return linuxPath, nil
		default:
			return "", workspace.ErrForeignPath
		}
	default:
		return "", workspace.ErrInvalidHost
	}
}

func (m fallbackPathMapper) ClipboardForm(p string) string {
	switch m.host.Kind {
	case workspace.HostWSL:
		if workspace.ClassifyPath(p) == workspace.PathOther {
			return p
		}
		if linuxPath, err := m.ToLinux(p); err == nil {
			return linuxPath
		}
		return p
	default:
		return p
	}
}

func parseWSLUNC(raw string) (distro, linuxPath string, ok bool) {
	unc, ok := wspath.ParseWSLUNC(raw)
	if !ok {
		return "", "", false
	}
	return unc.Distro, unc.LinuxPath, true
}

func resolveMapper(host workspace.Host, mapper workspace.PathMapper) workspace.PathMapper {
	if mapper != nil {
		return mapper
	}
	return DefaultPathMapper(host)
}
