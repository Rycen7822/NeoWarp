package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/runner/mux"
	"github.com/Rycen7822/NeoWarp/internal/workspace"
	wspath "github.com/Rycen7822/NeoWarp/internal/workspace/path"
	"github.com/Rycen7822/NeoWarp/protocol/runnerv1"
)

const emptyGitTreeHash = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

var errOutputTooLarge = errors.New("output exceeds MaxReviewBytes")

func (s *runnerServer) handleFSRead(
	ctx context.Context,
	raw json.RawMessage,
	respond func(any) error,
) error {
	var p runnerv1.FSReadParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: "invalid fs.read params"}
	}
	if p.Root == "" {
		return &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: "fs.read root is required"}
	}
	if p.Channel < runnerv1.ChannelFirstDynamic {
		return &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: "fs.read requires dynamic channel >= 16"}
	}
	if p.Base != "" {
		if strings.HasPrefix(p.Base, "-") || strings.ContainsRune(p.Base, 0) || !strings.Contains(p.Base, ":") {
			return &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: "invalid git base object spec"}
		}
	}

	absRoot, resolvedRoot, err := validateRootDir(p.Root)
	if err != nil {
		return err
	}

	var targetFile string
	if p.Path != "" {
		rel, err := wspath.ValidateRelPath(p.Path)
		if err != nil {
			return &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: err.Error()}
		}
		candidate := filepath.Join(absRoot, filepath.FromSlash(rel))
		if err := verifySymlinkContainment(resolvedRoot, candidate); err != nil {
			return err
		}
		targetFile = candidate
	}

	stream, err := s.mux.AcceptChannel(p.Channel)
	if err != nil {
		if errors.Is(err, mux.ErrChannelInUse) {
			return &runnerv1.Error{Code: runnerv1.CodeChannelInUse, Message: err.Error()}
		}
		return &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: err.Error()}
	}
	defer stream.Close()

	select {
	case s.readSlots <- struct{}{}:
		defer func() { <-s.readSlots }()
	case <-ctx.Done():
		return ctx.Err()
	}

	maxBytes := s.opts.MaxReviewBytes
	var baseBytes []byte
	hasBase := false
	if p.Base != "" {
		b, truncated, err := runGitBounded(ctx, absRoot, maxBytes, "cat-file", "-p", p.Base)
		if truncated {
			return &runnerv1.Error{Code: runnerv1.CodeTooLarge, Message: workspace.ErrReviewTooLarge.Error()}
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return &runnerv1.Error{Code: runnerv1.CodeNotFound, Message: err.Error()}
		}
		if bytes.IndexByte(b, 0) >= 0 {
			return &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: workspace.ErrReviewBinary.Error()}
		}
		baseBytes = b
		hasBase = true
	}

	var currentBytes []byte
	if targetFile != "" {
		b, err := readFileBounded(ctx, targetFile, maxBytes)
		if err != nil {
			if errors.Is(err, errOutputTooLarge) {
				return &runnerv1.Error{Code: runnerv1.CodeTooLarge, Message: workspace.ErrReviewTooLarge.Error()}
			}
			if errors.Is(err, os.ErrNotExist) {
				return &runnerv1.Error{Code: runnerv1.CodeNotFound, Message: err.Error()}
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return &runnerv1.Error{Code: runnerv1.CodeInternalError, Message: err.Error()}
		}
		if bytes.IndexByte(b, 0) >= 0 {
			return &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: workspace.ErrReviewBinary.Error()}
		}
		currentBytes = b
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if err := respond(runnerv1.FSReadResult{
		HasBase:      hasBase,
		BaseBytes:    uint32(len(baseBytes)),
		CurrentBytes: uint32(len(currentBytes)),
	}); err != nil {
		return err
	}

	if err := writeStreamChunked(ctx, stream, baseBytes); err != nil {
		_ = stream.CloseWrite("cancelled")
		return err
	}
	if err := writeStreamChunked(ctx, stream, currentBytes); err != nil {
		_ = stream.CloseWrite("cancelled")
		return err
	}
	return stream.CloseWrite("")
}

func (s *runnerServer) handleGitStatus(ctx context.Context, raw json.RawMessage) (any, error) {
	var p runnerv1.GitStatusParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: "invalid git.status params"}
	}
	absRoot, _, err := validateRootDir(p.Root)
	if err != nil {
		return nil, err
	}
	out, truncated, err := runGitBounded(
		ctx, absRoot, s.opts.MaxReviewBytes,
		"status", "--porcelain=v1", "--branch", "-z", "--untracked-files=all",
	)
	if truncated {
		return nil, &runnerv1.Error{Code: runnerv1.CodeTooLarge, Message: workspace.ErrReviewTooLarge.Error()}
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &runnerv1.Error{Code: runnerv1.CodeInternalError, Message: err.Error()}
	}
	return parseGitStatusPorcelainZ(out), nil
}

func (s *runnerServer) handleGitDiff(
	ctx context.Context,
	raw json.RawMessage,
	respond func(any) error,
) error {
	var p runnerv1.GitDiffParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: "invalid git.diff params"}
	}
	if p.Channel < runnerv1.ChannelFirstDynamic {
		return &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: "git.diff requires dynamic channel >= 16"}
	}
	if strings.HasPrefix(p.Base, "-") || strings.ContainsRune(p.Base, 0) {
		return &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: "invalid git diff base ref"}
	}
	cleanPaths := make([]string, 0, len(p.Paths))
	for _, rp := range p.Paths {
		rel, err := wspath.ValidateRelPath(rp)
		if err != nil {
			return &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: err.Error()}
		}
		cleanPaths = append(cleanPaths, rel)
	}

	absRoot, _, err := validateRootDir(p.Root)
	if err != nil {
		return err
	}

	stream, err := s.mux.AcceptChannel(p.Channel)
	if err != nil {
		if errors.Is(err, mux.ErrChannelInUse) {
			return &runnerv1.Error{Code: runnerv1.CodeChannelInUse, Message: err.Error()}
		}
		return &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: err.Error()}
	}
	defer stream.Close()

	diffTarget := "HEAD"
	if p.Base != "" {
		mbOut, _, mbErr := runGitBounded(ctx, absRoot, 4096, "merge-base", "HEAD", p.Base)
		if mbErr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return &runnerv1.Error{Code: runnerv1.CodeNotFound, Message: mbErr.Error()}
		}
		diffTarget = strings.TrimSpace(string(mbOut))
	} else {
		if _, _, headErr := runGitBounded(ctx, absRoot, 4096, "rev-parse", "--verify", "HEAD"); headErr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			diffTarget = emptyGitTreeHash
		}
	}

	args := []string{"diff", "--no-ext-diff", "--no-color", diffTarget}
	if len(cleanPaths) > 0 {
		args = append(args, "--")
		args = append(args, cleanPaths...)
	}
	diffBytes, truncated, err := runGitBounded(ctx, absRoot, s.opts.MaxReviewBytes, args...)
	if err != nil && !truncated {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &runnerv1.Error{Code: runnerv1.CodeInternalError, Message: err.Error()}
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	if err := respond(runnerv1.GitDiffResult{
		Bytes:     uint32(len(diffBytes)),
		Truncated: truncated,
	}); err != nil {
		return err
	}
	if err := writeStreamChunked(ctx, stream, diffBytes); err != nil {
		_ = stream.CloseWrite("cancelled")
		return err
	}
	return stream.CloseWrite("")
}

func validateRootDir(root string) (absRoot, resolvedRoot string, err error) {
	if root == "" || strings.ContainsRune(root, 0) {
		return "", "", &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: "invalid root path"}
	}
	absRoot, err = filepath.Abs(root)
	if err != nil {
		return "", "", &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: err.Error()}
	}
	st, err := os.Stat(absRoot)
	if err != nil {
		return "", "", &runnerv1.Error{Code: runnerv1.CodeNotFound, Message: err.Error()}
	}
	if !st.IsDir() {
		return "", "", &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: "root is not a directory"}
	}
	resolved, evalErr := filepath.EvalSymlinks(absRoot)
	if evalErr != nil {
		resolved = absRoot
	}
	return filepath.Clean(absRoot), filepath.Clean(resolved), nil
}

func verifySymlinkContainment(resolvedRoot, candidate string) error {
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: err.Error()}
	}
	rel, err := filepath.Rel(resolvedRoot, filepath.Clean(resolved))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return &runnerv1.Error{
			Code:    runnerv1.CodeInvalidParams,
			Message: "symlink target escapes repository root",
		}
	}
	return nil
}

func readFileBounded(ctx context.Context, path string, maxBytes int) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st.IsDir() {
		return nil, fmt.Errorf("path is a directory: %s", path)
	}
	if st.Size() > int64(maxBytes) {
		return nil, errOutputTooLarge
	}

	var buf bytes.Buffer
	chunk := make([]byte, 32*1024)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n, readErr := f.Read(chunk)
		if n > 0 {
			if buf.Len()+n > maxBytes {
				return nil, errOutputTooLarge
			}
			buf.Write(chunk[:n])
		}
		if errors.Is(readErr, io.EOF) {
			return buf.Bytes(), nil
		}
		if readErr != nil {
			return nil, readErr
		}
	}
}

func runGitBounded(ctx context.Context, root string, maxBytes int, gitArgs ...string) ([]byte, bool, error) {
	args := append([]string{"-C", root}, gitArgs...)
	cmd := exec.Command("git", args...)
	configureProcessGroup(cmd)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, false, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return nil, false, err
	}
	pg := attachProcessGroup(cmd)
	defer pg.Close()

	doneKill := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			pg.Kill()
		case <-doneKill:
		}
	}()

	var out bytes.Buffer
	truncated := false
	buf := make([]byte, 32*1024)
	for {
		n, readErr := stdout.Read(buf)
		if n > 0 {
			remaining := maxBytes - out.Len()
			if n > remaining {
				if remaining > 0 {
					out.Write(buf[:remaining])
				}
				truncated = true
				pg.Kill()
				_, _ = io.Copy(io.Discard, stdout)
				break
			}
			out.Write(buf[:n])
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			break
		}
	}

	waitErr := cmd.Wait()
	close(doneKill)

	if truncated {
		return out.Bytes(), true, nil
	}
	if ctx.Err() != nil {
		return nil, false, ctx.Err()
	}
	if waitErr != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, false, fmt.Errorf("git %s: %w (%s)", strings.Join(gitArgs, " "), waitErr, msg)
		}
		return nil, false, fmt.Errorf("git %s: %w", strings.Join(gitArgs, " "), waitErr)
	}
	return out.Bytes(), false, nil
}

func writeStreamChunked(ctx context.Context, stream *mux.Stream, data []byte) error {
	const chunkSize = 256 * 1024
	for len(data) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		n := len(data)
		if n > chunkSize {
			n = chunkSize
		}
		if _, err := stream.Write(data[:n]); err != nil {
			return err
		}
		data = data[n:]
	}
	return nil
}

func parseGitStatusPorcelainZ(raw []byte) runnerv1.GitStatusResult {
	res := runnerv1.GitStatusResult{Entries: []runnerv1.GitStatusEntry{}}
	if len(raw) == 0 {
		return res
	}
	tokens := bytes.Split(raw, []byte{0})
	for i := 0; i < len(tokens); i++ {
		tok := string(tokens[i])
		if tok == "" {
			continue
		}
		if strings.HasPrefix(tok, "## ") {
			parseBranchHeader(tok[3:], &res)
			continue
		}
		if len(tok) < 4 || tok[2] != ' ' {
			continue
		}
		idx := tok[0]
		wt := tok[1]
		entry := runnerv1.GitStatusEntry{
			Path:     tok[3:],
			Index:    string(idx),
			Worktree: string(wt),
		}
		if idx == 'R' || idx == 'C' || wt == 'R' || wt == 'C' {
			if i+1 < len(tokens) {
				i++
				entry.OrigPath = string(tokens[i])
			}
		}
		res.Entries = append(res.Entries, entry)
	}
	return res
}

func parseBranchHeader(header string, res *runnerv1.GitStatusResult) {
	if strings.HasPrefix(header, "No commits yet on ") {
		res.Branch = strings.TrimPrefix(header, "No commits yet on ")
		return
	}
	if strings.HasPrefix(header, "Initial commit on ") {
		res.Branch = strings.TrimPrefix(header, "Initial commit on ")
		return
	}
	if strings.HasPrefix(header, "HEAD (no branch)") {
		res.Branch = "HEAD"
		return
	}

	mainPart := header
	bracket := ""
	if idx := strings.Index(header, " ["); idx >= 0 && strings.HasSuffix(header, "]") {
		mainPart = header[:idx]
		bracket = header[idx+2 : len(header)-1]
	}

	if before, after, ok := strings.Cut(mainPart, "..."); ok {
		res.Branch = before
		res.Upstream = after
	} else {
		res.Branch = mainPart
	}

	for _, part := range strings.Split(bracket, ",") {
		part = strings.TrimSpace(part)
		if after, ok := strings.CutPrefix(part, "ahead "); ok {
			res.Ahead, _ = strconv.Atoi(strings.TrimSpace(after))
		} else if after, ok := strings.CutPrefix(part, "behind "); ok {
			res.Behind, _ = strconv.Atoi(strings.TrimSpace(after))
		}
	}
}
