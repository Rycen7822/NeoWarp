package rpcv1

import "encoding/json"

const (
	MethodEdgeStatus   = "edge.status"
	MethodEdgeShutdown = "edge.shutdown"

	MethodEdgeMCPInfo          = "edge.mcp.info"
	MethodEdgeMCPConfigure     = "edge.mcp.configure"
	MethodEdgeMCPMintToken     = "edge.mcp.mint_token"
	MethodEdgeMCPRevokeSession = "edge.mcp.revoke_session"
	MethodEdgeMCPRevokeToken   = "edge.mcp.revoke_token"
	MethodEdgeMCPResetExternal = "edge.mcp.reset_external"

	MethodEdgeFeedRegister       = "edge.feed.register"
	MethodEdgeFeedUnregister     = "edge.feed.unregister"
	MethodEdgeFeedRemoveBoard    = "edge.feed.remove_board"
	MethodEdgeFeedReleaseSession = "edge.feed.release_session"
	MethodEdgeFeedSyncBoards     = "edge.feed.sync_boards"

	MethodLSPAcquire      = "lsp.acquire"
	MethodLSPRelease      = "lsp.release"
	MethodLSPCall         = "lsp.call"
	MethodLSPNotify       = "lsp.notify"
	MethodLSPOpen         = "lsp.open"
	MethodLSPChange       = "lsp.change"
	MethodLSPClose        = "lsp.close"
	MethodLSPHover        = "lsp.hover"
	MethodLSPDefinition   = "lsp.definition"
	MethodLSPCompletion   = "lsp.completion"
	MethodLSPDiagnostics  = "lsp.diagnostics"
	MethodLSPStatus       = "lsp.status"
	MethodLSPShutdown     = "lsp.shutdown"
	MethodLSPAnnotate     = "lsp.annotate"
	MethodLSPCapabilities = "lsp.capabilities"
	MethodLSPEvent        = "lsp.event"
)

type EdgeStatusResult struct {
	PID               int    `json:"pid"`
	Version           string `json:"version,omitempty"`
	BinaryHash        string `json:"binary_hash,omitempty"`
	DataDir           string `json:"data_dir,omitempty"`
	AttachedClients   int    `json:"attached_clients"`
	ActiveFeedWorkers int    `json:"active_feed_workers"`
	ActiveFeedLeases  int    `json:"active_feed_leases"`
	ActiveLSPServers  int    `json:"active_lsp_servers"`
	MCPEnabled        bool   `json:"mcp_enabled"`
	MCPURL            string `json:"mcp_url,omitempty"`
	MCPPort           int    `json:"mcp_port,omitempty"`
	MCPActiveTokens   int    `json:"mcp_active_tokens"`
	PrimaryEndpoint   string `json:"primary_endpoint,omitempty"`
}

type EdgeShutdownParams struct {
	Force bool `json:"force,omitempty"`
}

type EdgeShutdownResult struct {
	OK bool `json:"ok"`
}

type EdgeMCPInfoResult struct {
	Enabled                bool   `json:"enabled"`
	ExternalEnabled        bool   `json:"external_enabled,omitempty"`
	ExternalClientsEnabled bool   `json:"external_clients_enabled,omitempty"`
	URL                    string `json:"url,omitempty"`
	MCPURL                 string `json:"mcp_url,omitempty"`
	Origin                 string `json:"origin,omitempty"`
	Port                   int    `json:"port,omitempty"`
	TokenID                string `json:"token_id,omitempty"`
	ActiveTokens           int    `json:"active_tokens,omitempty"`
	BotToolsUpstream       string `json:"bot_tools_upstream,omitempty"`
}

type EdgeMCPConfigureParams struct {
	PluginEnabled          *bool   `json:"plugin_enabled,omitempty"`
	ExternalEnabled        *bool   `json:"external_enabled,omitempty"`
	ExternalClientsEnabled *bool   `json:"external_clients_enabled,omitempty"`
	PreferredPort          *int    `json:"preferred_port,omitempty"`
	PrimaryEndpoint        string  `json:"primary_endpoint,omitempty"`
	PrimaryKind            string  `json:"primary_kind,omitempty"`
	BotToolsUpstream       *string `json:"bot_tools_upstream,omitempty"`
	ProxyAuthToken         *string `json:"proxy_auth_token,omitempty"`
	EnsureListening        bool    `json:"ensure_listening,omitempty"`
	ResetExternalToken     bool    `json:"reset_external_token,omitempty"`
}

type EdgeMCPConfigureResult struct {
	EdgeMCPInfoResult
	ExternalToken string `json:"external_token,omitempty"`
}

type EdgeMCPMintTokenParams struct {
	Preset             string `json:"preset"`
	Initiator          string `json:"initiator,omitempty"`
	SessionID          string `json:"session_id,omitempty"`
	BotID              string `json:"bot_id,omitempty"`
	WorkerID           string `json:"worker_id,omitempty"`
	ProjectID          string `json:"project_id,omitempty"`
	WorkspaceID        string `json:"workspace_id,omitempty"`
	TabID              string `json:"tab_id,omitempty"`
	PaneID             string `json:"pane_id,omitempty"`
	RevokePriorSession bool   `json:"revoke_prior_session,omitempty"`
}

type EdgeMCPMintTokenResult struct {
	Token   string `json:"token"`
	TokenID string `json:"token_id"`
	URL     string `json:"url"`
	MCPURL  string `json:"mcp_url"`
	Origin  string `json:"origin"`
	Port    int    `json:"port"`
}

type EdgeMCPRevokeSessionParams struct {
	SessionID string `json:"session_id"`
}

type EdgeMCPRevokeSessionResult struct {
	Revoked int `json:"revoked"`
}

type EdgeMCPRevokeTokenParams struct {
	TokenID string `json:"token_id"`
}

type EdgeMCPRevokeTokenResult struct {
	Revoked bool `json:"revoked"`
}

type EdgeMCPResetExternalResult struct {
	Token   string `json:"token"`
	TokenID string `json:"token_id"`
	URL     string `json:"url"`
	MCPURL  string `json:"mcp_url"`
	Port    int    `json:"port"`
}

type LSPTarget struct {
	Language    string `json:"language"`
	WorkspaceID string `json:"workspace_id"`
	HostKind    string `json:"host_kind,omitempty"`
	HostID      string `json:"host_id,omitempty"`
	Distro      string `json:"distro,omitempty"`
	RootURI     string `json:"root_uri,omitempty"`
	RootDir     string `json:"root_dir,omitempty"`
}

type LSPAcquireParams struct {
	LSPTarget
	ClientID string `json:"client_id,omitempty"`
}

type LSPAcquireResult struct {
	LeaseID     string `json:"lease_id"`
	Language    string `json:"language"`
	WorkspaceID string `json:"workspace_id"`
	Active      bool   `json:"active"`
}

type LSPReleaseParams struct {
	LeaseID string `json:"lease_id"`
}

type LSPCallParams struct {
	LSPTarget
	LeaseID string          `json:"lease_id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type LSPCallResult struct {
	Result json.RawMessage `json:"result,omitempty"`
}

type LSPNotifyParams struct {
	LSPTarget
	LeaseID string          `json:"lease_id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type LSPOpenParams struct {
	LSPTarget
	LeaseID    string `json:"lease_id,omitempty"`
	URI        string `json:"uri"`
	LanguageID string `json:"language_id,omitempty"`
	Version    int    `json:"version,omitempty"`
	Text       string `json:"text"`
}

type LSPChangeParams struct {
	LSPTarget
	LeaseID string          `json:"lease_id,omitempty"`
	URI     string          `json:"uri"`
	Version int             `json:"version"`
	Text    string          `json:"text,omitempty"`
	Changes json.RawMessage `json:"changes,omitempty"`
}

type LSPCloseParams struct {
	LSPTarget
	LeaseID string `json:"lease_id,omitempty"`
	URI     string `json:"uri"`
}

type LSPPosition struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type LSPPositionParams struct {
	LSPTarget
	LeaseID  string      `json:"lease_id,omitempty"`
	URI      string      `json:"uri"`
	Position LSPPosition `json:"position"`
}

type LSPDiagnosticsParams struct {
	LSPTarget
	URI string `json:"uri,omitempty"`
}

type LSPDiagnosticsResult struct {
	URI         string                     `json:"uri,omitempty"`
	Diagnostics json.RawMessage            `json:"diagnostics,omitempty"`
	ByURI       map[string]json.RawMessage `json:"by_uri,omitempty"`
}

type LSPServerStatus struct {
	Language    string `json:"language"`
	WorkspaceID string `json:"workspace_id"`
	HostKind    string `json:"host_kind,omitempty"`
	HostID      string `json:"host_id,omitempty"`
	Distro      string `json:"distro,omitempty"`
	RefCount    int    `json:"ref_count"`
	Starting    bool   `json:"starting,omitempty"`
}

type LSPStatusResult struct {
	ActiveCount int               `json:"active_count"`
	Servers     []LSPServerStatus `json:"servers"`
}

type LSPShutdownParams struct {
	Language    string `json:"language,omitempty"`
	WorkspaceID string `json:"workspace_id,omitempty"`
	All         bool   `json:"all,omitempty"`
}

type LSPShutdownResult struct {
	OK      bool `json:"ok"`
	Stopped int  `json:"stopped"`
}

type LSPAnnotateParams struct {
	WorkspaceID string   `json:"workspace_id"`
	RootDir     string   `json:"root_dir,omitempty"`
	EntryNames  []string `json:"entry_names,omitempty"`
}

type LSPCapability struct {
	Language   string   `json:"language"`
	ServerName string   `json:"server_name"`
	Markers    []string `json:"markers,omitempty"`
	Available  bool     `json:"available"`
	Active     bool     `json:"active"`
}

type LSPCapabilitiesResult struct {
	Capabilities []LSPCapability `json:"capabilities"`
}
