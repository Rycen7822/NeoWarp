// Package remote freezes the P4 controlled remote runner deployment, Slurm /
// cluster job lifecycle, and runner journal reconciliation contracts.
//
// Security boundaries enforced by this contract:
//   - Transport MUST be an authenticated SSH tunnel (with StrictHostKeyChecking)
//     or mutual TLS (mTLS >= TLS 1.2 with client cert + CA verification). Raw
//     unauthenticated TCP is strictly forbidden.
//   - Remote runner binaries MUST be SHA-256 checksummed, verified remotely,
//     and staged atomically into a content-addressed path.
//   - Journal reconciliation never guesses success on missing remote state,
//     never regresses terminal records, enforces monotonically increasing
//     fence tokens, and checks ProcessIdentity (PID + StartTime).
package remote

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/runner"
)

// Remote runner contract errors.
var (
	ErrInsecureTransport = errors.New("remote: insecure or unauthenticated transport is forbidden (use ssh_tunnel or mtls)")
	ErrInvalidDeploySpec = errors.New("remote: invalid remote runner deployment spec")
	ErrInvalidClusterJob = errors.New("remote: invalid cluster job spec")
	ErrInvalidReconcile  = errors.New("remote: invalid journal reconciliation input")
)

const runnerBinaryName = "neowarp-runner"

// TransportKind selects an authenticated encrypted transport for remote runners.
// Raw unauthenticated TCP is intentionally omitted and rejected by Validate.
type TransportKind string

const (
	TransportSSHTunnel TransportKind = "ssh_tunnel"
	TransportMTLS      TransportKind = "mtls"
)

// Valid reports whether k is an allowed authenticated remote transport.
func (k TransportKind) Valid() bool {
	return k == TransportSSHTunnel || k == TransportMTLS
}

// SSHTunnelConfig configures an SSH tunnel transport with mandatory host key
// verification and loopback/Unix-socket-only forwarding.
type SSHTunnelConfig struct {
	Host                  string        `json:"host"`
	Port                  int           `json:"port"`
	User                  string        `json:"user"`
	KnownHostsPath        string        `json:"known_hosts_path"`
	StrictHostKeyChecking bool          `json:"strict_host_key_checking"`
	IdentityFile          string        `json:"identity_file,omitempty"`
	UseSSHAgent           bool          `json:"use_ssh_agent,omitempty"`
	RemoteForwardSocket   string        `json:"remote_forward_socket,omitempty"`
	ConnectTimeout        time.Duration `json:"connect_timeout,omitempty"`
}

// Validate enforces strict SSH host key verification and safe forwarding bounds.
func (c SSHTunnelConfig) Validate() error {
	if !isSafeHostToken(c.Host) {
		return fmt.Errorf("%w: invalid ssh host %q", ErrInsecureTransport, c.Host)
	}
	if c.Port < 1 || c.Port > 65535 {
		return fmt.Errorf("%w: invalid ssh port %d", ErrInsecureTransport, c.Port)
	}
	if !isSafeToken(c.User) {
		return fmt.Errorf("%w: invalid ssh user %q", ErrInsecureTransport, c.User)
	}
	if !c.StrictHostKeyChecking {
		return fmt.Errorf("%w: ssh strict_host_key_checking must be true", ErrInsecureTransport)
	}
	if strings.TrimSpace(c.KnownHostsPath) == "" || strings.ContainsAny(c.KnownHostsPath, "\x00\r\n") {
		return fmt.Errorf("%w: ssh known_hosts_path is required", ErrInsecureTransport)
	}
	if strings.TrimSpace(c.IdentityFile) == "" && !c.UseSSHAgent {
		return fmt.Errorf("%w: ssh requires identity_file or use_ssh_agent", ErrInsecureTransport)
	}
	if c.RemoteForwardSocket != "" {
		if err := validateForwardTarget(c.RemoteForwardSocket); err != nil {
			return err
		}
	}
	if c.ConnectTimeout < 0 {
		return fmt.Errorf("%w: connect_timeout must be >= 0", ErrInsecureTransport)
	}
	return nil
}

// MTLSConfig configures mutual TLS with mandatory CA and client certificate auth.
type MTLSConfig struct {
	Endpoint           string `json:"endpoint"`
	ServerName         string `json:"server_name"`
	CACertPath         string `json:"ca_cert_path"`
	ClientCertPath     string `json:"client_cert_path"`
	ClientKeyPath      string `json:"client_key_path"`
	MinTLSVersion      uint16 `json:"min_tls_version,omitempty"`
	InsecureSkipVerify bool   `json:"insecure_skip_verify,omitempty"`
}

// Validate enforces mutual TLS with certificate verification and TLS >= 1.2.
func (c MTLSConfig) Validate() error {
	if c.InsecureSkipVerify {
		return fmt.Errorf("%w: mtls insecure_skip_verify must be false", ErrInsecureTransport)
	}
	if host, port, err := net.SplitHostPort(strings.TrimSpace(c.Endpoint)); err != nil || host == "" || port == "" {
		return fmt.Errorf("%w: invalid mtls endpoint %q", ErrInsecureTransport, c.Endpoint)
	}
	if strings.TrimSpace(c.ServerName) == "" {
		return fmt.Errorf("%w: mtls server_name is required", ErrInsecureTransport)
	}
	if strings.TrimSpace(c.CACertPath) == "" ||
		strings.TrimSpace(c.ClientCertPath) == "" ||
		strings.TrimSpace(c.ClientKeyPath) == "" {
		return fmt.Errorf("%w: mtls requires ca_cert_path, client_cert_path, and client_key_path", ErrInsecureTransport)
	}
	if c.MinTLSVersion != 0 && c.MinTLSVersion < tls.VersionTLS12 {
		return fmt.Errorf("%w: mtls min_tls_version 0x%x must be >= TLS 1.2", ErrInsecureTransport, c.MinTLSVersion)
	}
	return nil
}

// EffectiveMinTLSVersion returns the configured MinTLSVersion or TLS 1.3 default.
func (c MTLSConfig) EffectiveMinTLSVersion() uint16 {
	if c.MinTLSVersion == 0 {
		return tls.VersionTLS13
	}
	return c.MinTLSVersion
}

// EndpointSpec identifies one remote host and its authenticated transport.
type EndpointSpec struct {
	HostID    string           `json:"host_id"`
	Transport TransportKind    `json:"transport"`
	SSH       *SSHTunnelConfig `json:"ssh,omitempty"`
	MTLS      *MTLSConfig      `json:"mtls,omitempty"`
}

// Validate rejects raw TCP or mismatched transport configuration.
func (e EndpointSpec) Validate() error {
	if !isSafeToken(e.HostID) {
		return fmt.Errorf("%w: invalid host_id %q", ErrInsecureTransport, e.HostID)
	}
	if !e.Transport.Valid() {
		return fmt.Errorf("%w: transport %q", ErrInsecureTransport, e.Transport)
	}
	switch e.Transport {
	case TransportSSHTunnel:
		if e.SSH == nil || e.MTLS != nil {
			return fmt.Errorf("%w: ssh_tunnel requires ssh config only", ErrInsecureTransport)
		}
		return e.SSH.Validate()
	case TransportMTLS:
		if e.MTLS == nil || e.SSH != nil {
			return fmt.Errorf("%w: mtls requires mtls config only", ErrInsecureTransport)
		}
		return e.MTLS.Validate()
	}
	return fmt.Errorf("%w: transport %q", ErrInsecureTransport, e.Transport)
}

// BinaryArtifactSpec describes a checksummed static remote runner binary.
type BinaryArtifactSpec struct {
	Version      string `json:"version"`
	GOOS         string `json:"goos"`
	GOARCH       string `json:"goarch"`
	SHA256       string `json:"sha256"`
	SizeBytes    int64  `json:"size_bytes"`
	SignatureRef string `json:"signature_ref,omitempty"`
}

// Validate enforces mandatory SHA-256 checksum and safe version/platform tokens.
func (a BinaryArtifactSpec) Validate() error {
	if !isSafeToken(a.Version) {
		return fmt.Errorf("%w: invalid artifact version %q", ErrInvalidDeploySpec, a.Version)
	}
	if !isSafeToken(a.GOOS) || !isSafeToken(a.GOARCH) {
		return fmt.Errorf("%w: invalid artifact platform %q/%q", ErrInvalidDeploySpec, a.GOOS, a.GOARCH)
	}
	if !isHexSHA256(a.SHA256) {
		return fmt.Errorf("%w: artifact sha256 must be 64 lowercase hex chars", ErrInvalidDeploySpec)
	}
	if a.SizeBytes <= 0 {
		return fmt.Errorf("%w: artifact size_bytes must be > 0", ErrInvalidDeploySpec)
	}
	return nil
}

// ContentAddressedTag returns "<version>-<sha256[:12]>".
func (a BinaryArtifactSpec) ContentAddressedTag() (string, error) {
	if err := a.Validate(); err != nil {
		return "", err
	}
	return a.Version + "-" + a.SHA256[:12], nil
}

// DeployRequest requests controlled checksummed atomic deployment of a static
// neowarp-runner binary onto a remote host over SSH tunnel or mTLS.
type DeployRequest struct {
	Endpoint           EndpointSpec       `json:"endpoint"`
	Artifact           BinaryArtifactSpec `json:"artifact"`
	InstallRoot        string             `json:"install_root"`
	AtomicInstall      bool               `json:"atomic_install"`
	VerifyRemoteSHA256 bool               `json:"verify_remote_sha256"`
}

// Validate enforces authenticated transport, checksum verification, safe POSIX
// install path, and atomic staging.
func (r DeployRequest) Validate() error {
	if err := r.Endpoint.Validate(); err != nil {
		return err
	}
	if err := r.Artifact.Validate(); err != nil {
		return err
	}
	if err := validatePOSIXAbsPath(r.InstallRoot); err != nil {
		return fmt.Errorf("%w: install_root: %v", ErrInvalidDeploySpec, err)
	}
	if !r.AtomicInstall {
		return fmt.Errorf("%w: atomic_install must be true", ErrInvalidDeploySpec)
	}
	if !r.VerifyRemoteSHA256 {
		return fmt.Errorf("%w: verify_remote_sha256 must be true", ErrInvalidDeploySpec)
	}
	return nil
}

// ExpectedRunnerPath computes the canonical content-addressed remote binary path.
func (r DeployRequest) ExpectedRunnerPath() (string, error) {
	if err := r.Validate(); err != nil {
		return "", err
	}
	tag, err := r.Artifact.ContentAddressedTag()
	if err != nil {
		return "", err
	}
	root := strings.TrimRight(r.InstallRoot, "/")
	return root + "/" + tag + "/" + runnerBinaryName, nil
}

// DeployResult reports the verified remote runner installation outcome.
type DeployResult struct {
	HostID         string    `json:"host_id"`
	RunnerPath     string    `json:"runner_path"`
	VerifiedSHA256 string    `json:"verified_sha256"`
	AlreadyPresent bool      `json:"already_present,omitempty"`
	DeployedAt     time.Time `json:"deployed_at"`
}

// Deployer performs controlled checksummed remote runner staging and verification.
type Deployer interface {
	Deploy(ctx context.Context, req DeployRequest) (DeployResult, error)
	Verify(ctx context.Context, endpoint EndpointSpec, runnerPath, expectedSHA256 string) error
}

// SchedulerKind identifies the remote job execution backend.
type SchedulerKind string

const (
	SchedulerSlurm        SchedulerKind = "slurm"
	SchedulerDirectRemote SchedulerKind = "direct_remote"
)

// Valid reports whether k is a supported remote scheduler kind.
func (k SchedulerKind) Valid() bool {
	return k == SchedulerSlurm || k == SchedulerDirectRemote
}

// ClusterResources declares resource bounds for Slurm or remote cluster jobs.
type ClusterResources struct {
	Partition   string        `json:"partition,omitempty"`
	Account     string        `json:"account,omitempty"`
	Nodes       int           `json:"nodes,omitempty"`
	CPUsPerTask int           `json:"cpus_per_task,omitempty"`
	MemoryMB    int64         `json:"memory_mb,omitempty"`
	GPUs        int           `json:"gpus,omitempty"`
	GPUType     string        `json:"gpu_type,omitempty"`
	WallTime    time.Duration `json:"wall_time,omitempty"`
}

// ClusterJobSpec defines one remote/Slurm job submission tied to a core
// runner.JobSpec and idempotency key.
type ClusterJobSpec struct {
	JobID       string           `json:"job_id"`
	OperationID string           `json:"operation_id"`
	FenceToken  uint64           `json:"fence_token"`
	Scheduler   SchedulerKind    `json:"scheduler"`
	Endpoint    EndpointSpec     `json:"endpoint"`
	Job         runner.JobSpec   `json:"job"`
	Resources   ClusterResources `json:"resources"`
	StdoutPath  string           `json:"stdout_path,omitempty"`
	StderrPath  string           `json:"stderr_path,omitempty"`
}

// Validate checks endpoint security, job spec, idempotency alignment, and
// Slurm resource requirements.
func (s ClusterJobSpec) Validate() error {
	if !isSafeToken(s.JobID) {
		return fmt.Errorf("%w: invalid job_id %q", ErrInvalidClusterJob, s.JobID)
	}
	if strings.TrimSpace(s.OperationID) == "" {
		return fmt.Errorf("%w: operation_id is required", ErrInvalidClusterJob)
	}
	if s.FenceToken == 0 {
		return fmt.Errorf("%w: fence_token must be > 0", ErrInvalidClusterJob)
	}
	if !s.Scheduler.Valid() {
		return fmt.Errorf("%w: unsupported scheduler %q", ErrInvalidClusterJob, s.Scheduler)
	}
	if err := s.Endpoint.Validate(); err != nil {
		return err
	}
	if err := s.Job.Validate(); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidClusterJob, err)
	}
	if s.Job.OperationID != s.OperationID {
		return fmt.Errorf("%w: job.operation_id %q != operation_id %q", ErrInvalidClusterJob, s.Job.OperationID, s.OperationID)
	}
	if s.Resources.Nodes < 0 || s.Resources.CPUsPerTask < 0 || s.Resources.MemoryMB < 0 ||
		s.Resources.GPUs < 0 || s.Resources.WallTime < 0 {
		return fmt.Errorf("%w: resource limits must be non-negative", ErrInvalidClusterJob)
	}
	if s.Scheduler == SchedulerSlurm {
		if !isSafeToken(s.Resources.Partition) {
			return fmt.Errorf("%w: slurm job requires valid partition", ErrInvalidClusterJob)
		}
		if s.Resources.Nodes < 1 {
			return fmt.Errorf("%w: slurm job requires nodes >= 1", ErrInvalidClusterJob)
		}
		if s.Resources.WallTime <= 0 {
			return fmt.Errorf("%w: slurm job requires wall_time > 0", ErrInvalidClusterJob)
		}
	}
	if s.StdoutPath != "" {
		if err := validatePOSIXAbsPath(s.StdoutPath); err != nil {
			return fmt.Errorf("%w: stdout_path: %v", ErrInvalidClusterJob, err)
		}
	}
	if s.StderrPath != "" {
		if err := validatePOSIXAbsPath(s.StderrPath); err != nil {
			return fmt.Errorf("%w: stderr_path: %v", ErrInvalidClusterJob, err)
		}
	}
	return nil
}

// ClusterJobState is the normalized Slurm / remote cluster lifecycle state.
type ClusterJobState string

const (
	ClusterStatePending    ClusterJobState = "pending"
	ClusterStateRunning    ClusterJobState = "running"
	ClusterStateCompleting ClusterJobState = "completing"
	ClusterStateCompleted  ClusterJobState = "completed"
	ClusterStateFailed     ClusterJobState = "failed"
	ClusterStateCancelled  ClusterJobState = "cancelled"
	ClusterStateTimeout    ClusterJobState = "timeout"
	ClusterStateNodeFail   ClusterJobState = "node_fail"
	ClusterStateUnknown    ClusterJobState = "unknown"
)

// Terminal reports whether s is a final cluster job state.
func (s ClusterJobState) Terminal() bool {
	switch s {
	case ClusterStateCompleted, ClusterStateFailed, ClusterStateCancelled,
		ClusterStateTimeout, ClusterStateNodeFail:
		return true
	}
	return false
}

// ToRunnerJobState maps a cluster scheduler state onto NeoWarp's canonical
// runner.JobState without ever guessing success on unknown outcomes.
func (s ClusterJobState) ToRunnerJobState() runner.JobState {
	switch s {
	case ClusterStatePending:
		return runner.JobStarting
	case ClusterStateRunning, ClusterStateCompleting:
		return runner.JobRunning
	case ClusterStateCompleted:
		return runner.JobExited
	case ClusterStateFailed, ClusterStateTimeout, ClusterStateNodeFail:
		return runner.JobFailed
	case ClusterStateCancelled:
		return runner.JobCancelled
	default:
		return runner.JobLost
	}
}

// SubmitResult returns the remote scheduler job handle and deduplication flag.
type SubmitResult struct {
	JobID        string          `json:"job_id"`
	OperationID  string          `json:"operation_id"`
	RemoteJobID  string          `json:"remote_job_id"`
	State        ClusterJobState `json:"state"`
	SubmittedAt  time.Time       `json:"submitted_at"`
	Deduplicated bool            `json:"deduplicated,omitempty"`
}

// ClusterJobStatus is one status polling observation from Slurm / remote host.
type ClusterJobStatus struct {
	JobID       string          `json:"job_id"`
	RemoteJobID string          `json:"remote_job_id"`
	State       ClusterJobState `json:"state"`
	ExitCode    *int            `json:"exit_code,omitempty"`
	NodeList    []string        `json:"node_list,omitempty"`
	StartedAt   time.Time       `json:"started_at,omitempty"`
	FinishedAt  time.Time       `json:"finished_at,omitempty"`
	Reason      string          `json:"reason,omitempty"`
	ObservedAt  time.Time       `json:"observed_at"`
}

// CancelRequest requests fenced cancellation of a remote/Slurm job.
type CancelRequest struct {
	Endpoint    EndpointSpec `json:"endpoint"`
	JobID       string       `json:"job_id"`
	RemoteJobID string       `json:"remote_job_id"`
	FenceToken  uint64       `json:"fence_token"`
	Reason      string       `json:"reason,omitempty"`
}

// Validate checks endpoint security and identifiers for cancellation.
func (r CancelRequest) Validate() error {
	if err := r.Endpoint.Validate(); err != nil {
		return err
	}
	if !isSafeToken(r.JobID) || !isSafeToken(r.RemoteJobID) {
		return fmt.Errorf("%w: cancel requires valid job_id and remote_job_id", ErrInvalidClusterJob)
	}
	if r.FenceToken == 0 {
		return fmt.Errorf("%w: cancel requires fence_token > 0", ErrInvalidClusterJob)
	}
	return nil
}

// CancelResult reports the outcome of a remote cancellation request.
type CancelResult struct {
	JobID       string          `json:"job_id"`
	RemoteJobID string          `json:"remote_job_id"`
	Cancelled   bool            `json:"cancelled"`
	State       ClusterJobState `json:"state"`
}

// ClusterScheduler defines the Slurm / remote cluster job control contract.
type ClusterScheduler interface {
	Submit(ctx context.Context, spec ClusterJobSpec) (SubmitResult, error)
	PollStatus(ctx context.Context, endpoint EndpointSpec, remoteJobID string) (ClusterJobStatus, error)
	Cancel(ctx context.Context, req CancelRequest) (CancelResult, error)
}

// ReconcileAction classifies the deterministic outcome of comparing local and
// remote runner journals for one JobID.
type ReconcileAction string

const (
	ReconcileNoop             ReconcileAction = "noop"
	ReconcileAdvanceState     ReconcileAction = "advance_state"
	ReconcileMarkLost         ReconcileAction = "mark_lost"
	ReconcileFenceConflict    ReconcileAction = "fence_conflict"
	ReconcileTerminalMismatch ReconcileAction = "terminal_mismatch"
)

// RemoteJournalSnapshot carries the latest journal records and optional Slurm /
// cluster statuses fetched from a remote execution host.
type RemoteJournalSnapshot struct {
	HostID          string                      `json:"host_id"`
	CapturedAt      time.Time                   `json:"captured_at"`
	Records         []runner.JournalRecord      `json:"records"`
	ClusterStatuses map[string]ClusterJobStatus `json:"cluster_statuses,omitempty"`
}

// ReconcileEntry describes the reconciliation decision for one JobID.
type ReconcileEntry struct {
	JobID         string                `json:"job_id"`
	LocalRecord   *runner.JournalRecord `json:"local_record,omitempty"`
	RemoteRecord  *runner.JournalRecord `json:"remote_record,omitempty"`
	ClusterStatus *ClusterJobStatus     `json:"cluster_status,omitempty"`
	Action        ReconcileAction       `json:"action"`
	MergedRecord  *runner.JournalRecord `json:"merged_record,omitempty"`
	Reason        string                `json:"reason"`
}

// ReconcileReport summarizes journal reconciliation for one remote host.
type ReconcileReport struct {
	HostID       string           `json:"host_id"`
	ReconciledAt time.Time        `json:"reconciled_at"`
	Entries      []ReconcileEntry `json:"entries"`
	HasConflicts bool             `json:"has_conflicts"`
}

// ReconcileJournal deterministically reconciles local journal records against a
// RemoteJournalSnapshot:
//   - Never regresses a local terminal state (flags terminal_mismatch on disagreement).
//   - Flags fence_conflict when remote carries a lower fence for a newer update or
//     when a live PID+StartTime identity diverges.
//   - Marks unfinished local jobs missing from both remote journal and cluster
//     status as runner.JobLost (outcome unknown; never guesses success).
//   - Advances unfinished local jobs cleanly from remote journal or Slurm status.
func ReconcileJournal(local []runner.JournalRecord, remote RemoteJournalSnapshot) (ReconcileReport, error) {
	if !isSafeToken(remote.HostID) {
		return ReconcileReport{}, fmt.Errorf("%w: invalid host_id %q", ErrInvalidReconcile, remote.HostID)
	}
	if remote.CapturedAt.IsZero() {
		return ReconcileReport{}, fmt.Errorf("%w: remote captured_at is required", ErrInvalidReconcile)
	}

	localByID := make(map[string]runner.JournalRecord, len(local))
	for _, rec := range local {
		if strings.TrimSpace(rec.JobID) == "" {
			return ReconcileReport{}, fmt.Errorf("%w: local journal record missing job_id", ErrInvalidReconcile)
		}
		localByID[rec.JobID] = rec
	}
	remoteByID := make(map[string]runner.JournalRecord, len(remote.Records))
	for _, rec := range remote.Records {
		if strings.TrimSpace(rec.JobID) == "" {
			return ReconcileReport{}, fmt.Errorf("%w: remote journal record missing job_id", ErrInvalidReconcile)
		}
		remoteByID[rec.JobID] = rec
	}

	jobSet := make(map[string]struct{}, len(localByID)+len(remoteByID)+len(remote.ClusterStatuses))
	for id := range localByID {
		jobSet[id] = struct{}{}
	}
	for id := range remoteByID {
		jobSet[id] = struct{}{}
	}
	for id := range remote.ClusterStatuses {
		jobSet[id] = struct{}{}
	}
	jobIDs := make([]string, 0, len(jobSet))
	for id := range jobSet {
		jobIDs = append(jobIDs, id)
	}
	sort.Strings(jobIDs)

	report := ReconcileReport{
		HostID:       remote.HostID,
		ReconciledAt: remote.CapturedAt,
		Entries:      make([]ReconcileEntry, 0, len(jobIDs)),
	}

	for _, id := range jobIDs {
		lRec, hasLocal := localByID[id]
		rRec, hasRemote := remoteByID[id]
		cStat, hasCluster := remote.ClusterStatuses[id]

		entry := ReconcileEntry{JobID: id}
		if hasLocal {
			cp := cloneJournalRecord(lRec)
			entry.LocalRecord = &cp
		}
		if hasRemote {
			cp := cloneJournalRecord(rRec)
			entry.RemoteRecord = &cp
		}
		if hasCluster {
			cp := cStat
			entry.ClusterStatus = &cp
		}

		switch {
		case !hasLocal && hasRemote:
			cp := cloneJournalRecord(rRec)
			entry.Action = ReconcileAdvanceState
			entry.MergedRecord = &cp
			entry.Reason = "adopted remote journal record missing locally"

		case !hasLocal && !hasRemote && hasCluster:
			merged := runner.JournalRecord{
				JobID:     id,
				StartedAt: cStat.StartedAt,
				ExitCode:  cloneIntPtr(cStat.ExitCode),
				State:     cStat.State.ToRunnerJobState(),
			}
			entry.Action = ReconcileAdvanceState
			entry.MergedRecord = &merged
			entry.Reason = "adopted remote cluster status missing locally"

		case hasLocal && lRec.State.Terminal():
			if hasRemote && rRec.State != lRec.State {
				entry.Action = ReconcileTerminalMismatch
				entry.Reason = fmt.Sprintf("local terminal state %q disagrees with remote %q", lRec.State, rRec.State)
				report.HasConflicts = true
			} else if !hasRemote && hasCluster && cStat.State.Terminal() && cStat.State.ToRunnerJobState() != lRec.State {
				entry.Action = ReconcileTerminalMismatch
				entry.Reason = fmt.Sprintf("local terminal state %q disagrees with cluster %q", lRec.State, cStat.State)
				report.HasConflicts = true
			} else {
				entry.Action = ReconcileNoop
				entry.Reason = "local terminal state already finalized"
			}

		case hasLocal && !hasRemote && !hasCluster:
			lost := cloneJournalRecord(lRec)
			lost.State = runner.JobLost
			lost.ExitCode = nil
			entry.Action = ReconcileMarkLost
			entry.MergedRecord = &lost
			entry.Reason = "unfinished local job absent from remote journal and cluster status"

		case hasLocal && hasRemote:
			if rRec.FenceToken < lRec.FenceToken {
				entry.Action = ReconcileFenceConflict
				entry.Reason = fmt.Sprintf("remote fence %d < local fence %d", rRec.FenceToken, lRec.FenceToken)
				report.HasConflicts = true
			} else if lRec.State == runner.JobRunning && rRec.State == runner.JobRunning &&
				lRec.Identity().StartTime != 0 && !lRec.Identity().Same(rRec.Identity()) {
				lost := cloneJournalRecord(lRec)
				lost.FenceToken = rRec.FenceToken
				lost.State = runner.JobLost
				lost.ExitCode = nil
				entry.Action = ReconcileMarkLost
				entry.MergedRecord = &lost
				entry.Reason = "running process identity (PID+StartTime) mismatch; marked lost"
				report.HasConflicts = true
			} else if rRec.State == lRec.State && rRec.FenceToken == lRec.FenceToken &&
				lRec.Identity().Same(rRec.Identity()) {
				entry.Action = ReconcileNoop
				entry.Reason = "local and remote journal records match"
			} else {
				cp := cloneJournalRecord(rRec)
				if hasCluster && cStat.State.Terminal() && !cp.State.Terminal() {
					cp.State = cStat.State.ToRunnerJobState()
					cp.ExitCode = cloneIntPtr(cStat.ExitCode)
				}
				entry.Action = ReconcileAdvanceState
				entry.MergedRecord = &cp
				entry.Reason = fmt.Sprintf("advanced local state %q -> %q from remote journal", lRec.State, cp.State)
			}

		default:
			// hasLocal (unfinished), !hasRemote, hasCluster.
			nextState := cStat.State.ToRunnerJobState()
			merged := cloneJournalRecord(lRec)
			merged.State = nextState
			merged.ExitCode = cloneIntPtr(cStat.ExitCode)
			if nextState == runner.JobLost {
				entry.Action = ReconcileMarkLost
				entry.MergedRecord = &merged
				entry.Reason = "cluster status unknown; marked lost"
			} else if nextState == lRec.State {
				entry.Action = ReconcileNoop
				entry.Reason = "cluster status matches local state"
			} else {
				entry.Action = ReconcileAdvanceState
				entry.MergedRecord = &merged
				entry.Reason = fmt.Sprintf("advanced local state %q -> %q from cluster status", lRec.State, nextState)
			}
		}

		report.Entries = append(report.Entries, entry)
	}
	return report, nil
}

// JournalReconciler fetches remote runner/cluster state and reconciles it
// into the local durable runner.Journal.
type JournalReconciler interface {
	FetchRemoteSnapshot(ctx context.Context, endpoint EndpointSpec) (RemoteJournalSnapshot, error)
	Reconcile(ctx context.Context, endpoint EndpointSpec, local runner.Journal) (ReconcileReport, error)
}

func cloneJournalRecord(r runner.JournalRecord) runner.JournalRecord {
	r.ExitCode = cloneIntPtr(r.ExitCode)
	return r
}

func cloneIntPtr(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func validateForwardTarget(target string) error {
	if strings.ContainsAny(target, "\x00\r\n") {
		return fmt.Errorf("%w: forward socket contains control characters", ErrInsecureTransport)
	}
	if strings.HasPrefix(target, "/") {
		return validatePOSIXAbsPath(target)
	}
	host, port, err := net.SplitHostPort(target)
	if err != nil || port == "" {
		return fmt.Errorf("%w: forward target %q must be unix path or loopback host:port", ErrInsecureTransport, target)
	}
	lower := strings.ToLower(host)
	if lower != "localhost" && lower != "127.0.0.1" && lower != "::1" {
		return fmt.Errorf("%w: ssh forward target %q must bind loopback only", ErrInsecureTransport, target)
	}
	return nil
}

func validatePOSIXAbsPath(p string) error {
	if !strings.HasPrefix(p, "/") {
		return fmt.Errorf("path %q must be an absolute POSIX path", p)
	}
	if strings.ContainsAny(p, "\x00\r\n;$`|&<>\"'\\") {
		return fmt.Errorf("path %q contains unsafe characters", p)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return fmt.Errorf("path %q must not contain traversal", p)
		}
	}
	return nil
}

func isSafeHostToken(s string) bool {
	if s == "" || strings.HasPrefix(s, "-") || strings.ContainsAny(s, " \t\r\n\x00/\\;@") {
		return false
	}
	return true
}

func isSafeToken(s string) bool {
	if s == "" || s == "." || s == ".." || strings.HasPrefix(s, "-") {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == '-' || c == '+'
		if !ok {
			return false
		}
	}
	return true
}

func isHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}
