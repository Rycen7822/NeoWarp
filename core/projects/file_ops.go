package projects

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	wsgit "github.com/Rycen7822/NeoWarp/core/workspace/git"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

const (
	FileOpCreateFile = "create_file"
	FileOpCreateDir  = "create_dir"
	FileOpRename     = "rename"
	FileOpDelete     = "delete"
)

const (
	posixCreateFileScript = `p="$1"; if [ -e "$p" ] || [ -L "$p" ]; then printf 'EXISTS\n' >&2; exit 17; fi; ` +
		`(set -C; : > "$p")`
	posixCreateDirScript = `p="$1"; if [ -e "$p" ] || [ -L "$p" ]; then printf 'EXISTS\n' >&2; exit 17; fi; ` +
		`mkdir -- "$p"`
	posixRenameScript = `src="$1"; dst="$2"; if [ ! -e "$src" ] && [ ! -L "$src" ]; then printf 'NOTFOUND\n' >&2; exit 2; fi; ` +
		`if [ -e "$dst" ] || [ -L "$dst" ]; then printf 'EXISTS\n' >&2; exit 17; fi; mv -- "$src" "$dst"`
	posixDeleteFileScript = `p="$1"; if [ ! -e "$p" ] && [ ! -L "$p" ]; then printf 'NOTFOUND\n' >&2; exit 2; fi; rm -f -- "$p"`
	posixDeleteDirScript  = `p="$1"; if [ ! -e "$p" ] && [ ! -L "$p" ]; then printf 'NOTFOUND\n' >&2; exit 2; fi; rm -rf -- "$p"`
)

func (s *Service) EnvFileOp(ctx context.Context, req rpcv1.EnvFileOpParams) (rpcv1.EnvFileOpResult, error) {
	env, err := s.resolveEnvironment(ctx, req.EnvID)
	if err != nil {
		return rpcv1.EnvFileOpResult{}, err
	}
	normRoot, err := normalizeEnvPath(env, req.RootPath)
	if err != nil {
		return rpcv1.EnvFileOpResult{}, fmt.Errorf("%w: invalid root_path: %v", ErrInvalidArgument, err)
	}
	normPath, err := normalizeEnvPath(env, req.Path)
	if err != nil {
		return rpcv1.EnvFileOpResult{}, fmt.Errorf("%w: invalid path: %v", ErrInvalidArgument, err)
	}
	if !isStrictChildPath(env.Kind, normRoot, normPath) {
		return rpcv1.EnvFileOpResult{}, fmt.Errorf("%w: path %q must be strictly inside root %q", ErrInvalidArgument, normPath, normRoot)
	}

	op := strings.ToLower(strings.TrimSpace(req.Op))
	var normNew string
	if op == FileOpRename {
		normNew, err = normalizeEnvPath(env, req.NewPath)
		if err != nil {
			return rpcv1.EnvFileOpResult{}, fmt.Errorf("%w: invalid new_path: %v", ErrInvalidArgument, err)
		}
		if !isStrictChildPath(env.Kind, normRoot, normNew) {
			return rpcv1.EnvFileOpResult{}, fmt.Errorf("%w: new_path %q must be strictly inside root %q", ErrInvalidArgument, normNew, normRoot)
		}
		if normPath == normNew {
			return rpcv1.EnvFileOpResult{EnvID: env.ID, Path: normNew}, nil
		}
	}

	switch env.Kind {
	case EnvKindLocal:
		if err := localFileOp(op, normPath, normNew, req.Recursive); err != nil {
			return rpcv1.EnvFileOpResult{}, err
		}
	case EnvKindWSL:
		if err := posixEnvFileOp(ctx, op, normPath, normNew, req.Recursive, func(argv []string) (wsgit.ExecResult, error) {
			return runWSLProcess(ctx, env.WSLDistro, "", argv, nil, 8192)
		}); err != nil {
			return rpcv1.EnvFileOpResult{}, err
		}
	case EnvKindSSH:
		if env.SSHConfig == nil {
			return rpcv1.EnvFileOpResult{}, fmt.Errorf("%w: ssh environment missing ssh_config", ErrInvalidArgument)
		}
		if err := posixEnvFileOp(ctx, op, normPath, normNew, req.Recursive, func(argv []string) (wsgit.ExecResult, error) {
			return runSSHCommand(ctx, s.sshBin, *env.SSHConfig, "", argv, 8192)
		}); err != nil {
			return rpcv1.EnvFileOpResult{}, err
		}
	default:
		return rpcv1.EnvFileOpResult{}, fmt.Errorf("%w: unsupported environment kind %q", ErrInvalidArgument, env.Kind)
	}

	outPath := normPath
	if op == FileOpRename {
		outPath = normNew
	}
	return rpcv1.EnvFileOpResult{EnvID: env.ID, Path: outPath}, nil
}

func isStrictChildPath(envKind, root, target string) bool {
	if root == "" || target == "" {
		return false
	}
	if envKind == EnvKindLocal {
		rel, err := filepath.Rel(root, target)
		if err != nil || rel == "" || rel == "." {
			return false
		}
		clean := filepath.ToSlash(filepath.Clean(rel))
		return clean != "." && clean != ".." && !strings.HasPrefix(clean, "../")
	}
	r := path.Clean(root)
	t := path.Clean(target)
	if r == t {
		return false
	}
	if r == "/" {
		return strings.HasPrefix(t, "/") && len(t) > 1
	}
	return strings.HasPrefix(t, r+"/")
}

func localFileOp(op, targetPath, newPath string, recursive bool) error {
	switch op {
	case FileOpCreateFile:
		f, err := os.OpenFile(targetPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			if errors.Is(err, os.ErrExist) {
				return fmt.Errorf("%w: %q already exists", ErrConflict, targetPath)
			}
			return err
		}
		return f.Close()
	case FileOpCreateDir:
		if err := os.Mkdir(targetPath, 0o755); err != nil {
			if errors.Is(err, os.ErrExist) {
				return fmt.Errorf("%w: %q already exists", ErrConflict, targetPath)
			}
			return err
		}
		return nil
	case FileOpRename:
		oldInfo, err := os.Lstat(targetPath)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("%w: %q not found", ErrNotFound, targetPath)
			}
			return err
		}
		if newInfo, statErr := os.Lstat(newPath); statErr == nil {
			if !(os.SameFile(oldInfo, newInfo) && strings.EqualFold(filepath.Clean(targetPath), filepath.Clean(newPath))) {
				return fmt.Errorf("%w: %q already exists", ErrConflict, newPath)
			}
		}
		return os.Rename(targetPath, newPath)
	case FileOpDelete:
		if _, err := os.Lstat(targetPath); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("%w: %q not found", ErrNotFound, targetPath)
			}
			return err
		}
		if recursive {
			return os.RemoveAll(targetPath)
		}
		return os.Remove(targetPath)
	default:
		return fmt.Errorf("%w: unsupported file op %q", ErrInvalidArgument, op)
	}
}

func posixEnvFileOp(
	ctx context.Context,
	op, targetPath, newPath string,
	recursive bool,
	execFn func(argv []string) (wsgit.ExecResult, error),
) error {
	var argv []string
	switch op {
	case FileOpCreateFile:
		argv = []string{"sh", "-c", posixCreateFileScript, "neowarp-fileop", targetPath}
	case FileOpCreateDir:
		argv = []string{"sh", "-c", posixCreateDirScript, "neowarp-fileop", targetPath}
	case FileOpRename:
		argv = []string{"sh", "-c", posixRenameScript, "neowarp-fileop", targetPath, newPath}
	case FileOpDelete:
		script := posixDeleteFileScript
		if recursive {
			script = posixDeleteDirScript
		}
		argv = []string{"sh", "-c", script, "neowarp-fileop", targetPath}
	default:
		return fmt.Errorf("%w: unsupported file op %q", ErrInvalidArgument, op)
	}
	res, err := execFn(argv)
	if err != nil {
		return err
	}
	if res.ExitCode == 0 {
		return nil
	}
	stderr := strings.TrimSpace(string(res.Stderr))
	if res.ExitCode == 17 || strings.Contains(stderr, "EXISTS") {
		return fmt.Errorf("%w: target already exists", ErrConflict)
	}
	if res.ExitCode == 2 || strings.Contains(stderr, "NOTFOUND") {
		return fmt.Errorf("%w: target not found", ErrNotFound)
	}
	if stderr == "" {
		stderr = fmt.Sprintf("exit code %d", res.ExitCode)
	}
	return fmt.Errorf("file op %s failed: %s", op, stderr)
}
