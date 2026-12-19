package projects

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	wsgit "github.com/Rycen7822/NeoWarp/internal/workspace/git"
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

var forbiddenSSHOptions = map[string]struct{}{
	"include":             {},
	"knownhostscommand":   {},
	"localcommand":        {},
	"match":               {},
	"permitlocalcommand":  {},
	"pkcs11provider":      {},
	"proxycommand":        {},
	"remotecommand":       {},
	"securitykeyprovider": {},
}

// ValidateSSHConfig validates host, credentials, paths, ProxyJump, and -o
// directives using the same forbidden-directive blocklist as internal/terminal/ssh.
func ValidateSSHConfig(cfg SSHConfig) error {
	if err := validateSSHHost(cfg.Host); err != nil {
		return err
	}
	if cfg.User != "" {
		if err := validateSSHUser(cfg.User); err != nil {
			return err
		}
	}
	if cfg.Port != 0 {
		if err := validateSSHPort(cfg.Port); err != nil {
			return err
		}
	}
	if cfg.IdentityFile != "" {
		if err := validateSSHPathArg(cfg.IdentityFile); err != nil {
			return err
		}
	}
	if cfg.ProxyJump != "" {
		if err := validateSSHProxyJump(cfg.ProxyJump); err != nil {
			return err
		}
	}
	if cfg.ConfigFile != "" {
		if err := validateSSHPathArg(cfg.ConfigFile); err != nil {
			return err
		}
	}
	for _, opt := range cfg.SSHOptions {
		if err := validateSSHOption(opt); err != nil {
			return err
		}
	}
	return nil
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
		if err := rejectSSHControlChars(remoteDir); err != nil {
			return nil, fmt.Errorf("%w: invalid remote dir: %v", ErrInvalidArgument, err)
		}
	}
	for _, tok := range remoteArgv {
		if err := rejectSSHControlChars(tok); err != nil {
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
		quoted[i] = quotePOSIXSingle(tok)
	}
	remoteCmd := strings.Join(quoted, " ")
	if remoteDir != "" {
		remoteCmd = buildRemoteCDExpr(remoteDir) + " && " + remoteCmd
	}
	args = append(args, remoteCmd)
	return args, nil
}

// ParseSSHConfigFile safely parses an OpenSSH client config file (such as
// ~/.ssh/config) into validated concrete host candidates, skipping wildcards,
// Match blocks, and entries containing disallowed directives.
func ParseSSHConfigFile(configPath string) ([]SSHConfigCandidate, error) {
	resolved := strings.TrimSpace(configPath)
	if resolved == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return nil, nil
		}
		resolved = filepath.Join(home, ".ssh", "config")
	}
	f, err := os.Open(resolved)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	return ParseSSHConfig(io.LimitReader(f, 1<<20))
}

// ParseSSHConfig parses OpenSSH client configuration from r into concrete host
// candidates without expanding Include or executing external commands.
func ParseSSHConfig(r io.Reader) ([]SSHConfigCandidate, error) {
	type hostDraft struct {
		alias  string
		cfg    SSHConfig
		unsafe bool
	}

	var drafts []*hostDraft
	byAlias := make(map[string]*hostDraft)
	var active []*hostDraft

	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := stripSSHConfigComment(sc.Text())
		if line == "" {
			continue
		}
		key, val, ok := splitSSHConfigDirective(line)
		if !ok {
			continue
		}
		lowerKey := strings.ToLower(key)
		switch lowerKey {
		case "host":
			active = nil
			for _, pat := range splitSSHConfigFields(val) {
				if !isConcreteSSHHostAlias(pat) {
					continue
				}
				lowerAlias := strings.ToLower(pat)
				d, exists := byAlias[lowerAlias]
				if !exists {
					d = &hostDraft{alias: pat, cfg: SSHConfig{Host: pat}}
					byAlias[lowerAlias] = d
					drafts = append(drafts, d)
				}
				active = append(active, d)
			}
		case "match":
			active = nil
		default:
			if len(active) == 0 {
				continue
			}
			if _, forbidden := forbiddenSSHOptions[lowerKey]; forbidden {
				for _, d := range active {
					d.unsafe = true
				}
				continue
			}
			cleanVal := unquoteSSHConfigValue(val)
			for _, d := range active {
				switch lowerKey {
				case "hostname":
					if d.cfg.Host == d.alias && cleanVal != "" {
						d.cfg.Host = cleanVal
					}
				case "user":
					if d.cfg.User == "" && cleanVal != "" {
						d.cfg.User = cleanVal
					}
				case "port":
					if d.cfg.Port == 0 {
						if p, err := strconv.Atoi(cleanVal); err == nil {
							d.cfg.Port = p
						}
					}
				case "identityfile":
					if d.cfg.IdentityFile == "" && cleanVal != "" {
						d.cfg.IdentityFile = cleanVal
					}
				case "proxyjump":
					if d.cfg.ProxyJump == "" && cleanVal != "" {
						d.cfg.ProxyJump = cleanVal
					}
				}
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}

	out := make([]SSHConfigCandidate, 0, len(drafts))
	for _, d := range drafts {
		if d.unsafe {
			continue
		}
		if err := ValidateSSHConfig(d.cfg); err != nil {
			continue
		}
		out = append(out, SSHConfigCandidate{
			Alias:  d.alias,
			Config: d.cfg,
		})
	}
	return out, nil
}

// RemoteBrowseDir lists entries under dirPath on an SSH host via non-interactive ssh -T.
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

func validateSSHHost(host string) error {
	if host == "" {
		return fmt.Errorf("%w: empty ssh host", ErrInvalidArgument)
	}
	if err := rejectSSHControlChars(host); err != nil {
		return fmt.Errorf("%w: invalid ssh host: %v", ErrInvalidArgument, err)
	}
	if strings.HasPrefix(host, "-") {
		return fmt.Errorf("%w: ssh host must not start with '-'", ErrInvalidArgument)
	}
	for i := 0; i < len(host); i++ {
		if !isSSHHostChar(host[i]) {
			return fmt.Errorf("%w: invalid host character %q in %q", ErrInvalidArgument, host[i], host)
		}
	}
	return nil
}

func isSSHHostChar(c byte) bool {
	return (c >= 'a' && c <= 'z') ||
		(c >= 'A' && c <= 'Z') ||
		(c >= '0' && c <= '9') ||
		c == '.' || c == '-' || c == '_' || c == ':' || c == '[' || c == ']' || c == '%'
}

func validateSSHUser(user string) error {
	if err := rejectSSHControlChars(user); err != nil {
		return fmt.Errorf("%w: invalid ssh user: %v", ErrInvalidArgument, err)
	}
	if strings.HasPrefix(user, "-") {
		return fmt.Errorf("%w: ssh user must not start with '-'", ErrInvalidArgument)
	}
	for i := 0; i < len(user); i++ {
		c := user[i]
		ok := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == '-'
		if !ok {
			return fmt.Errorf("%w: invalid ssh user character %q", ErrInvalidArgument, c)
		}
	}
	return nil
}

func validateSSHPort(port int) error {
	if port < 1 || port > 65535 {
		return fmt.Errorf("%w: ssh port %d out of range 1..65535", ErrInvalidArgument, port)
	}
	return nil
}

func validateSSHPathArg(p string) error {
	if strings.TrimSpace(p) == "" {
		return fmt.Errorf("%w: empty ssh path argument", ErrInvalidArgument)
	}
	if err := rejectSSHControlChars(p); err != nil {
		return fmt.Errorf("%w: invalid ssh path: %v", ErrInvalidArgument, err)
	}
	if strings.HasPrefix(p, "-") {
		return fmt.Errorf("%w: ssh path must not start with '-'", ErrInvalidArgument)
	}
	return nil
}

func validateSSHProxyJump(jump string) error {
	if strings.TrimSpace(jump) == "" {
		return fmt.Errorf("%w: empty ProxyJump", ErrInvalidArgument)
	}
	if err := rejectSSHControlChars(jump); err != nil {
		return fmt.Errorf("%w: invalid ProxyJump: %v", ErrInvalidArgument, err)
	}
	if strings.EqualFold(jump, "none") {
		return nil
	}
	for _, hop := range strings.Split(jump, ",") {
		if hop == "" {
			return fmt.Errorf("%w: empty hop in ProxyJump %q", ErrInvalidArgument, jump)
		}
		if err := validateSSHJumpHop(hop); err != nil {
			return err
		}
	}
	return nil
}

func validateSSHJumpHop(hop string) error {
	hostPart := hop
	if at := strings.IndexByte(hop, '@'); at >= 0 {
		userPart := hop[:at]
		hostPart = hop[at+1:]
		if userPart == "" || validateSSHUser(userPart) != nil {
			return fmt.Errorf("%w: invalid ProxyJump user in %q", ErrInvalidArgument, hop)
		}
	}
	if strings.HasPrefix(hostPart, "[") {
		closeIdx := strings.IndexByte(hostPart, ']')
		if closeIdx <= 1 {
			return fmt.Errorf("%w: malformed IPv6 ProxyJump host %q", ErrInvalidArgument, hop)
		}
		addr := hostPart[:closeIdx+1]
		rest := hostPart[closeIdx+1:]
		if err := validateSSHHost(addr); err != nil {
			return err
		}
		if rest != "" {
			if !strings.HasPrefix(rest, ":") {
				return fmt.Errorf("%w: malformed ProxyJump port in %q", ErrInvalidArgument, hop)
			}
			port, err := strconv.Atoi(rest[1:])
			if err != nil || validateSSHPort(port) != nil {
				return fmt.Errorf("%w: invalid ProxyJump port in %q", ErrInvalidArgument, hop)
			}
		}
		return nil
	}
	if colon := strings.LastIndexByte(hostPart, ':'); colon >= 0 {
		port, err := strconv.Atoi(hostPart[colon+1:])
		if err != nil || validateSSHPort(port) != nil {
			return fmt.Errorf("%w: invalid ProxyJump port in %q", ErrInvalidArgument, hop)
		}
		hostPart = hostPart[:colon]
	}
	return validateSSHHost(hostPart)
}

func validateSSHOption(opt string) error {
	trimmed := strings.TrimSpace(opt)
	if trimmed == "" {
		return fmt.Errorf("%w: empty ssh -o option", ErrInvalidArgument)
	}
	if err := rejectSSHControlChars(opt); err != nil {
		return fmt.Errorf("%w: invalid ssh -o option: %v", ErrInvalidArgument, err)
	}
	if strings.HasPrefix(trimmed, "-") {
		return fmt.Errorf("%w: ssh -o option must not start with '-'", ErrInvalidArgument)
	}
	sepIdx := strings.IndexAny(trimmed, "= ")
	if sepIdx <= 0 {
		return fmt.Errorf("%w: malformed ssh -o option %q", ErrInvalidArgument, opt)
	}
	key := strings.TrimSpace(trimmed[:sepIdx])
	val := strings.TrimSpace(strings.TrimLeft(trimmed[sepIdx:], "= "))
	if key == "" || val == "" {
		return fmt.Errorf("%w: empty key or value in ssh -o option %q", ErrInvalidArgument, opt)
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')) {
			return fmt.Errorf("%w: invalid ssh -o option key %q", ErrInvalidArgument, key)
		}
	}
	lowerKey := strings.ToLower(key)
	if _, forbidden := forbiddenSSHOptions[lowerKey]; forbidden {
		return fmt.Errorf("%w: %q is not allowed", ErrForbiddenSSH, key)
	}
	if lowerKey == "proxyjump" {
		return validateSSHProxyJump(val)
	}
	return nil
}

func buildRemoteCDExpr(remoteDir string) string {
	if remoteDir == "~" || remoteDir == "~/" {
		return `cd -- "$HOME"`
	}
	if strings.HasPrefix(remoteDir, "~/") {
		return `cd -- "$HOME"/` + quotePOSIXSingle(remoteDir[2:])
	}
	return "cd -- " + quotePOSIXSingle(remoteDir)
}

func quotePOSIXSingle(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func rejectSSHControlChars(s string) error {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == 0 || c == '\r' || c == '\n' || c < 0x20 || c == 0x7f {
			return fmt.Errorf("contains disallowed control byte 0x%02x", c)
		}
	}
	return nil
}

func stripSSHConfigComment(line string) string {
	inQuote := false
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '"':
			inQuote = !inQuote
		case '#':
			if !inQuote {
				return strings.TrimSpace(line[:i])
			}
		}
	}
	return strings.TrimSpace(line)
}

func splitSSHConfigDirective(line string) (string, string, bool) {
	idx := strings.IndexAny(line, " \t=")
	if idx <= 0 {
		return "", "", false
	}
	key := strings.TrimSpace(line[:idx])
	rest := strings.TrimSpace(strings.TrimLeft(line[idx:], " \t="))
	if key == "" || rest == "" {
		return "", "", false
	}
	return key, rest, true
}

func splitSSHConfigFields(val string) []string {
	var out []string
	var cur strings.Builder
	inQuote := false
	for i := 0; i < len(val); i++ {
		c := val[i]
		switch {
		case c == '"':
			inQuote = !inQuote
		case (c == ' ' || c == '\t') && !inQuote:
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteByte(c)
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func unquoteSSHConfigValue(val string) string {
	val = strings.TrimSpace(val)
	if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
		return val[1 : len(val)-1]
	}
	return val
}

func isConcreteSSHHostAlias(pat string) bool {
	if pat == "" || strings.HasPrefix(pat, "!") || strings.ContainsAny(pat, "*?") {
		return false
	}
	return validateSSHHost(pat) == nil
}
