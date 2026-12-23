package projects

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Rycen7822/NeoWarp/core/workspace"
	wsgit "github.com/Rycen7822/NeoWarp/core/workspace/git"
	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func NewWSLGitService(distro string) (*wsgit.Service, error) {
	clean := strings.TrimSpace(distro)
	if clean == "" {
		return nil, fmt.Errorf("%w: wsl environment missing distro", ErrInvalidArgument)
	}
	return wsgit.NewService(wsgit.Options{
		Host: workspace.Host{
			Kind:   workspace.HostWSL,
			ID:     workspace.HostID(clean),
			Distro: clean,
		},
		Runner: wsgit.RunnerExecutorFunc(func(ctx context.Context, req wsgit.ExecRequest) (wsgit.ExecResult, error) {
			return runWSLProcess(ctx, clean, req.Root, req.Argv, envPairsToMap(req.Env), req.MaxBytes)
		}),
	})
}

func (s *Service) gitServiceForEnv(env Environment) (*wsgit.Service, error) {
	switch env.Kind {
	case EnvKindLocal:
		return s.localGit, nil
	case EnvKindWSL:
		return NewWSLGitService(env.WSLDistro)
	case EnvKindSSH:
		if env.SSHConfig == nil {
			return nil, fmt.Errorf("%w: ssh environment missing ssh_config", ErrInvalidArgument)
		}
		cfg := *env.SSHConfig
		if err := ValidateSSHConfig(cfg); err != nil {
			return nil, err
		}
		sshBin := s.sshBin
		return wsgit.NewService(wsgit.Options{
			Host: workspace.Host{
				Kind: workspace.HostRemote,
				ID:   workspace.HostID(env.ID),
			},
			Runner: wsgit.RunnerExecutorFunc(func(ctx context.Context, req wsgit.ExecRequest) (wsgit.ExecResult, error) {
				remoteArgv := req.Argv
				if len(req.Env) > 0 {
					remoteArgv = make([]string, 0, 1+len(req.Env)+len(req.Argv))
					remoteArgv = append(remoteArgv, "env")
					remoteArgv = append(remoteArgv, req.Env...)
					remoteArgv = append(remoteArgv, req.Argv...)
				}
				return runSSHCommand(ctx, sshBin, cfg, req.Root, remoteArgv, req.MaxBytes)
			}),
		})
	default:
		return nil, fmt.Errorf("%w: unsupported environment kind %q", ErrInvalidArgument, env.Kind)
	}
}

func (s *Service) browseDirForEnv(ctx context.Context, env Environment, rawPath string) (rpcv1.EnvBrowseDirResult, error) {
	switch env.Kind {
	case EnvKindLocal:
		return browseLocalDir(env.ID, rawPath)
	case EnvKindWSL:
		return browseWSLDir(ctx, env, rawPath)
	case EnvKindSSH:
		if env.SSHConfig == nil {
			return rpcv1.EnvBrowseDirResult{}, fmt.Errorf("%w: ssh environment missing ssh_config", ErrInvalidArgument)
		}
		target := strings.TrimSpace(rawPath)
		if target != "" && target != "~" && !strings.HasPrefix(target, "~/") {
			norm, err := normalizeEnvPath(env, target)
			if err != nil {
				return rpcv1.EnvBrowseDirResult{}, err
			}
			target = norm
		}
		resolved, entries, err := RemoteBrowseDir(ctx, s.sshBin, *env.SSHConfig, target)
		if err != nil {
			return rpcv1.EnvBrowseDirResult{}, err
		}
		return rpcv1.EnvBrowseDirResult{
			EnvID:   env.ID,
			Path:    resolved,
			Parent:  posixParentDir(resolved),
			Entries: entries,
		}, nil
	default:
		return rpcv1.EnvBrowseDirResult{}, fmt.Errorf("%w: unsupported environment kind %q", ErrInvalidArgument, env.Kind)
	}
}

func browseLocalDir(envID, rawPath string) (rpcv1.EnvBrowseDirResult, error) {
	target := strings.TrimSpace(rawPath)
	if target == "" || target == "~" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			home = "."
		}
		target = home
	} else if strings.HasPrefix(target, "~/") || strings.HasPrefix(target, `~\`) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			target = filepath.Join(home, target[2:])
		}
	}
	if wspath.IsWSLUNC(target) {
		return rpcv1.EnvBrowseDirResult{}, fmt.Errorf("%w: WSL UNC path requires a WSL environment", ErrInvalidArgument)
	}
	abs, err := filepath.Abs(target)
	if err != nil {
		return rpcv1.EnvBrowseDirResult{}, fmt.Errorf("%w: %v", ErrInvalidArgument, err)
	}
	dirEntries, err := os.ReadDir(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return rpcv1.EnvBrowseDirResult{}, fmt.Errorf("%w: directory %q not found", ErrNotFound, abs)
		}
		return rpcv1.EnvBrowseDirResult{}, err
	}
	entries := make([]DirEntry, 0, len(dirEntries))
	for _, de := range dirEntries {
		name := de.Name()
		isDir := de.IsDir()
		if !isDir && de.Type()&os.ModeSymlink != 0 {
			if st, statErr := os.Stat(filepath.Join(abs, name)); statErr == nil {
				isDir = st.IsDir()
			}
		}
		entries = append(entries, DirEntry{
			Name:  name,
			Path:  filepath.Join(abs, name),
			IsDir: isDir,
		})
	}
	sortDirEntries(entries)
	parent := filepath.Dir(abs)
	if parent == abs {
		parent = ""
	}
	return rpcv1.EnvBrowseDirResult{
		EnvID:   envID,
		Path:    abs,
		Parent:  parent,
		Entries: entries,
	}, nil
}

func browseWSLDir(ctx context.Context, env Environment, rawPath string) (rpcv1.EnvBrowseDirResult, error) {
	target := strings.TrimSpace(rawPath)
	if target != "" && target != "~" && !strings.HasPrefix(target, "~/") {
		norm, err := normalizeEnvPath(env, target)
		if err != nil {
			return rpcv1.EnvBrowseDirResult{}, err
		}
		target = norm
	}
	res, err := runWSLProcess(
		ctx, env.WSLDistro, "",
		[]string{"sh", "-c", posixBrowseScript, "neowarp-browse", target},
		nil, 2<<20,
	)
	if err != nil {
		return rpcv1.EnvBrowseDirResult{}, err
	}
	if res.ExitCode != 0 {
		msg := strings.TrimSpace(string(res.Stderr))
		if msg == "" {
			msg = fmt.Sprintf("exit code %d", res.ExitCode)
		}
		return rpcv1.EnvBrowseDirResult{}, fmt.Errorf("wsl browse %q failed: %s", target, msg)
	}
	resolved, entries, err := parsePOSIXBrowseOutput(res.Stdout)
	if err != nil {
		return rpcv1.EnvBrowseDirResult{}, err
	}
	return rpcv1.EnvBrowseDirResult{
		EnvID:   env.ID,
		Path:    resolved,
		Parent:  posixParentDir(resolved),
		Entries: entries,
	}, nil
}

func (s *Service) dirExistsForEnv(ctx context.Context, env Environment, dir string) (bool, error) {
	switch env.Kind {
	case EnvKindLocal:
		info, err := os.Stat(dir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return false, nil
			}
			return false, err
		}
		return info.IsDir(), nil
	case EnvKindWSL:
		res, err := runWSLProcess(ctx, env.WSLDistro, "", []string{"test", "-d", dir}, nil, 1024)
		if err != nil {
			return false, err
		}
		return res.ExitCode == 0, nil
	case EnvKindSSH:
		if env.SSHConfig == nil {
			return false, fmt.Errorf("%w: ssh environment missing ssh_config", ErrInvalidArgument)
		}
		res, err := runSSHCommand(ctx, s.sshBin, *env.SSHConfig, "", []string{"test", "-d", dir}, 1024)
		if err != nil {
			return false, err
		}
		return res.ExitCode == 0, nil
	default:
		return false, fmt.Errorf("%w: unsupported environment kind %q", ErrInvalidArgument, env.Kind)
	}
}

func (s *Service) mkdirForEnv(ctx context.Context, env Environment, dir string) error {
	switch env.Kind {
	case EnvKindLocal:
		return os.MkdirAll(dir, 0o755)
	case EnvKindWSL:
		res, err := runWSLProcess(ctx, env.WSLDistro, "", []string{"mkdir", "-p", "--", dir}, nil, 4096)
		if err != nil {
			return err
		}
		if res.ExitCode != 0 {
			return fmt.Errorf("wsl mkdir %q failed: %s", dir, strings.TrimSpace(string(res.Stderr)))
		}
		return nil
	case EnvKindSSH:
		if env.SSHConfig == nil {
			return fmt.Errorf("%w: ssh environment missing ssh_config", ErrInvalidArgument)
		}
		res, err := runSSHCommand(ctx, s.sshBin, *env.SSHConfig, "", []string{"mkdir", "-p", "--", dir}, 4096)
		if err != nil {
			return err
		}
		if res.ExitCode != 0 {
			return fmt.Errorf("ssh mkdir %q failed: %s", dir, strings.TrimSpace(string(res.Stderr)))
		}
		return nil
	default:
		return fmt.Errorf("%w: unsupported environment kind %q", ErrInvalidArgument, env.Kind)
	}
}

func envHost(env Environment) (workspace.Host, error) {
	switch env.Kind {
	case EnvKindLocal:
		return workspace.Host{Kind: workspace.HostLocal, ID: EnvLocalID}, nil
	case EnvKindWSL:
		return workspace.Host{
			Kind:   workspace.HostWSL,
			ID:     workspace.HostID(env.WSLDistro),
			Distro: env.WSLDistro,
		}, nil
	case EnvKindSSH:
		return workspace.Host{
			Kind: workspace.HostRemote,
			ID:   workspace.HostID(env.ID),
		}, nil
	default:
		return workspace.Host{}, fmt.Errorf("%w: unknown environment kind %q", ErrInvalidArgument, env.Kind)
	}
}

func normalizeEnvPath(env Environment, rawPath string) (string, error) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" || strings.ContainsRune(trimmed, 0) {
		return "", fmt.Errorf("%w: path is required", ErrInvalidArgument)
	}
	if strings.HasPrefix(trimmed, "-") {
		return "", fmt.Errorf("%w: path %q must not start with '-'", ErrInvalidArgument, trimmed)
	}
	if env.Kind == EnvKindLocal {
		if wspath.IsWSLUNC(trimmed) {
			return "", fmt.Errorf("%w: WSL UNC path requires a WSL environment", ErrInvalidArgument)
		}
		abs, err := filepath.Abs(trimmed)
		if err != nil {
			return "", fmt.Errorf("%w: invalid local path %q: %v", ErrInvalidArgument, trimmed, err)
		}
		return filepath.Clean(abs), nil
	}
	host, err := envHost(env)
	if err != nil {
		return "", err
	}
	mapper, err := wspath.NewMapper(host)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidArgument, err)
	}
	norm, err := mapper.ToLinux(trimmed)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidArgument, err)
	}
	return norm, nil
}

func sameEnvPath(env Environment, a, b string) bool {
	if env.Kind == EnvKindLocal {
		na, errA := normalizeEnvPath(env, a)
		nb, errB := normalizeEnvPath(env, b)
		if errA != nil || errB != nil {
			return false
		}
		if runtime.GOOS == "windows" {
			return strings.EqualFold(na, nb)
		}
		return na == nb
	}
	host, err := envHost(env)
	if err != nil {
		return a == b
	}
	mapper, err := wspath.NewMapper(host)
	if err != nil {
		return a == b
	}
	return mapper.SamePath(a, b)
}

func joinEnvChildDir(env Environment, parentDir, child string) (string, error) {
	cleanChild := strings.TrimSpace(child)
	if cleanChild == "" || cleanChild == "." || cleanChild == ".." ||
		strings.ContainsAny(cleanChild, `/\:`+"\x00\r\n") || strings.HasPrefix(cleanChild, "-") {
		return "", fmt.Errorf("%w: invalid directory name %q", ErrInvalidArgument, child)
	}
	if env.Kind == EnvKindLocal {
		return filepath.Join(parentDir, cleanChild), nil
	}
	return path.Join(parentDir, cleanChild), nil
}

func envParentDir(env Environment, p string) string {
	if env.Kind == EnvKindLocal {
		return filepath.Dir(p)
	}
	return path.Dir(p)
}

func posixParentDir(p string) string {
	cleaned := path.Clean(p)
	if cleaned == "/" || cleaned == "." || cleaned == "" {
		return ""
	}
	return path.Dir(cleaned)
}

func pathBaseName(p string) string {
	slash := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(p), `\`, "/"), "/")
	if slash == "" {
		return strings.TrimSpace(p)
	}
	base := path.Base(slash)
	if base == "." || base == "/" {
		return slash
	}
	return base
}

func deriveCloneDirName(repoURL string) string {
	u := strings.TrimSpace(repoURL)
	u = strings.TrimRight(u, `/\`)
	if u == "" {
		return ""
	}
	if idx := strings.LastIndexAny(u, `/\:`); idx >= 0 && idx+1 < len(u) {
		u = u[idx+1:]
	}
	u = strings.TrimSuffix(u, ".git")
	return strings.TrimSpace(u)
}

func envPairsToMap(pairs []string) map[string]string {
	if len(pairs) == 0 {
		return nil
	}
	out := make(map[string]string, len(pairs))
	for _, pair := range pairs {
		if k, v, ok := strings.Cut(pair, "="); ok && k != "" {
			out[k] = v
		}
	}
	return out
}
