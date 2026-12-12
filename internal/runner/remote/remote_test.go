package remote

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/runner"
	"github.com/Rycen7822/NeoWarp/internal/runner/journal"
	"github.com/Rycen7822/NeoWarp/internal/runner/mux"
)

type testPKI struct {
	caPath         string
	serverCertPath string
	serverKeyPath  string
	clientCertPath string
	clientKeyPath  string
	rogueCertPath  string
	rogueKeyPath   string
	caPool         *x509.CertPool
}

func generateTestPKI(t *testing.T) testPKI {
	t.Helper()
	dir := t.TempDir()

	caKey, caCert, caPEM := makeTestCA(t, "NeoWarp Test CA")
	rogueKey, rogueCert, _ := makeTestCA(t, "Rogue Untrusted CA")

	srvCertPEM, srvKeyPEM := makeLeafCert(t, caKey, caCert, "runner.local.test", true, []net.IP{net.ParseIP("127.0.0.1")})
	cliCertPEM, cliKeyPEM := makeLeafCert(t, caKey, caCert, "neowarp-client", false, nil)
	rogueCliPEM, rogueCliKeyPEM := makeLeafCert(t, rogueKey, rogueCert, "rogue-client", false, nil)

	writeFile := func(name string, data []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		return p
	}

	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		t.Fatal("append CA PEM failed")
	}

	return testPKI{
		caPath:         writeFile("ca.pem", caPEM),
		serverCertPath: writeFile("server.pem", srvCertPEM),
		serverKeyPath:  writeFile("server.key", srvKeyPEM),
		clientCertPath: writeFile("client.pem", cliCertPEM),
		clientKeyPath:  writeFile("client.key", cliKeyPEM),
		rogueCertPath:  writeFile("rogue.pem", rogueCliPEM),
		rogueKeyPath:   writeFile("rogue.key", rogueCliKeyPEM),
		caPool:         pool,
	}
}

func makeTestCA(t *testing.T, cn string) (*ecdsa.PrivateKey, *x509.Certificate, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create CA cert: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse CA cert: %v", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return key, cert, pemBytes
}

func makeLeafCert(
	t *testing.T,
	caKey *ecdsa.PrivateKey,
	caCert *x509.Certificate,
	cn string,
	isServer bool,
	ips []net.IP,
) ([]byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate leaf key: %v", err)
	}
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		t.Fatalf("serial: %v", err)
	}
	usage := x509.ExtKeyUsageClientAuth
	var dnsNames []string
	if isServer {
		usage = x509.ExtKeyUsageServerAuth
		dnsNames = []string{cn}
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: cn},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{usage},
		DNSNames:     dnsNames,
		IPAddresses:  ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &key.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create leaf cert: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}

func TestLoopbackMTLSValidAndRejectedPeersAndCleanTeardown(t *testing.T) {
	pki := generateTestPKI(t)
	baseGoroutines := runtime.NumGoroutine()

	ln, err := ListenMTLS(MTLSServerConfig{
		ListenAddr:     "127.0.0.1:0",
		CACertPath:     pki.caPath,
		ServerCertPath: pki.serverCertPath,
		ServerKeyPath:  pki.serverKeyPath,
	})
	if err != nil {
		t.Fatalf("ListenMTLS failed: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var serverWG sync.WaitGroup
	var rejectedCount atomic.Int32
	serverWG.Add(1)
	go func() {
		defer serverWG.Done()
		for {
			conn, acceptErr := ln.Accept(ctx)
			if acceptErr != nil {
				if errors.Is(acceptErr, ErrInsecureTransport) {
					rejectedCount.Add(1)
					continue
				}
				return
			}
			serverWG.Add(1)
			go func(c net.Conn) {
				defer serverWG.Done()
				defer c.Close()
				m := mux.New(c, mux.Options{LogWriter: io.Discard})
				m.Handle("remote.ping", func(_ context.Context, _ json.RawMessage) (any, error) {
					return map[string]string{"pong": "mtls-ok"}, nil
				})
				m.Start()
				<-m.Done()
			}(conn)
		}
	}()

	mgr := NewTransportManager()
	addr := ln.Addr().String()

	// 1. Valid mTLS connection succeeds over TLS 1.3 and runs runner mux RPC cleanly.
	validEp := EndpointSpec{
		HostID:    "cluster-mtls-loopback",
		Transport: TransportMTLS,
		MTLS: &MTLSConfig{
			Endpoint:       addr,
			ServerName:     "runner.local.test",
			CACertPath:     pki.caPath,
			ClientCertPath: pki.clientCertPath,
			ClientKeyPath:  pki.clientKeyPath,
		},
	}
	conn, err := mgr.Dial(ctx, validEp, DialOptions{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("valid mTLS dial failed: %v", err)
	}
	if conn.Kind() != TransportMTLS || mgr.ActiveCount() != 1 {
		t.Fatalf("unexpected conn kind=%q active=%d", conn.Kind(), mgr.ActiveCount())
	}

	clientMux := mux.New(conn, mux.Options{LogWriter: io.Discard})
	clientMux.Start()
	var pong map[string]string
	if err := clientMux.Call(ctx, "remote.ping", nil, &pong); err != nil {
		t.Fatalf("mux call over mTLS failed: %v", err)
	}
	if pong["pong"] != "mtls-ok" {
		t.Fatalf("unexpected pong: %+v", pong)
	}
	_ = clientMux.Close()

	// 2. Missing client certificate must be rejected by server.
	noCertDialer := &tls.Dialer{
		NetDialer: &net.Dialer{Timeout: 3 * time.Second},
		Config: &tls.Config{
			MinVersion: tls.VersionTLS13,
			ServerName: "runner.local.test",
			RootCAs:    pki.caPool,
		},
	}
	badConn, dialErr := noCertDialer.DialContext(ctx, "tcp", addr)
	if dialErr == nil {
		// In TLS 1.3 the server sends certificate_required alert after handshake completes on client side.
		_, readErr := badConn.Read(make([]byte, 16))
		_ = badConn.Close()
		if readErr == nil {
			t.Fatal("expected server rejection for missing client certificate, got nil read error")
		}
	}

	// 3. Wrong/rogue CA client certificate must be rejected by server.
	rogueEp := EndpointSpec{
		HostID:    "cluster-mtls-rogue",
		Transport: TransportMTLS,
		MTLS: &MTLSConfig{
			Endpoint:       addr,
			ServerName:     "runner.local.test",
			CACertPath:     pki.caPath,
			ClientCertPath: pki.rogueCertPath,
			ClientKeyPath:  pki.rogueKeyPath,
		},
	}
	rogueConn, rogueErr := mgr.Dial(ctx, rogueEp, DialOptions{Timeout: 3 * time.Second})
	if rogueErr == nil {
		_, readErr := rogueConn.Read(make([]byte, 16))
		_ = rogueConn.Close()
		if readErr == nil {
			t.Fatal("expected server rejection for untrusted client cert, got nil read error")
		}
	}

	// 4. Plain unauthenticated TCP, InsecureSkipVerify, and TLS 1.2 downgrade rejected client-side.
	for _, badEp := range []EndpointSpec{
		{HostID: "raw-tcp", Transport: TransportKind("tcp")},
		{
			HostID:    "skip-verify",
			Transport: TransportMTLS,
			MTLS: &MTLSConfig{
				Endpoint:           addr,
				ServerName:         "runner.local.test",
				CACertPath:         pki.caPath,
				ClientCertPath:     pki.clientCertPath,
				ClientKeyPath:      pki.clientKeyPath,
				InsecureSkipVerify: true,
			},
		},
		{
			HostID:    "tls12-downgrade",
			Transport: TransportMTLS,
			MTLS: &MTLSConfig{
				Endpoint:       addr,
				ServerName:     "runner.local.test",
				CACertPath:     pki.caPath,
				ClientCertPath: pki.clientCertPath,
				ClientKeyPath:  pki.clientKeyPath,
				MinTLSVersion:  tls.VersionTLS12,
			},
		},
	} {
		if _, err := mgr.Dial(ctx, badEp, DialOptions{}); !errors.Is(err, ErrInsecureTransport) {
			t.Fatalf("endpoint %s: expected ErrInsecureTransport, got %v", badEp.HostID, err)
		}
	}

	// 5. Clean teardown closes all connections and stops server goroutines with zero leaks.
	if err := mgr.Close(); err != nil {
		t.Fatalf("mgr.Close: %v", err)
	}
	if err := ln.Close(); err != nil {
		t.Fatalf("ln.Close: %v", err)
	}
	serverWG.Wait()

	if mgr.ActiveCount() != 0 {
		t.Fatalf("expected 0 active client conns after Close, got %d", mgr.ActiveCount())
	}
	if ln.ActiveConnections() != 0 {
		t.Fatalf("expected 0 active server conns after Close, got %d", ln.ActiveConnections())
	}
	if rejectedCount.Load() < 2 {
		t.Fatalf("expected server to reject >= 2 invalid client cert attempts, got %d", rejectedCount.Load())
	}

	waitForGoroutines(t, baseGoroutines+2, 2*time.Second)
}

type fakeSSHProcess struct {
	stdinW   *io.PipeWriter
	stdoutR  *io.PipeReader
	stderrR  *io.PipeReader
	stderrW  *io.PipeWriter
	killed   atomic.Bool
	waitDone chan struct{}
}

func (p *fakeSSHProcess) Stdin() io.WriteCloser { return p.stdinW }
func (p *fakeSSHProcess) Stdout() io.ReadCloser { return p.stdoutR }
func (p *fakeSSHProcess) Stderr() io.Reader     { return p.stderrR }
func (p *fakeSSHProcess) Kill() error {
	p.killed.Store(true)
	_ = p.stderrW.Close()
	select {
	case <-p.waitDone:
	default:
		close(p.waitDone)
	}
	return nil
}
func (p *fakeSSHProcess) Wait() error {
	<-p.waitDone
	return nil
}

type fakeSSHLauncher struct {
	mu       sync.Mutex
	lastBin  string
	lastArgs []string
	proc     *fakeSSHProcess
}

func (l *fakeSSHLauncher) Start(_ context.Context, binary string, args []string) (SSHProcess, error) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()

	proc := &fakeSSHProcess{
		stdinW:   inW,
		stdoutR:  outR,
		stderrR:  errR,
		stderrW:  errW,
		waitDone: make(chan struct{}),
	}
	go func() {
		_, _ = io.WriteString(errW, "ssh tunnel active\n")
		_, _ = io.Copy(outW, inR)
		_ = outW.Close()
		_ = errW.Close()
	}()

	l.mu.Lock()
	l.lastBin = binary
	l.lastArgs = append([]string(nil), args...)
	l.proc = proc
	l.mu.Unlock()
	return proc, nil
}

func TestSSHTunnelBuildArgsAndCleanTeardown(t *testing.T) {
	baseGoroutines := runtime.NumGoroutine()
	ep := validSSHEndpoint()

	// Hardened argv + strict single-quoting prevents shell injection.
	args, err := BuildSSHArgs(*ep.SSH, []string{
		"/home/researcher/.cache/neowarp/bin/0.4.0-abcdef012345/neowarp-runner",
		"--flag",
		"safe; rm -rf / && $(whoami) 'quote'",
	})
	if err != nil {
		t.Fatalf("BuildSSHArgs failed: %v", err)
	}
	joined := strings.Join(args, " ")
	for _, mustContain := range []string{
		"-T",
		"BatchMode=yes",
		"StrictHostKeyChecking=yes",
		"UserKnownHostsFile=/home/me/.ssh/known_hosts",
		"ForwardAgent=no",
		"IdentitiesOnly=yes",
		"IdentityAgent=none",
		"researcher@login.cluster.internal",
	} {
		if !strings.Contains(joined, mustContain) {
			t.Fatalf("expected %q in ssh args: %q", mustContain, joined)
		}
	}
	if !strings.Contains(args[len(args)-1], `'safe; rm -rf / && $(whoami) '\''quote'\'''`) {
		t.Fatalf("remote arg not safely single-quoted: %q", args[len(args)-1])
	}

	// Stdio forward mode (-W loopback:port) without remote command.
	fwdArgs, err := BuildSSHArgs(*ep.SSH, nil)
	if err != nil {
		t.Fatalf("BuildSSHArgs forward mode failed: %v", err)
	}
	if !strings.Contains(strings.Join(fwdArgs, " "), "-W 127.0.0.1:49152") {
		t.Fatalf("expected -W loopback forward, got %v", fwdArgs)
	}

	launcher := &fakeSSHLauncher{}
	mgr := NewTransportManager()
	conn, err := mgr.Dial(context.Background(), ep, DialOptions{
		SSH: SSHDialOptions{
			SSHBinary:  "ssh",
			RemoteArgv: []string{"/opt/neowarp-runner"},
			Launcher:   launcher,
		},
	})
	if err != nil {
		t.Fatalf("Dial SSH tunnel failed: %v", err)
	}
	if conn.Kind() != TransportSSHTunnel || mgr.ActiveCount() != 1 {
		t.Fatalf("unexpected SSH conn kind=%q active=%d", conn.Kind(), mgr.ActiveCount())
	}

	payload := []byte("hello-ssh-mux")
	if _, err := conn.Write(payload); err != nil {
		t.Fatalf("ssh write: %v", err)
	}
	buf := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatalf("ssh read: %v", err)
	}
	if string(buf) != string(payload) {
		t.Fatalf("echo = %q, want %q", string(buf), string(payload))
	}

	if err := mgr.Close(); err != nil {
		t.Fatalf("mgr.Close: %v", err)
	}
	if mgr.ActiveCount() != 0 {
		t.Fatalf("expected 0 active conns after teardown, got %d", mgr.ActiveCount())
	}
	if !launcher.proc.killed.Load() {
		t.Fatal("expected SSH process to be killed on teardown")
	}
	waitForGoroutines(t, baseGoroutines+2, 2*time.Second)
}

type fakeRemoteHost struct {
	mu           sync.Mutex
	files        map[string][]byte
	removedTags  []string
	activeBinary string
	execCalls    [][]string
	failAll      error
}

func newFakeRemoteHost() *fakeRemoteHost {
	return &fakeRemoteHost{files: make(map[string][]byte)}
}

func (h *fakeRemoteHost) Exec(
	_ context.Context,
	_ EndpointSpec,
	remoteArgv []string,
	stdin io.Reader,
) ([]byte, []byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.failAll != nil {
		return nil, []byte(h.failAll.Error()), h.failAll
	}
	h.execCalls = append(h.execCalls, append([]string(nil), remoteArgv...))

	if len(remoteArgv) >= 4 && remoteArgv[0] == "/bin/sh" && remoteArgv[1] == "-c" {
		tag := remoteArgv[3]
		switch tag {
		case "neowarp-remote-verify":
			target := remoteArgv[4]
			data, ok := h.files[target]
			if !ok {
				return nil, []byte("runner binary missing"), errors.New("exit 3")
			}
			sum := sha256.Sum256(data)
			return []byte(hex.EncodeToString(sum[:]) + "\n"), nil, nil

		case "neowarp-remote-deploy":
			root, verTag, expectedSizeStr, expectedSHA := remoteArgv[4], remoteArgv[5], remoteArgv[6], remoteArgv[7]
			body, err := io.ReadAll(stdin)
			if err != nil {
				return nil, []byte(err.Error()), err
			}
			if fmt.Sprintf("%d", len(body)) != expectedSizeStr {
				return nil, []byte("size mismatch"), errors.New("exit 1")
			}
			sum := sha256.Sum256(body)
			actualSHA := hex.EncodeToString(sum[:])
			if actualSHA != expectedSHA {
				return nil, []byte("sha256 mismatch"), errors.New("exit 2")
			}
			target := root + "/" + verTag + "/" + runnerBinaryName
			h.files[target] = body
			return []byte(target + " " + actualSHA + "\n"), nil, nil

		case "neowarp-remote-cleanup":
			base := remoteArgv[4]
			keep := make(map[string]struct{})
			for _, k := range remoteArgv[5:] {
				keep[k] = struct{}{}
			}
			var removed []string
			for p := range h.files {
				if !strings.HasPrefix(p, base+"/") {
					continue
				}
				rest := strings.TrimPrefix(p, base+"/")
				ver := strings.SplitN(rest, "/", 2)[0]
				if _, ok := keep[ver]; ok || p == h.activeBinary {
					continue
				}
				delete(h.files, p)
				removed = append(removed, ver)
			}
			h.removedTags = append(h.removedTags, removed...)
			return []byte(strings.Join(removed, "\n") + "\n"), nil, nil
		}
	}
	return nil, []byte("unsupported command"), errors.New("unsupported")
}

func TestControlledRemoteDeploySHA256VerificationAndCleanup(t *testing.T) {
	binBytes := []byte("#!/bin/sh\necho neowarp-runner-v0.4.0\n")
	sum := sha256.Sum256(binBytes)
	binSHA := hex.EncodeToString(sum[:])

	host := newFakeRemoteHost()
	installRoot := "/home/researcher/.cache/neowarp/bin"
	// Seed an old unreferenced version and an active in-use version.
	host.files[installRoot+"/0.3.0-111111111111/neowarp-runner"] = []byte("old-unused")
	activeOld := installRoot + "/0.3.5-222222222222/neowarp-runner"
	host.files[activeOld] = []byte("old-in-use")
	host.activeBinary = activeOld

	// 0. RequireSignature without a SignatureVerifier must fail closed at construction time.
	if _, err := NewRemoteDeployer(RemoteDeployerOptions{
		Artifacts: ArtifactResolverFunc(func(_ context.Context, _ BinaryArtifactSpec) ([]byte, error) {
			return binBytes, nil
		}),
		Exec:             host,
		RequireSignature: true,
	}); !errors.Is(err, ErrUnverifiedArtifact) {
		t.Fatalf("expected ErrUnverifiedArtifact when RequireSignature=true and SignatureVerifier=nil, got %v", err)
	}

	deployer, err := NewRemoteDeployer(RemoteDeployerOptions{
		Artifacts: ArtifactResolverFunc(func(_ context.Context, _ BinaryArtifactSpec) ([]byte, error) {
			return binBytes, nil
		}),
		Exec:             host,
		RequireSignature: true,
		SignatureVerifier: SignatureVerifierFunc(func(_ context.Context, spec BinaryArtifactSpec, _ []byte) error {
			if spec.SignatureRef != "sig:ed25519:valid" {
				return errors.New("bad signature")
			}
			return nil
		}),
		AutoCleanup: true,
	})
	if err != nil {
		t.Fatalf("NewRemoteDeployer: %v", err)
	}

	req := DeployRequest{
		Endpoint: validSSHEndpoint(),
		Artifact: BinaryArtifactSpec{
			Version:      "0.4.0",
			GOOS:         "linux",
			GOARCH:       "amd64",
			SHA256:       binSHA,
			SizeBytes:    int64(len(binBytes)),
			SignatureRef: "sig:ed25519:valid",
		},
		InstallRoot:        installRoot,
		AtomicInstall:      true,
		VerifyRemoteSHA256: true,
	}

	// 1. Unsigned artifact must be rejected.
	unsigned := req
	unsigned.Artifact.SignatureRef = ""
	if _, err := deployer.Deploy(context.Background(), unsigned); !errors.Is(err, ErrUnverifiedArtifact) {
		t.Fatalf("expected ErrUnverifiedArtifact for unsigned deploy, got %v", err)
	}

	// 2. Local checksum mismatch rejected before upload.
	badSHA := req
	badSHA.Artifact.SHA256 = strings.Repeat("0", 64)
	if _, err := deployer.Deploy(context.Background(), badSHA); !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("expected ErrChecksumMismatch for mismatched local sha, got %v", err)
	}

	// 3. Valid deploy succeeds, stages atomically, verifies SHA-256, cleans up unreferenced old version.
	res, err := deployer.Deploy(context.Background(), req)
	if err != nil {
		t.Fatalf("Deploy failed: %v", err)
	}
	wantPath := installRoot + "/0.4.0-" + binSHA[:12] + "/neowarp-runner"
	if res.RunnerPath != wantPath || res.VerifiedSHA256 != binSHA || res.AlreadyPresent {
		t.Fatalf("unexpected DeployResult: %+v", res)
	}
	if _, stillOld := host.files[installRoot+"/0.3.0-111111111111/neowarp-runner"]; stillOld {
		t.Fatal("expected unreferenced old version 0.3.0 to be cleaned up")
	}
	if _, stillActive := host.files[activeOld]; !stillActive {
		t.Fatal("expected active in-use old version 0.3.5 to be preserved")
	}

	// 4. Re-deploy hits verified fast path (AlreadyPresent == true).
	res2, err := deployer.Deploy(context.Background(), req)
	if err != nil || !res2.AlreadyPresent {
		t.Fatalf("expected AlreadyPresent fast path, got res=%+v err=%v", res2, err)
	}

	// 5. Tampered remote binary is caught by mandatory SHA-256 verification before exec!
	host.files[wantPath] = []byte("TAMPERED-BINARY-BYTES")
	if err := deployer.Verify(context.Background(), req.Endpoint, wantPath, binSHA); !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("expected ErrChecksumMismatch for tampered remote binary, got %v", err)
	}
	if _, err := deployer.Deploy(context.Background(), req); !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("expected Deploy to fail closed on tampered remote binary, got %v", err)
	}

	// 6. Unsafe remote paths rejected.
	for _, badPath := range []string{
		"relative/neowarp-runner",
		"/home/researcher/../etc/neowarp-runner",
		"/tmp/bad;rm -rf /neowarp-runner",
		"/home/researcher/not-runner",
	} {
		if err := deployer.Verify(context.Background(), req.Endpoint, badPath, binSHA); !errors.Is(err, ErrUnsafeRemotePath) {
			t.Fatalf("path %q: expected ErrUnsafeRemotePath, got %v", badPath, err)
		}
	}
}

type fakeClusterExec struct {
	mu           sync.Mutex
	sbatchCount  int
	lastScript   string
	squeueOut    string
	sacctOut     string
	cancelledIDs []string
	journalData  []byte
	failErr      error
}

func (f *fakeClusterExec) Exec(
	_ context.Context,
	_ EndpointSpec,
	remoteArgv []string,
	stdin io.Reader,
) ([]byte, []byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failErr != nil {
		return nil, []byte(f.failErr.Error()), f.failErr
	}
	if len(remoteArgv) == 0 {
		return nil, nil, errors.New("empty argv")
	}
	switch remoteArgv[0] {
	case "sbatch":
		body, _ := io.ReadAll(stdin)
		f.sbatchCount++
		f.lastScript = string(body)
		return []byte("842109;gpu-cluster\n"), nil, nil
	case "squeue":
		return []byte(f.squeueOut), nil, nil
	case "sacct":
		return []byte(f.sacctOut), nil, nil
	case "scancel":
		f.cancelledIDs = append(f.cancelledIDs, remoteArgv[1])
		return nil, nil, nil
	case "/bin/sh":
		if len(remoteArgv) >= 4 && remoteArgv[3] == "neowarp-journal-fetch" {
			return append([]byte(nil), f.journalData...), nil, nil
		}
	}
	return nil, []byte("unknown cmd"), errors.New("unknown cmd")
}

func TestClusterSchedulerSubmitStatusCancelAndShellSafety(t *testing.T) {
	j, err := journal.Open(filepath.Join(t.TempDir(), "local.jsonl"))
	if err != nil {
		t.Fatalf("open journal: %v", err)
	}
	defer j.Close()

	mockExec := &fakeClusterExec{
		squeueOut: "842109|RUNNING|gpu-node-01|2026-12-12T10:00:00|None\n",
		sacctOut:  "842109|COMPLETED|0:0|gpu-node-01|2026-12-12T10:00:00|2026-12-12T10:05:00|None\n",
	}
	sched := NewRemoteClusterScheduler(ClusterSchedulerOptions{
		Exec:    mockExec,
		Journal: j,
	})

	spec := ClusterJobSpec{
		JobID:       "job-train-42",
		OperationID: "op-train-42",
		FenceToken:  2,
		Scheduler:   SchedulerSlurm,
		Endpoint:    validSSHEndpoint(),
		Job: runner.JobSpec{
			OperationID: "op-train-42",
			Argv:        []string{"python3", "train.py", "--note", "$(touch /tmp/pwn); 'quoted'"},
			Cwd:         "/scratch/researcher/exp",
			Env:         []string{"EXPERIMENT_TAG=run1; rm -rf /"},
		},
		Resources: ClusterResources{
			Partition:   "gpu-a100",
			Account:     "ml-lab",
			Nodes:       1,
			CPUsPerTask: 8,
			MemoryMB:    32768,
			GPUs:        2,
			GPUType:     "a100",
			WallTime:    90 * time.Minute,
		},
		StdoutPath: "/scratch/researcher/exp/job.out",
		StderrPath: "/scratch/researcher/exp/job.err",
	}

	// Submit once, then submit again with same OperationID -> deduplicated without re-running sbatch.
	res1, err := sched.Submit(context.Background(), spec)
	if err != nil {
		t.Fatalf("Submit failed: %v", err)
	}
	if res1.RemoteJobID != "842109" || res1.Deduplicated {
		t.Fatalf("unexpected SubmitResult: %+v", res1)
	}
	if !strings.Contains(mockExec.lastScript, `export EXPERIMENT_TAG='run1; rm -rf /'`) {
		t.Fatalf("env var not safely quoted in sbatch script:\n%s", mockExec.lastScript)
	}
	if !strings.Contains(mockExec.lastScript, `'$(touch /tmp/pwn); '\''quoted'\'''`) {
		t.Fatalf("argv not safely quoted in sbatch script:\n%s", mockExec.lastScript)
	}

	res2, err := sched.Submit(context.Background(), spec)
	if err != nil {
		t.Fatalf("idempotent second Submit failed: %v", err)
	}
	if !res2.Deduplicated || res2.RemoteJobID != "842109" || mockExec.sbatchCount != 1 {
		t.Fatalf("expected deduplicated submit (sbatchCount=1), got res=%+v count=%d", res2, mockExec.sbatchCount)
	}

	// PollStatus uses squeue when live, falls back to sacct when completed.
	stLive, err := sched.PollStatus(context.Background(), spec.Endpoint, "842109")
	if err != nil || stLive.State != ClusterStateRunning {
		t.Fatalf("expected running from squeue, got st=%+v err=%v", stLive, err)
	}
	mockExec.squeueOut = ""
	stDone, err := sched.PollStatus(context.Background(), spec.Endpoint, "842109")
	if err != nil || stDone.State != ClusterStateCompleted || stDone.ExitCode == nil || *stDone.ExitCode != 0 {
		t.Fatalf("expected completed(0) from sacct, got st=%+v err=%v", stDone, err)
	}

	// Cancel rejects stale fence token, accepts valid fence token.
	_, err = sched.Cancel(context.Background(), CancelRequest{
		Endpoint:    spec.Endpoint,
		JobID:       spec.JobID,
		RemoteJobID: "842109",
		FenceToken:  1,
	})
	if !errors.Is(err, runner.ErrStaleFence) {
		t.Fatalf("expected ErrStaleFence on stale cancel, got %v", err)
	}
	cancelRes, err := sched.Cancel(context.Background(), CancelRequest{
		Endpoint:    spec.Endpoint,
		JobID:       spec.JobID,
		RemoteJobID: "842109",
		FenceToken:  3,
	})
	if err != nil || !cancelRes.Cancelled || cancelRes.State != ClusterStateCancelled {
		t.Fatalf("unexpected CancelResult: %+v err=%v", cancelRes, err)
	}
	if len(mockExec.cancelledIDs) != 1 || mockExec.cancelledIDs[0] != "842109" {
		t.Fatalf("expected scancel 842109, got %v", mockExec.cancelledIDs)
	}

	// Regression #1: whitespace in StdoutPath/StderrPath must not inject #SBATCH options.
	badOutSpec := spec
	badOutSpec.StdoutPath = "/tmp/job.out --export=ALL --account=root"
	if _, err := RenderSbatchScript(badOutSpec); !errors.Is(err, ErrInvalidClusterJob) {
		t.Fatalf("expected ErrInvalidClusterJob for whitespace in stdout_path, got %v", err)
	}
	badErrSpec := spec
	badErrSpec.StderrPath = "/tmp/job.err\t--export=ALL"
	if _, err := RenderSbatchScript(badErrSpec); !errors.Is(err, ErrInvalidClusterJob) {
		t.Fatalf("expected ErrInvalidClusterJob for whitespace in stderr_path, got %v", err)
	}

	// Regression #2: failed sbatch must NOT turn a retry into fake-success Deduplicated=true with empty RemoteJobID.
	failSpec := spec
	failSpec.JobID = "job-sbatch-fail"
	failSpec.OperationID = "op-sbatch-fail"
	failSpec.Job.OperationID = "op-sbatch-fail"
	mockExec.failErr = errors.New("sbatch: batch script rejected")
	if _, err := sched.Submit(context.Background(), failSpec); err == nil {
		t.Fatal("expected first Submit to fail when sbatch errors")
	}
	mockExec.failErr = nil
	if res, err := sched.Submit(context.Background(), failSpec); !errors.Is(err, ErrOperationReconcileRequired) {
		t.Fatalf("expected ErrOperationReconcileRequired on retry after failed sbatch, got res=%+v err=%v", res, err)
	}
}

func TestRemoteJournalReconciliationPIDReuseAndAmbiguousDisconnect(t *testing.T) {
	ctx := context.Background()
	localJournal, err := journal.Open(filepath.Join(t.TempDir(), "local.jsonl"))
	if err != nil {
		t.Fatalf("open local journal: %v", err)
	}
	defer localJournal.Close()

	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	// Seed 4 unfinished local jobs.
	seed := []runner.JournalRecord{
		{JobID: "job-done", OperationID: "op-done", FenceToken: 2, PID: 1001, ProcessStartTime: 5000, StartedAt: now, State: runner.JobRunning},
		{JobID: "job-reused-pid", OperationID: "op-reuse", FenceToken: 2, PID: 1002, ProcessStartTime: 6000, StartedAt: now, State: runner.JobRunning},
		{JobID: "job-op-clash", OperationID: "op-local", FenceToken: 2, PID: 1003, ProcessStartTime: 7000, StartedAt: now, State: runner.JobRunning},
		{JobID: "job-still-live", OperationID: "op-live", FenceToken: 2, PID: 1004, ProcessStartTime: 8000, StartedAt: now, State: runner.JobRunning},
	}
	for _, r := range seed {
		if err := localJournal.Append(ctx, r); err != nil {
			t.Fatalf("seed append %s: %v", r.JobID, err)
		}
	}

	// Build remote JSONL journal lines (plus a trailing partial crash line that must be ignored).
	type remoteDiskRecord struct {
		Version          int             `json:"v"`
		JobID            string          `json:"job_id"`
		OperationID      string          `json:"operation_id,omitempty"`
		FenceToken       uint64          `json:"fence_token"`
		PID              int             `json:"pid,omitempty"`
		ProcessStartTime uint64          `json:"process_start_time,omitempty"`
		ExitCode         *int            `json:"exit_code,omitempty"`
		State            runner.JobState `json:"state"`
	}
	exitZero := 0
	var remoteBuf bytes.Buffer
	writeRemoteRec := func(r remoteDiskRecord) {
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatalf("marshal remote rec: %v", err)
		}
		remoteBuf.Write(b)
		remoteBuf.WriteByte('\n')
	}
	writeRemoteRec(remoteDiskRecord{
		Version: 1, JobID: "job-done", OperationID: "op-done", FenceToken: 2,
		PID: 1001, ProcessStartTime: 5000, ExitCode: &exitZero, State: runner.JobExited,
	})
	writeRemoteRec(remoteDiskRecord{
		Version: 1, JobID: "job-reused-pid", OperationID: "op-reuse", FenceToken: 2,
		PID: 1002, ProcessStartTime: 6000, State: runner.JobRunning,
	})
	writeRemoteRec(remoteDiskRecord{
		Version: 1, JobID: "job-op-clash", OperationID: "op-DIFFERENT", FenceToken: 2,
		PID: 1003, ProcessStartTime: 7000, ExitCode: &exitZero, State: runner.JobExited,
	})
	writeRemoteRec(remoteDiskRecord{
		Version: 1, JobID: "job-still-live", OperationID: "op-live", FenceToken: 2,
		PID: 1004, ProcessStartTime: 8000, State: runner.JobRunning,
	})
	remoteBuf.WriteString(`{"v":1,"job_id":"truncated-crash-line`)

	mockExec := &fakeClusterExec{journalData: remoteBuf.Bytes()}
	reconciler, err := NewRemoteJournalReconciler(ReconcilerOptions{
		Exec:              mockExec,
		RemoteJournalPath: "/home/researcher/.cache/neowarp/journal.jsonl",
		ProcessInspector: RemoteProcessInspectorFunc(
			func(_ context.Context, _ EndpointSpec, pid int) (runner.ProcessIdentity, bool, error) {
				switch pid {
				case 1002:
					// PID 1002 was reused by a completely different process (StartTime 999999 != 6000).
					return runner.ProcessIdentity{PID: 1002, StartTime: 999999}, true, nil
				case 1004:
					return runner.ProcessIdentity{PID: 1004, StartTime: 8000}, true, nil
				default:
					return runner.ProcessIdentity{}, false, nil
				}
			},
		),
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewRemoteJournalReconciler: %v", err)
	}

	report, err := reconciler.Reconcile(ctx, validSSHEndpoint(), localJournal)
	if err != nil {
		t.Fatalf("Reconcile failed: %v", err)
	}
	if !report.HasConflicts {
		t.Fatal("expected report.HasConflicts == true due to PID reuse + operation_id mismatch")
	}

	// Verify durable updates in localJournal.
	gotDone, _ := localJournal.Get(ctx, "job-done")
	if gotDone.State != runner.JobExited || gotDone.ExitCode == nil || *gotDone.ExitCode != 0 {
		t.Fatalf("job-done expected exited(0), got %+v", gotDone)
	}
	gotReused, _ := localJournal.Get(ctx, "job-reused-pid")
	if gotReused.State != runner.JobLost {
		t.Fatalf("job-reused-pid must be marked lost to prevent PID reuse false positive, got %+v", gotReused)
	}
	gotOpClash, _ := localJournal.Get(ctx, "job-op-clash")
	if gotOpClash.State != runner.JobRunning {
		t.Fatalf("job-op-clash must not be overwritten on operation_id mismatch, got %+v", gotOpClash)
	}
	gotLive, _ := localJournal.Get(ctx, "job-still-live")
	if gotLive.State != runner.JobRunning {
		t.Fatalf("job-still-live should remain running, got %+v", gotLive)
	}

	// Simulate an ambiguous transport disconnect where remote host is unreachable.
	mockExec.failErr = errors.New("ssh: connection reset by peer")
	disc, err := reconciler.HandleAmbiguousDisconnect(
		ctx, validSSHEndpoint(), localJournal, errors.New("eof mid-frame"), true,
	)
	if err != nil {
		t.Fatalf("HandleAmbiguousDisconnect failed: %v", err)
	}
	if disc.Disposition != DisconnectOutcomeUnknown || disc.ShouldBlindRetry || !disc.RequiresReconcile {
		t.Fatalf("unexpected disconnect result: %+v", disc)
	}
	gotLiveAfterDisc, _ := localJournal.Get(ctx, "job-still-live")
	if gotLiveAfterDisc.State != runner.JobLost {
		t.Fatalf("unfinished job must transition to JobLost (outcome_unknown) on unrecoverable disconnect, got %+v", gotLiveAfterDisc)
	}
}

func waitForGoroutines(t *testing.T, maxAllowed int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= maxAllowed {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("possible goroutine leak: have %d goroutines, max allowed %d", runtime.NumGoroutine(), maxAllowed)
}
