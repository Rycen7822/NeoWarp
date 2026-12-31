package sshutil

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

var (
	ErrInvalidHost     = errors.New("ssh: invalid host")
	ErrInvalidUser     = errors.New("ssh: invalid user")
	ErrInvalidPort     = errors.New("ssh: invalid port")
	ErrInvalidPath     = errors.New("ssh: invalid path argument")
	ErrInvalidArg      = errors.New("ssh: invalid or disallowed ssh argument")
	ErrForbiddenOption = errors.New("ssh: forbidden ssh -o directive")
)

var forbiddenOptions = map[string]struct{}{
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

// HostConfig holds the validated SSH connection fields parsed from OpenSSH config files.
type HostConfig struct {
	Host         string
	Port         int
	User         string
	IdentityFile string
	ProxyJump    string
	ConfigFile   string
	SSHOptions   []string
}

// ConfigCandidate represents one safe concrete Host alias parsed from an OpenSSH config file.
type ConfigCandidate struct {
	Alias  string
	Config HostConfig
}

// IsForbiddenOption reports whether directive key is on the SSH command-execution blocklist.
func IsForbiddenOption(key string) bool {
	_, forbidden := forbiddenOptions[strings.ToLower(strings.TrimSpace(key))]
	return forbidden
}

func ValidateHost(host string) error {
	if host == "" {
		return fmt.Errorf("%w: empty host", ErrInvalidHost)
	}
	if err := RejectControlChars(host); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidHost, err)
	}
	if strings.HasPrefix(host, "-") {
		return fmt.Errorf("%w: host must not start with '-'", ErrInvalidHost)
	}
	for i := 0; i < len(host); i++ {
		if !isHostChar(host[i]) {
			return fmt.Errorf("%w: invalid character %q in %q", ErrInvalidHost, host[i], host)
		}
	}
	return nil
}

func isHostChar(c byte) bool {
	return (c >= 'a' && c <= 'z') ||
		(c >= 'A' && c <= 'Z') ||
		(c >= '0' && c <= '9') ||
		c == '.' || c == '-' || c == '_' || c == ':' || c == '[' || c == ']' || c == '%'
}

func ValidateUser(user string) error {
	if user == "" {
		return fmt.Errorf("%w: empty user", ErrInvalidUser)
	}
	if err := RejectControlChars(user); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidUser, err)
	}
	if strings.HasPrefix(user, "-") {
		return fmt.Errorf("%w: user must not start with '-'", ErrInvalidUser)
	}
	for i := 0; i < len(user); i++ {
		c := user[i]
		ok := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == '-'
		if !ok {
			return fmt.Errorf("%w: invalid character %q in %q", ErrInvalidUser, c, user)
		}
	}
	return nil
}

func ValidatePort(port int) error {
	if port < 1 || port > 65535 {
		return fmt.Errorf("%w: port %d out of range 1..65535", ErrInvalidPort, port)
	}
	return nil
}

func ValidatePathArg(p string) error {
	if strings.TrimSpace(p) == "" {
		return fmt.Errorf("%w: empty path", ErrInvalidPath)
	}
	if err := RejectControlChars(p); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidPath, err)
	}
	if strings.HasPrefix(p, "-") {
		return fmt.Errorf("%w: path %q must not start with '-'", ErrInvalidPath, p)
	}
	return nil
}

func ValidateProxyJump(jump string) error {
	if strings.TrimSpace(jump) == "" {
		return fmt.Errorf("%w: empty -J ProxyJump", ErrInvalidArg)
	}
	if err := RejectControlChars(jump); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidArg, err)
	}
	if strings.EqualFold(jump, "none") {
		return nil
	}
	for _, hop := range strings.Split(jump, ",") {
		if hop == "" {
			return fmt.Errorf("%w: empty hop in ProxyJump %q", ErrInvalidArg, jump)
		}
		if err := ValidateJumpHop(hop); err != nil {
			return err
		}
	}
	return nil
}

func ValidateJumpHop(hop string) error {
	hostPart := hop
	if at := strings.IndexByte(hop, '@'); at >= 0 {
		userPart := hop[:at]
		hostPart = hop[at+1:]
		if err := ValidateUser(userPart); err != nil {
			return fmt.Errorf("%w: invalid jump user: %v", ErrInvalidArg, err)
		}
	}
	if strings.HasPrefix(hostPart, "[") {
		closeBracket := strings.IndexByte(hostPart, ']')
		if closeBracket <= 1 {
			return fmt.Errorf("%w: malformed IPv6 jump host %q", ErrInvalidArg, hop)
		}
		addr := hostPart[:closeBracket+1]
		rest := hostPart[closeBracket+1:]
		if err := ValidateHost(addr); err != nil {
			return fmt.Errorf("%w: invalid jump host: %v", ErrInvalidArg, err)
		}
		if rest != "" {
			if !strings.HasPrefix(rest, ":") {
				return fmt.Errorf("%w: malformed jump port in %q", ErrInvalidArg, hop)
			}
			port, err := strconv.Atoi(rest[1:])
			if err != nil || ValidatePort(port) != nil {
				return fmt.Errorf("%w: invalid jump port in %q", ErrInvalidPort, hop)
			}
		}
		return nil
	}
	if colon := strings.LastIndexByte(hostPart, ':'); colon >= 0 {
		port, err := strconv.Atoi(hostPart[colon+1:])
		if err != nil || ValidatePort(port) != nil {
			return fmt.Errorf("%w: invalid jump port in %q", ErrInvalidPort, hop)
		}
		hostPart = hostPart[:colon]
	}
	if err := ValidateHost(hostPart); err != nil {
		return fmt.Errorf("%w: invalid jump host: %v", ErrInvalidArg, err)
	}
	return nil
}

func ValidateOption(opt string) error {
	trimmed := strings.TrimSpace(opt)
	if trimmed == "" {
		return fmt.Errorf("%w: empty -o option", ErrInvalidArg)
	}
	if err := RejectControlChars(opt); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidArg, err)
	}
	if strings.HasPrefix(trimmed, "-") {
		return fmt.Errorf("%w: -o option must not start with '-'", ErrInvalidArg)
	}
	sepIdx := strings.IndexAny(trimmed, "= ")
	if sepIdx <= 0 {
		return fmt.Errorf("%w: malformed -o option %q (expected Key=Value)", ErrInvalidArg, opt)
	}
	key := strings.TrimSpace(trimmed[:sepIdx])
	val := strings.TrimSpace(strings.TrimLeft(trimmed[sepIdx:], "= "))
	if key == "" || val == "" {
		return fmt.Errorf("%w: empty key or value in -o option %q", ErrInvalidArg, opt)
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')) {
			return fmt.Errorf("%w: invalid -o option key %q", ErrInvalidArg, key)
		}
	}
	lowerKey := strings.ToLower(key)
	if IsForbiddenOption(lowerKey) {
		return fmt.Errorf("%w: %q is not allowed", ErrForbiddenOption, key)
	}
	if lowerKey == "proxyjump" {
		return ValidateProxyJump(val)
	}
	return nil
}

func ValidateConfig(cfg HostConfig) error {
	if err := ValidateHost(cfg.Host); err != nil {
		return err
	}
	if cfg.User != "" {
		if err := ValidateUser(cfg.User); err != nil {
			return err
		}
	}
	if cfg.Port != 0 {
		if err := ValidatePort(cfg.Port); err != nil {
			return err
		}
	}
	if cfg.IdentityFile != "" {
		if err := ValidatePathArg(cfg.IdentityFile); err != nil {
			return err
		}
	}
	if cfg.ProxyJump != "" {
		if err := ValidateProxyJump(cfg.ProxyJump); err != nil {
			return err
		}
	}
	if cfg.ConfigFile != "" {
		if err := ValidatePathArg(cfg.ConfigFile); err != nil {
			return err
		}
	}
	for _, opt := range cfg.SSHOptions {
		if err := ValidateOption(opt); err != nil {
			return err
		}
	}
	return nil
}

func BuildRemoteCDExpr(remoteDir string) string {
	if remoteDir == "~" || remoteDir == "~/" {
		return `cd -- "$HOME"`
	}
	if strings.HasPrefix(remoteDir, "~/") {
		return `cd -- "$HOME"/` + QuotePOSIXSingle(remoteDir[2:])
	}
	return "cd -- " + QuotePOSIXSingle(remoteDir)
}

func QuotePOSIXSingle(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func RejectControlChars(s string) error {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == 0 || c == '\r' || c == '\n' || c < 0x20 || c == 0x7f {
			return fmt.Errorf("contains disallowed control byte 0x%02x", c)
		}
	}
	return nil
}

// ParseConfigFile parses an OpenSSH config file (default ~/.ssh/config) into safe concrete candidates.
func ParseConfigFile(configPath string) ([]ConfigCandidate, error) {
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
	defer func() { _ = f.Close() }()
	return ParseConfig(io.LimitReader(f, 1<<20))
}

// ParseConfig parses OpenSSH client config from r without expanding Include or running commands.
func ParseConfig(r io.Reader) ([]ConfigCandidate, error) {
	type hostDraft struct {
		alias  string
		cfg    HostConfig
		unsafe bool
	}

	var drafts []*hostDraft
	byAlias := make(map[string]*hostDraft)
	var active []*hostDraft

	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := stripConfigComment(sc.Text())
		if line == "" {
			continue
		}
		key, val, ok := splitConfigDirective(line)
		if !ok {
			continue
		}
		lowerKey := strings.ToLower(key)
		switch lowerKey {
		case "host":
			active = nil
			for _, pat := range splitConfigFields(val) {
				if !isConcreteHostAlias(pat) {
					continue
				}
				lowerAlias := strings.ToLower(pat)
				d, exists := byAlias[lowerAlias]
				if !exists {
					d = &hostDraft{alias: pat, cfg: HostConfig{Host: pat}}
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
			if IsForbiddenOption(lowerKey) {
				for _, d := range active {
					d.unsafe = true
				}
				continue
			}
			cleanVal := unquoteConfigValue(val)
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

	out := make([]ConfigCandidate, 0, len(drafts))
	for _, d := range drafts {
		if d.unsafe || ValidateConfig(d.cfg) != nil {
			continue
		}
		out = append(out, ConfigCandidate{Alias: d.alias, Config: d.cfg})
	}
	return out, nil
}

func stripConfigComment(line string) string {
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

func splitConfigDirective(line string) (string, string, bool) {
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

func splitConfigFields(val string) []string {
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

func unquoteConfigValue(val string) string {
	val = strings.TrimSpace(val)
	if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
		return val[1 : len(val)-1]
	}
	return val
}

func isConcreteHostAlias(pat string) bool {
	if pat == "" || strings.HasPrefix(pat, "!") || strings.ContainsAny(pat, "*?") {
		return false
	}
	return ValidateHost(pat) == nil
}
