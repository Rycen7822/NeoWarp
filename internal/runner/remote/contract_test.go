package remote

import (
	"crypto/tls"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/runner"
)

const testArtifactSHA = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"

func validSSHEndpoint() EndpointSpec {
	return EndpointSpec{
		HostID:    "cluster-gpu-01",
		Transport: TransportSSHTunnel,
		SSH: &SSHTunnelConfig{
			Host:                  "login.cluster.internal",
			Port:                  22,
			User:                  "researcher",
			KnownHostsPath:        "/home/me/.ssh/known_hosts",
			StrictHostKeyChecking: true,
			IdentityFile:          "/home/me/.ssh/id_ed25519",
			RemoteForwardSocket:   "127.0.0.1:49152",
			ConnectTimeout:        10 * time.Second,
		},
	}
}

func validMTLSEndpoint() EndpointSpec {
	return EndpointSpec{
		HostID:    "cluster-mtls-01",
		Transport: TransportMTLS,
		MTLS: &MTLSConfig{
			Endpoint:       "runner.cluster.internal:8443",
			ServerName:     "runner.cluster.internal",
			CACertPath:     "/etc/neowarp/ca.pem",
			ClientCertPath: "/etc/neowarp/client.pem",
			ClientKeyPath:  "/etc/neowarp/client.key",
		},
	}
}

func TestTransportSecurityRejectsRawTCPAndDisabledVerification(t *testing.T) {
	if err := validSSHEndpoint().Validate(); err != nil {
		t.Fatalf("valid SSH endpoint failed: %v", err)
	}
	mtls := validMTLSEndpoint()
	if err := mtls.Validate(); err != nil {
		t.Fatalf("valid mTLS endpoint failed: %v", err)
	}
	if got := mtls.MTLS.EffectiveMinTLSVersion(); got != tls.VersionTLS13 {
		t.Fatalf("EffectiveMinTLSVersion = 0x%x, want TLS 1.3", got)
	}

	// Raw TCP must always be rejected.
	for _, badKind := range []TransportKind{"", "tcp", "raw_tcp", "http", "plaintext"} {
		ep := EndpointSpec{HostID: "h1", Transport: badKind}
		if err := ep.Validate(); !errors.Is(err, ErrInsecureTransport) {
			t.Fatalf("transport %q: expected ErrInsecureTransport, got %v", badKind, err)
		}
	}

	// SSH without StrictHostKeyChecking or with wildcard bind must be rejected.
	badSSH := validSSHEndpoint()
	badSSH.SSH.StrictHostKeyChecking = false
	if err := badSSH.Validate(); !errors.Is(err, ErrInsecureTransport) {
		t.Fatalf("expected ErrInsecureTransport for disabled host key check, got %v", err)
	}
	badForward := validSSHEndpoint()
	badForward.SSH.RemoteForwardSocket = "0.0.0.0:9000"
	if err := badForward.Validate(); !errors.Is(err, ErrInsecureTransport) {
		t.Fatalf("expected ErrInsecureTransport for wildcard bind, got %v", err)
	}

	// mTLS with InsecureSkipVerify, TLS 1.1, or missing client cert must be rejected.
	badSkip := validMTLSEndpoint()
	badSkip.MTLS.InsecureSkipVerify = true
	if err := badSkip.Validate(); !errors.Is(err, ErrInsecureTransport) {
		t.Fatalf("expected ErrInsecureTransport for InsecureSkipVerify, got %v", err)
	}
	badTLS := validMTLSEndpoint()
	badTLS.MTLS.MinTLSVersion = tls.VersionTLS11
	if err := badTLS.Validate(); !errors.Is(err, ErrInsecureTransport) {
		t.Fatalf("expected ErrInsecureTransport for TLS 1.1, got %v", err)
	}
	noClientCert := validMTLSEndpoint()
	noClientCert.MTLS.ClientCertPath = ""
	if err := noClientCert.Validate(); !errors.Is(err, ErrInsecureTransport) {
		t.Fatalf("expected ErrInsecureTransport for missing client cert, got %v", err)
	}
}

func TestControlledChecksummedDeployRequest(t *testing.T) {
	req := DeployRequest{
		Endpoint: validSSHEndpoint(),
		Artifact: BinaryArtifactSpec{
			Version:   "0.4.0",
			GOOS:      "linux",
			GOARCH:    "amd64",
			SHA256:    testArtifactSHA,
			SizeBytes: 8 << 20,
		},
		InstallRoot:        "/home/researcher/.cache/neowarp/bin",
		AtomicInstall:      true,
		VerifyRemoteSHA256: true,
	}
	path, err := req.ExpectedRunnerPath()
	if err != nil {
		t.Fatalf("ExpectedRunnerPath failed: %v", err)
	}
	want := "/home/researcher/.cache/neowarp/bin/0.4.0-abcdef012345/neowarp-runner"
	if path != want {
		t.Fatalf("ExpectedRunnerPath = %q, want %q", path, want)
	}

	noVerify := req
	noVerify.VerifyRemoteSHA256 = false
	if err := noVerify.Validate(); !errors.Is(err, ErrInvalidDeploySpec) {
		t.Fatalf("expected ErrInvalidDeploySpec when VerifyRemoteSHA256=false, got %v", err)
	}

	noAtomic := req
	noAtomic.AtomicInstall = false
	if err := noAtomic.Validate(); !errors.Is(err, ErrInvalidDeploySpec) {
		t.Fatalf("expected ErrInvalidDeploySpec when AtomicInstall=false, got %v", err)
	}

	badSHA := req
	badSHA.Artifact.SHA256 = "not-a-sha"
	if err := badSHA.Validate(); !errors.Is(err, ErrInvalidDeploySpec) {
		t.Fatalf("expected ErrInvalidDeploySpec for invalid sha256, got %v", err)
	}

	badInstall := req
	badInstall.InstallRoot = "/tmp/neowarp;rm -rf /"
	if err := badInstall.Validate(); !errors.Is(err, ErrInvalidDeploySpec) {
		t.Fatalf("expected ErrInvalidDeploySpec for shell injection path, got %v", err)
	}
}

func TestClusterJobSpecAndSlurmStateMapping(t *testing.T) {
	spec := ClusterJobSpec{
		JobID:       "job-train-01",
		OperationID: "op-train-01",
		FenceToken:  3,
		Scheduler:   SchedulerSlurm,
		Endpoint:    validMTLSEndpoint(),
		Job: runner.JobSpec{
			OperationID: "op-train-01",
			Argv:        []string{"python3", "train.py", "--epochs", "10"},
			Cwd:         "/scratch/researcher/exp",
		},
		Resources: ClusterResources{
			Partition:   "gpu-a100",
			Nodes:       1,
			CPUsPerTask: 8,
			MemoryMB:    32768,
			GPUs:        1,
			GPUType:     "a100",
			WallTime:    2 * time.Hour,
		},
		StdoutPath: "/scratch/researcher/exp/logs/job.out",
		StderrPath: "/scratch/researcher/exp/logs/job.err",
	}
	if err := spec.Validate(); err != nil {
		t.Fatalf("valid Slurm ClusterJobSpec failed: %v", err)
	}

	noPartition := spec
	noPartition.Resources.Partition = ""
	if err := noPartition.Validate(); !errors.Is(err, ErrInvalidClusterJob) {
		t.Fatalf("expected ErrInvalidClusterJob without Slurm partition, got %v", err)
	}

	cancel := CancelRequest{
		Endpoint:    validSSHEndpoint(),
		JobID:       "job-train-01",
		RemoteJobID: "842109",
		FenceToken:  3,
		Reason:      "budget cap reached",
	}
	if err := cancel.Validate(); err != nil {
		t.Fatalf("valid CancelRequest failed: %v", err)
	}

	stateMap := map[ClusterJobState]runner.JobState{
		ClusterStatePending:    runner.JobStarting,
		ClusterStateRunning:    runner.JobRunning,
		ClusterStateCompleting: runner.JobRunning,
		ClusterStateCompleted:  runner.JobExited,
		ClusterStateFailed:     runner.JobFailed,
		ClusterStateTimeout:    runner.JobFailed,
		ClusterStateNodeFail:   runner.JobFailed,
		ClusterStateCancelled:  runner.JobCancelled,
		ClusterStateUnknown:    runner.JobLost,
	}
	for cs, want := range stateMap {
		if got := cs.ToRunnerJobState(); got != want {
			t.Errorf("ClusterJobState(%q).ToRunnerJobState() = %q, want %q", cs, got, want)
		}
	}
}

func TestReconcileJournalSemantics(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 30, 0, 0, time.UTC)
	exitZero := 0
	exitOne := 1

	local := []runner.JournalRecord{
		// 1. Clean advance: local running -> remote exited.
		{JobID: "job-advance", OperationID: "op-1", FenceToken: 2, PID: 100, ProcessStartTime: 500, State: runner.JobRunning},
		// 2. Missing remotely: unfinished local -> must mark lost (never guess success).
		{JobID: "job-vanished", OperationID: "op-2", FenceToken: 2, PID: 101, ProcessStartTime: 501, State: runner.JobRunning},
		// 3. PID reuse / process identity mismatch -> mark lost + conflict.
		{JobID: "job-pid-mismatch", OperationID: "op-3", FenceToken: 2, PID: 102, ProcessStartTime: 502, State: runner.JobRunning},
		// 4. Stale remote fence -> fence conflict.
		{JobID: "job-stale-fence", OperationID: "op-4", FenceToken: 5, PID: 103, ProcessStartTime: 503, State: runner.JobRunning},
		// 5. Local terminal disagrees with remote -> terminal mismatch.
		{JobID: "job-term-clash", OperationID: "op-5", FenceToken: 2, PID: 104, ProcessStartTime: 504, ExitCode: &exitZero, State: runner.JobExited},
		// 6. Local starting, no remote journal, Slurm reports timeout -> advance to failed.
		{JobID: "job-slurm-timeout", OperationID: "op-6", FenceToken: 2, State: runner.JobStarting},
	}

	remote := RemoteJournalSnapshot{
		HostID:     "cluster-gpu-01",
		CapturedAt: now,
		Records: []runner.JournalRecord{
			{JobID: "job-advance", OperationID: "op-1", FenceToken: 2, PID: 100, ProcessStartTime: 500, ExitCode: &exitZero, State: runner.JobExited},
			{JobID: "job-pid-mismatch", OperationID: "op-3", FenceToken: 2, PID: 102, ProcessStartTime: 999999, State: runner.JobRunning},
			{JobID: "job-stale-fence", OperationID: "op-4", FenceToken: 3, PID: 103, ProcessStartTime: 503, State: runner.JobExited, ExitCode: &exitZero},
			{JobID: "job-term-clash", OperationID: "op-5", FenceToken: 2, PID: 104, ProcessStartTime: 504, ExitCode: &exitOne, State: runner.JobFailed},
			// 7. Remote-only record adopted locally.
			{JobID: "job-remote-only", OperationID: "op-7", FenceToken: 1, PID: 200, ProcessStartTime: 800, State: runner.JobRunning},
		},
		ClusterStatuses: map[string]ClusterJobStatus{
			"job-slurm-timeout": {JobID: "job-slurm-timeout", RemoteJobID: "9901", State: ClusterStateTimeout, ObservedAt: now},
		},
	}

	report, err := ReconcileJournal(local, remote)
	if err != nil {
		t.Fatalf("ReconcileJournal failed: %v", err)
	}
	if !report.HasConflicts {
		t.Fatal("expected report.HasConflicts == true")
	}

	byJob := make(map[string]ReconcileEntry, len(report.Entries))
	for _, e := range report.Entries {
		byJob[e.JobID] = e
	}

	if e := byJob["job-advance"]; e.Action != ReconcileAdvanceState || e.MergedRecord == nil || e.MergedRecord.State != runner.JobExited {
		t.Fatalf("job-advance unexpected: %+v", e)
	}
	if e := byJob["job-vanished"]; e.Action != ReconcileMarkLost || e.MergedRecord == nil || e.MergedRecord.State != runner.JobLost {
		t.Fatalf("job-vanished unexpected: %+v", e)
	}
	if e := byJob["job-pid-mismatch"]; e.Action != ReconcileMarkLost || e.MergedRecord == nil || e.MergedRecord.State != runner.JobLost {
		t.Fatalf("job-pid-mismatch unexpected: %+v", e)
	}
	if e := byJob["job-stale-fence"]; e.Action != ReconcileFenceConflict || !strings.Contains(e.Reason, "fence") {
		t.Fatalf("job-stale-fence unexpected: %+v", e)
	}
	if e := byJob["job-term-clash"]; e.Action != ReconcileTerminalMismatch {
		t.Fatalf("job-term-clash unexpected: %+v", e)
	}
	if e := byJob["job-slurm-timeout"]; e.Action != ReconcileAdvanceState || e.MergedRecord == nil || e.MergedRecord.State != runner.JobFailed {
		t.Fatalf("job-slurm-timeout unexpected: %+v", e)
	}
	if e := byJob["job-remote-only"]; e.Action != ReconcileAdvanceState || e.MergedRecord == nil || e.MergedRecord.State != runner.JobRunning {
		t.Fatalf("job-remote-only unexpected: %+v", e)
	}
}
