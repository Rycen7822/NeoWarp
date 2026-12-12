//go:build ignore

// Command fetch_ghostty_vt stages the pinned libghostty-vt binary for the
// current GOOS-GOARCH into a target directory, verifying its SHA-256 digest
// against third_party/mygo/plugins/terminal/mygo-plugin.json.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

type pluginManifest struct {
	Libraries []struct {
		Name  string `json:"name"`
		Files map[string]struct {
			Name   string `json:"name"`
			SHA256 string `json:"sha256"`
			URL    string `json:"url"`
		} `json:"files"`
	} `json:"libraries"`
}

func main() {
	manifestFlag := flag.String(
		"manifest",
		filepath.Join("third_party", "mygo", "plugins", "terminal", "mygo-plugin.json"),
		"path to mygo-plugin.json",
	)
	outDirFlag := flag.String("out-dir", "", "directory to place verified library")
	targetFlag := flag.String("target", runtime.GOOS+"-"+runtime.GOARCH, "GOOS-GOARCH target")
	flag.Parse()

	if strings.TrimSpace(*outDirFlag) == "" {
		fmt.Fprintln(os.Stderr, "fetch_ghostty_vt: -out-dir is required")
		os.Exit(1)
	}

	name, url, wantHash, err := lookupArtifact(*manifestFlag, *targetFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fetch_ghostty_vt: %v\n", err)
		os.Exit(1)
	}

	destDir := filepath.Join(*outDirFlag, *targetFlag)
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "fetch_ghostty_vt: mkdir %s: %v\n", destDir, err)
		os.Exit(1)
	}
	destPath := filepath.Join(destDir, name)

	if ok, err := verifyFileHash(destPath, wantHash); err == nil && ok {
		fmt.Println(destPath)
		return
	}

	if err := downloadAndVerify(url, destPath, wantHash); err != nil {
		fmt.Fprintf(os.Stderr, "fetch_ghostty_vt: %v\n", err)
		os.Exit(1)
	}
	fmt.Println(destPath)
}

func lookupArtifact(manifestPath, target string) (string, string, string, error) {
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return "", "", "", fmt.Errorf("read %s: %w", manifestPath, err)
	}
	var m pluginManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return "", "", "", fmt.Errorf("parse %s: %w", manifestPath, err)
	}
	for _, lib := range m.Libraries {
		if lib.Name != "libghostty-vt" {
			continue
		}
		f, ok := lib.Files[target]
		if !ok {
			return "", "", "", fmt.Errorf("target %q not found in %s", target, manifestPath)
		}
		if f.Name == "" || f.URL == "" || len(f.SHA256) != 64 {
			return "", "", "", fmt.Errorf("incomplete manifest entry for %q", target)
		}
		return f.Name, f.URL, strings.ToLower(f.SHA256), nil
	}
	return "", "", "", fmt.Errorf("libghostty-vt not found in %s", manifestPath)
}

func verifyFileHash(path, wantHash string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false, err
	}
	return hex.EncodeToString(h.Sum(nil)) == wantHash, nil
}

func downloadAndVerify(url, destPath, wantHash string) error {
	client := &http.Client{Timeout: 2 * time.Minute}
	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		if attempt > 1 {
			time.Sleep(time.Duration(attempt) * time.Second)
		}
		err := downloadOnce(client, url, destPath, wantHash)
		if err == nil {
			return nil
		}
		lastErr = err
	}
	return lastErr
}

func downloadOnce(client *http.Client, url, destPath, wantHash string) error {
	resp, err := client.Get(url)
	if err != nil {
		return fmt.Errorf("GET %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: HTTP %d", url, resp.StatusCode)
	}

	tmp, err := os.CreateTemp(filepath.Dir(destPath), "ghostty-vt-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, h), resp.Body); err != nil {
		tmp.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}

	gotHash := hex.EncodeToString(h.Sum(nil))
	if gotHash != wantHash {
		return fmt.Errorf("sha256 mismatch: got %s, want %s", gotHash, wantHash)
	}
	if err := os.Chmod(tmpPath, 0o755); err != nil && runtime.GOOS != "windows" {
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		return fmt.Errorf("rename to %s: %w", destPath, err)
	}
	return nil
}
