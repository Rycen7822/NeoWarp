package ssh

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/Rycen7822/NeoWarp/platform/sshutil"
	"github.com/Rycen7822/NeoWarp/runtime/terminal"
)

const DefaultSSHBinary = "ssh"

var (
	ErrInvalidBinary    = errors.New("ssh: invalid ssh binary")
	ErrInvalidHost      = sshutil.ErrInvalidHost
	ErrInvalidUser      = sshutil.ErrInvalidUser
	ErrInvalidPort      = sshutil.ErrInvalidPort
	ErrInvalidPath      = sshutil.ErrInvalidPath
	ErrInvalidArg       = sshutil.ErrInvalidArg
	ErrForbiddenOption  = sshutil.ErrForbiddenOption
	ErrInvalidRemoteDir = errors.New("ssh: invalid remote directory")
)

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

// BuildCommand builds a validated native OpenSSH argv slice without local shell concatenation.
func BuildCommand(spec terminal.SSHSpec) ([]string, error) {
	return BuildCommandWithOptions(spec, Options{})
}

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

func validateHost(host string) error      { return sshutil.ValidateHost(host) }
func validateUser(user string) error      { return sshutil.ValidateUser(user) }
func validatePort(port int) error         { return sshutil.ValidatePort(port) }
func validatePathArg(p string) error      { return sshutil.ValidatePathArg(p) }
func validateProxyJump(jump string) error { return sshutil.ValidateProxyJump(jump) }
func validateSSHOption(opt string) error  { return sshutil.ValidateOption(opt) }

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
	if err := sshutil.RejectControlChars(dir); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidRemoteDir, err)
	}
	return nil
}

func appendRemoteCommand(argv *[]string, remoteDir string, remoteCmd []string) error {
	for _, tok := range remoteCmd {
		if err := sshutil.RejectControlChars(tok); err != nil {
			return fmt.Errorf("%w: remote command token: %v", ErrInvalidArg, err)
		}
	}
	if remoteDir == "" {
		if len(remoteCmd) > 0 {
			*argv = append(*argv, remoteCmd...)
		}
		return nil
	}

	cdExpr := sshutil.BuildRemoteCDExpr(remoteDir)
	if len(remoteCmd) == 0 {
		*argv = append(*argv, cdExpr+` && exec "${SHELL:-/bin/sh}" -l`)
		return nil
	}

	quoted := make([]string, len(remoteCmd))
	for i, tok := range remoteCmd {
		quoted[i] = sshutil.QuotePOSIXSingle(tok)
	}
	*argv = append(*argv, cdExpr+" && "+strings.Join(quoted, " "))
	return nil
}

func rejectControlChars(s string) error { return sshutil.RejectControlChars(s) }
