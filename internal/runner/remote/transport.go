package remote

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/procutil"
)

// Transport runtime errors.
var (
	ErrTransportClosed  = errors.New("remote: transport closed")
	ErrSSHCommandFailed = errors.New("remote: ssh command failed")
)

const (
	defaultDialTimeout    = 15 * time.Second
	maxCapturedStderrByte = 64 * 1024
)

// TransportConn is an authenticated, encrypted bidirectional stream to a remote
// host (either an SSH stdio tunnel or a mutual TLS connection).
type TransportConn interface {
	io.ReadWriteCloser
	HostID() string
	Kind() TransportKind
	RemoteAddr() string
}

// MTLSServerConfig configures a mutual-TLS listener requiring TLS 1.3+ and
// verified client certificates signed by CACertPath.
type MTLSServerConfig struct {
	ListenAddr     string
	CACertPath     string
	ServerCertPath string
	ServerKeyPath  string
	MinTLSVersion  uint16
}

// Validate checks server mTLS certificate paths and TLS 1.3 minimum.
func (c MTLSServerConfig) Validate() error {
	if strings.TrimSpace(c.ListenAddr) == "" {
		return fmt.Errorf("%w: mtls server listen_addr is required", ErrInsecureTransport)
	}
	if _, _, err := net.SplitHostPort(strings.TrimSpace(c.ListenAddr)); err != nil {
		return fmt.Errorf("%w: invalid mtls listen_addr %q", ErrInsecureTransport, c.ListenAddr)
	}
	if strings.TrimSpace(c.CACertPath) == "" ||
		strings.TrimSpace(c.ServerCertPath) == "" ||
		strings.TrimSpace(c.ServerKeyPath) == "" {
		return fmt.Errorf(
			"%w: mtls server requires ca_cert_path, server_cert_path, and server_key_path",
			ErrInsecureTransport,
		)
	}
	if c.MinTLSVersion != 0 && c.MinTLSVersion < tls.VersionTLS13 {
		return fmt.Errorf(
			"%w: mtls server min_tls_version 0x%x must be >= TLS 1.3",
			ErrInsecureTransport, c.MinTLSVersion,
		)
	}
	return nil
}

// BuildMTLSClientConfig validates cfg and builds a strict mutual-TLS client
// tls.Config enforcing TLS 1.3 minimum, CA verification, and client cert auth.
func BuildMTLSClientConfig(cfg MTLSConfig) (*tls.Config, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	minVer := cfg.EffectiveMinTLSVersion()
	if minVer < tls.VersionTLS13 {
		return nil, fmt.Errorf(
			"%w: mtls requires TLS 1.3 minimum (got 0x%x)",
			ErrInsecureTransport, minVer,
		)
	}
	caPool, err := loadCertPool(cfg.CACertPath)
	if err != nil {
		return nil, fmt.Errorf("%w: load ca cert: %v", ErrInsecureTransport, err)
	}
	clientCert, err := tls.LoadX509KeyPair(cfg.ClientCertPath, cfg.ClientKeyPath)
	if err != nil {
		return nil, fmt.Errorf("%w: load client keypair: %v", ErrInsecureTransport, err)
	}
	return &tls.Config{
		MinVersion:         minVer,
		InsecureSkipVerify: false,
		ServerName:         strings.TrimSpace(cfg.ServerName),
		RootCAs:            caPool,
		Certificates:       []tls.Certificate{clientCert},
	}, nil
}

// BuildMTLSServerConfig validates cfg and builds a strict mutual-TLS server
// tls.Config requiring client certificates verified against CACertPath.
func BuildMTLSServerConfig(cfg MTLSServerConfig) (*tls.Config, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	minVer := cfg.MinTLSVersion
	if minVer == 0 {
		minVer = tls.VersionTLS13
	}
	caPool, err := loadCertPool(cfg.CACertPath)
	if err != nil {
		return nil, fmt.Errorf("%w: load server ca cert: %v", ErrInsecureTransport, err)
	}
	serverCert, err := tls.LoadX509KeyPair(cfg.ServerCertPath, cfg.ServerKeyPath)
	if err != nil {
		return nil, fmt.Errorf("%w: load server keypair: %v", ErrInsecureTransport, err)
	}
	return &tls.Config{
		MinVersion:   minVer,
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    caPool,
		Certificates: []tls.Certificate{serverCert},
	}, nil
}

func loadCertPool(path string) (*x509.CertPool, error) {
	pemBytes, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pemBytes) {
		return nil, fmt.Errorf("no valid PEM certificates in %q", path)
	}
	return pool, nil
}

// MTLSListener accepts mutual-TLS connections and tracks active connections
// for clean, leak-free teardown.
type MTLSListener struct {
	ln     net.Listener
	tlsCfg *tls.Config

	mu     sync.Mutex
	closed bool
	conns  map[*trackedTLSConn]struct{}
}

type trackedTLSConn struct {
	*tls.Conn
	owner     *MTLSListener
	closeOnce sync.Once
}

func (c *trackedTLSConn) Close() error {
	var err error
	c.closeOnce.Do(func() {
		c.owner.untrack(c)
		err = c.Conn.Close()
	})
	return err
}

// ListenMTLS binds a TCP listener protected by mutual TLS 1.3+.
func ListenMTLS(cfg MTLSServerConfig) (*MTLSListener, error) {
	tlsCfg, err := BuildMTLSServerConfig(cfg)
	if err != nil {
		return nil, err
	}
	rawLn, err := net.Listen("tcp", strings.TrimSpace(cfg.ListenAddr))
	if err != nil {
		return nil, fmt.Errorf("remote: listen mtls %s: %w", cfg.ListenAddr, err)
	}
	return &MTLSListener{
		ln:     rawLn,
		tlsCfg: tlsCfg,
		conns:  make(map[*trackedTLSConn]struct{}),
	}, nil
}

// Addr returns the listener's bound network address.
func (l *MTLSListener) Addr() net.Addr {
	return l.ln.Addr()
}

// Accept waits for the next client connection and completes the mutual-TLS
// handshake before returning. Unauthenticated or invalid peers are rejected
// and closed immediately.
func (l *MTLSListener) Accept(ctx context.Context) (net.Conn, error) {
	rawConn, err := l.ln.Accept()
	if err != nil {
		return nil, err
	}
	tlsConn := tls.Server(rawConn, l.tlsCfg.Clone())
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		_ = tlsConn.Close()
		return nil, fmt.Errorf("%w: mtls server handshake failed: %v", ErrInsecureTransport, err)
	}
	state := tlsConn.ConnectionState()
	if state.Version < tls.VersionTLS13 || len(state.VerifiedChains) == 0 {
		_ = tlsConn.Close()
		return nil, fmt.Errorf("%w: mtls client certificate verification incomplete", ErrInsecureTransport)
	}
	tracked := &trackedTLSConn{Conn: tlsConn, owner: l}
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		_ = tlsConn.Close()
		return nil, ErrTransportClosed
	}
	l.conns[tracked] = struct{}{}
	l.mu.Unlock()
	return tracked, nil
}

func (l *MTLSListener) untrack(c *trackedTLSConn) {
	l.mu.Lock()
	delete(l.conns, c)
	l.mu.Unlock()
}

// ActiveConnections returns the number of currently open accepted connections.
func (l *MTLSListener) ActiveConnections() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.conns)
}

// Close stops accepting new connections and closes every active server socket.
func (l *MTLSListener) Close() error {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil
	}
	l.closed = true
	active := make([]*trackedTLSConn, 0, len(l.conns))
	for c := range l.conns {
		active = append(active, c)
	}
	l.conns = make(map[*trackedTLSConn]struct{})
	l.mu.Unlock()

	var errs []error
	if err := l.ln.Close(); err != nil {
		errs = append(errs, err)
	}
	for _, c := range active {
		if err := c.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

type mtlsConn struct {
	hostID    string
	remote    string
	conn      *tls.Conn
	onClose   func()
	closeOnce sync.Once
}

func (c *mtlsConn) Read(p []byte) (int, error)  { return c.conn.Read(p) }
func (c *mtlsConn) Write(p []byte) (int, error) { return c.conn.Write(p) }
func (c *mtlsConn) HostID() string              { return c.hostID }
func (c *mtlsConn) Kind() TransportKind         { return TransportMTLS }
func (c *mtlsConn) RemoteAddr() string          { return c.remote }

func (c *mtlsConn) Close() error {
	var err error
	c.closeOnce.Do(func() {
		err = c.conn.Close()
		if c.onClose != nil {
			c.onClose()
		}
	})
	return err
}

// DialMTLS establishes a mutual-TLS 1.3+ connection to cfg.Endpoint.
func DialMTLS(ctx context.Context, hostID string, cfg MTLSConfig, timeout time.Duration) (TransportConn, error) {
	if !isSafeToken(hostID) {
		return nil, fmt.Errorf("%w: invalid host_id %q", ErrInsecureTransport, hostID)
	}
	tlsCfg, err := BuildMTLSClientConfig(cfg)
	if err != nil {
		return nil, err
	}
	if timeout <= 0 {
		timeout = defaultDialTimeout
	}
	dialer := &tls.Dialer{
		NetDialer: &net.Dialer{Timeout: timeout},
		Config:    tlsCfg,
	}
	raw, err := dialer.DialContext(ctx, "tcp", strings.TrimSpace(cfg.Endpoint))
	if err != nil {
		return nil, fmt.Errorf("remote: dial mtls %s: %w", cfg.Endpoint, err)
	}
	tc, ok := raw.(*tls.Conn)
	if !ok {
		_ = raw.Close()
		return nil, fmt.Errorf("%w: unexpected non-TLS connection", ErrInsecureTransport)
	}
	state := tc.ConnectionState()
	if state.Version < tls.VersionTLS13 || len(state.VerifiedChains) == 0 {
		_ = tc.Close()
		return nil, fmt.Errorf("%w: server TLS handshake did not satisfy TLS 1.3 + verified CA", ErrInsecureTransport)
	}
	return &mtlsConn{
		hostID: hostID,
		remote: tc.RemoteAddr().String(),
		conn:   tc,
	}, nil
}

// ShellQuote wraps s in POSIX single quotes so it cannot trigger shell expansion.
func ShellQuote(s string) string {
	if s == "" {
		return "''"
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// BuildSSHArgs constructs hardened, non-interactive OpenSSH arguments for either
// remote command execution over stdio or loopback stdio forwarding (-W).
// Remote arguments are individually POSIX single-quoted to prevent shell injection.
func BuildSSHArgs(cfg SSHTunnelConfig, remoteArgv []string) ([]string, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	for i, arg := range remoteArgv {
		if strings.ContainsRune(arg, '\x00') {
			return nil, fmt.Errorf("%w: remote argv[%d] contains NUL byte", ErrInsecureTransport, i)
		}
	}

	args := []string{
		"-T",
		"-o", "BatchMode=yes",
		"-o", "StrictHostKeyChecking=yes",
		"-o", "UserKnownHostsFile=" + cfg.KnownHostsPath,
		"-o", "ForwardAgent=no",
		"-o", "ClearAllForwardings=yes",
		"-p", strconv.Itoa(cfg.Port),
	}
	if strings.TrimSpace(cfg.IdentityFile) != "" {
		args = append(args, "-i", cfg.IdentityFile, "-o", "IdentitiesOnly=yes")
	}
	if !cfg.UseSSHAgent {
		args = append(args, "-o", "IdentityAgent=none")
	}
	if cfg.ConnectTimeout > 0 {
		secs := int(cfg.ConnectTimeout / time.Second)
		if secs < 1 {
			secs = 1
		}
		args = append(args, "-o", "ConnectTimeout="+strconv.Itoa(secs))
	}

	if len(remoteArgv) == 0 {
		if cfg.RemoteForwardSocket == "" {
			return nil, fmt.Errorf(
				"%w: ssh tunnel requires remote command argv or remote_forward_socket",
				ErrInsecureTransport,
			)
		}
		if strings.HasPrefix(cfg.RemoteForwardSocket, "/") {
			// StreamLocal stdio proxy isn't universal across OpenSSH -W; reject unless host:port
			// or explicit remote command is supplied.
			return nil, fmt.Errorf(
				"%w: ssh stdio forward without remote command requires loopback host:port (got %q)",
				ErrInsecureTransport, cfg.RemoteForwardSocket,
			)
		}
		args = append(args, "-W", cfg.RemoteForwardSocket)
	}

	args = append(args, cfg.User+"@"+cfg.Host)
	if len(remoteArgv) > 0 {
		quoted := make([]string, len(remoteArgv))
		for i, a := range remoteArgv {
			quoted[i] = ShellQuote(a)
		}
		args = append(args, "--", strings.Join(quoted, " "))
	}
	return args, nil
}

// SSHProcess abstracts an active SSH stdio subprocess for deterministic testing.
type SSHProcess interface {
	Stdin() io.WriteCloser
	Stdout() io.ReadCloser
	Stderr() io.Reader
	Wait() error
	Kill() error
}

// SSHLauncher starts an SSH subprocess with stdio pipes.
type SSHLauncher interface {
	Start(ctx context.Context, binary string, args []string) (SSHProcess, error)
}

type execSSHLauncher struct{}

type execSSHProcess struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	stderr io.ReadCloser
}

func (p *execSSHProcess) Stdin() io.WriteCloser { return p.stdin }
func (p *execSSHProcess) Stdout() io.ReadCloser { return p.stdout }
func (p *execSSHProcess) Stderr() io.Reader     { return p.stderr }
func (p *execSSHProcess) Wait() error           { return p.cmd.Wait() }
func (p *execSSHProcess) Kill() error {
	if p.cmd.Process == nil {
		return nil
	}
	err := p.cmd.Process.Kill()
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return err
}

func (execSSHLauncher) Start(ctx context.Context, binary string, args []string) (SSHProcess, error) {
	cmd := exec.CommandContext(ctx, binary, args...)
	procutil.HideWindow(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		return nil, err
	}
	return &execSSHProcess{
		cmd:    cmd,
		stdin:  stdin,
		stdout: stdout,
		stderr: stderr,
	}, nil
}

// SSHDialOptions configures SSH stdio tunnel creation.
type SSHDialOptions struct {
	SSHBinary  string
	RemoteArgv []string
	Launcher   SSHLauncher
}

type sshTunnelConn struct {
	hostID     string
	remote     string
	proc       SSHProcess
	cancel     context.CancelFunc
	onClose    func()
	stderrDone chan struct{}
	stderrMu   sync.Mutex
	stderrBuf  bytes.Buffer
	closeOnce  sync.Once
	closeErr   error
}

func (c *sshTunnelConn) Read(p []byte) (int, error)  { return c.proc.Stdout().Read(p) }
func (c *sshTunnelConn) Write(p []byte) (int, error) { return c.proc.Stdin().Write(p) }
func (c *sshTunnelConn) HostID() string              { return c.hostID }
func (c *sshTunnelConn) Kind() TransportKind         { return TransportSSHTunnel }
func (c *sshTunnelConn) RemoteAddr() string          { return c.remote }

// StderrSummary returns any captured diagnostic stderr output from the SSH process.
func (c *sshTunnelConn) StderrSummary() string {
	c.stderrMu.Lock()
	defer c.stderrMu.Unlock()
	return strings.TrimSpace(c.stderrBuf.String())
}

func (c *sshTunnelConn) Close() error {
	c.closeOnce.Do(func() {
		var errs []error
		if c.cancel != nil {
			c.cancel()
		}
		if err := c.proc.Stdin().Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			errs = append(errs, err)
		}
		if err := c.proc.Stdout().Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			errs = append(errs, err)
		}
		if err := c.proc.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			errs = append(errs, err)
		}
		_ = c.proc.Wait()
		<-c.stderrDone
		if c.onClose != nil {
			c.onClose()
		}
		c.closeErr = errors.Join(errs...)
	})
	return c.closeErr
}

// DialSSHTunnel opens an authenticated SSH stdio tunnel to cfg.Host.
func DialSSHTunnel(
	ctx context.Context,
	hostID string,
	cfg SSHTunnelConfig,
	opts SSHDialOptions,
) (TransportConn, error) {
	if !isSafeToken(hostID) {
		return nil, fmt.Errorf("%w: invalid host_id %q", ErrInsecureTransport, hostID)
	}
	args, err := BuildSSHArgs(cfg, opts.RemoteArgv)
	if err != nil {
		return nil, err
	}
	sshBin := opts.SSHBinary
	if sshBin == "" {
		sshBin = "ssh"
	}
	launcher := opts.Launcher
	if launcher == nil {
		launcher = execSSHLauncher{}
	}
	procCtx, cancel := context.WithCancel(ctx)
	proc, err := launcher.Start(procCtx, sshBin, args)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("remote: start ssh tunnel to %s:%d: %w", cfg.Host, cfg.Port, err)
	}
	conn := &sshTunnelConn{
		hostID:     hostID,
		remote:     net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)),
		proc:       proc,
		cancel:     cancel,
		stderrDone: make(chan struct{}),
	}
	go func() {
		defer close(conn.stderrDone)
		if r := proc.Stderr(); r != nil {
			limited := io.LimitReader(r, maxCapturedStderrByte)
			var tmp bytes.Buffer
			_, _ = io.Copy(&tmp, limited)
			conn.stderrMu.Lock()
			_, _ = conn.stderrBuf.Write(tmp.Bytes())
			conn.stderrMu.Unlock()
		}
	}()
	return conn, nil
}

// DialOptions configures TransportManager.Dial across SSH tunnel and mTLS endpoints.
type DialOptions struct {
	SSH     SSHDialOptions
	Timeout time.Duration
}

// TransportManager dials authenticated SSH tunnel or mTLS connections and tracks
// all active connections so Teardown closes every socket and subprocess cleanly.
type TransportManager struct {
	mu     sync.Mutex
	closed bool
	conns  map[TransportConn]struct{}
}

// NewTransportManager returns an empty TransportManager.
func NewTransportManager() *TransportManager {
	return &TransportManager{
		conns: make(map[TransportConn]struct{}),
	}
}

// Dial validates ep (rejecting raw TCP or disabled verification) and establishes
// an authenticated TransportConn tracked by m.
func (m *TransportManager) Dial(ctx context.Context, ep EndpointSpec, opts DialOptions) (TransportConn, error) {
	if err := ep.Validate(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, ErrTransportClosed
	}
	m.mu.Unlock()

	var (
		conn TransportConn
		err  error
	)
	switch ep.Transport {
	case TransportSSHTunnel:
		conn, err = DialSSHTunnel(ctx, ep.HostID, *ep.SSH, opts.SSH)
	case TransportMTLS:
		conn, err = DialMTLS(ctx, ep.HostID, *ep.MTLS, opts.Timeout)
	default:
		return nil, fmt.Errorf("%w: unsupported transport %q", ErrInsecureTransport, ep.Transport)
	}
	if err != nil {
		return nil, err
	}

	wrapped := &managedTransportConn{
		TransportConn: conn,
		manager:       m,
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		_ = conn.Close()
		return nil, ErrTransportClosed
	}
	m.conns[wrapped] = struct{}{}
	m.mu.Unlock()
	return wrapped, nil
}

type managedTransportConn struct {
	TransportConn
	manager   *TransportManager
	closeOnce sync.Once
	closeErr  error
}

func (c *managedTransportConn) Close() error {
	c.closeOnce.Do(func() {
		c.manager.untrack(c)
		c.closeErr = c.TransportConn.Close()
	})
	return c.closeErr
}

func (m *TransportManager) untrack(c TransportConn) {
	m.mu.Lock()
	delete(m.conns, c)
	m.mu.Unlock()
}

// ActiveCount returns the number of currently open managed connections.
func (m *TransportManager) ActiveCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.conns)
}

// Close tears down all open SSH tunnels and mTLS sockets and prevents new dials.
func (m *TransportManager) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	active := make([]TransportConn, 0, len(m.conns))
	for c := range m.conns {
		active = append(active, c)
	}
	m.conns = make(map[TransportConn]struct{})
	m.mu.Unlock()

	var errs []error
	for _, c := range active {
		if err := c.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
