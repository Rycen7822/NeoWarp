package workspace

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/internal/terminal"
)

const (
	warpMaxPersistentHistory = 2000
	warpMaxCompletionItems   = 40
	warpMaxPathBinaries      = 600
	warpMaxHistoryFileBytes  = 4 << 20
)

type WarpCompletionItem struct {
	Label      string
	InsertText string
	Detail     string
	Kind       string
	AddSpace   bool
	IsDir      bool
}

type warpCompletionResult struct {
	TokenStart int
	TokenEnd   int
	Quote      string
	Items      []WarpCompletionItem
}

type warpCompletionContext struct {
	Input   string
	Caret   int
	CWD     string
	Spec    terminal.SessionLaunchSpec
	Env     PaneEnvInfo
	LiveEnv map[string]string
	History []string
	PathCmd []string
}

type subcmdSpec struct {
	name   string
	detail string
}

type hostCompletionCache struct {
	mu           sync.RWMutex
	histLoaded   map[string]bool
	histLoading  map[string]bool
	histEntries  map[string][]string
	pathLoaded   map[string]bool
	pathLoading  map[string]bool
	pathCommands map[string][]string
}

var globalCompCache = &hostCompletionCache{
	histLoaded:   make(map[string]bool),
	histLoading:  make(map[string]bool),
	histEntries:  make(map[string][]string),
	pathLoaded:   make(map[string]bool),
	pathLoading:  make(map[string]bool),
	pathCommands: make(map[string][]string),
}

func completionCacheKey(spec terminal.SessionLaunchSpec, home string) string {
	if spec.Host == terminal.HostWSL {
		return "wsl:" + strings.ToLower(strings.TrimSpace(spec.WSLDistro)) + ":" + strings.TrimSpace(home)
	}
	return "local:" + strings.TrimSpace(home)
}

func (c *hostCompletionCache) getHistory(spec terminal.SessionLaunchSpec, home string, onLoaded func()) []string {
	key := completionCacheKey(spec, home)
	c.mu.RLock()
	if c.histLoaded[key] {
		entries := c.histEntries[key]
		c.mu.RUnlock()
		return entries
	}
	loading := c.histLoading[key]
	c.mu.RUnlock()
	if loading {
		return nil
	}
	c.mu.Lock()
	if c.histLoaded[key] || c.histLoading[key] {
		entries := c.histEntries[key]
		c.mu.Unlock()
		return entries
	}
	c.histLoading[key] = true
	c.mu.Unlock()

	go func() {
		entries := loadPersistentShellHistory(spec, home)
		c.mu.Lock()
		c.histEntries[key] = entries
		c.histLoaded[key] = true
		c.histLoading[key] = false
		c.mu.Unlock()
		if onLoaded != nil && len(entries) > 0 {
			onLoaded()
		}
	}()
	return nil
}

func (c *hostCompletionCache) getPathCommands(
	spec terminal.SessionLaunchSpec,
	home string,
	liveEnv map[string]string,
	onLoaded func(),
) []string {
	key := completionCacheKey(spec, home)
	c.mu.RLock()
	if c.pathLoaded[key] {
		cmds := c.pathCommands[key]
		c.mu.RUnlock()
		return cmds
	}
	loading := c.pathLoading[key]
	c.mu.RUnlock()
	if loading {
		return nil
	}
	c.mu.Lock()
	if c.pathLoaded[key] || c.pathLoading[key] {
		cmds := c.pathCommands[key]
		c.mu.Unlock()
		return cmds
	}
	c.pathLoading[key] = true
	c.mu.Unlock()

	envCopy := make(map[string]string, len(liveEnv))
	for k, v := range liveEnv {
		envCopy[k] = v
	}
	go func() {
		cmds := scanPathCommands(spec, home, envCopy)
		c.mu.Lock()
		c.pathCommands[key] = cmds
		c.pathLoaded[key] = true
		c.pathLoading[key] = false
		c.mu.Unlock()
		if onLoaded != nil && len(cmds) > 0 {
			onLoaded()
		}
	}()
	return nil
}

func loadPersistentShellHistory(spec terminal.SessionLaunchSpec, home string) []string {
	var paths []string
	if spec.Host == terminal.HostWSL {
		if h := strings.TrimRight(strings.TrimSpace(home), "/"); h != "" && spec.WSLDistro != "" {
			for _, name := range []string{".zsh_history", ".bash_history", ".local/share/fish/fish_history"} {
				if p := resolveWSLPathToHost(h+"/"+name, spec.WSLDistro); p != "" {
					paths = append(paths, p)
				}
			}
		}
	} else if runtime.GOOS == "windows" {
		if appData := strings.TrimSpace(os.Getenv("APPDATA")); appData != "" {
			paths = append(paths, filepath.Join(appData, "Microsoft", "Windows", "PowerShell", "PSReadLine", "ConsoleHost_history.txt"))
		}
		if h := resolveLocalHome(home); h != "" {
			paths = append(paths, filepath.Join(h, ".bash_history"))
		}
	} else {
		if h := resolveLocalHome(home); h != "" {
			paths = append(paths,
				filepath.Join(h, ".zsh_history"),
				filepath.Join(h, ".bash_history"),
				filepath.Join(h, ".local", "share", "fish", "fish_history"),
			)
		}
	}

	seen := make(map[string]bool, 512)
	out := make([]string, 0, 512)
	for _, p := range paths {
		entries := parseShellHistoryFile(p)
		for i := len(entries) - 1; i >= 0; i-- {
			cmd := strings.TrimSpace(entries[i])
			if cmd == "" || strings.Contains(cmd, "\n") || seen[cmd] {
				continue
			}
			seen[cmd] = true
			out = append(out, cmd)
			if len(out) >= warpMaxPersistentHistory {
				return out
			}
		}
	}
	return out
}

func parseShellHistoryFile(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()

	if info, err := f.Stat(); err == nil && info.Size() > warpMaxHistoryFileBytes {
		_, _ = f.Seek(info.Size()-warpMaxHistoryFileBytes, 0)
	}

	isFish := strings.HasSuffix(strings.ToLower(path), "fish_history")
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 256<<10)

	var out []string
	var pending string
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if isFish {
			if strings.HasPrefix(line, "- cmd: ") {
				cmd := strings.TrimSpace(strings.TrimPrefix(line, "- cmd: "))
				if cmd != "" {
					out = append(out, cmd)
				}
			}
			continue
		}
		if pending != "" {
			line = pending + line
			pending = ""
		}
		if strings.HasSuffix(line, `\`) {
			pending = strings.TrimSuffix(line, `\`)
			continue
		}
		if strings.HasPrefix(line, ": ") {
			if semi := strings.IndexByte(line, ';'); semi >= 0 && semi+1 < len(line) {
				line = line[semi+1:]
			}
		}
		line = strings.TrimSpace(line)
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

func scanPathCommands(spec terminal.SessionLaunchSpec, home string, liveEnv map[string]string) []string {
	var dirs []string
	if spec.Host == terminal.HostWSL {
		if spec.WSLDistro == "" {
			return nil
		}
		rawDirs := []string{"/usr/local/bin", "/usr/bin", "/bin"}
		if h := strings.TrimRight(strings.TrimSpace(home), "/"); h != "" {
			rawDirs = append(rawDirs, h+"/.local/bin", h+"/bin")
		}
		if nvmBin := strings.TrimSpace(liveEnv["NVM_BIN"]); strings.HasPrefix(nvmBin, "/") {
			rawDirs = append(rawDirs, nvmBin)
		}
		if condaPrefix := strings.TrimSpace(liveEnv["CONDA_PREFIX"]); strings.HasPrefix(condaPrefix, "/") {
			rawDirs = append(rawDirs, strings.TrimRight(condaPrefix, "/")+"/bin")
		}
		for _, d := range rawDirs {
			if hp := resolveWSLPathToHost(d, spec.WSLDistro); hp != "" {
				dirs = append(dirs, hp)
			}
		}
	} else {
		pathEnv := os.Getenv("PATH")
		for _, d := range filepath.SplitList(pathEnv) {
			if clean := strings.TrimSpace(d); clean != "" {
				dirs = append(dirs, clean)
			}
		}
	}

	seen := make(map[string]bool, 256)
	out := make([]string, 0, 256)
	for _, d := range dirs {
		entries, err := os.ReadDir(d)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			if runtime.GOOS == "windows" && spec.Host != terminal.HostWSL {
				ext := strings.ToLower(filepath.Ext(name))
				switch ext {
				case ".exe", ".cmd", ".bat", ".ps1", ".com":
					name = strings.TrimSuffix(name, filepath.Ext(name))
				default:
					continue
				}
			}
			key := strings.ToLower(name)
			if name == "" || seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, name)
			if len(out) >= warpMaxPathBinaries {
				sort.Strings(out)
				return out
			}
		}
	}
	sort.Strings(out)
	return out
}

func findHistoryGhostSuggestion(input string, sessionHist, persistHist []string) string {
	if input == "" || strings.ContainsAny(input, "\r\n") {
		return ""
	}
	for i := len(sessionHist) - 1; i >= 0; i-- {
		cand := sessionHist[i]
		if len(cand) > len(input) && strings.HasPrefix(cand, input) {
			return cand
		}
	}
	for _, cand := range persistHist {
		if len(cand) > len(input) && strings.HasPrefix(cand, input) {
			return cand
		}
	}
	lowIn := strings.ToLower(input)
	for i := len(sessionHist) - 1; i >= 0; i-- {
		cand := sessionHist[i]
		if len(cand) > len(input) && strings.HasPrefix(strings.ToLower(cand), lowIn) {
			return cand
		}
	}
	for _, cand := range persistHist {
		if len(cand) > len(input) && strings.HasPrefix(strings.ToLower(cand), lowIn) {
			return cand
		}
	}
	return ""
}

func computeWarpCompletions(ctx warpCompletionContext) warpCompletionResult {
	caret := min(max(ctx.Caret, 0), len(ctx.Input))
	before := ctx.Input[:caret]
	segStart := findLastShellSegmentStart(before)
	seg := before[segStart:]

	tokens, tokStarts, tokQuote := tokenizeCommandSegment(seg)
	trailingSpace := len(seg) > 0 && (seg[len(seg)-1] == ' ' || seg[len(seg)-1] == '\t')

	var curTok string
	var tokStart int
	var argIndex int
	if len(tokens) == 0 {
		curTok = ""
		tokStart = caret
		argIndex = 0
	} else if trailingSpace {
		curTok = ""
		tokStart = caret
		argIndex = len(tokens)
		tokQuote = ""
	} else {
		curTok = tokens[len(tokens)-1]
		tokStart = segStart + tokStarts[len(tokStarts)-1]
		argIndex = len(tokens) - 1
	}

	res := warpCompletionResult{
		TokenStart: tokStart,
		TokenEnd:   caret,
		Quote:      tokQuote,
	}

	if argIndex == 0 {
		if looksLikePathToken(curTok) {
			res.Items = completeFilesystemItems(curTok, ctx, false)
			return res
		}
		res.Items = completeCommandNames(curTok, ctx)
		return res
	}

	cmdName := normalizeCommandName(tokens[0])
	prevArgs := tokens[1:argIndex]
	items := completeSubcommandOrTarget(cmdName, prevArgs, curTok, ctx)
	if len(items) > 0 {
		res.Items = items
		return res
	}

	dirsOnly := cmdName == "cd" || cmdName == "pushd" || cmdName == "rmdir"
	res.Items = completeFilesystemItems(curTok, ctx, dirsOnly)
	return res
}

func findLastShellSegmentStart(s string) int {
	inQuote := byte(0)
	last := 0
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inQuote != 0 {
			if ch == inQuote {
				inQuote = 0
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			inQuote = ch
			continue
		}
		if ch == ';' || ch == '|' || ch == '&' {
			last = i + 1
		}
	}
	for last < len(s) && (s[last] == ' ' || s[last] == '\t') {
		last++
	}
	return last
}

func tokenizeCommandSegment(seg string) ([]string, []int, string) {
	var tokens []string
	var starts []int
	var lastQuote string
	i := 0
	for i < len(seg) {
		for i < len(seg) && (seg[i] == ' ' || seg[i] == '\t') {
			i++
		}
		if i >= len(seg) {
			break
		}
		start := i
		quote := ""
		var sb strings.Builder
		if seg[i] == '"' || seg[i] == '\'' {
			q := seg[i]
			quote = string(q)
			i++
			for i < len(seg) && seg[i] != q {
				sb.WriteByte(seg[i])
				i++
			}
			if i < len(seg) && seg[i] == q {
				i++
			}
		} else {
			for i < len(seg) && seg[i] != ' ' && seg[i] != '\t' {
				sb.WriteByte(seg[i])
				i++
			}
		}
		tokens = append(tokens, sb.String())
		starts = append(starts, start)
		lastQuote = quote
	}
	return tokens, starts, lastQuote
}

func looksLikePathToken(tok string) bool {
	if tok == "" {
		return false
	}
	if strings.HasPrefix(tok, "./") || strings.HasPrefix(tok, "../") ||
		strings.HasPrefix(tok, `.\`) || strings.HasPrefix(tok, `..\`) ||
		strings.HasPrefix(tok, "~/") || strings.HasPrefix(tok, `~\`) ||
		strings.HasPrefix(tok, "/") || strings.ContainsAny(tok, `/\`) {
		return true
	}
	return len(tok) >= 2 && tok[1] == ':'
}

func normalizeCommandName(raw string) string {
	clean := strings.TrimSpace(raw)
	if idx := strings.LastIndexAny(clean, `/\`); idx >= 0 {
		clean = clean[idx+1:]
	}
	clean = strings.ToLower(clean)
	for _, ext := range []string{".exe", ".cmd", ".bat", ".ps1"} {
		clean = strings.TrimSuffix(clean, ext)
	}
	return clean
}

func completeCommandNames(prefix string, ctx warpCompletionContext) []WarpCompletionItem {
	seen := make(map[string]bool, 128)
	var prefixMatches []WarpCompletionItem
	var subMatches []WarpCompletionItem
	lowPref := strings.ToLower(prefix)

	addCand := func(name, detail, kind string) {
		key := strings.ToLower(name)
		if name == "" || seen[key] {
			return
		}
		if lowPref != "" {
			if strings.HasPrefix(key, lowPref) {
				seen[key] = true
				prefixMatches = append(prefixMatches, WarpCompletionItem{
					Label: name, InsertText: name, Detail: detail, Kind: kind, AddSpace: true,
				})
				return
			}
			if len(lowPref) >= 2 && strings.Contains(key, lowPref) {
				seen[key] = true
				subMatches = append(subMatches, WarpCompletionItem{
					Label: name, InsertText: name, Detail: detail, Kind: kind, AddSpace: true,
				})
			}
			return
		}
		seen[key] = true
		prefixMatches = append(prefixMatches, WarpCompletionItem{
			Label: name, InsertText: name, Detail: detail, Kind: kind, AddSpace: true,
		})
	}

	for _, cmd := range ctx.History {
		fields := strings.Fields(cmd)
		if len(fields) > 0 && !looksLikePathToken(fields[0]) {
			addCand(fields[0], "recent", "cmd")
		}
	}
	for _, b := range builtinAndCommonCommands {
		addCand(b.name, b.detail, "cmd")
	}
	for _, bin := range ctx.PathCmd {
		addCand(bin, "bin", "cmd")
	}

	sort.SliceStable(prefixMatches, func(i, j int) bool {
		if prefixMatches[i].Detail == "recent" && prefixMatches[j].Detail != "recent" {
			return true
		}
		if prefixMatches[i].Detail != "recent" && prefixMatches[j].Detail == "recent" {
			return false
		}
		return strings.ToLower(prefixMatches[i].Label) < strings.ToLower(prefixMatches[j].Label)
	})
	sort.SliceStable(subMatches, func(i, j int) bool {
		return strings.ToLower(subMatches[i].Label) < strings.ToLower(subMatches[j].Label)
	})

	out := append(prefixMatches, subMatches...)
	if len(out) > warpMaxCompletionItems {
		out = out[:warpMaxCompletionItems]
	}
	return out
}

func completeSubcommandOrTarget(
	cmd string,
	prevArgs []string,
	prefix string,
	ctx warpCompletionContext,
) []WarpCompletionItem {
	switch cmd {
	case "conda", "mamba":
		if len(prevArgs) == 0 {
			return filterSubcmdSpecs(condaSubcommands, prefix, "sub")
		}
		sub := strings.ToLower(prevArgs[0])
		if sub == "activate" || (sub == "remove" && hasFlag(prevArgs, "-n", "--name")) ||
			(sub == "run" && hasFlag(prevArgs, "-n", "--name")) {
			return completeCondaEnvs(prefix, ctx)
		}
		if sub == "env" {
			if len(prevArgs) == 1 {
				return filterSubcmdSpecs(condaEnvSubcommands, prefix, "sub")
			}
			if len(prevArgs) >= 2 && hasFlag(prevArgs, "-n", "--name") {
				return completeCondaEnvs(prefix, ctx)
			}
		}

	case "git":
		if len(prevArgs) == 0 {
			return filterSubcmdSpecs(gitSubcommands, prefix, "sub")
		}
		sub := strings.ToLower(prevArgs[0])
		switch sub {
		case "checkout", "switch", "merge", "rebase", "branch", "push", "pull", "log":
			if strings.HasPrefix(prefix, "-") {
				return filterSubcmdSpecs(gitCommonFlags, prefix, "flag")
			}
			return completeGitBranches(prefix, ctx)
		case "stash":
			if len(prevArgs) == 1 {
				return filterSubcmdSpecs(gitStashSubcommands, prefix, "sub")
			}
		case "worktree":
			if len(prevArgs) == 1 {
				return filterSubcmdSpecs(gitWorktreeSubcommands, prefix, "sub")
			}
		case "commit":
			if strings.HasPrefix(prefix, "-") || prefix == "" {
				return filterSubcmdSpecs(gitCommitFlags, prefix, "flag")
			}
		}

	case "npm", "pnpm", "yarn", "bun":
		if len(prevArgs) == 0 {
			items := filterSubcmdSpecs(pkgManagerSubcommands, prefix, "sub")
			if cmd != "npm" {
				items = appendUniqueItems(items, completePackageJSONScripts(prefix, ctx))
			}
			return limitItems(items)
		}
		if strings.EqualFold(prevArgs[0], "run") && len(prevArgs) == 1 {
			return completePackageJSONScripts(prefix, ctx)
		}

	case "uv":
		if len(prevArgs) == 0 {
			return filterSubcmdSpecs(uvSubcommands, prefix, "sub")
		}
		if strings.EqualFold(prevArgs[0], "pip") && len(prevArgs) == 1 {
			return filterSubcmdSpecs(pipSubcommands, prefix, "sub")
		}
		if strings.EqualFold(prevArgs[0], "python") && len(prevArgs) == 1 {
			return filterSubcmdSpecs(uvPythonSubcommands, prefix, "sub")
		}

	case "pip", "pip3":
		if len(prevArgs) == 0 {
			return filterSubcmdSpecs(pipSubcommands, prefix, "sub")
		}

	case "docker":
		if len(prevArgs) == 0 {
			return filterSubcmdSpecs(dockerSubcommands, prefix, "sub")
		}
		if strings.EqualFold(prevArgs[0], "compose") && len(prevArgs) == 1 {
			return filterSubcmdSpecs(dockerComposeSubcommands, prefix, "sub")
		}

	case "go":
		if len(prevArgs) == 0 {
			return filterSubcmdSpecs(goSubcommands, prefix, "sub")
		}
		if strings.EqualFold(prevArgs[0], "mod") && len(prevArgs) == 1 {
			return filterSubcmdSpecs(goModSubcommands, prefix, "sub")
		}

	case "cargo":
		if len(prevArgs) == 0 {
			return filterSubcmdSpecs(cargoSubcommands, prefix, "sub")
		}

	case "kubectl":
		if len(prevArgs) == 0 {
			return filterSubcmdSpecs(kubectlSubcommands, prefix, "sub")
		}

	case "systemctl":
		if len(prevArgs) == 0 {
			return filterSubcmdSpecs(systemctlSubcommands, prefix, "sub")
		}

	case "wsl":
		if len(prevArgs) == 0 {
			return filterSubcmdSpecs(wslFlags, prefix, "flag")
		}

	case "ssh":
		if len(prevArgs) == 0 && !strings.HasPrefix(prefix, "-") {
			return completeSSHHosts(prefix, ctx)
		}
	}
	return nil
}

func hasFlag(args []string, flags ...string) bool {
	for _, a := range args {
		for _, f := range flags {
			if a == f {
				return true
			}
		}
	}
	return false
}

func filterSubcmdSpecs(specs []subcmdSpec, prefix, kind string) []WarpCompletionItem {
	low := strings.ToLower(prefix)
	var pref, sub []WarpCompletionItem
	for _, sp := range specs {
		nameLow := strings.ToLower(sp.name)
		item := WarpCompletionItem{
			Label:      sp.name,
			InsertText: sp.name,
			Detail:     sp.detail,
			Kind:       kind,
			AddSpace:   true,
		}
		if low == "" || strings.HasPrefix(nameLow, low) {
			pref = append(pref, item)
		} else if len(low) >= 2 && strings.Contains(nameLow, low) {
			sub = append(sub, item)
		}
	}
	return limitItems(append(pref, sub...))
}

func completeCondaEnvs(prefix string, ctx warpCompletionContext) []WarpCompletionItem {
	var envDirs []string
	var envTxtPaths []string
	isWSL := ctx.Spec.Host == terminal.HostWSL

	addHostDir := func(p string) {
		if clean := strings.TrimSpace(p); clean != "" {
			envDirs = append(envDirs, clean)
		}
	}
	if isWSL && ctx.Spec.WSLDistro != "" {
		home := strings.TrimRight(strings.TrimSpace(ctx.Env.Home), "/")
		if home != "" {
			for _, sub := range []string{"miniconda3/envs", "anaconda3/envs", "miniforge3/envs", "mambaforge/envs", ".conda/envs"} {
				addHostDir(resolveWSLPathToHost(home+"/"+sub, ctx.Spec.WSLDistro))
			}
			envTxtPaths = append(envTxtPaths, resolveWSLPathToHost(home+"/.conda/environments.txt", ctx.Spec.WSLDistro))
		}
		if cp := strings.TrimRight(strings.TrimSpace(ctx.LiveEnv["CONDA_PREFIX"]), "/"); strings.HasPrefix(cp, "/") {
			if idx := strings.LastIndex(cp, "/envs/"); idx >= 0 {
				addHostDir(resolveWSLPathToHost(cp[:idx+5], ctx.Spec.WSLDistro))
			} else {
				addHostDir(resolveWSLPathToHost(cp+"/envs", ctx.Spec.WSLDistro))
			}
		}
	} else {
		home := resolveLocalHome(ctx.Env.Home)
		if home != "" {
			for _, sub := range []string{"miniconda3", "anaconda3", "miniforge3", "mambaforge", ".conda"} {
				addHostDir(filepath.Join(home, sub, "envs"))
			}
			envTxtPaths = append(envTxtPaths, filepath.Join(home, ".conda", "environments.txt"))
		}
		if cp := strings.TrimSpace(ctx.LiveEnv["CONDA_PREFIX"]); cp != "" {
			parent := filepath.Dir(cp)
			if strings.EqualFold(filepath.Base(parent), "envs") {
				addHostDir(parent)
			} else {
				addHostDir(filepath.Join(cp, "envs"))
			}
		}
	}

	seen := map[string]bool{"base": true}
	names := []string{"base"}
	for _, dir := range envDirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			if !seen[e.Name()] {
				seen[e.Name()] = true
				names = append(names, e.Name())
			}
		}
	}
	for _, txt := range envTxtPaths {
		data, err := os.ReadFile(txt)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			clean := strings.TrimSpace(line)
			if clean == "" {
				continue
			}
			base := cleanEnvBaseName(clean)
			if base != "" && !strings.HasPrefix(base, ".") && !seen[base] {
				seen[base] = true
				names = append(names, base)
			}
		}
	}
	sort.Strings(names)
	low := strings.ToLower(prefix)
	var out []WarpCompletionItem
	for _, n := range names {
		if low == "" || strings.HasPrefix(strings.ToLower(n), low) || (len(low) >= 2 && strings.Contains(strings.ToLower(n), low)) {
			out = append(out, WarpCompletionItem{
				Label: n, InsertText: n, Detail: "conda env", Kind: "env", AddSpace: true,
			})
		}
	}
	return limitItems(out)
}

func completeGitBranches(prefix string, ctx warpCompletionContext) []WarpCompletionItem {
	hostDir := resolveCWDToHost(ctx.CWD, ctx.Spec)
	if hostDir == "" {
		return nil
	}
	gitDir := findHostGitDir(hostDir)
	if gitDir == "" {
		return nil
	}

	seen := make(map[string]bool, 32)
	var items []WarpCompletionItem
	low := strings.ToLower(prefix)
	addBranch := func(name, detail string) {
		name = strings.TrimSpace(name)
		if name == "" || name == "HEAD" || seen[name] {
			return
		}
		if low != "" && !strings.HasPrefix(strings.ToLower(name), low) && !(len(low) >= 2 && strings.Contains(strings.ToLower(name), low)) {
			return
		}
		seen[name] = true
		items = append(items, WarpCompletionItem{
			Label: name, InsertText: name, Detail: detail, Kind: "git", AddSpace: true,
		})
	}

	headsDir := filepath.Join(gitDir, "refs", "heads")
	_ = filepath.WalkDir(headsDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if rel, rErr := filepath.Rel(headsDir, p); rErr == nil {
			addBranch(filepath.ToSlash(rel), "branch")
		}
		return nil
	})

	if data, err := os.ReadFile(filepath.Join(gitDir, "packed-refs")); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 2 || strings.HasPrefix(fields[0], "#") || strings.HasPrefix(fields[0], "^") {
				continue
			}
			ref := fields[1]
			if strings.HasPrefix(ref, "refs/heads/") {
				addBranch(strings.TrimPrefix(ref, "refs/heads/"), "branch")
			} else if strings.HasPrefix(ref, "refs/remotes/") {
				rem := strings.TrimPrefix(ref, "refs/remotes/")
				if !strings.HasSuffix(rem, "/HEAD") {
					addBranch(rem, "remote")
				}
			}
		}
	}

	sort.SliceStable(items, func(i, j int) bool {
		iPref := strings.HasPrefix(strings.ToLower(items[i].Label), low)
		jPref := strings.HasPrefix(strings.ToLower(items[j].Label), low)
		if iPref != jPref {
			return iPref
		}
		return items[i].Label < items[j].Label
	})
	return limitItems(items)
}

func findHostGitDir(dir string) string {
	cur := filepath.Clean(dir)
	for cur != "" {
		dotGit := filepath.Join(cur, ".git")
		info, err := os.Stat(dotGit)
		if err == nil {
			if info.IsDir() {
				return dotGit
			}
			if data, rErr := os.ReadFile(dotGit); rErr == nil {
				line := strings.TrimSpace(strings.SplitN(string(data), "\n", 2)[0])
				if strings.HasPrefix(line, "gitdir:") {
					gd := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
					if !filepath.IsAbs(gd) {
						gd = filepath.Clean(filepath.Join(cur, filepath.FromSlash(gd)))
					}
					return gd
				}
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return ""
}

func completePackageJSONScripts(prefix string, ctx warpCompletionContext) []WarpCompletionItem {
	hostDir := resolveCWDToHost(ctx.CWD, ctx.Spec)
	if hostDir == "" {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(hostDir, "package.json"))
	if err != nil {
		return nil
	}
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal(data, &pkg); err != nil || len(pkg.Scripts) == 0 {
		return nil
	}
	keys := make([]string, 0, len(pkg.Scripts))
	for k := range pkg.Scripts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	low := strings.ToLower(prefix)
	var out []WarpCompletionItem
	for _, k := range keys {
		if low == "" || strings.HasPrefix(strings.ToLower(k), low) || (len(low) >= 2 && strings.Contains(strings.ToLower(k), low)) {
			detail := strings.TrimSpace(pkg.Scripts[k])
			if len(detail) > 36 {
				detail = detail[:35] + "…"
			}
			out = append(out, WarpCompletionItem{
				Label: k, InsertText: k, Detail: detail, Kind: "pkg", AddSpace: true,
			})
		}
	}
	return limitItems(out)
}

func completeSSHHosts(prefix string, ctx warpCompletionContext) []WarpCompletionItem {
	var cfgPath string
	if ctx.Spec.Host == terminal.HostWSL && ctx.Spec.WSLDistro != "" && strings.TrimSpace(ctx.Env.Home) != "" {
		cfgPath = resolveWSLPathToHost(strings.TrimRight(ctx.Env.Home, "/")+"/.ssh/config", ctx.Spec.WSLDistro)
	} else if h := resolveLocalHome(ctx.Env.Home); h != "" {
		cfgPath = filepath.Join(h, ".ssh", "config")
	}
	if cfgPath == "" {
		return nil
	}
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		return nil
	}
	seen := make(map[string]bool)
	low := strings.ToLower(prefix)
	var out []WarpCompletionItem
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) < 2 || !strings.EqualFold(fields[0], "Host") {
			continue
		}
		for _, host := range fields[1:] {
			if strings.ContainsAny(host, "*?!") || seen[host] {
				continue
			}
			if low == "" || strings.HasPrefix(strings.ToLower(host), low) {
				seen[host] = true
				out = append(out, WarpCompletionItem{
					Label: host, InsertText: host, Detail: "ssh host", Kind: "ssh", AddSpace: true,
				})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Label < out[j].Label })
	return limitItems(out)
}

func completeFilesystemItems(rawTok string, ctx warpCompletionContext, dirsOnly bool) []WarpCompletionItem {
	isWSL := ctx.Spec.Host == terminal.HostWSL || strings.HasPrefix(strings.TrimSpace(ctx.CWD), "/")
	sep := string(filepath.Separator)
	if isWSL {
		sep = "/"
	}

	dirPart, basePart := splitPathPrefix(rawTok)
	searchDir := resolveSearchDir(dirPart, ctx, isWSL)
	if searchDir == "" {
		return nil
	}
	entries, err := os.ReadDir(searchDir)
	if err != nil || len(entries) == 0 {
		return nil
	}

	lowBase := strings.ToLower(basePart)
	var dirs, files []WarpCompletionItem
	for _, e := range entries {
		name := e.Name()
		if basePart == "" && strings.HasPrefix(name, ".") {
			continue
		}
		isDir := e.IsDir()
		if dirsOnly && !isDir {
			continue
		}
		if lowBase != "" && !strings.HasPrefix(strings.ToLower(name), lowBase) {
			continue
		}
		insert := dirPart + name
		label := name
		kind := "file"
		detail := ""
		if isDir {
			insert += sep
			label += sep
			kind = "dir"
			detail = "dir"
		}
		item := WarpCompletionItem{
			Label:      label,
			InsertText: insert,
			Detail:     detail,
			Kind:       kind,
			AddSpace:   !isDir,
			IsDir:      isDir,
		}
		if isDir {
			dirs = append(dirs, item)
		} else {
			files = append(files, item)
		}
	}
	sort.Slice(dirs, func(i, j int) bool { return strings.ToLower(dirs[i].Label) < strings.ToLower(dirs[j].Label) })
	sort.Slice(files, func(i, j int) bool { return strings.ToLower(files[i].Label) < strings.ToLower(files[j].Label) })
	return limitItems(append(dirs, files...))
}

func resolveSearchDir(dirPart string, ctx warpCompletionContext, isWSL bool) string {
	hostCWD := resolveCWDToHost(ctx.CWD, ctx.Spec)
	if dirPart == "" {
		return hostCWD
	}
	if dirPart == "~/" || dirPart == `~\` || strings.HasPrefix(dirPart, "~/") || strings.HasPrefix(dirPart, `~\`) {
		rest := dirPart[2:]
		if isWSL {
			home := strings.TrimRight(strings.TrimSpace(ctx.Env.Home), "/")
			if home == "" {
				return ""
			}
			target := home
			if rest != "" {
				target += "/" + strings.ReplaceAll(rest, `\`, "/")
			}
			return resolveWSLPathToHost(target, ctx.Spec.WSLDistro)
		}
		home := resolveLocalHome(ctx.Env.Home)
		if home == "" {
			return ""
		}
		return filepath.Join(home, filepath.FromSlash(rest))
	}
	if isWSL && strings.HasPrefix(dirPart, "/") {
		return resolveWSLPathToHost(dirPart, ctx.Spec.WSLDistro)
	}
	if filepath.IsAbs(dirPart) {
		return dirPart
	}
	if hostCWD == "" {
		return ""
	}
	return filepath.Join(hostCWD, filepath.FromSlash(dirPart))
}

func resolveCWDToHost(cwd string, spec terminal.SessionLaunchSpec) string {
	clean := strings.TrimSpace(cwd)
	if clean == "" {
		return ""
	}
	if runtime.GOOS == "windows" && (spec.Host == terminal.HostWSL || strings.HasPrefix(clean, "/")) {
		return resolveWSLPathToHost(clean, spec.WSLDistro)
	}
	return clean
}

func resolveLocalHome(paneHome string) string {
	if clean := strings.TrimSpace(paneHome); clean != "" && !strings.HasPrefix(clean, "/") {
		return clean
	}
	if runtime.GOOS != "windows" && strings.TrimSpace(paneHome) != "" {
		return strings.TrimSpace(paneHome)
	}
	if h, err := os.UserHomeDir(); err == nil {
		return h
	}
	return ""
}

func longestCommonCompletionPrefix(items []WarpCompletionItem) string {
	if len(items) == 0 {
		return ""
	}
	lcp := items[0].InsertText
	for _, it := range items[1:] {
		lcp = commonPrefixFold(lcp, it.InsertText)
		if lcp == "" {
			return ""
		}
	}
	return lcp
}

func formatCompletionInsert(item WarpCompletionItem, quote string) string {
	text := item.InsertText
	alreadyQuoted := (len(text) >= 2 && text[0] == '"' && text[len(text)-1] == '"') ||
		(len(text) >= 2 && text[0] == '\'' && text[len(text)-1] == '\'')
	if quote != "" && !alreadyQuoted {
		text = quote + text
		if !item.IsDir {
			text += quote
		}
	} else if !alreadyQuoted && strings.ContainsAny(text, " \t") {
		text = `"` + text + `"`
	}
	if item.AddSpace && !item.IsDir {
		text += " "
	}
	return text
}

func convertNativeCompletionResponse(
	resp terminal.NativeCompletionResponse,
	input string,
	caret int,
) warpCompletionResult {
	caret = min(max(caret, 0), len(input))
	tokStart, tokEnd, quote := findFallbackTokenSpan(input, caret)
	if resp.ReplaceStart >= 0 && resp.ReplaceStart <= caret {
		tokStart = resp.ReplaceStart
		tokEnd = min(caret, resp.ReplaceStart+max(resp.ReplaceLength, 0))
		if tokEnd < tokStart {
			tokEnd = caret
		}
		quote = ""
		if tokStart < tokEnd && (input[tokStart] == '"' || input[tokStart] == '\'') {
			quote = string(input[tokStart])
		}
	}

	items := make([]WarpCompletionItem, 0, len(resp.Candidates))
	seen := make(map[string]bool, len(resp.Candidates))
	for _, c := range resp.Candidates {
		ins := strings.TrimSpace(c.InsertText)
		if ins == "" {
			continue
		}
		lbl := strings.TrimSpace(c.Label)
		if lbl == "" {
			lbl = ins
		}
		detail := strings.TrimSpace(c.Detail)
		key := ins + "\x1f" + detail
		if seen[key] {
			continue
		}
		seen[key] = true
		kind := strings.TrimSpace(c.Kind)
		if kind == "" {
			kind = "sh"
		}
		isDir := kind == "dir" || strings.HasSuffix(ins, "/") || strings.HasSuffix(ins, `\`)
		addSpace := !isDir &&
			!strings.HasSuffix(ins, "=") &&
			!strings.HasSuffix(ins, ":") &&
			!strings.HasSuffix(ins, "/") &&
			!strings.HasSuffix(ins, `\`)
		items = append(items, WarpCompletionItem{
			Label:      lbl,
			InsertText: ins,
			Detail:     detail,
			Kind:       kind,
			AddSpace:   addSpace,
			IsDir:      isDir,
		})
		if len(items) >= warpMaxCompletionItems {
			break
		}
	}
	return warpCompletionResult{
		TokenStart: tokStart,
		TokenEnd:   tokEnd,
		Quote:      quote,
		Items:      items,
	}
}

func findFallbackTokenSpan(input string, caret int) (int, int, string) {
	before := input[:caret]
	segStart := findLastShellSegmentStart(before)
	seg := before[segStart:]
	tokens, tokStarts, tokQuote := tokenizeCommandSegment(seg)
	trailingSpace := len(seg) > 0 && (seg[len(seg)-1] == ' ' || seg[len(seg)-1] == '\t')
	if len(tokens) == 0 || trailingSpace {
		return caret, caret, ""
	}
	return segStart + tokStarts[len(tokStarts)-1], caret, tokQuote
}

func filterCompletionItems(items []WarpCompletionItem, prefix string) []WarpCompletionItem {
	clean := strings.TrimLeft(prefix, `"'`)
	if clean == "" {
		return items
	}
	low := strings.ToLower(clean)
	var pref, sub []WarpCompletionItem
	for _, it := range items {
		insLow := strings.ToLower(strings.TrimLeft(it.InsertText, `"'`))
		lblLow := strings.ToLower(it.Label)
		if strings.HasPrefix(insLow, low) || strings.HasPrefix(lblLow, low) {
			pref = append(pref, it)
		} else if len(low) >= 2 && (strings.Contains(insLow, low) || strings.Contains(lblLow, low)) {
			sub = append(sub, it)
		}
	}
	return limitItems(append(pref, sub...))
}

func appendUniqueItems(base, extra []WarpCompletionItem) []WarpCompletionItem {
	seen := make(map[string]bool, len(base))
	for _, it := range base {
		seen[strings.ToLower(it.Label)] = true
	}
	for _, it := range extra {
		k := strings.ToLower(it.Label)
		if !seen[k] {
			seen[k] = true
			base = append(base, it)
		}
	}
	return base
}

func limitItems(items []WarpCompletionItem) []WarpCompletionItem {
	if len(items) > warpMaxCompletionItems {
		return items[:warpMaxCompletionItems]
	}
	return items
}

var builtinAndCommonCommands = []subcmdSpec{
	{"cd", "change directory"},
	{"ls", "list directory"},
	{"ll", "long list"},
	{"la", "list all"},
	{"pwd", "print working dir"},
	{"cat", "print file"},
	{"mkdir", "create directory"},
	{"rm", "remove files"},
	{"cp", "copy files"},
	{"mv", "move/rename"},
	{"touch", "create/update file"},
	{"find", "search files"},
	{"grep", "search text"},
	{"rg", "ripgrep search"},
	{"fd", "fast file finder"},
	{"clear", "clear screen"},
	{"exit", "exit shell"},
	{"export", "set env var"},
	{"unset", "unset env var"},
	{"echo", "print text"},
	{"which", "locate command"},
	{"git", "version control"},
	{"conda", "conda envs"},
	{"mamba", "fast conda"},
	{"uv", "Python toolchain"},
	{"python", "Python runtime"},
	{"python3", "Python 3 runtime"},
	{"pip", "Python packages"},
	{"node", "Node.js runtime"},
	{"npm", "Node package mgr"},
	{"npx", "run npm package"},
	{"pnpm", "fast Node pkg mgr"},
	{"yarn", "Yarn pkg mgr"},
	{"bun", "Bun JS runtime"},
	{"nvm", "Node version mgr"},
	{"go", "Go toolchain"},
	{"cargo", "Rust package mgr"},
	{"docker", "containers"},
	{"kubectl", "Kubernetes CLI"},
	{"ssh", "remote shell"},
	{"scp", "secure copy"},
	{"rsync", "file sync"},
	{"curl", "HTTP client"},
	{"wget", "download files"},
	{"tar", "archive tool"},
	{"vim", "Vi editor"},
	{"nvim", "Neovim editor"},
	{"code", "VS Code"},
	{"htop", "process viewer"},
	{"btop", "resource monitor"},
	{"tmux", "terminal mux"},
	{"make", "build tool"},
	{"cmake", "CMake build"},
	{"gh", "GitHub CLI"},
	{"claude", "Claude Code"},
	{"codex", "Codex CLI"},
	{"wsl", "WSL manager"},
}

var condaSubcommands = []subcmdSpec{
	{"activate", "activate environment"},
	{"deactivate", "deactivate environment"},
	{"env", "manage environments"},
	{"list", "list installed packages"},
	{"install", "install packages"},
	{"create", "create environment"},
	{"remove", "remove packages/env"},
	{"update", "update packages"},
	{"info", "conda system info"},
	{"search", "search packages"},
	{"clean", "remove caches"},
	{"config", "modify configuration"},
	{"run", "run command in env"},
}

var condaEnvSubcommands = []subcmdSpec{
	{"list", "list all environments"},
	{"create", "create from file"},
	{"remove", "remove environment"},
	{"export", "export environment yaml"},
	{"update", "update environment"},
}

var gitSubcommands = []subcmdSpec{
	{"status", "working tree status"},
	{"diff", "show changes"},
	{"add", "stage files"},
	{"commit", "record changes"},
	{"checkout", "switch branches/restore"},
	{"switch", "switch branches"},
	{"branch", "list/create/delete branches"},
	{"log", "commit history"},
	{"pull", "fetch and integrate"},
	{"push", "push refs to remote"},
	{"fetch", "download objects/refs"},
	{"merge", "join histories"},
	{"rebase", "reapply commits"},
	{"stash", "stash changes"},
	{"reset", "reset HEAD"},
	{"restore", "restore files"},
	{"worktree", "manage worktrees"},
	{"cherry-pick", "apply commits"},
	{"clone", "clone repository"},
	{"init", "init repository"},
	{"remote", "manage remotes"},
	{"tag", "manage tags"},
	{"show", "show commit/object"},
	{"clean", "remove untracked"},
}

var gitStashSubcommands = []subcmdSpec{
	{"push", "save stash"},
	{"pop", "apply & drop latest"},
	{"apply", "apply without drop"},
	{"list", "list stashes"},
	{"drop", "delete stash"},
	{"show", "inspect stash"},
	{"clear", "remove all stashes"},
}

var gitWorktreeSubcommands = []subcmdSpec{
	{"list", "list worktrees"},
	{"add", "create worktree"},
	{"remove", "remove worktree"},
	{"prune", "prune stale worktrees"},
	{"move", "move worktree"},
}

var gitCommonFlags = []subcmdSpec{
	{"-b", "create new branch"},
	{"-d", "delete branch"},
	{"-D", "force delete branch"},
	{"--all", "all branches/refs"},
	{"--cached", "staged changes"},
	{"--stat", "diffstat summary"},
	{"--oneline", "compact log"},
	{"--force-with-lease", "safe force push"},
}

var gitCommitFlags = []subcmdSpec{
	{"-m", "commit message"},
	{"-am", "stage modified & commit"},
	{"-S", "GPG sign commit"},
	{"--amend", "amend last commit"},
	{"--no-verify", "skip hooks"},
}

var pkgManagerSubcommands = []subcmdSpec{
	{"run", "run package script"},
	{"install", "install dependencies"},
	{"add", "add package"},
	{"remove", "remove package"},
	{"test", "run tests"},
	{"build", "build project"},
	{"dev", "start dev server"},
	{"start", "start app"},
	{"exec", "execute binary"},
	{"update", "update packages"},
	{"list", "list packages"},
	{"outdated", "check outdated"},
	{"init", "initialize package.json"},
}

var uvSubcommands = []subcmdSpec{
	{"run", "run command in project env"},
	{"sync", "sync project environment"},
	{"add", "add dependency"},
	{"remove", "remove dependency"},
	{"lock", "update lockfile"},
	{"venv", "create virtual environment"},
	{"pip", "pip-compatible interface"},
	{"python", "manage Python versions"},
	{"tool", "run/install CLI tools"},
	{"init", "create new project"},
	{"build", "build distributions"},
	{"cache", "manage uv cache"},
}

var uvPythonSubcommands = []subcmdSpec{
	{"list", "list Python versions"},
	{"install", "install Python"},
	{"uninstall", "uninstall Python"},
	{"find", "locate Python"},
	{"pin", "pin Python version"},
}

var pipSubcommands = []subcmdSpec{
	{"install", "install packages"},
	{"uninstall", "uninstall packages"},
	{"list", "list installed"},
	{"freeze", "output requirements"},
	{"show", "show package info"},
	{"check", "verify dependencies"},
	{"cache", "inspect pip cache"},
}

var dockerSubcommands = []subcmdSpec{
	{"ps", "list containers"},
	{"run", "run container"},
	{"exec", "exec in container"},
	{"build", "build image"},
	{"images", "list images"},
	{"logs", "container logs"},
	{"compose", "Docker Compose"},
	{"stop", "stop container"},
	{"start", "start container"},
	{"restart", "restart container"},
	{"rm", "remove container"},
	{"rmi", "remove image"},
	{"pull", "pull image"},
	{"push", "push image"},
	{"inspect", "inspect object"},
	{"system", "manage Docker"},
}

var dockerComposeSubcommands = []subcmdSpec{
	{"up", "create and start"},
	{"down", "stop and remove"},
	{"ps", "list services"},
	{"logs", "view logs"},
	{"build", "build services"},
	{"exec", "execute in service"},
	{"restart", "restart services"},
	{"pull", "pull images"},
	{"config", "validate compose file"},
}

var goSubcommands = []subcmdSpec{
	{"run", "compile and run"},
	{"build", "compile packages"},
	{"test", "run tests"},
	{"vet", "static analysis"},
	{"fmt", "format sources"},
	{"mod", "module maintenance"},
	{"get", "add/update dependency"},
	{"install", "build and install"},
	{"doc", "show documentation"},
	{"env", "Go environment"},
	{"clean", "remove caches"},
	{"generate", "run generators"},
	{"version", "print Go version"},
}

var goModSubcommands = []subcmdSpec{
	{"tidy", "sync go.mod/go.sum"},
	{"download", "download modules"},
	{"init", "initialize module"},
	{"vendor", "vendor dependencies"},
	{"verify", "verify dependencies"},
	{"graph", "module graph"},
	{"why", "explain dependency"},
}

var cargoSubcommands = []subcmdSpec{
	{"run", "build and run"},
	{"build", "compile package"},
	{"test", "run tests"},
	{"check", "type-check fast"},
	{"clippy", "run Clippy lints"},
	{"fmt", "format code"},
	{"add", "add dependency"},
	{"remove", "remove dependency"},
	{"update", "update Cargo.lock"},
	{"clean", "remove target"},
	{"doc", "build docs"},
	{"bench", "run benchmarks"},
}

var kubectlSubcommands = []subcmdSpec{
	{"get", "display resources"},
	{"describe", "resource details"},
	{"logs", "pod logs"},
	{"exec", "execute in container"},
	{"apply", "apply manifest"},
	{"delete", "delete resources"},
	{"edit", "edit resource"},
	{"port-forward", "forward ports"},
	{"config", "kubeconfig"},
	{"rollout", "manage rollouts"},
	{"top", "resource usage"},
	{"events", "cluster events"},
}

var systemctlSubcommands = []subcmdSpec{
	{"status", "unit status"},
	{"start", "start unit"},
	{"stop", "stop unit"},
	{"restart", "restart unit"},
	{"reload", "reload config"},
	{"enable", "enable on boot"},
	{"disable", "disable on boot"},
	{"daemon-reload", "reload unit files"},
	{"list-units", "list units"},
}

var wslFlags = []subcmdSpec{
	{"--list", "list distributions"},
	{"--status", "WSL status"},
	{"--shutdown", "terminate all distros"},
	{"--terminate", "terminate distro"},
	{"--distribution", "select distro"},
	{"--update", "update WSL"},
	{"--version", "WSL version"},
}
