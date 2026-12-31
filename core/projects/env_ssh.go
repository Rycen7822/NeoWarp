package projects

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strconv"
	"strings"

	wsgit "github.com/Rycen7822/NeoWarp/core/workspace/git"
	"github.com/Rycen7822/NeoWarp/platform/sshutil"
)

const defaultSSHBinary = "ssh"

const posixBrowseScript = `target="$1"; ` +
	`if [ -z "$target" ] || [ "$target" = "~" ]; then target="$HOME"; ` +
	`elif [ "${target#~/}" != "$target" ]; then target="$HOME/${target#~/}"; fi; ` +
	`cd -- "$target" || exit 1; pwd -P; printf '\0'; ` +
	`for entry in .* *; do ` +
	`[ "$entry" = "." ] || [ "$entry" = ".." ] && continue; ` +
	`[ -e "$entry" ] || [ -L "$entry" ] || continue; ` +
	`if [ -d "$entry" ]; then printf 'D\t%s\0' "$entry"; else printf 'F\t%s\0' "$entry"; fi; ` +
	`done`

func mapSSHUtilErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sshutil.ErrForbiddenOption) {
		return fmt.Errorf("%w: %v", ErrForbiddenSSH, err)
	}
	return fmt.Errorf("%w: %v", ErrInvalidArgument, err)
}

// ValidateSSHConfig validates host, credentials, paths, ProxyJump, and -o
// directives using the same forbidden-directive blocklist as runtime/terminal/ssh.
func ValidateSSHConfig(cfg SSHConfig) error {
	return mapSSHUtilErr(sshutil.ValidateConfig(sshutil.HostConfig{
		Host:         cfg.Host,
		Port:         cfg.Port,
		User:         cfg.User,
		IdentityFile: cfg.IdentityFile,
		ProxyJump:    cfg.ProxyJump,
		ConfigFile:   cfg.ConfigFile,
		SSHOptions:   cfg.SSHOptions,
	}))
}

// BuildSSHExecArgs constructs a validated non-interactive `ssh -T` argument list
// with BatchMode=yes, ConnectTimeout=10, and POSIX-quoted remote arguments.
func BuildSSHExecArgs(cfg SSHConfig, remoteDir string, remoteArgv []string) ([]string, error) {
	if err := ValidateSSHConfig(cfg); err != nil {
		return nil, err
	}
	if len(remoteArgv) == 0 {
		return nil, fmt.Errorf("%w: empty remote command", ErrInvalidArgument)
	}
	if remoteDir != "" {
		if err := sshutil.RejectControlChars(remoteDir); err != nil {
			return nil, fmt.Errorf("%w: invalid remote dir: %v", ErrInvalidArgument, err)
		}
	}
	for _, tok := range remoteArgv {
		if err := sshutil.RejectControlChars(tok); err != nil {
			return nil, fmt.Errorf("%w: invalid remote arg: %v", ErrInvalidArgument, err)
		}
	}

	args := make([]string, 0, 14+len(cfg.SSHOptions)*2)
	args = append(args, "-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10")
	if cfg.Port != 0 {
		args = append(args, "-p", strconv.Itoa(cfg.Port))
	}
	if cfg.IdentityFile != "" {
		args = append(args, "-i", cfg.IdentityFile)
	}
	if cfg.ProxyJump != "" {
		args = append(args, "-J", cfg.ProxyJump)
	}
	if cfg.ConfigFile != "" {
		args = append(args, "-F", cfg.ConfigFile)
	}
	for _, opt := range cfg.SSHOptions {
		args = append(args, "-o", opt)
	}
	target := cfg.Host
	if cfg.User != "" {
		target = cfg.User + "@" + cfg.Host
	}
	args = append(args, "--", target)

	quoted := make([]string, len(remoteArgv))
	for i, tok := range remoteArgv {
		quoted[i] = sshutil.QuotePOSIXSingle(tok)
	}
	remoteCmd := strings.Join(quoted, " ")
	if remoteDir != "" {
		remoteCmd = sshutil.BuildRemoteCDExpr(remoteDir) + " && " + remoteCmd
	}
	args = append(args, remoteCmd)
	return args, nil
}

// ParseSSHConfigFile parses an OpenSSH config file (default ~/.ssh/config) into
// validated host candidates, skipping wildcards, Match blocks, and unsafe directives.
func ParseSSHConfigFile(configPath string) ([]SSHConfigCandidate, error) {
	cands, err := sshutil.ParseConfigFile(configPath)
	if err != nil {
		return nil, err
	}
	return toProjectSSHCandidates(cands), nil
}

// ParseSSHConfig parses OpenSSH client configuration from r into concrete host
// candidates without expanding Include or executing external commands.
func ParseSSHConfig(r io.Reader) ([]SSHConfigCandidate, error) {
	cands, err := sshutil.ParseConfig(r)
	if err != nil {
		return nil, err
	}
	return toProjectSSHCandidates(cands), nil
}

func toProjectSSHCandidates(cands []sshutil.ConfigCandidate) []SSHConfigCandidate {
	out := make([]SSHConfigCandidate, 0, len(cands))
	for _, c := range cands {
		out = append(out, SSHConfigCandidate{
			Alias: c.Alias,
			Config: SSHConfig{
				Host:         c.Config.Host,
				Port:         c.Config.Port,
				User:         c.Config.User,
				IdentityFile: c.Config.IdentityFile,
				ProxyJump:    c.Config.ProxyJump,
				ConfigFile:   c.Config.ConfigFile,
				SSHOptions:   c.Config.SSHOptions,
			},
		})
	}
	return out
}

func RemoteBrowseDir(
	ctx context.Context,
	sshBinary string,
	cfg SSHConfig,
	dirPath string,
) (string, []DirEntry, error) {
	if strings.TrimSpace(sshBinary) == "" {
		sshBinary = defaultSSHBinary
	}
	args, err := BuildSSHExecArgs(cfg, "", []string{"sh", "-c", posixBrowseScript, "neowarp-browse", dirPath})
	if err != nil {
		return "", nil, err
	}
	res, err := execBoundedCommand(ctx, sshBinary, args, "", nil, "", 2<<20)
	if err != nil {
		return "", nil, err
	}
	if res.ExitCode != 0 {
		msg := strings.TrimSpace(string(res.Stderr))
		if msg == "" {
			msg = fmt.Sprintf("exit code %d", res.ExitCode)
		}
		return "", nil, fmt.Errorf("ssh browse %q failed: %s", dirPath, msg)
	}
	return parsePOSIXBrowseOutput(res.Stdout)
}

func runSSHCommand(
	ctx context.Context,
	sshBinary string,
	cfg SSHConfig,
	remoteDir string,
	remoteArgv []string,
	maxBytes int,
) (wsgit.ExecResult, error) {
	if strings.TrimSpace(sshBinary) == "" {
		sshBinary = defaultSSHBinary
	}
	args, err := BuildSSHExecArgs(cfg, remoteDir, remoteArgv)
	if err != nil {
		return wsgit.ExecResult{}, err
	}
	return execBoundedCommand(ctx, sshBinary, args, "", nil, "", maxBytes)
}

func parsePOSIXBrowseOutput(raw []byte) (string, []DirEntry, error) {
	tokens := bytes.Split(raw, []byte{0})
	if len(tokens) == 0 {
		return "", nil, fmt.Errorf("%w: empty directory listing", ErrInvalidArgument)
	}
	resolved := strings.TrimSpace(string(tokens[0]))
	if !strings.HasPrefix(resolved, "/") {
		return "", nil, fmt.Errorf("%w: invalid resolved path %q", ErrInvalidArgument, resolved)
	}
	resolved = path.Clean(resolved)
	entries := make([]DirEntry, 0, len(tokens)-1)
	for _, tok := range tokens[1:] {
		if len(tok) == 0 {
			continue
		}
		kind, name, ok := strings.Cut(string(tok), "\t")
		if !ok || name == "" || name == "." || name == ".." {
			continue
		}
		entries = append(entries, DirEntry{
			Name:  name,
			Path:  path.Join(resolved, name),
			IsDir: kind == "D",
		})
	}
	sortDirEntries(entries)
	return resolved, entries, nil
}

func sortDirEntries(entries []DirEntry) {
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		li := strings.ToLower(entries[i].Name)
		lj := strings.ToLower(entries[j].Name)
		if li != lj {
			return li < lj
		}
		return entries[i].Name < entries[j].Name
	})
}
