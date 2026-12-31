package policy

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
)

const (
	promptKeyFileName       = "prompt-origin-ed25519"
	domainPrefixInstruction = "neowarp-factory:instruction:v1\n"
	domainPrefixApproval    = "neowarp-factory:approval:v1\n"
)

// Sentinel errors returned when Ed25519 verification rejects tampered, expired, or replayed payloads.
var (
	ErrInvalidSignature   = errors.New("policy: invalid Ed25519 signature")
	ErrKeyIDMismatch      = errors.New("policy: signing key ID mismatch")
	ErrTicketExpired      = errors.New("policy: signed payload expired")
	ErrTicketReplayed     = errors.New("policy: signed approval ticket replayed")
	ErrPlanDigestMismatch = errors.New("policy: approval ticket plan digest mismatch")
	ErrBotL3Forbidden     = errors.New("policy: bot caller forbidden from L3 approval")
	ErrInsecureKeyPerms   = errors.New("policy: prompt signing key requires private 0600 regular file")
)

// InstructionPayload carries control-plane instructions authenticated by the host Ed25519 signer.
type InstructionPayload struct {
	RunID         string `json:"run_id"`
	StageID       string `json:"stage_id"`
	Nonce         string `json:"nonce"`
	IssuedAtMS    int64  `json:"issued_at_ms"`
	ExpiresAtMS   int64  `json:"expires_at_ms"`
	SystemPrompt  string `json:"system_prompt"`
	BlueprintHash string `json:"blueprint_hash,omitempty"`
}

// SignedInstruction pairs an InstructionPayload with its Ed25519 provenance metadata.
type SignedInstruction struct {
	Payload   InstructionPayload `json:"payload"`
	KeyID     string             `json:"key_id"`
	Signature string             `json:"signature"`
}

// ApprovalTicket binds an approval decision to a specific canonical PlanDigest and single-use nonce.
type ApprovalTicket struct {
	ApprovalID  string           `json:"approval_id"`
	RunID       string           `json:"run_id"`
	ToolName    string           `json:"tool_name,omitempty"`
	PlanDigest  string           `json:"plan_digest"`
	RiskLevel   model.RiskLevel  `json:"risk_level"`
	CallerKind  model.CallerKind `json:"caller_kind"`
	Actor       string           `json:"actor"`
	Nonce       string           `json:"nonce"`
	IssuedAtMS  int64            `json:"issued_at_ms"`
	ExpiresAtMS int64            `json:"expires_at_ms"`
	SingleUse   bool             `json:"single_use"`
}

// SignedApprovalTicket pairs an ApprovalTicket with its Ed25519 signature.
type SignedApprovalTicket struct {
	Ticket    ApprovalTicket `json:"ticket"`
	KeyID     string         `json:"key_id"`
	Signature string         `json:"signature"`
}

// PromptSigner signs and verifies control-plane instructions and approval tickets using an out-of-container Ed25519 key.
type PromptSigner struct {
	priv  ed25519.PrivateKey
	pub   ed25519.PublicKey
	keyID string

	mu          sync.Mutex
	usedNonces  map[string]int64
	now         func() time.Time
	maxNonceCap int
}

// LoadOrCreatePromptSigner loads or atomically creates a 0600 Ed25519 keypair under keyDir.
func LoadOrCreatePromptSigner(keyDir string) (*PromptSigner, error) {
	if err := os.MkdirAll(keyDir, 0o700); err != nil {
		return nil, fmt.Errorf("create signer key dir: %w", err)
	}
	keyPath := filepath.Join(keyDir, promptKeyFileName)
	_, err := os.Lstat(keyPath)
	if errors.Is(err, fs.ErrNotExist) {
		if err := createPromptKeyAtomic(keyDir, keyPath); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, fmt.Errorf("stat signer key: %w", err)
	}

	info, err := os.Lstat(keyPath)
	if err != nil {
		return nil, fmt.Errorf("lstat signer key: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, ErrInsecureKeyPerms
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return nil, ErrInsecureKeyPerms
	}
	encoded, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, fmt.Errorf("read signer key: %w", err)
	}
	priv, err := decodeEd25519PrivateKey(encoded)
	if err != nil {
		return nil, err
	}
	return newPromptSignerFromPrivateKey(priv), nil
}

// NewEphemeralPromptSigner generates an in-memory Ed25519 signer for isolated sessions or tests.
func NewEphemeralPromptSigner() (*PromptSigner, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate Ed25519 key: %w", err)
	}
	return newPromptSignerFromPrivateKey(priv), nil
}

func newPromptSignerFromPrivateKey(priv ed25519.PrivateKey) *PromptSigner {
	pub := priv.Public().(ed25519.PublicKey)
	sum := sha256.Sum256(pub)
	return &PromptSigner{
		priv:        priv,
		pub:         pub,
		keyID:       hex.EncodeToString(sum[:8]),
		usedNonces:  make(map[string]int64),
		now:         time.Now,
		maxNonceCap: 4096,
	}
}

func createPromptKeyAtomic(keyDir, keyPath string) error {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return fmt.Errorf("generate Ed25519 key: %w", err)
	}
	tmp, err := os.CreateTemp(keyDir, ".prompt-origin-*")
	if err != nil {
		return fmt.Errorf("create temp key file: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if runtime.GOOS != "windows" {
		if err := tmp.Chmod(0o600); err != nil {
			_ = tmp.Close()
			return fmt.Errorf("chmod temp key file: %w", err)
		}
	}
	encoded := base64.RawURLEncoding.EncodeToString(priv)
	_, writeErr := tmp.WriteString(encoded)
	if writeErr == nil {
		writeErr = tmp.Sync()
	}
	if err := errors.Join(writeErr, tmp.Close()); err != nil {
		return fmt.Errorf("write temp key file: %w", err)
	}
	if err := os.Link(tmpName, keyPath); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return nil
		}
		if renameErr := os.Rename(tmpName, keyPath); renameErr != nil && !errors.Is(renameErr, fs.ErrExist) {
			return fmt.Errorf("install signer key: %w", renameErr)
		}
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(keyPath, 0o600)
	}
	return nil
}

func decodeEd25519PrivateKey(encoded []byte) (ed25519.PrivateKey, error) {
	raw, err := base64.RawURLEncoding.DecodeString(string(encoded))
	if err != nil || len(raw) != ed25519.PrivateKeySize {
		return nil, errors.New("policy: invalid Ed25519 private key encoding")
	}
	return ed25519.PrivateKey(raw), nil
}

// KeyID returns the short SHA-256 fingerprint identifying this signer's public key.
func (s *PromptSigner) KeyID() string {
	return s.keyID
}

// PublicKeyBase64 returns the RawURL base64-encoded Ed25519 public key.
func (s *PromptSigner) PublicKeyBase64() string {
	return base64.RawURLEncoding.EncodeToString(s.pub)
}

// SignInstruction signs a control-plane instruction payload with a fresh nonce if omitted.
func (s *PromptSigner) SignInstruction(payload InstructionPayload) (SignedInstruction, error) {
	if payload.Nonce == "" {
		nonce, err := randomHexToken(16)
		if err != nil {
			return SignedInstruction{}, err
		}
		payload.Nonce = nonce
	}
	nowMS := s.now().UTC().UnixMilli()
	if payload.IssuedAtMS == 0 {
		payload.IssuedAtMS = nowMS
	}
	if payload.ExpiresAtMS == 0 {
		payload.ExpiresAtMS = nowMS + (15 * time.Minute).Milliseconds()
	}
	msg, err := canonicalSignBytes(domainPrefixInstruction, payload)
	if err != nil {
		return SignedInstruction{}, err
	}
	sig := ed25519.Sign(s.priv, msg)
	return SignedInstruction{
		Payload:   payload,
		KeyID:     s.keyID,
		Signature: base64.RawURLEncoding.EncodeToString(sig),
	}, nil
}

// VerifyInstruction validates key ID, Ed25519 signature, and expiry on a signed instruction.
func (s *PromptSigner) VerifyInstruction(signed SignedInstruction) error {
	if signed.KeyID != s.keyID {
		return ErrKeyIDMismatch
	}
	sigBytes, err := base64.RawURLEncoding.DecodeString(signed.Signature)
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		return ErrInvalidSignature
	}
	msg, err := canonicalSignBytes(domainPrefixInstruction, signed.Payload)
	if err != nil {
		return err
	}
	if !ed25519.Verify(s.pub, msg, sigBytes) {
		return ErrInvalidSignature
	}
	nowMS := s.now().UTC().UnixMilli()
	if signed.Payload.ExpiresAtMS > 0 && nowMS > signed.Payload.ExpiresAtMS {
		return ErrTicketExpired
	}
	return nil
}

// SignApprovalTicket signs a plan-digest-bound approval ticket, rejecting L3 bot approvals.
func (s *PromptSigner) SignApprovalTicket(ticket ApprovalTicket) (SignedApprovalTicket, error) {
	if ticket.RiskLevel == model.RiskL3 && ticket.CallerKind == model.CallerBot {
		return SignedApprovalTicket{}, ErrBotL3Forbidden
	}
	if ticket.PlanDigest == "" {
		return SignedApprovalTicket{}, errors.New("policy: approval ticket requires non-empty plan_digest")
	}
	if ticket.Nonce == "" {
		nonce, err := randomHexToken(16)
		if err != nil {
			return SignedApprovalTicket{}, err
		}
		ticket.Nonce = nonce
	}
	nowMS := s.now().UTC().UnixMilli()
	if ticket.IssuedAtMS == 0 {
		ticket.IssuedAtMS = nowMS
	}
	if ticket.ExpiresAtMS == 0 {
		ticket.ExpiresAtMS = nowMS + (10 * time.Minute).Milliseconds()
	}
	msg, err := canonicalSignBytes(domainPrefixApproval, ticket)
	if err != nil {
		return SignedApprovalTicket{}, err
	}
	sig := ed25519.Sign(s.priv, msg)
	return SignedApprovalTicket{
		Ticket:    ticket,
		KeyID:     s.keyID,
		Signature: base64.RawURLEncoding.EncodeToString(sig),
	}, nil
}

// VerifyApprovalTicket checks signature, expiry, L3 human redline, plan digest, and single-use replay.
func (s *PromptSigner) VerifyApprovalTicket(signed SignedApprovalTicket, expectedPlanDigest string) error {
	if signed.KeyID != s.keyID {
		return ErrKeyIDMismatch
	}
	if signed.Ticket.RiskLevel == model.RiskL3 && signed.Ticket.CallerKind == model.CallerBot {
		return ErrBotL3Forbidden
	}
	sigBytes, err := base64.RawURLEncoding.DecodeString(signed.Signature)
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		return ErrInvalidSignature
	}
	msg, err := canonicalSignBytes(domainPrefixApproval, signed.Ticket)
	if err != nil {
		return err
	}
	if !ed25519.Verify(s.pub, msg, sigBytes) {
		return ErrInvalidSignature
	}
	nowMS := s.now().UTC().UnixMilli()
	if signed.Ticket.ExpiresAtMS > 0 && nowMS > signed.Ticket.ExpiresAtMS {
		return ErrTicketExpired
	}
	if expectedPlanDigest != "" && signed.Ticket.PlanDigest != expectedPlanDigest {
		return ErrPlanDigestMismatch
	}
	if signed.Ticket.SingleUse {
		if signed.Ticket.Nonce == "" {
			return ErrInvalidSignature
		}
		if err := s.consumeNonce(signed.Ticket.Nonce, signed.Ticket.ExpiresAtMS, nowMS); err != nil {
			return err
		}
	}
	return nil
}

func (s *PromptSigner) consumeNonce(nonce string, expiresAtMS, nowMS int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, seen := s.usedNonces[nonce]; seen {
		return ErrTicketReplayed
	}
	if len(s.usedNonces) >= s.maxNonceCap {
		for k, exp := range s.usedNonces {
			if exp > 0 && nowMS > exp {
				delete(s.usedNonces, k)
			}
		}
	}
	s.usedNonces[nonce] = expiresAtMS
	return nil
}

func canonicalSignBytes(prefix string, v any) ([]byte, error) {
	encoded, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("marshal signed payload: %w", err)
	}
	out := make([]byte, 0, len(prefix)+len(encoded))
	out = append(out, prefix...)
	out = append(out, encoded...)
	return out, nil
}

func randomHexToken(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("crypto/rand failed: %w", err)
	}
	return hex.EncodeToString(buf), nil
}
