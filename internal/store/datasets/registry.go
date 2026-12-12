package datasets

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/protocol/researchv1"
)

const (
	indexFormatVersion uint8  = 1
	indexSchemaVersion string = "neowarp.datasets.index/v1"
)

type persistedIndex struct {
	Version       uint8                        `json:"version"`
	SchemaVersion string                       `json:"schema_version"`
	UpdatedAt     time.Time                    `json:"updated_at"`
	IndexSHA256   string                       `json:"index_sha256"`
	Manifests     []researchv1.DatasetManifest `json:"manifests"`
}

// RegisterRequest describes an external read-only dataset to index without
// copying any dataset bytes.
type RegisterRequest struct {
	DatasetID       string
	Name            string
	RootPath        string
	AccessMode      string // optional; empty defaults to read_only; any other value is rejected
	Materialization string // optional; empty defaults to zero_copy; any other value is rejected
	AllowOverwrite  bool
}

// RegistryOption configures a Registry instance.
type RegistryOption func(*Registry)

// WithHashBufferSize sets the bounded streaming hash buffer size in bytes.
func WithHashBufferSize(size int) RegistryOption {
	return func(r *Registry) {
		r.scanOpts.BufferSize = size
	}
}

// WithClock overrides the clock used for manifest and index timestamps.
func WithClock(now func() time.Time) RegistryOption {
	return func(r *Registry) {
		r.scanOpts.Now = now
	}
}

// Registry persists external read-only dataset manifests in an atomic,
// corruption-safe JSON index file cleanly decoupled from GUI startup.
type Registry struct {
	mu        sync.RWMutex
	indexPath string
	scanOpts  ScanOptions
	manifests map[string]researchv1.DatasetManifest
}

// OpenRegistry loads an existing dataset manifest index from indexPath or
// initializes an empty registry when indexPath does not exist yet.
// Corrupt or tampered index files return ErrCorruptIndex without overwriting.
func OpenRegistry(indexPath string, opts ...RegistryOption) (*Registry, error) {
	trimmed := strings.TrimSpace(indexPath)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: index path is required", ErrInvalidRequest)
	}
	absIndex, err := filepath.Abs(trimmed)
	if err != nil {
		return nil, fmt.Errorf("abs index path: %w", err)
	}

	reg := &Registry{
		indexPath: absIndex,
		manifests: make(map[string]researchv1.DatasetManifest),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(reg)
		}
	}

	if err := reg.load(); err != nil {
		return nil, err
	}
	return reg, nil
}

// IndexPath returns the absolute path of the persisted JSON manifest index.
func (r *Registry) IndexPath() string {
	return r.indexPath
}

// Register scans req.RootPath read-only (zero-copy), validates the manifest,
// and atomically persists the metadata index.
func (r *Registry) Register(ctx context.Context, req RegisterRequest) (researchv1.DatasetManifest, error) {
	if err := validateRegisterModes(req); err != nil {
		return researchv1.DatasetManifest{}, err
	}
	id := strings.TrimSpace(req.DatasetID)
	if id == "" {
		return researchv1.DatasetManifest{}, fmt.Errorf("%w: dataset_id is required", ErrInvalidRequest)
	}

	r.mu.RLock()
	_, exists := r.manifests[id]
	scanOpts := r.scanOpts
	r.mu.RUnlock()
	if exists && !req.AllowOverwrite {
		return researchv1.DatasetManifest{}, fmt.Errorf("%w: %q", ErrDatasetExists, id)
	}

	manifest, err := ScanManifest(ctx, id, req.Name, req.RootPath, scanOpts)
	if err != nil {
		return researchv1.DatasetManifest{}, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.manifests[id]; dup && !req.AllowOverwrite {
		return researchv1.DatasetManifest{}, fmt.Errorf("%w: %q", ErrDatasetExists, id)
	}

	prev, hadPrev := r.manifests[id]
	r.manifests[id] = cloneManifest(manifest)
	if err := r.saveLocked(); err != nil {
		if hadPrev {
			r.manifests[id] = prev
		} else {
			delete(r.manifests, id)
		}
		return researchv1.DatasetManifest{}, err
	}
	return cloneManifest(manifest), nil
}

// Get returns a defensive copy of the registered manifest for datasetID.
func (r *Registry) Get(datasetID string) (researchv1.DatasetManifest, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	m, ok := r.manifests[strings.TrimSpace(datasetID)]
	if !ok {
		return researchv1.DatasetManifest{}, fmt.Errorf("%w: %q", ErrDatasetNotFound, datasetID)
	}
	return cloneManifest(m), nil
}

// List returns all registered dataset manifests sorted by DatasetID.
func (r *Registry) List() []researchv1.DatasetManifest {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.sortedManifestsLocked()
}

// Unregister removes datasetID from the metadata index without ever touching
// or deleting files at the external dataset root.
func (r *Registry) Unregister(datasetID string) error {
	id := strings.TrimSpace(datasetID)
	r.mu.Lock()
	defer r.mu.Unlock()
	prev, ok := r.manifests[id]
	if !ok {
		return fmt.Errorf("%w: %q", ErrDatasetNotFound, datasetID)
	}
	delete(r.manifests, id)
	if err := r.saveLocked(); err != nil {
		r.manifests[id] = prev
		return err
	}
	return nil
}

// VerifyManifest verifies the on-disk external dataset for datasetID against
// its stored manifest using bounded streaming SHA-256 hashing.
func (r *Registry) VerifyManifest(ctx context.Context, datasetID string) (VerificationReport, error) {
	manifest, err := r.Get(datasetID)
	if err != nil {
		return VerificationReport{}, err
	}
	r.mu.RLock()
	opts := r.scanOpts
	r.mu.RUnlock()
	return VerifyManifest(ctx, manifest, opts)
}

// DatasetRef returns a validated domain.DatasetRef for datasetID suitable for
// embedding into domain.ExperimentSpec provenance records.
func (r *Registry) DatasetRef(datasetID string) (domain.DatasetRef, error) {
	m, err := r.Get(datasetID)
	if err != nil {
		return domain.DatasetRef{}, err
	}
	ref := domain.DatasetRef{
		DatasetID:        m.DatasetID,
		Path:             m.RootPath,
		ManifestChecksum: m.ManifestSHA256,
		ReadOnly:         m.AccessMode == researchv1.DatasetAccessModeReadOnly,
	}
	if err := ref.Validate(); err != nil {
		return domain.DatasetRef{}, err
	}
	return ref, nil
}

// OpenReadOnly opens relPath within a registered dataset strictly read-only.
func (r *Registry) OpenReadOnly(datasetID, relPath string) (*os.File, error) {
	m, err := r.Get(datasetID)
	if err != nil {
		return nil, err
	}
	return OpenReadOnlyFile(m.RootPath, relPath)
}

// RejectMutation explicitly enforces that registered external datasets cannot
// be mutated or copied through the registry.
func (r *Registry) RejectMutation(datasetID, operation string) error {
	if _, err := r.Get(datasetID); err != nil {
		return err
	}
	return fmt.Errorf("%w: mutation %q refused for dataset %q", ErrReadOnlyDataset, operation, datasetID)
}

func validateRegisterModes(req RegisterRequest) error {
	access := strings.TrimSpace(req.AccessMode)
	if access != "" && access != researchv1.DatasetAccessModeReadOnly {
		return fmt.Errorf("%w: unsupported access_mode %q", ErrReadOnlyDataset, req.AccessMode)
	}
	mat := strings.TrimSpace(req.Materialization)
	if mat != "" && mat != researchv1.DatasetMaterializationZeroCopy {
		return fmt.Errorf("%w: unsupported materialization %q", ErrZeroCopyViolation, req.Materialization)
	}
	return nil
}

func (r *Registry) load() error {
	raw, err := os.ReadFile(r.indexPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read dataset index: %w", err)
	}

	var doc persistedIndex
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("%w: invalid json: %v", ErrCorruptIndex, err)
	}
	if doc.Version != indexFormatVersion || doc.SchemaVersion != indexSchemaVersion {
		return fmt.Errorf(
			"%w: unsupported index version=%d schema=%q",
			ErrCorruptIndex, doc.Version, doc.SchemaVersion,
		)
	}
	wantDigest, err := computeIndexSHA256(doc.Manifests)
	if err != nil {
		return fmt.Errorf("%w: compute digest: %v", ErrCorruptIndex, err)
	}
	if doc.IndexSHA256 == "" || doc.IndexSHA256 != wantDigest {
		return fmt.Errorf(
			"%w: index_sha256 mismatch (got %q, want %q)",
			ErrCorruptIndex, doc.IndexSHA256, wantDigest,
		)
	}

	loaded := make(map[string]researchv1.DatasetManifest, len(doc.Manifests))
	for _, m := range doc.Manifests {
		if err := m.Validate(); err != nil {
			return fmt.Errorf("%w: manifest %q invalid: %v", ErrCorruptIndex, m.DatasetID, err)
		}
		if _, dup := loaded[m.DatasetID]; dup {
			return fmt.Errorf("%w: duplicate dataset_id %q", ErrCorruptIndex, m.DatasetID)
		}
		loaded[m.DatasetID] = cloneManifest(m)
	}
	r.manifests = loaded
	return nil
}

func (r *Registry) saveLocked() error {
	manifests := r.sortedManifestsLocked()
	digest, err := computeIndexSHA256(manifests)
	if err != nil {
		return fmt.Errorf("compute dataset index checksum: %w", err)
	}
	doc := persistedIndex{
		Version:       indexFormatVersion,
		SchemaVersion: indexSchemaVersion,
		UpdatedAt:     r.scanOpts.nowUTC(),
		IndexSHA256:   digest,
		Manifests:     manifests,
	}
	payload, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal dataset index: %w", err)
	}
	payload = append(payload, '\n')
	return writeFileAtomic(r.indexPath, payload)
}

func (r *Registry) sortedManifestsLocked() []researchv1.DatasetManifest {
	out := make([]researchv1.DatasetManifest, 0, len(r.manifests))
	for _, m := range r.manifests {
		out = append(out, cloneManifest(m))
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].DatasetID < out[j].DatasetID
	})
	return out
}

func computeIndexSHA256(manifests []researchv1.DatasetManifest) (string, error) {
	sorted := make([]researchv1.DatasetManifest, len(manifests))
	for i, m := range manifests {
		sorted[i] = cloneManifest(m)
		sort.Slice(sorted[i].Entries, func(a, b int) bool {
			return sorted[i].Entries[a].RelPath < sorted[i].Entries[b].RelPath
		})
	}
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].DatasetID < sorted[j].DatasetID
	})
	canonical, err := json.Marshal(sorted)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}

func writeFileAtomic(dstPath string, data []byte) error {
	dir := filepath.Dir(dstPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create index dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".datasets-index-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp index file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp index file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp index file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp index file: %w", err)
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return fmt.Errorf("atomic replace index file: %w", err)
	}
	cleanup = false
	return nil
}

func cloneManifest(m researchv1.DatasetManifest) researchv1.DatasetManifest {
	cp := m
	if m.Entries != nil {
		cp.Entries = make([]researchv1.DatasetFileChecksum, len(m.Entries))
		copy(cp.Entries, m.Entries)
	}
	return cp
}
