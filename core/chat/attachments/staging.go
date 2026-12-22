package attachments

import (
	"context"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

// MaxAttachmentBytes bounds the maximum size of a single chat attachment upload or inline read.
const MaxAttachmentBytes int64 = 25 << 20

// ReadBoundedRegularFile reads path if it is a regular file not exceeding maxBytes.
func ReadBoundedRegularFile(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: source_path must be a regular file", ErrInvalidArgument)
	}
	if info.Size() > maxBytes {
		return nil, ErrUploadSizeExceeded
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, ErrUploadSizeExceeded
	}
	return data, nil
}

// AttachmentMIMEType resolves the canonical media type from explicit metadata,
// filename extension, or content sniffing on data.
func AttachmentMIMEType(ref rpcv1.ChatAttachmentRef, data []byte) string {
	if mt := normalizeMIME(ref.MimeType); mt != "" {
		return mt
	}
	name := strings.TrimSpace(ref.Name)
	if name == "" {
		name = filepath.Base(ref.Path)
	}
	if ext := filepath.Ext(name); ext != "" {
		if mt := normalizeMIME(mime.TypeByExtension(ext)); mt != "" {
			return mt
		}
	}
	if len(data) > 0 {
		return normalizeMIME(http.DetectContentType(data))
	}
	return ""
}

func normalizeMIME(raw string) string {
	mt := strings.TrimSpace(raw)
	if idx := strings.IndexByte(mt, ';'); idx >= 0 {
		mt = strings.TrimSpace(mt[:idx])
	}
	return strings.ToLower(mt)
}

// PrepareAttachments normalizes attachment references, validates staged paste files
// inside store's root directory, and claims their upload IDs for sessionID.
func PrepareAttachments(
	ctx context.Context,
	store *Store,
	sessionID string,
	raw []rpcv1.ChatAttachmentRef,
) ([]rpcv1.ChatAttachmentRef, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	rootDir := ""
	if store != nil {
		rootDir = store.RootDir()
	}
	out := make([]rpcv1.ChatAttachmentRef, 0, len(raw))
	var stagedIdx []int
	var stagedPaths []string
	var claimIDs []string
	seenClaim := make(map[string]struct{})
	for _, ref := range raw {
		p := strings.TrimSpace(ref.Path)
		if p == "" {
			return nil, fmt.Errorf("%w: attachment path is required", ErrInvalidArgument)
		}
		ref.Path = p
		ref.ID = strings.TrimSpace(ref.ID)
		ref.Name = strings.TrimSpace(ref.Name)
		if ref.Name == "" {
			ref.Name = filepath.Base(p)
		}
		if rootDir != "" && IsInsidePasteFolder(rootDir, p) {
			stagedIdx = append(stagedIdx, len(out))
			stagedPaths = append(stagedPaths, p)
			if ref.ID != "" {
				if _, dup := seenClaim[ref.ID]; !dup {
					seenClaim[ref.ID] = struct{}{}
					claimIDs = append(claimIDs, ref.ID)
				}
			}
		}
		out = append(out, ref)
	}
	if len(stagedPaths) > 0 && store != nil {
		restored := RestorePastes(rootDir, stagedPaths)
		if len(restored) != len(stagedPaths) {
			return nil, fmt.Errorf("%w: too many attachments in a single message", ErrInvalidArgument)
		}
		for i, r := range restored {
			if !r.Kept {
				return nil, fmt.Errorf("%w: %s", ErrAttachmentExpired, out[stagedIdx[i]].Name)
			}
		}
	}
	if len(claimIDs) > 0 && store != nil {
		if err := store.Claim(ctx, sessionID, claimIDs); err != nil {
			return nil, err
		}
	}
	return out, nil
}
