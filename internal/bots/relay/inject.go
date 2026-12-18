package relay

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/internal/chat/adapters"
)

const (
	// PiBotToolsEnv is the one-shot environment variable deleted immediately by the Pi extension.
	PiBotToolsEnv = "NEOWARP_PI_BOT_TOOLS"
	// PiBotToolsExtensionFile is the filename of the Pi MCP registration extension.
	PiBotToolsExtensionFile = "neowarp-bot-tools.ts"
	// MaxAntigravityScopedNameLength caps scoped Antigravity ACP MCP server names.
	MaxAntigravityScopedNameLength = 64
	// AntigravityScopeSuffixLength is the hex digest suffix length for scoped agy MCP names.
	AntigravityScopeSuffixLength = 8
	// StdioTargetEnvName is the env key used to forward wrapped stdio MCP specs.
	StdioTargetEnvName = "NEOWARP_MCP_STDIO_TARGET"
	// DefaultStdioEnvChunkBytes stays well below Linux MAX_ARG_STRLEN (128 KiB).
	DefaultStdioEnvChunkBytes = 64 * 1024
)

var (
	windowsCmdShims = map[string]bool{
		"npx": true, "npm": true, "pnpm": true, "pnpx": true, "yarn": true,
	}
	reCmdSpecial         = regexp.MustCompile(`[&|<>^()%]`)
	reCodexServerKindKey = regexp.MustCompile(`^mcp_servers\.(.+)\.(command|url)$`)
	reCodexRefusedServer = regexp.MustCompile(`\bis not supported for (?:stdio|streamable_http)\s+in ` + "`" + `mcp_servers\.([^` + "`" + `]+)` + "`")
	reTomlTableHeader    = regexp.MustCompile(`^\s*\[([^\[\]]+)\]\s*(?:#.*)?$`)
)

// BuildClaudeMCPConfig formats servers for Claude Code's stream-json initialize
// control_request mcpServers map without writing any files to the owner's config.
func BuildClaudeMCPConfig(servers []adapters.MCPServerSpec, goos string) map[string]any {
	out := make(map[string]any, len(servers))
	for _, srv := range servers {
		if strings.TrimSpace(srv.Name) == "" {
			continue
		}
		if srv.URL != "" {
			entry := map[string]any{
				"type": "http",
				"url":  srv.URL,
			}
			if len(srv.Headers) > 0 {
				entry["headers"] = cloneStringMap(srv.Headers)
			}
			out[srv.Name] = entry
			continue
		}
		if srv.Command != "" {
			cmd, args := wrapClaudeStdioCommand(srv.Command, srv.Args, goos)
			entry := map[string]any{
				"type":    "stdio",
				"command": cmd,
				"args":    args,
			}
			if len(srv.Env) > 0 {
				entry["env"] = cloneStringMap(srv.Env)
			}
			out[srv.Name] = entry
		}
	}
	return out
}

func wrapClaudeStdioCommand(command string, args []string, goos string) (string, []string) {
	if goos == "windows" && windowsCmdShims[strings.ToLower(strings.TrimSpace(command))] {
		out := make([]string, 0, len(args)+2)
		out = append(out, "/c", command)
		for _, a := range args {
			if a == "" || strings.ContainsAny(a, " \t\r\n\"") {
				out = append(out, a)
			} else {
				out = append(out, reCmdSpecial.ReplaceAllString(a, "^^^$0"))
			}
		}
		return "cmd", out
	}
	cp := make([]string, len(args))
	copy(cp, args)
	return command, cp
}

// CodexTOMLOwnership describes the MCP servers declared in a Codex config.toml.
type CodexTOMLOwnership struct {
	Names        map[string]bool
	CommandNames map[string]bool
	OwnsRoot     bool
}

// ReadCodexConfigTOMLOwnership parses owner MCP server definitions from Codex
// config.toml so bot URL servers colliding with owner stdio servers are skipped.
func ReadCodexConfigTOMLOwnership(configTOML string) CodexTOMLOwnership {
	out := CodexTOMLOwnership{
		Names:        make(map[string]bool),
		CommandNames: make(map[string]bool),
	}
	var tablePath []string
	inMultiline := false
	delim := ""

	for _, rawLine := range strings.Split(strings.ReplaceAll(configTOML, "\r\n", "\n"), "\n") {
		if !inMultiline {
			trimmed := strings.TrimSpace(rawLine)
			if trimmed != "" && !strings.HasPrefix(trimmed, "#") {
				if strings.HasPrefix(trimmed, "[[") {
					tablePath = nil
				} else if m := reTomlTableHeader.FindStringSubmatch(rawLine); len(m) == 2 {
					segs := parseTOMLPathSegments(m[1])
					tablePath = segs
					if len(segs) >= 2 && segs[0] == "mcp_servers" && segs[1] != "" {
						out.Names[segs[1]] = true
					}
				} else if lhs, rhs, ok := splitTOMLKeyValue(rawLine); ok {
					keySegs := parseTOMLPathSegments(lhs)
					full := make([]string, 0, len(tablePath)+len(keySegs))
					full = append(full, tablePath...)
					full = append(full, keySegs...)
					if len(full) >= 1 && full[0] == "mcp_servers" {
						if len(full) == 1 {
							out.OwnsRoot = true
							recordTOMLMcpRootInlineTable(rhs, &out)
						} else if full[1] != "" {
							out.Names[full[1]] = true
							if len(full) == 3 && full[2] == "command" {
								out.CommandNames[full[1]] = true
							} else if len(full) == 2 && inlineTableHasCommand(rhs) {
								out.CommandNames[full[1]] = true
							}
						}
					}
				}
			}
		}
		inMultiline, delim = advanceTOMLMultiline(rawLine, inMultiline, delim)
	}
	return out
}

func parseTOMLPathSegments(raw string) []string {
	var segs []string
	var cur strings.Builder
	var quote byte
	escaped := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if quote != 0 {
			if quote == '"' && !escaped && c == '\\' {
				escaped = true
				continue
			}
			if !escaped && c == quote {
				quote = 0
				continue
			}
			escaped = false
			cur.WriteByte(c)
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == '.' {
			segs = append(segs, strings.TrimSpace(cur.String()))
			cur.Reset()
			continue
		}
		cur.WriteByte(c)
	}
	if cur.Len() > 0 || len(segs) > 0 {
		segs = append(segs, strings.TrimSpace(cur.String()))
	}
	return segs
}

func splitTOMLKeyValue(line string) (string, string, bool) {
	var quote byte
	escaped := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if quote != 0 {
			if quote == '"' && !escaped && c == '\\' {
				escaped = true
				continue
			}
			if !escaped && c == quote {
				quote = 0
				continue
			}
			escaped = false
			continue
		}
		if c == '#' {
			return "", "", false
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == '=' {
			lhs := strings.TrimSpace(line[:i])
			if lhs == "" {
				return "", "", false
			}
			return lhs, strings.TrimSpace(line[i+1:]), true
		}
	}
	return "", "", false
}

type tomlInlineEntry struct {
	keySegs []string
	val     string
}

func parseTOMLInlineTable(rhs string) ([]tomlInlineEntry, bool) {
	s := strings.TrimSpace(rhs)
	if !strings.HasPrefix(s, "{") {
		return nil, false
	}
	end := findTOMLInlineTableEnd(s)
	if end <= 0 {
		return nil, false
	}
	body := strings.TrimSpace(s[1:end])
	if body == "" {
		return nil, true
	}
	var out []tomlInlineEntry
	for _, part := range splitTOMLTopLevel(body, ',') {
		lhs, val, ok := splitTOMLKeyValue(part)
		if !ok {
			continue
		}
		segs := parseTOMLPathSegments(lhs)
		if len(segs) == 0 {
			continue
		}
		out = append(out, tomlInlineEntry{keySegs: segs, val: val})
	}
	return out, true
}

func findTOMLInlineTableEnd(s string) int {
	depth := 0
	var quote byte
	escaped := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if quote == '"' && !escaped && c == '\\' {
				escaped = true
				continue
			}
			if !escaped && c == quote {
				quote = 0
				continue
			}
			escaped = false
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth == 0 && c == '}' {
				return i
			}
		}
	}
	return -1
}

func splitTOMLTopLevel(body string, sep byte) []string {
	var parts []string
	depth := 0
	var quote byte
	escaped := false
	start := 0
	for i := 0; i < len(body); i++ {
		c := body[i]
		if quote != 0 {
			if quote == '"' && !escaped && c == '\\' {
				escaped = true
				continue
			}
			if !escaped && c == quote {
				quote = 0
				continue
			}
			escaped = false
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
		case '{', '[':
			depth++
		case '}', ']':
			if depth > 0 {
				depth--
			}
		default:
			if c == sep && depth == 0 {
				parts = append(parts, strings.TrimSpace(body[start:i]))
				start = i + 1
			}
		}
	}
	if tail := strings.TrimSpace(body[start:]); tail != "" {
		parts = append(parts, tail)
	}
	return parts
}

func inlineTableHasCommand(rhs string) bool {
	entries, ok := parseTOMLInlineTable(rhs)
	if !ok {
		return false
	}
	for _, ent := range entries {
		if len(ent.keySegs) == 1 && ent.keySegs[0] == "command" {
			return true
		}
	}
	return false
}

func recordTOMLMcpRootInlineTable(rhs string, out *CodexTOMLOwnership) {
	entries, ok := parseTOMLInlineTable(rhs)
	if !ok {
		return
	}
	for _, ent := range entries {
		if len(ent.keySegs) == 0 || ent.keySegs[0] == "" {
			continue
		}
		name := ent.keySegs[0]
		out.Names[name] = true
		if len(ent.keySegs) == 1 && inlineTableHasCommand(ent.val) {
			out.CommandNames[name] = true
		} else if len(ent.keySegs) == 2 && ent.keySegs[1] == "command" {
			out.CommandNames[name] = true
		}
	}
}

func advanceTOMLMultiline(line string, inMulti bool, delim string) (bool, string) {
	for i := 0; i < len(line); i++ {
		if inMulti {
			if delim == `"""` && line[i] == '\\' {
				i++
				continue
			}
			if strings.HasPrefix(line[i:], delim) {
				inMulti = false
				delim = ""
				i += 2
			}
			continue
		}
		if line[i] == '#' {
			break
		}
		if strings.HasPrefix(line[i:], `"""`) {
			inMulti = true
			delim = `"""`
			i += 2
		} else if strings.HasPrefix(line[i:], `'''`) {
			inMulti = true
			delim = `'''`
			i += 2
		} else if line[i] == '"' || line[i] == '\'' {
			q := line[i]
			for i++; i < len(line); i++ {
				if q == '"' && line[i] == '\\' {
					i++
					continue
				}
				if line[i] == q {
					break
				}
			}
		}
	}
	return inMulti, delim
}

// BuildCodexThreadConfig constructs Codex dotted thread config keys for servers,
// skipping any URL server whose name collides with an owner stdio server in config.toml.
func BuildCodexThreadConfig(servers []adapters.MCPServerSpec, ownerStdioNames map[string]bool) (map[string]any, []string) {
	cfg := make(map[string]any)
	var skipped []string
	for _, srv := range servers {
		if strings.TrimSpace(srv.Name) == "" {
			continue
		}
		if srv.URL != "" && ownerStdioNames[srv.Name] {
			skipped = append(skipped, srv.Name)
			continue
		}
		prefix := "mcp_servers." + srv.Name
		if srv.URL != "" {
			cfg[prefix+".url"] = srv.URL
			if len(srv.Headers) > 0 {
				cfg[prefix+".http_headers"] = cloneStringMap(srv.Headers)
			}
			continue
		}
		if srv.Command != "" {
			cfg[prefix+".command"] = srv.Command
			args := make([]string, len(srv.Args))
			copy(args, srv.Args)
			cfg[prefix+".args"] = args
			if len(srv.Env) > 0 {
				cfg[prefix+".env"] = cloneStringMap(srv.Env)
			}
		}
	}
	return cfg, skipped
}

// StripCodexMcpConflicts removes any server from threadCfg whose kind (url vs
// command) conflicts with a server reported in Codex's config/read response.
func StripCodexMcpConflicts(configRead, threadCfg map[string]any) (map[string]any, []string) {
	loaded := extractCodexLoadedKinds(configRead)
	if len(loaded) == 0 {
		return threadCfg, nil
	}
	added := codexThreadServerKinds(threadCfg)
	var leftOut []string
	for name, kind := range added {
		if ownKind, ok := loaded[name]; ok && ownKind != "" && ownKind != kind {
			leftOut = append(leftOut, name)
		}
	}
	sort.Strings(leftOut)
	return withoutCodexServers(threadCfg, leftOut), leftOut
}

// CodexRefusedServerName extracts the conflicting server name when Codex rejects
// thread/start or thread/resume due to a stdio/streamable_http merge clash.
func CodexRefusedServerName(err error, threadCfg map[string]any) string {
	if err == nil || len(threadCfg) == 0 {
		return ""
	}
	m := reCodexRefusedServer.FindStringSubmatch(err.Error())
	if len(m) != 2 {
		return ""
	}
	kinds := codexThreadServerKinds(threadCfg)
	rawName := m[1]
	if _, ok := kinds[rawName]; ok {
		return rawName
	}
	if segs := parseTOMLPathSegments(rawName); len(segs) > 0 {
		joined := strings.Join(segs, ".")
		if _, ok := kinds[joined]; ok {
			return joined
		}
		if len(segs) > 1 {
			parent := strings.Join(segs[:len(segs)-1], ".")
			if _, ok := kinds[parent]; ok {
				return parent
			}
		}
	}
	if dot := strings.LastIndexByte(rawName, '.'); dot > 0 {
		parent := rawName[:dot]
		if _, ok := kinds[parent]; ok {
			return parent
		}
	}
	return ""
}

// OpenCodexWithoutRefusedServers opens a Codex thread with threadCfg and retries
// without conflicting servers whenever Codex refuses a stdio/URL collision.
func OpenCodexWithoutRefusedServers[T any](
	ctx context.Context,
	threadCfg map[string]any,
	openFn func(ctx context.Context, cfg map[string]any) (T, error),
	readConfigFn func(ctx context.Context) (map[string]any, error),
) (T, []string, error) {
	var zero T
	var leftOut []string
	cfg := threadCfg
	for {
		opened, err := openFn(ctx, cfg)
		if err == nil {
			return opened, leftOut, nil
		}
		name := CodexRefusedServerName(err, cfg)
		if name == "" {
			return zero, leftOut, err
		}
		drop := []string{name}
		if readConfigFn != nil && len(leftOut) == 0 {
			if cfgRead, rErr := readConfigFn(ctx); rErr == nil {
				_, extras := StripCodexMcpConflicts(cfgRead, cfg)
				for _, extra := range extras {
					if extra != name {
						drop = append(drop, extra)
					}
				}
			}
		}
		leftOut = append(leftOut, drop...)
		cfg = withoutCodexServers(cfg, drop)
	}
}

func codexThreadServerKinds(threadCfg map[string]any) map[string]string {
	out := make(map[string]string)
	for k := range threadCfg {
		if m := reCodexServerKindKey.FindStringSubmatch(k); len(m) == 3 {
			out[m[1]] = m[2]
		}
	}
	return out
}

func extractCodexLoadedKinds(configRead map[string]any) map[string]string {
	if configRead == nil {
		return nil
	}
	cfgObj, _ := configRead["config"].(map[string]any)
	if cfgObj == nil {
		return nil
	}
	servers, _ := cfgObj["mcp_servers"].(map[string]any)
	if len(servers) == 0 {
		return nil
	}
	out := make(map[string]string, len(servers))
	for name, raw := range servers {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if cmd, ok := m["command"].(string); ok && cmd != "" {
			out[name] = "command"
		} else if u, ok := m["url"].(string); ok && u != "" {
			out[name] = "url"
		}
	}
	return out
}

func withoutCodexServers(threadCfg map[string]any, names []string) map[string]any {
	if len(names) == 0 {
		return threadCfg
	}
	prefixes := make([]string, len(names))
	for i, n := range names {
		prefixes[i] = "mcp_servers." + n + "."
	}
	out := make(map[string]any, len(threadCfg))
	for k, v := range threadCfg {
		if strings.HasSuffix(k, ".enabled") && v == false {
			out[k] = v
			continue
		}
		matched := false
		for _, p := range prefixes {
			if strings.HasPrefix(k, p) && !strings.Contains(strings.TrimPrefix(k, p), ".") {
				matched = true
				break
			}
		}
		if !matched {
			out[k] = v
		}
	}
	return out
}

// ScopeAntigravityServerName deterministically scopes an Antigravity ACP MCP
// server name to <prefix>_<8hex> (<= 64 chars), excluding ephemeral relay port
// and Authorization bearer token from the identity hash.
func ScopeAntigravityServerName(srv adapters.MCPServerSpec, botID string) string {
	scopeKey := "host"
	if strings.TrimSpace(botID) != "" {
		scopeKey = "bot:" + strings.TrimSpace(botID)
	}
	identity := stableAntigravityIdentity(srv)
	raw, _ := json.Marshal([]any{scopeKey, srv.Name, identity})
	sum := sha256.Sum256(raw)
	suffix := hex.EncodeToString(sum[:])[:AntigravityScopeSuffixLength]

	maxPrefix := MaxAntigravityScopedNameLength - AntigravityScopeSuffixLength - 1
	prefix := truncateUTF8Bytes(srv.Name, maxPrefix)
	return prefix + "_" + suffix
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	end := 0
	for i := range s {
		if i > maxBytes {
			break
		}
		end = i
	}
	return s[:end]
}

func stableAntigravityIdentity(srv adapters.MCPServerSpec) map[string]any {
	if srv.URL == "" {
		envPairs := sortedPairs(srv.Env, false)
		return map[string]any{
			"kind":    "stdio",
			"command": srv.Command,
			"args":    srv.Args,
			"env":     envPairs,
		}
	}
	relayPath, isRelayed := extractLoopbackRelayPath(srv.URL)
	hasAuth := false
	for k := range srv.Headers {
		if strings.EqualFold(k, "authorization") {
			hasAuth = true
			break
		}
	}
	if isRelayed && hasAuth {
		filtered := make(map[string]string, len(srv.Headers))
		for k, v := range srv.Headers {
			if !strings.EqualFold(k, "authorization") {
				filtered[k] = v
			}
		}
		return map[string]any{
			"kind":      "http",
			"relayPath": relayPath,
			"headers":   sortedPairs(filtered, true),
		}
	}
	return map[string]any{
		"kind":    "http",
		"url":     srv.URL,
		"headers": sortedPairs(srv.Headers, true),
	}
}

func extractLoopbackRelayPath(rawURL string) (string, bool) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "http" {
		return "", false
	}
	host := u.Hostname()
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return "", false
	}
	pathAndQuery := u.RequestURI()
	if _, ok := ParseRelayPath(pathAndQuery); !ok {
		return "", false
	}
	return pathAndQuery, true
}

func sortedPairs(m map[string]string, lowerKeys bool) [][2]string {
	pairs := make([][2]string, 0, len(m))
	for k, v := range m {
		if lowerKeys {
			k = strings.ToLower(k)
		}
		pairs = append(pairs, [2]string{k, v})
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i][0] != pairs[j][0] {
			return pairs[i][0] < pairs[j][0]
		}
		return pairs[i][1] < pairs[j][1]
	})
	return pairs
}

// BuildACPMCPServers formats servers for ACP session/new stdin mcpServers
// injection, applying deterministic <prefix>_<8hex> scoping for Antigravity.
func BuildACPMCPServers(agent string, servers []adapters.MCPServerSpec, botID string) []adapters.MCPServerSpec {
	out := make([]adapters.MCPServerSpec, 0, len(servers))
	isAgy := strings.EqualFold(strings.TrimSpace(agent), "antigravity") || strings.EqualFold(strings.TrimSpace(agent), "agy")
	for _, srv := range servers {
		if strings.TrimSpace(srv.Name) == "" {
			continue
		}
		cp := adapters.MCPServerSpec{
			Name:    srv.Name,
			URL:     srv.URL,
			Headers: cloneStringMap(srv.Headers),
			Command: srv.Command,
			Args:    append([]string(nil), srv.Args...),
			Env:     cloneStringMap(srv.Env),
		}
		if len(srv.Headers) == 0 {
			cp.Headers = nil
		}
		if len(srv.Env) == 0 {
			cp.Env = nil
		}
		if isAgy {
			cp.Name = ScopeAntigravityServerName(cp, botID)
		}
		out = append(out, cp)
	}
	return out
}

// StdioEnvEntry holds one environment variable chunk for wrapped stdio MCP servers.
type StdioEnvEntry struct {
	Name  string
	Value string
}

// EncodeStdioTargetEnv splits payload into UTF-8-safe env entries each <= maxChunkBytes.
func EncodeStdioTargetEnv(payload string, maxChunkBytes int) []StdioEnvEntry {
	if maxChunkBytes <= 0 {
		maxChunkBytes = DefaultStdioEnvChunkBytes
	}
	if len(payload) <= maxChunkBytes {
		return []StdioEnvEntry{{Name: StdioTargetEnvName, Value: payload}}
	}
	var out []StdioEnvEntry
	idx := 0
	for start := 0; start < len(payload); idx++ {
		end := start
		for end < len(payload) {
			_, size := utf8.DecodeRuneInString(payload[end:])
			if end-start+size > maxChunkBytes && end > start {
				break
			}
			end += size
		}
		out = append(out, StdioEnvEntry{
			Name:  StdioTargetEnvName + "_" + strconv.Itoa(idx),
			Value: payload[start:end],
		})
		start = end
	}
	return out
}

// BuildPiExtensionSource generates the Pi --extension TypeScript module that
// caches envName in globalThis, immediately deletes process.env.<envName> so
// child commands never inherit relay tokens, and registers every MCP server.
func BuildPiExtensionSource(envName string) string {
	if strings.TrimSpace(envName) == "" {
		envName = PiBotToolsEnv
	}
	lines := []string{
		"const KEPT = Symbol.for('neowarp." + envName + "')",
		"export default function (pi) {",
		"  globalThis[KEPT] ??= process.env." + envName,
		"  delete process.env." + envName,
		"  const raw = globalThis[KEPT]",
		"  if (!raw || typeof pi.registerMcpServer !== 'function') return",
		"  for (const [name, config] of Object.entries(JSON.parse(raw))) {",
		"    try {",
		"      pi.registerMcpServer(name, config)",
		"    } catch (error) {",
		"      console.error(`NeoWarp could not add the tool ${name}:`, error)",
		"    }",
		"  }",
		"}",
		"",
	}
	return strings.Join(lines, "\n")
}

// BuildPiToolsConfigJSON serializes servers into Pi's mcp.json object format.
func BuildPiToolsConfigJSON(servers []adapters.MCPServerSpec) (string, error) {
	if len(servers) == 0 {
		return "", nil
	}
	doc := make(map[string]any, len(servers))
	for _, srv := range servers {
		if strings.TrimSpace(srv.Name) == "" {
			continue
		}
		if srv.URL != "" {
			entry := map[string]any{"url": srv.URL}
			if len(srv.Headers) > 0 {
				entry["headers"] = cloneStringMap(srv.Headers)
			}
			doc[srv.Name] = entry
		} else if srv.Command != "" {
			entry := map[string]any{
				"command": srv.Command,
				"args":    append([]string(nil), srv.Args...),
			}
			if len(srv.Env) > 0 {
				entry["env"] = cloneStringMap(srv.Env)
			}
			doc[srv.Name] = entry
		}
	}
	if len(doc) == 0 {
		return "", nil
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// PiLaunchInjection bundles the extension source, env map (with NO_PROXY merged
// when relayed), and extra CLI flags needed to inject bot tools into Pi.
type PiLaunchInjection struct {
	ExtensionFile   string
	ExtensionSource string
	Env             map[string]string
}

// BuildPiLaunchInjection prepares zero-leak Pi MCP injection env and extension script.
func BuildPiLaunchInjection(
	servers []adapters.MCPServerSpec,
	relayed bool,
	baseEnv map[string]string,
) (PiLaunchInjection, error) {
	cfgJSON, err := BuildPiToolsConfigJSON(servers)
	if err != nil {
		return PiLaunchInjection{}, err
	}
	env := cloneStringMap(baseEnv)
	if cfgJSON == "" {
		return PiLaunchInjection{Env: env}, nil
	}
	env[PiBotToolsEnv] = cfgJSON
	if relayed {
		env = MergeNoProxy(env)
	}
	return PiLaunchInjection{
		ExtensionFile:   PiBotToolsExtensionFile,
		ExtensionSource: BuildPiExtensionSource(PiBotToolsEnv),
		Env:             env,
	}, nil
}
