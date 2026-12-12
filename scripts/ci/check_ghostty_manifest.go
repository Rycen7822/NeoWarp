//go:build ignore

// Command check_ghostty_manifest verifies that third_party/mygo/UPSTREAM.json
// and third_party/mygo/plugins/terminal/mygo-plugin.json agree on the pinned
// libghostty-vt commit, source URL, and all 6 platform artifact SHA-256 hashes.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

var requiredPlatforms = []string{
	"darwin-amd64",
	"darwin-arm64",
	"linux-amd64",
	"linux-arm64",
	"windows-amd64",
	"windows-arm64",
}

type upstreamManifest struct {
	Ghostty upstreamGhostty `json:"ghostty"`
}

type upstreamGhostty struct {
	LibraryName    string                      `json:"library_name"`
	Repo           string                      `json:"repo"`
	SourceURL      string                      `json:"source_url"`
	Commit         string                      `json:"commit"`
	Version        string                      `json:"version"`
	MyGoReleaseTag string                      `json:"mygo_release_tag"`
	ManifestPath   string                      `json:"manifest_path"`
	Artifacts      map[string]upstreamArtifact `json:"artifacts"`
}

type upstreamArtifact struct {
	Name      string `json:"name"`
	SHA256    string `json:"sha256"`
	URL       string `json:"url"`
	SizeBytes int64  `json:"size_bytes"`
	ZigTarget string `json:"zig_target"`
}

type pluginManifest struct {
	Libraries []pluginLibrary `json:"libraries"`
}

type pluginLibrary struct {
	Name   string                `json:"name"`
	Source string                `json:"source"`
	Files  map[string]pluginFile `json:"files"`
}

type pluginFile struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	URL    string `json:"url"`
}

func main() {
	rootFlag := flag.String("root", "", "repository root (defaults to auto-detect via go.mod)")
	upstreamFlag := flag.String("upstream", "", "path to third_party/mygo/UPSTREAM.json")
	manifestFlag := flag.String("manifest", "", "path to plugins/terminal/mygo-plugin.json")
	flag.Parse()

	root, err := resolveRoot(*rootFlag)
	if err != nil && (*upstreamFlag == "" || *manifestFlag == "") {
		fmt.Fprintf(os.Stderr, "check_ghostty_manifest: %v\n", err)
		os.Exit(1)
	}

	upstreamPath := *upstreamFlag
	if upstreamPath == "" {
		upstreamPath = filepath.Join(root, "third_party", "mygo", "UPSTREAM.json")
	}
	manifestPath := *manifestFlag
	if manifestPath == "" {
		manifestPath = filepath.Join(
			root, "third_party", "mygo", "plugins", "terminal", "mygo-plugin.json",
		)
	}

	violations, commit, err := verifyManifests(upstreamPath, manifestPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "check_ghostty_manifest: %v\n", err)
		os.Exit(1)
	}
	if len(violations) > 0 {
		fmt.Fprintf(os.Stderr, "check_ghostty_manifest: FAIL (%d mismatch(es)):\n", len(violations))
		for _, v := range violations {
			fmt.Fprintf(os.Stderr, "  - %s\n", v)
		}
		os.Exit(1)
	}

	fmt.Printf(
		"check_ghostty_manifest: PASS (commit=%s, platforms=%d/6 verified)\n",
		commit, len(requiredPlatforms),
	)
}

func resolveRoot(explicit string) (string, error) {
	if explicit != "" {
		return filepath.Abs(explicit)
	}
	dir, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("getwd: %w", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("could not locate repository root (go.mod not found)")
		}
		dir = parent
	}
}

func verifyManifests(upstreamPath, manifestPath string) ([]string, string, error) {
	rawUpstream, err := os.ReadFile(upstreamPath)
	if err != nil {
		return nil, "", fmt.Errorf("read %s: %w", upstreamPath, err)
	}
	var up upstreamManifest
	if err := json.Unmarshal(rawUpstream, &up); err != nil {
		return nil, "", fmt.Errorf("parse %s: %w", upstreamPath, err)
	}

	rawPlugin, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, "", fmt.Errorf("read %s: %w", manifestPath, err)
	}
	var pl pluginManifest
	if err := json.Unmarshal(rawPlugin, &pl); err != nil {
		return nil, "", fmt.Errorf("parse %s: %w", manifestPath, err)
	}

	var errs []string
	g := up.Ghostty

	if g.LibraryName == "" {
		errs = append(errs, "UPSTREAM.json ghostty.library_name is empty")
	}
	if !isLowerHex(g.Commit, 40) {
		errs = append(errs, fmt.Sprintf("UPSTREAM.json ghostty.commit invalid SHA-1: %q", g.Commit))
	}
	if g.ManifestPath != "plugins/terminal/mygo-plugin.json" {
		errs = append(errs, fmt.Sprintf(
			"UPSTREAM.json ghostty.manifest_path = %q, want %q",
			g.ManifestPath, "plugins/terminal/mygo-plugin.json",
		))
	}
	if g.Commit != "" && !strings.HasSuffix(g.SourceURL, "/"+g.Commit) {
		errs = append(errs, fmt.Sprintf(
			"UPSTREAM.json ghostty.source_url %q does not end with commit %q",
			g.SourceURL, g.Commit,
		))
	}
	if len(g.Commit) >= 12 && !strings.Contains(g.MyGoReleaseTag, g.Commit[:12]) {
		errs = append(errs, fmt.Sprintf(
			"UPSTREAM.json ghostty.mygo_release_tag %q does not contain commit prefix %q",
			g.MyGoReleaseTag, g.Commit[:12],
		))
	}

	var matched []pluginLibrary
	for _, lib := range pl.Libraries {
		if lib.Name == g.LibraryName {
			matched = append(matched, lib)
		}
	}
	if len(matched) != 1 {
		errs = append(errs, fmt.Sprintf(
			"mygo-plugin.json has %d libraries named %q, want 1",
			len(matched), g.LibraryName,
		))
		return errs, g.Commit, nil
	}
	lib := matched[0]

	if lib.Source != g.SourceURL {
		errs = append(errs, fmt.Sprintf(
			"source URL mismatch: UPSTREAM.json=%q vs mygo-plugin.json=%q",
			g.SourceURL, lib.Source,
		))
	}
	if g.Commit != "" && !strings.HasSuffix(lib.Source, "/"+g.Commit) {
		errs = append(errs, fmt.Sprintf(
			"mygo-plugin.json source %q does not end with pinned commit %q",
			lib.Source, g.Commit,
		))
	}

	reqSet := make(map[string]struct{}, len(requiredPlatforms))
	for _, plat := range requiredPlatforms {
		reqSet[plat] = struct{}{}
	}
	errs = append(errs, checkExtraKeys("UPSTREAM.json artifacts", g.Artifacts, reqSet)...)
	errs = append(errs, checkExtraKeys("mygo-plugin.json files", lib.Files, reqSet)...)

	for _, plat := range requiredPlatforms {
		upArt, okUp := g.Artifacts[plat]
		plFile, okPl := lib.Files[plat]
		if !okUp {
			errs = append(errs, fmt.Sprintf("UPSTREAM.json missing platform %q", plat))
		}
		if !okPl {
			errs = append(errs, fmt.Sprintf("mygo-plugin.json missing platform %q", plat))
		}
		if !okUp || !okPl {
			continue
		}
		if !isLowerHex(upArt.SHA256, 64) {
			errs = append(errs, fmt.Sprintf(
				"UPSTREAM.json %s invalid sha256: %q", plat, upArt.SHA256,
			))
		}
		if !isLowerHex(plFile.SHA256, 64) {
			errs = append(errs, fmt.Sprintf(
				"mygo-plugin.json %s invalid sha256: %q", plat, plFile.SHA256,
			))
		}
		if upArt.SHA256 != plFile.SHA256 {
			errs = append(errs, fmt.Sprintf(
				"platform %s sha256 mismatch: UPSTREAM=%s vs mygo-plugin=%s",
				plat, upArt.SHA256, plFile.SHA256,
			))
		}
		if upArt.Name == "" || upArt.Name != plFile.Name {
			errs = append(errs, fmt.Sprintf(
				"platform %s name mismatch: UPSTREAM=%q vs mygo-plugin=%q",
				plat, upArt.Name, plFile.Name,
			))
		}
		if upArt.URL == "" || upArt.URL != plFile.URL {
			errs = append(errs, fmt.Sprintf(
				"platform %s url mismatch: UPSTREAM=%q vs mygo-plugin=%q",
				plat, upArt.URL, plFile.URL,
			))
		}
		if g.MyGoReleaseTag != "" && !strings.Contains(upArt.URL, g.MyGoReleaseTag) {
			errs = append(errs, fmt.Sprintf(
				"platform %s url %q does not reference tag %q",
				plat, upArt.URL, g.MyGoReleaseTag,
			))
		}
		if !strings.Contains(upArt.URL, plat) {
			errs = append(errs, fmt.Sprintf(
				"platform %s url %q does not reference platform %q",
				plat, upArt.URL, plat,
			))
		}
		if upArt.SizeBytes <= 0 {
			errs = append(errs, fmt.Sprintf(
				"UPSTREAM.json %s size_bytes must be > 0 (got %d)", plat, upArt.SizeBytes,
			))
		}
	}

	return errs, g.Commit, nil
}

func checkExtraKeys[V any](label string, m map[string]V, allowed map[string]struct{}) []string {
	var extra []string
	for k := range m {
		if _, ok := allowed[k]; !ok {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	var errs []string
	for _, k := range extra {
		errs = append(errs, fmt.Sprintf("%s has unexpected platform %q", label, k))
	}
	return errs
}

func isLowerHex(s string, wantLen int) bool {
	if len(s) != wantLen {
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
