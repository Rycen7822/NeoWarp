package ssh

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/terminal"
)

// DefaultSSHBinary is the local OpenSSH client executable name.
const DefaultSSHBinary = "ssh"

var (
	ErrInvalidBinary    = errors.New("ssh: invalid ssh binary")
	ErrInvalidHost      = errors.New("ssh: invalid host")
	ErrInvalidUser      = errors.New("ssh: invalid user")
	ErrInvalidPort      = errors.New("ssh: invalid port")
	ErrInvalidPath      = errors.New("ssh: invalid path argument")
	ErrInvalidArg       = errors.New("ssh: invalid or disallowed ssh argument")
	ErrForbiddenOption  = errors.New("ssh: forbidden ssh -o directive")
	ErrInvalidRemoteDir = errors.New("ssh: invalid remote directory")
)

// Options provides structured native OpenSSH flags beyond terminal.SSHSpec.
type Options struct {
	ProxyJump     string
	ConfigFile    string
	SSHOptions    []string
	ForceTTY      bool
	DisableTTY    bool
	RemoteCommand []string
}

var allowedBoolFlags = map[string]struct{}{
	"-4": {},
	"-6": {},
	"-A": {},
	"-a": {},
	"-C": {},
	"-K": {},
	"-k": {},
	"-q": {},
	"-T": {},
	"-t": {},
	"-v": {},
	"-X": {},
	"-Y": {},
}

var allowedValueFlags = map[string]struct{}{
	"-D": {},
	"-F": {},
	"-i": {},
	"-J": {},
	"-L": {},
	"-l": {},
	"-o": {},
	"-p": {},
	"-R": {},
}

// forbiddenSSHOptions blocks OpenSSH configuration directives that execute
// local commands or load arbitrary config files from untrusted input.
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

// BuildCommand builds a strictly validated native OpenSSH argv slice for spec
// with zero local shell string concatenation and zero remote runner dependency.
func BuildCommand(spec terminal.SSHSpec) ([]string, error) {
	return BuildCommandWithOptions(spec, Options{})
}

// BuildCommandWithOptions builds a strictly validated native OpenSSH argv slice
// combining spec and structured Options.
func BuildCommandWithOptions(spec terminal.SSHSpec, opts Options) ([]string, error) {
	bin := spec.SSHBinary
	if bin == "" {
		bin = DefaultSSHBinary
	}
	if err := validateBinary(bin); err != nil {
		return nil, err
	}
	if err := validateHost(spec.Host); err != nil {
		return nil, err
	}
	if spec.User != "" {
		if err := validateUser(spec.User); err != nil {
			return nil, err
		}
	}
	if spec.Port != 0 {
		if err := validatePort(spec.Port); err != nil {
			return nil, err
		}
	}
	if spec.IdentityFile != "" {
		if err := validatePathArg(spec.IdentityFile); err != nil {
			return nil, err
		}
	}
	if spec.RemoteDir != "" {
		if err := validateRemoteDir(spec.RemoteDir); err != nil {
			return nil, err
		}
	}
	if opts.ForceTTY && opts.DisableTTY {
		return nil, fmt.Errorf("%w: cannot combine -t and -T", ErrInvalidArg)
	}
	if opts.DisableTTY && spec.RemoteDir != "" && len(opts.RemoteCommand) == 0 {
		return nil, fmt.Errorf("%w: -T cannot be used with interactive RemoteDir", ErrInvalidArg)
	}

	argv := make([]string, 0, 12+len(spec.ExtraArgs)+len(opts.SSHOptions)*2+len(opts.RemoteCommand))
	argv = append(argv, bin)

	needTTY := opts.ForceTTY || (spec.RemoteDir != "" && len(opts.RemoteCommand) == 0)
	hasT := false
	hasUpperT := false
	if needTTY {
		argv = append(argv, "-t")
		hasT = true
	} else if opts.DisableTTY {
		argv = append(argv, "-T")
		hasUpperT = true
	}

	if spec.Port != 0 {
		argv = append(argv, "-p", strconv.Itoa(spec.Port))
	}
	if spec.IdentityFile != "" {
		argv = append(argv, "-i", spec.IdentityFile)
	}
	if opts.ProxyJump != "" {
		if err := validateProxyJump(opts.ProxyJump); err != nil {
			return nil, err
		}
		argv = append(argv, "-J", opts.ProxyJump)
	}
	if opts.ConfigFile != "" {
		if err := validatePathArg(opts.ConfigFile); err != nil {
			return nil, err
		}
		argv = append(argv, "-F", opts.ConfigFile)
	}
	for _, opt := range opts.SSHOptions {
		if err := validateSSHOption(opt); err != nil {
			return nil, err
		}
		argv = append(argv, "-o", opt)
	}

	extraValidated, err := validateExtraArgs(spec.ExtraArgs, spec.Port != 0, spec.User != "", hasT, hasUpperT)
	if err != nil {
		return nil, err
	}
	argv = append(argv, extraValidated...)

	target := spec.Host
	if spec.User != "" {
		target = spec.User + "@" + spec.Host
	}
	// Terminate OpenSSH option parsing before destination as defense-in-depth.
	argv = append(argv, "--", target)

	if err := appendRemoteCommand(&argv, spec.RemoteDir, opts.RemoteCommand); err != nil {
		return nil, err
	}

	return argv, nil
}

func validateExtraArgs(
	args []string,
	hasPort, hasUser, hasT, hasUpperT bool,
) ([]string, error) {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if err := rejectControlChars(arg); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidArg, err)
		}
		if arg == "" || arg == "-" || arg == "--" || !strings.HasPrefix(arg, "-") {
			return nil, fmt.Errorf("%w: unexpected argument %q", ErrInvalidArg, arg)
		}

		if _, ok := allowedBoolFlags[arg]; ok {
			if arg == "-t" {
				if hasUpperT {
					return nil, fmt.Errorf("%w: cannot combine -t and -T", ErrInvalidArg)
				}
				if hasT {
					continue
				}
				hasT = true
			}
			if arg == "-T" {
				if hasT {
					return nil, fmt.Errorf("%w: cannot combine -t and -T", ErrInvalidArg)
				}
				if hasUpperT {
					continue
				}
				hasUpperT = true
			}
			out = append(out, arg)
			continue
		}

		flagName := arg
		var val string
		attached := false
		if len(arg) > 2 {
			candidate := arg[:2]
			if _, ok := allowedValueFlags[candidate]; ok {
				flagName = candidate
				val = arg[2:]
				attached = true
			}
		}

		if _, ok := allowedValueFlags[flagName]; !ok {
			return nil, fmt.Errorf("%w: unsupported flag %q", ErrInvalidArg, arg)
		}

		if !attached {
			if i+1 >= len(args) {
				return nil, fmt.Errorf("%w: flag %q requires a value", ErrInvalidArg, flagName)
			}
			i++
			val = args[i]
		}

		if err := validateFlagValue(flagName, val, &hasPort, &hasUser); err != nil {
			return nil, err
		}
		out = append(out, flagName, val)
	}
	return out, nil
}

func validateFlagValue(flagName, val string, hasPort, hasUser *bool) error {
	if err := rejectControlChars(val); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidArg, err)
	}
	switch flagName {
	case "-p":
		if *hasPort {
			return fmt.Errorf("%w: duplicate -p port option", ErrInvalidPort)
		}
		port, err := strconv.Atoi(val)
		if err != nil {
			return fmt.Errorf("%w: non-numeric port %q", ErrInvalidPort, val)
		}
		if err := validatePort(port); err != nil {
			return err
		}
		*hasPort = true
		return nil
	case "-l":
		if *hasUser {
			return fmt.Errorf("%w: duplicate -l user option", ErrInvalidUser)
		}
		if err := validateUser(val); err != nil {
			return err
		}
		*hasUser = true
		return nil
	case "-i", "-F":
		return validatePathArg(val)
	case "-J":
		return validateProxyJump(val)
	case "-o":
		return validateSSHOption(val)
	case "-L", "-R", "-D":
		return validateForwardSpec(val)
	default:
		return fmt.Errorf("%w: unsupported flag %q", ErrInvalidArg, flagName)
	}
}

func validateBinary(bin string) error {
	if strings.TrimSpace(bin) == "" {
		return fmt.Errorf("%w: empty binary", ErrInvalidBinary)
	}
	if err := rejectControlChars(bin); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidBinary, err)
	}
	if strings.HasPrefix(bin, "-") {
		return fmt.Errorf("%w: binary must not start with '-'", ErrInvalidBinary)
	}
	return nil
}

func validateHost(host string) error {
	if host == "" {
		return fmt.Errorf("%w: empty host", ErrInvalidHost)
	}
	if err := rejectControlChars(host); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidHost, err)
	}
	if strings.HasPrefix(host, "-") {
		return fmt.Errorf("%w: host must not start with '-'", ErrInvalidHost)
	}
	for i := 0; i < len(host); i++ {
		c := host[i]
		if !isHostChar(c) {
			return fmt.Errorf("%w: invalid character %q in %q", ErrInvalidHost, c, host)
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

func validateUser(user string) error {
	if user == "" {
		return fmt.Errorf("%w: empty user", ErrInvalidUser)
	}
	if err := rejectControlChars(user); err != nil {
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

func validatePort(port int) error {
	if port < 1 || port > 65535 {
		return fmt.Errorf("%w: port %d out of range 1..65535", ErrInvalidPort, port)
	}
	return nil
}

func validatePathArg(p string) error {
	if strings.TrimSpace(p) == "" {
		return fmt.Errorf("%w: empty path", ErrInvalidPath)
	}
	if err := rejectControlChars(p); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidPath, err)
	}
	if strings.HasPrefix(p, "-") {
		return fmt.Errorf("%w: path %q must not start with '-'", ErrInvalidPath, p)
	}
	return nil
}

func validateProxyJump(jump string) error {
	if strings.TrimSpace(jump) == "" {
		return fmt.Errorf("%w: empty -J ProxyJump", ErrInvalidArg)
	}
	if err := rejectControlChars(jump); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidArg, err)
	}
	if strings.EqualFold(jump, "none") {
		return nil
	}
	hops := strings.Split(jump, ",")
	for _, hop := range hops {
		if hop == "" {
			return fmt.Errorf("%w: empty hop in ProxyJump %q", ErrInvalidArg, jump)
		}
		if err := validateJumpHop(hop); err != nil {
			return err
		}
	}
	return nil
}

func validateJumpHop(hop string) error {
	hostPart := hop
	if at := strings.IndexByte(hop, '@'); at >= 0 {
		userPart := hop[:at]
		hostPart = hop[at+1:]
		if err := validateUser(userPart); err != nil {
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
		if err := validateHost(addr); err != nil {
			return fmt.Errorf("%w: invalid jump host: %v", ErrInvalidArg, err)
		}
		if rest != "" {
			if !strings.HasPrefix(rest, ":") {
				return fmt.Errorf("%w: malformed jump port in %q", ErrInvalidArg, hop)
			}
			port, err := strconv.Atoi(rest[1:])
			if err != nil || validatePort(port) != nil {
				return fmt.Errorf("%w: invalid jump port in %q", ErrInvalidPort, hop)
			}
		}
		return nil
	}
	if colon := strings.LastIndexByte(hostPart, ':'); colon >= 0 {
		portStr := hostPart[colon+1:]
		hostOnly := hostPart[:colon]
		port, err := strconv.Atoi(portStr)
		if err != nil || validatePort(port) != nil {
			return fmt.Errorf("%w: invalid jump port in %q", ErrInvalidPort, hop)
		}
		hostPart = hostOnly
	}
	if err := validateHost(hostPart); err != nil {
		return fmt.Errorf("%w: invalid jump host: %v", ErrInvalidArg, err)
	}
	return nil
}

func validateSSHOption(opt string) error {
	if strings.TrimSpace(opt) == "" {
		return fmt.Errorf("%w: empty -o option", ErrInvalidArg)
	}
	if err := rejectControlChars(opt); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidArg, err)
	}
	trimmed := strings.TrimSpace(opt)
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
	if _, forbidden := forbiddenSSHOptions[lowerKey]; forbidden {
		return fmt.Errorf("%w: %q is not allowed", ErrForbiddenOption, key)
	}
	if lowerKey == "proxyjump" {
		return validateProxyJump(val)
	}
	return nil
}

func validateForwardSpec(spec string) error {
	if spec == "" || strings.HasPrefix(spec, "-") {
		return fmt.Errorf("%w: invalid port forwarding spec %q", ErrInvalidArg, spec)
	}
	if strings.ContainsAny(spec, " \t\r\n\x00") {
		return fmt.Errorf("%w: port forwarding spec %q must not contain whitespace", ErrInvalidArg, spec)
	}
	return nil
}

func validateRemoteDir(dir string) error {
	if err := rejectControlChars(dir); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidRemoteDir, err)
	}
	return nil
}

func appendRemoteCommand(argv *[]string, remoteDir string, remoteCmd []string) error {
	for _, tok := range remoteCmd {
		if err := rejectControlChars(tok); err != nil {
			return fmt.Errorf("%w: remote command token: %v", ErrInvalidArg, err)
		}
	}
	if remoteDir == "" {
		if len(remoteCmd) > 0 {
			*argv = append(*argv, remoteCmd...)
		}
		return nil
	}

	cdExpr := buildRemoteCDExpr(remoteDir)
	if len(remoteCmd) == 0 {
		*argv = append(*argv, cdExpr+` && exec "${SHELL:-/bin/sh}" -l`)
		return nil
	}

	quoted := make([]string, len(remoteCmd))
	for i, tok := range remoteCmd {
		quoted[i] = quotePOSIXSingle(tok)
	}
	*argv = append(*argv, cdExpr+" && "+strings.Join(quoted, " "))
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

func rejectControlChars(s string) error {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == 0 || c == '\r' || c == '\n' || c < 0x20 || c == 0x7f {
			return fmt.Errorf("contains disallowed control byte 0x%02x", c)
		}
	}
	return nil
}
