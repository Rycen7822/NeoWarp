package controlspec

var (
	allPresets = []Preset{
		PresetBot,
		PresetPlugin,
		PresetOrchestrator,
		PresetChatAgent,
		PresetTerminalCLI,
		PresetExternal,
	}
	nonOrchestratorPresets = []Preset{
		PresetBot,
		PresetPlugin,
		PresetChatAgent,
		PresetTerminalCLI,
		PresetExternal,
	}
	viewPresets = []Preset{
		PresetBot,
		PresetPlugin,
	}
	botCollabPresets = []Preset{
		PresetBot,
		PresetOrchestrator,
		PresetPlugin,
	}
	orchestrationPresets = []Preset{
		PresetBot,
		PresetOrchestrator,
	}
)

var (
	catalogEntries = buildCatalog()
	nameIndex      = indexByName(catalogEntries)
	mcpIndex       = indexByMCP(catalogEntries)
	cliIndex       = indexByCLI(catalogEntries)
)

func indexByName(ops []Operation) map[string]int {
	m := make(map[string]int, len(ops))
	for i, op := range ops {
		m[op.Name] = i
	}
	return m
}

func indexByMCP(ops []Operation) map[string]int {
	m := make(map[string]int, len(ops))
	for i, op := range ops {
		if op.MCPName != "" {
			m[op.MCPName] = i
		}
	}
	return m
}

func indexByCLI(ops []Operation) map[string]int {
	m := make(map[string]int, len(ops))
	for i, op := range ops {
		m[cliPathKey(op.CLIPath)] = i
	}
	return m
}

func buildCatalog() []Operation {
	return []Operation{
		{
			Name:              "terminal.list",
			Group:             "terminal",
			CLIPath:           []string{"terminal", "list"},
			MCPName:           "neowarp_terminal_list",
			Summary:           "List terminal panes in the current project or workspace.",
			InputSchema:       scopedReadSchema(map[string]any{"tab_id": strProp("Optional tab identifier filter.")}),
			Risk:              RiskL0,
			ReadOnly:          true,
			Idempotent:        true,
			Presets:           allPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "terminal.create",
			Group:   "terminal",
			CLIPath: []string{"terminal", "create"},
			MCPName: "neowarp_terminal_create",
			Summary: "Create a new background terminal tab or pane without stealing focus by default.",
			InputSchema: scopedMutationSchema(map[string]any{
				"cwd":   strProp("Working directory inside the target workspace."),
				"shell": strProp("Optional shell override."),
				"title": strProp("Optional terminal title."),
				"focus": boolProp("Focus the new terminal (requires confirmation)."),
			}, nil),
			Risk:              RiskL1,
			Presets:           allPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "terminal.split",
			Group:   "terminal",
			CLIPath: []string{"terminal", "split"},
			MCPName: "neowarp_terminal_split",
			Summary: "Split an existing terminal pane in the background.",
			InputSchema: scopedMutationSchema(map[string]any{
				"pane_id":   strProp("Target pane identifier to split."),
				"direction": enumProp("Split axis.", []string{"horizontal", "vertical"}),
				"cwd":       strProp("Optional working directory for the new split."),
				"focus":     boolProp("Focus the new split pane (requires confirmation)."),
			}, []string{"pane_id"}),
			Risk:              RiskL1,
			Presets:           allPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "terminal.send",
			Group:   "terminal",
			CLIPath: []string{"terminal", "send"},
			MCPName: "neowarp_terminal_send",
			Summary: "Send input text or a command to a terminal pane (requires confirmation).",
			InputSchema: scopedMutationSchema(map[string]any{
				"pane_id": strProp("Target terminal pane identifier."),
				"input":   strProp("Text payload to write to the terminal."),
				"enter":   boolProp("Append a newline/carriage return after input."),
			}, []string{"pane_id", "input"}),
			Risk:              RiskL2,
			RequiresConfirm:   true,
			Presets:           allPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "terminal.read",
			Group:   "terminal",
			CLIPath: []string{"terminal", "read"},
			MCPName: "neowarp_terminal_read",
			Summary: "Read plain-text output lines from a terminal pane buffer.",
			InputSchema: scopedReadSchema(map[string]any{
				"pane_id": strProp("Target terminal pane identifier."),
				"lines":   intProp("Maximum trailing lines to return."),
			}, "pane_id"),
			Risk:              RiskL0,
			ReadOnly:          true,
			Idempotent:        true,
			Presets:           allPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "terminal.wait",
			Group:   "terminal",
			CLIPath: []string{"terminal", "wait"},
			MCPName: "neowarp_terminal_wait",
			Summary: "Wait for a terminal pane to match an output pattern or become idle.",
			InputSchema: scopedReadSchema(map[string]any{
				"pane_id":    strProp("Target terminal pane identifier."),
				"pattern":    strProp("Optional substring or regex pattern to match."),
				"timeout_ms": intProp("Bounded wait timeout in milliseconds."),
			}, "pane_id"),
			Risk:              RiskL0,
			ReadOnly:          true,
			Idempotent:        true,
			Presets:           allPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "terminal.close",
			Group:   "terminal",
			CLIPath: []string{"terminal", "close"},
			MCPName: "neowarp_terminal_close",
			Summary: "Close a terminal pane (destructive; requires confirmation).",
			InputSchema: scopedMutationSchema(map[string]any{
				"pane_id": strProp("Target terminal pane identifier to close."),
			}, []string{"pane_id"}),
			Risk:              RiskL2,
			RequiresConfirm:   true,
			Destructive:       true,
			Presets:           nonOrchestratorPresets,
			CrossProjectGuard: true,
		},
		{
			Name:              "tab.list",
			Group:             "tab",
			CLIPath:           []string{"tab", "list"},
			MCPName:           "neowarp_tab_list",
			Summary:           "List tabs in the current project or workspace.",
			InputSchema:       scopedReadSchema(map[string]any{}),
			Risk:              RiskL0,
			ReadOnly:          true,
			Idempotent:        true,
			Presets:           allPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "tab.create",
			Group:   "tab",
			CLIPath: []string{"tab", "create"},
			MCPName: "neowarp_tab_create",
			Summary: "Create a new background tab without stealing focus by default.",
			InputSchema: scopedMutationSchema(map[string]any{
				"kind":  enumProp("Tab kind.", []string{"terminal", "chat", "file"}),
				"title": strProp("Optional tab title."),
				"cwd":   strProp("Optional working directory."),
				"focus": boolProp("Focus the created tab (requires confirmation)."),
			}, nil),
			Risk:              RiskL1,
			Presets:           allPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "tab.focus",
			Group:   "tab",
			CLIPath: []string{"tab", "focus"},
			MCPName: "neowarp_tab_focus",
			Summary: "Switch active focus to a specific tab (requires confirmation).",
			InputSchema: scopedMutationSchema(map[string]any{
				"tab_id": strProp("Target tab identifier."),
			}, []string{"tab_id"}),
			Risk:              RiskL2,
			RequiresConfirm:   true,
			Idempotent:        true,
			Presets:           allPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "tab.close",
			Group:   "tab",
			CLIPath: []string{"tab", "close"},
			MCPName: "neowarp_tab_close",
			Summary: "Close a tab (destructive; requires confirmation).",
			InputSchema: scopedMutationSchema(map[string]any{
				"tab_id": strProp("Target tab identifier to close."),
			}, []string{"tab_id"}),
			Risk:              RiskL2,
			RequiresConfirm:   true,
			Destructive:       true,
			Presets:           nonOrchestratorPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "file.open",
			Group:   "file",
			CLIPath: []string{"file", "open"},
			MCPName: "neowarp_file_open",
			Summary: "Open a file preview in the background without stealing focus by default.",
			InputSchema: scopedReadSchema(map[string]any{
				"path":   strProp("File path inside the workspace."),
				"line":   intProp("Optional 1-based line number."),
				"column": intProp("Optional 1-based column number."),
				"focus":  boolProp("Focus the file preview tab (requires confirmation)."),
			}, "path"),
			Risk:              RiskL0,
			ReadOnly:          true,
			Idempotent:        true,
			Presets:           allPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "file.diff",
			Group:   "file",
			CLIPath: []string{"file", "diff"},
			MCPName: "neowarp_file_diff",
			Summary: "Open a Git diff view in the background without stealing focus by default.",
			InputSchema: scopedReadSchema(map[string]any{
				"path":   strProp("File path to diff inside the workspace."),
				"staged": boolProp("Show staged changes instead of working tree changes."),
				"focus":  boolProp("Focus the diff tab (requires confirmation)."),
			}, "path"),
			Risk:              RiskL0,
			ReadOnly:          true,
			Idempotent:        true,
			Presets:           allPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "file.open_changed",
			Group:   "file",
			CLIPath: []string{"file", "open-changed"},
			MCPName: "neowarp_file_open_changed",
			Summary: "Open changed repository files for review in the background.",
			InputSchema: scopedReadSchema(map[string]any{
				"staged": boolProp("Inspect staged files only."),
				"focus":  boolProp("Focus the review pane (requires confirmation)."),
			}),
			Risk:              RiskL0,
			ReadOnly:          true,
			Idempotent:        true,
			Presets:           allPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "ui.toast",
			Group:   "ui",
			CLIPath: []string{"ui", "toast"},
			MCPName: "neowarp_ui_toast",
			Summary: "Display a non-focus-stealing toast notification in NeoWarp.",
			InputSchema: scopedMutationSchema(map[string]any{
				"title":   strProp("Short toast title."),
				"message": strProp("Toast body message."),
				"level":   enumProp("Visual severity level.", []string{"info", "success", "warning", "error"}),
				"tab_id":  strProp("Optional target tab identifier for click navigation."),
			}, []string{"message"}),
			Risk:              RiskL0,
			Presets:           allPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "ui.status.set",
			Group:   "ui",
			CLIPath: []string{"ui", "status", "set"},
			MCPName: "neowarp_ui_status_set",
			Summary: "Set or clear a sidebar status pill for a workspace or tab.",
			InputSchema: scopedMutationSchema(map[string]any{
				"key":      strProp("Stable status pill key."),
				"label":    strProp("Status pill text; empty clears the pill."),
				"color":    strProp("Optional semantic color token."),
				"icon":     strProp("Optional icon token."),
				"priority": intProp("Optional display ordering priority."),
				"tab_id":   strProp("Optional tab scope identifier."),
			}, []string{"key"}),
			Risk:              RiskL0,
			Idempotent:        true,
			Presets:           allPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "ui.progress.set",
			Group:   "ui",
			CLIPath: []string{"ui", "progress", "set"},
			MCPName: "neowarp_ui_progress_set",
			Summary: "Set or clear a workspace or tab progress indicator.",
			InputSchema: scopedMutationSchema(map[string]any{
				"key":    strProp("Stable progress indicator key."),
				"value":  numProp("Progress fraction between 0.0 and 1.0; negative clears."),
				"label":  strProp("Optional short progress label."),
				"tab_id": strProp("Optional tab scope identifier."),
			}, []string{"key"}),
			Risk:              RiskL0,
			Idempotent:        true,
			Presets:           allPresets,
			CrossProjectGuard: true,
		},
		{
			Name:              "workspace.list",
			Group:             "workspace",
			CLIPath:           []string{"workspace", "list"},
			MCPName:           "neowarp_workspace_list",
			Summary:           "List workspaces and Git worktrees in the current project.",
			InputSchema:       scopedReadSchema(map[string]any{}),
			Risk:              RiskL0,
			ReadOnly:          true,
			Idempotent:        true,
			Presets:           allPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "workspace.create",
			Group:   "workspace",
			CLIPath: []string{"workspace", "create"},
			MCPName: "neowarp_workspace_create",
			Summary: "Create a new project workspace or Git worktree (requires confirmation).",
			InputSchema: scopedMutationSchema(map[string]any{
				"name":        strProp("Workspace display name."),
				"branch":      strProp("Target Git branch name."),
				"base_branch": strProp("Optional base branch or commit."),
			}, []string{"name"}),
			Risk:              RiskL2,
			RequiresConfirm:   true,
			Presets:           allPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "workspace.remove",
			Group:   "workspace",
			CLIPath: []string{"workspace", "remove"},
			MCPName: "neowarp_workspace_remove",
			Summary: "Remove a workspace or Git worktree (L3 destructive; requires explicit approval).",
			InputSchema: scopedMutationSchema(map[string]any{
				"target_workspace_id": strProp("Workspace identifier to remove."),
				"force":               boolProp("Force removal if dirty."),
			}, []string{"target_workspace_id"}),
			Risk:              RiskL3,
			RequiresConfirm:   true,
			Destructive:       true,
			Presets:           nonOrchestratorPresets,
			CrossProjectGuard: true,
		},
		{
			Name:              "chat.list",
			Group:             "chat",
			CLIPath:           []string{"chat", "list"},
			MCPName:           "neowarp_chat_list",
			Summary:           "List chat sessions within the caller project scope.",
			InputSchema:       scopedReadSchema(map[string]any{}),
			Risk:              RiskL0,
			ReadOnly:          true,
			Idempotent:        true,
			Presets:           allPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "chat.send",
			Group:   "chat",
			CLIPath: []string{"chat", "send"},
			MCPName: "neowarp_chat_send",
			Summary: "Send a message to another chat session (self-prompting forbidden).",
			InputSchema: scopedMutationSchema(map[string]any{
				"target_session_id": strProp("Destination chat session identifier (must differ from caller session)."),
				"message":           strProp("Message text to send."),
			}, []string{"target_session_id", "message"}),
			Risk:              RiskL2,
			RequiresConfirm:   true,
			Presets:           allPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "chat.read",
			Group:   "chat",
			CLIPath: []string{"chat", "read"},
			MCPName: "neowarp_chat_read",
			Summary: "Read recent messages from a chat session.",
			InputSchema: scopedReadSchema(map[string]any{
				"session_id": strProp("Chat session identifier to read."),
				"limit":      intProp("Maximum number of messages to return."),
			}, "session_id"),
			Risk:              RiskL0,
			ReadOnly:          true,
			Idempotent:        true,
			Presets:           allPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "bot.collab",
			Group:   "bot",
			CLIPath: []string{"bot", "collab"},
			MCPName: "neowarp_bot_collab",
			Summary: "Cross-session Bot collaboration gateway (load the bot-collaboration skill for action params).",
			InputSchema: objSchema(map[string]any{
				"action": enumProp(
					"Collaboration action to execute.",
					[]string{"bots", "bot_sessions", "sessions", "read", "item_output", "send"},
				),
				"params": objProp("Optional action-specific parameters (see bot-collaboration skill)."),
			}, []string{"action"}),
			Risk:              RiskL1,
			Presets:           botCollabPresets,
			CrossProjectGuard: false,
		},
		{
			Name:    "approval.list",
			Group:   "approval",
			CLIPath: []string{"approval", "list"},
			MCPName: "neowarp_approval_list",
			Summary: "List pending approvals and interactive prompts.",
			InputSchema: scopedReadSchema(map[string]any{
				"session_id": strProp("Optional session identifier filter."),
			}),
			Risk:              RiskL0,
			ReadOnly:          true,
			Idempotent:        true,
			Presets:           allPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "approval.resolve",
			Group:   "approval",
			CLIPath: []string{"approval", "resolve"},
			MCPName: "neowarp_approval_resolve",
			Summary: "Resolve a pending approval or interactive prompt.",
			InputSchema: scopedMutationSchema(map[string]any{
				"approval_id": strProp("Approval or prompt identifier."),
				"decision":    enumProp("Resolution decision.", []string{"allow_once", "allow_session", "allow_project", "reject"}),
				"feedback":    strProp("Optional rejection feedback forwarded to the agent."),
			}, []string{"approval_id", "decision"}),
			Risk:              RiskL3,
			RequiresConfirm:   true,
			Presets:           allPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "view.open",
			Group:   "view",
			CLIPath: []string{"view", "open"},
			MCPName: "neowarp_view_open",
			Summary: "Open a native inline declarative view inside Bot chat (Bot and plugin only).",
			InputSchema: scopedMutationSchema(map[string]any{
				"view_id": strProp("Stable declarative view identifier."),
				"kind":    strProp("Declarative view kind."),
				"title":   strProp("View title."),
				"spec":    objProp("Declarative view specification object."),
			}, []string{"view_id", "kind", "spec"}),
			Risk:              RiskL1,
			Presets:           viewPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "view.patch",
			Group:   "view",
			CLIPath: []string{"view", "patch"},
			MCPName: "neowarp_view_patch",
			Summary: "Patch an open declarative view with optimistic revision checks (Bot and plugin only).",
			InputSchema: scopedMutationSchema(map[string]any{
				"view_id":       strProp("Declarative view identifier."),
				"base_revision": intProp("Expected current revision for optimistic concurrency."),
				"patch":         objProp("Declarative patch payload."),
			}, []string{"view_id", "patch"}),
			Risk:              RiskL1,
			Presets:           viewPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "view.close",
			Group:   "view",
			CLIPath: []string{"view", "close"},
			MCPName: "neowarp_view_close",
			Summary: "Close an open declarative view (Bot and plugin only).",
			InputSchema: scopedMutationSchema(map[string]any{
				"view_id": strProp("Declarative view identifier to close."),
			}, []string{"view_id"}),
			Risk:              RiskL1,
			Destructive:       true,
			Idempotent:        true,
			Presets:           viewPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "view.snapshot",
			Group:   "view",
			CLIPath: []string{"view", "snapshot"},
			MCPName: "neowarp_view_snapshot",
			Summary: "Read the current state snapshot of a declarative view (Bot and plugin only).",
			InputSchema: scopedReadSchema(map[string]any{
				"view_id": strProp("Declarative view identifier."),
			}, "view_id"),
			Risk:              RiskL0,
			ReadOnly:          true,
			Idempotent:        true,
			Presets:           viewPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "warehouse.list",
			Group:   "warehouse",
			CLIPath: []string{"warehouse", "list"},
			MCPName: "neowarp_warehouse_list",
			Summary: "List reusable OpenUI Warehouse template metadata (Bot and plugin only).",
			InputSchema: scopedReadSchema(map[string]any{
				"query":  strProp("Optional case-insensitive filter across id, name, description, and tags."),
				"tag":    strProp("Optional exact tag filter."),
				"bot_id": strProp("Optional Bot identifier to include Bot-local templates."),
			}),
			Risk:              RiskL0,
			ReadOnly:          true,
			Idempotent:        true,
			Presets:           viewPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "warehouse.get",
			Group:   "warehouse",
			CLIPath: []string{"warehouse", "get"},
			MCPName: "neowarp_warehouse_get",
			Summary: "Fetch a Warehouse OpenUI template and its statement names by id (Bot and plugin only).",
			InputSchema: scopedReadSchema(map[string]any{
				"id":     strProp("Warehouse template slug identifier."),
				"bot_id": strProp("Optional Bot identifier to resolve Bot-local templates."),
			}, "id"),
			Risk:              RiskL0,
			ReadOnly:          true,
			Idempotent:        true,
			Presets:           viewPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "warehouse.save",
			Group:   "warehouse",
			CLIPath: []string{"warehouse", "save"},
			MCPName: "neowarp_warehouse_save",
			Summary: "Save a reusable OpenUI template to the global Warehouse (Bot and plugin only).",
			InputSchema: scopedMutationSchema(map[string]any{
				"id":               strProp("Optional template slug; derived from name when omitted."),
				"name":             strProp("Human-readable template title."),
				"description":      strProp("One-line template summary shown in warehouse list."),
				"tags":             strArrayProp("Optional search tags."),
				"data_description": strProp("Optional expected Query/data source hint."),
				"openui_source":    strProp("Full OpenUI Lang 1.0 source defining a root statement."),
				"from_canvas_id":   strProp("Optional Canvas identifier to copy source and metadata from."),
				"from_board_id":    strProp("Optional Board identifier to copy source and metadata from."),
				"bot_id":           strProp("Optional Bot identifier when copying from_canvas_id."),
			}, nil),
			Risk:              RiskL1,
			Presets:           viewPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "warehouse.delete",
			Group:   "warehouse",
			CLIPath: []string{"warehouse", "delete"},
			MCPName: "neowarp_warehouse_delete",
			Summary: "Delete a custom template from the global Warehouse (Bot and plugin only).",
			InputSchema: scopedMutationSchema(map[string]any{
				"id": strProp("Warehouse template slug identifier to delete."),
			}, []string{"id"}),
			Risk:              RiskL1,
			Destructive:       true,
			Presets:           viewPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "canvas.list",
			Group:   "canvas",
			CLIPath: []string{"canvas", "list"},
			MCPName: "neowarp_canvas_list",
			Summary: "List persisted OpenUI Canvases for a Bot (Bot and plugin only).",
			InputSchema: scopedReadSchema(map[string]any{
				"bot_id": strProp("Optional Bot identifier; defaults to caller Bot."),
			}),
			Risk:              RiskL0,
			ReadOnly:          true,
			Idempotent:        true,
			Presets:           viewPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "canvas.get",
			Group:   "canvas",
			CLIPath: []string{"canvas", "get"},
			MCPName: "neowarp_canvas_get",
			Summary: "Fetch a persisted Canvas with OpenUI source and statement names (Bot and plugin only).",
			InputSchema: scopedReadSchema(map[string]any{
				"id":     strProp("Canvas identifier."),
				"bot_id": strProp("Optional Bot identifier; defaults to caller Bot."),
			}, "id"),
			Risk:              RiskL0,
			ReadOnly:          true,
			Idempotent:        true,
			Presets:           viewPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "canvas.create",
			Group:   "canvas",
			CLIPath: []string{"canvas", "create"},
			MCPName: "neowarp_canvas_create",
			Summary: "Create or update a persisted OpenUI Canvas from source or Warehouse template (Bot and plugin only).",
			InputSchema: scopedMutationSchema(map[string]any{
				"id":             strProp("Optional Canvas identifier."),
				"bot_id":         strProp("Optional Bot identifier; defaults to caller Bot."),
				"session_id":     strProp("Optional Bot chat session identifier for live sync."),
				"title":          strProp("Canvas display title."),
				"subtitle":       strProp("Optional Canvas subtitle."),
				"from_warehouse": strProp("Optional Warehouse template slug to instantiate."),
				"openui_source":  strProp("Full OpenUI Lang 1.0 source."),
				"patch":          strProp("Optional OpenUI MergePatch applied immediately on create."),
				"board_id":       strProp("Optional linked Board identifier for edit round-trips."),
				"open":           boolProp("Open the Canvas panel in desktop (default true)."),
			}, nil),
			Risk:              RiskL1,
			Presets:           viewPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "canvas.patch",
			Group:   "canvas",
			CLIPath: []string{"canvas", "patch"},
			MCPName: "neowarp_canvas_patch",
			Summary: "Incrementally MergePatch a persisted Canvas in place (Bot and plugin only).",
			InputSchema: scopedMutationSchema(map[string]any{
				"id":           strProp("Target Canvas identifier."),
				"patch":        strProp("OpenUI MergePatch statements (use name = null to delete)."),
				"bot_id":       strProp("Optional Bot identifier; defaults to caller Bot."),
				"title":        strProp("Optional updated Canvas title."),
				"expected_rev": intProp("Optional expected revision for optimistic concurrency."),
				"open":         boolProp("Open or keep the Canvas panel visible in desktop (default true)."),
			}, []string{"id", "patch"}),
			Risk:              RiskL1,
			Presets:           viewPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "canvas.undo",
			Group:   "canvas",
			CLIPath: []string{"canvas", "undo"},
			MCPName: "neowarp_canvas_undo",
			Summary: "Revert a persisted Canvas to its previous history snapshot (Bot and plugin only).",
			InputSchema: scopedMutationSchema(map[string]any{
				"id":     strProp("Target Canvas identifier."),
				"bot_id": strProp("Optional Bot identifier; defaults to caller Bot."),
				"open":   boolProp("Open or keep the Canvas panel visible in desktop (default true)."),
			}, []string{"id"}),
			Risk:              RiskL1,
			Presets:           viewPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "canvas.delete",
			Group:   "canvas",
			CLIPath: []string{"canvas", "delete"},
			MCPName: "neowarp_canvas_delete",
			Summary: "Delete a persisted Canvas (Bot and plugin only).",
			InputSchema: scopedMutationSchema(map[string]any{
				"id":     strProp("Canvas identifier to delete."),
				"bot_id": strProp("Optional Bot identifier; defaults to caller Bot."),
			}, []string{"id"}),
			Risk:              RiskL1,
			Destructive:       true,
			Presets:           viewPresets,
			CrossProjectGuard: true,
		},
		{
			Name:              "board.list",
			Group:             "board",
			CLIPath:           []string{"board", "list"},
			MCPName:           "neowarp_board_list",
			Summary:           "List pinned global Right Sidebar Boards (Bot and plugin only).",
			InputSchema:       scopedReadSchema(map[string]any{}),
			Risk:              RiskL0,
			ReadOnly:          true,
			Idempotent:        true,
			Presets:           viewPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "board.get",
			Group:   "board",
			CLIPath: []string{"board", "get"},
			MCPName: "neowarp_board_get",
			Summary: "Fetch a pinned Board with OpenUI source and statement names (Bot and plugin only).",
			InputSchema: scopedReadSchema(map[string]any{
				"id": strProp("Board identifier."),
			}, "id"),
			Risk:              RiskL0,
			ReadOnly:          true,
			Idempotent:        true,
			Presets:           viewPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "board.pin",
			Group:   "board",
			CLIPath: []string{"board", "pin"},
			MCPName: "neowarp_board_pin",
			Summary: "Pin a Canvas, Warehouse template, or OpenUI source to the global Board sidebar (Bot and plugin only).",
			InputSchema: scopedMutationSchema(map[string]any{
				"id":             strProp("Optional Board identifier to create or update."),
				"bot_id":         strProp("Optional owning Bot identifier."),
				"canvas_id":      strProp("Optional Canvas identifier to pin."),
				"from_warehouse": strProp("Optional Warehouse template slug to pin."),
				"title":          strProp("Optional Board display title."),
				"subtitle":       strProp("Optional Board subtitle."),
				"openui_source":  strProp("Optional direct OpenUI Lang 1.0 source."),
				"patch":          strProp("Optional OpenUI MergePatch applied before pinning."),
			}, nil),
			Risk:              RiskL1,
			Presets:           viewPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "board.patch",
			Group:   "board",
			CLIPath: []string{"board", "patch"},
			MCPName: "neowarp_board_patch",
			Summary: "Incrementally MergePatch a pinned Board in place (Bot and plugin only).",
			InputSchema: scopedMutationSchema(map[string]any{
				"id":           strProp("Target Board identifier."),
				"patch":        strProp("OpenUI MergePatch statements (use name = null to delete)."),
				"title":        strProp("Optional updated Board title."),
				"expected_rev": intProp("Optional expected revision for optimistic concurrency."),
			}, []string{"id", "patch"}),
			Risk:              RiskL1,
			Presets:           viewPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "board.unpin",
			Group:   "board",
			CLIPath: []string{"board", "unpin"},
			MCPName: "neowarp_board_unpin",
			Summary: "Remove a pinned Board from the global Right Sidebar (Bot and plugin only).",
			InputSchema: scopedMutationSchema(map[string]any{
				"id": strProp("Board identifier to unpin."),
			}, []string{"id"}),
			Risk:              RiskL1,
			Destructive:       true,
			Presets:           viewPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "bot.orchestration.run_create",
			Group:   "bot.orchestration",
			CLIPath: []string{"bot", "orchestration", "run-create"},
			MCPName: "neowarp_bot_orchestration_run_create",
			Summary: "Create a Bot orchestration run (Bot and orchestrator only).",
			InputSchema: scopedMutationSchema(map[string]any{
				"bot_id": strProp("Owning Bot identifier."),
				"goal":   strProp("Orchestration run goal."),
			}, []string{"bot_id", "goal"}),
			Risk:              RiskL2,
			Presets:           orchestrationPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "bot.orchestration.worker_start",
			Group:   "bot.orchestration",
			CLIPath: []string{"bot", "orchestration", "worker-start"},
			MCPName: "neowarp_bot_orchestration_worker_start",
			Summary: "Start a worker under an orchestration run (Bot and orchestrator only).",
			InputSchema: scopedMutationSchema(map[string]any{
				"run_id": strProp("Orchestration run identifier."),
				"name":   strProp("Worker name."),
				"prompt": strProp("Initial worker instructions."),
			}, []string{"run_id", "name", "prompt"}),
			Risk:              RiskL2,
			Presets:           orchestrationPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "bot.orchestration.worker_list",
			Group:   "bot.orchestration",
			CLIPath: []string{"bot", "orchestration", "worker-list"},
			MCPName: "neowarp_bot_orchestration_worker_list",
			Summary: "List workers in an orchestration run (Bot and orchestrator only).",
			InputSchema: scopedReadSchema(map[string]any{
				"run_id": strProp("Orchestration run identifier."),
			}, "run_id"),
			Risk:              RiskL0,
			ReadOnly:          true,
			Idempotent:        true,
			Presets:           orchestrationPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "bot.orchestration.worker_read",
			Group:   "bot.orchestration",
			CLIPath: []string{"bot", "orchestration", "worker-read"},
			MCPName: "neowarp_bot_orchestration_worker_read",
			Summary: "Read recent output from an orchestration worker (Bot and orchestrator only).",
			InputSchema: scopedReadSchema(map[string]any{
				"worker_id": strProp("Worker identifier."),
				"limit":     intProp("Maximum entries to return."),
			}, "worker_id"),
			Risk:              RiskL0,
			ReadOnly:          true,
			Idempotent:        true,
			Presets:           orchestrationPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "bot.orchestration.send",
			Group:   "bot.orchestration",
			CLIPath: []string{"bot", "orchestration", "send"},
			MCPName: "neowarp_bot_orchestration_send",
			Summary: "Send a mailbox message to a worker or coordinator (self-prompting forbidden).",
			InputSchema: scopedMutationSchema(map[string]any{
				"target_session_id": strProp("Target worker or coordinator session identifier."),
				"worker_id":         strProp("Optional target worker identifier."),
				"message":           strProp("Message payload."),
			}, []string{"message"}),
			Risk:              RiskL2,
			Presets:           orchestrationPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "bot.orchestration.check",
			Group:   "bot.orchestration",
			CLIPath: []string{"bot", "orchestration", "check"},
			MCPName: "neowarp_bot_orchestration_check",
			Summary: "Check status and completion progress of an orchestration run.",
			InputSchema: scopedReadSchema(map[string]any{
				"run_id": strProp("Orchestration run identifier."),
			}, "run_id"),
			Risk:              RiskL0,
			ReadOnly:          true,
			Idempotent:        true,
			Presets:           orchestrationPresets,
			CrossProjectGuard: true,
		},
		{
			Name:    "bot.orchestration.inbox",
			Group:   "bot.orchestration",
			CLIPath: []string{"bot", "orchestration", "inbox"},
			MCPName: "neowarp_bot_orchestration_inbox",
			Summary: "Read unread mailbox messages for the caller in an orchestration run.",
			InputSchema: scopedReadSchema(map[string]any{
				"run_id": strProp("Orchestration run identifier."),
				"limit":  intProp("Maximum messages to fetch."),
			}, "run_id"),
			Risk:              RiskL0,
			ReadOnly:          true,
			Idempotent:        true,
			Presets:           orchestrationPresets,
			CrossProjectGuard: true,
		},
		{
			Name:        "daemon.status",
			Group:       "daemon",
			CLIPath:     []string{"daemon", "status"},
			Summary:     "Inspect local neowarpd health, PID, and active bridge status.",
			InputSchema: objSchema(map[string]any{}, nil),
			Risk:        RiskL0,
			ReadOnly:    true,
			Idempotent:  true,
			Presets:     allPresets,
			CLIOnly:     true,
		},
		{
			Name:    "agent.context",
			Group:   "discovery",
			CLIPath: []string{"agent-context"},
			Summary: "Export live capability-filtered control-plane JSON schema for agents.",
			InputSchema: objSchema(map[string]any{
				"preset": strProp("Optional caller preset override."),
			}, nil),
			Risk:       RiskL0,
			ReadOnly:   true,
			Idempotent: true,
			Presets:    allPresets,
			CLIOnly:    true,
		},
		{
			Name:        "skills.list",
			Group:       "skills",
			CLIPath:     []string{"skills", "list"},
			Summary:     "List capability-gated NeoWarp ADE operator skill topics.",
			InputSchema: objSchema(map[string]any{}, nil),
			Risk:        RiskL0,
			ReadOnly:    true,
			Idempotent:  true,
			Presets:     allPresets,
			CLIOnly:     true,
		},
		{
			Name:    "skills.get",
			Group:   "skills",
			CLIPath: []string{"skills", "get"},
			Summary: "Render a capability-gated Markdown skill guide for a topic.",
			InputSchema: objSchema(map[string]any{
				"topic": strProp("Skill topic identifier (e.g. neowarp-ade)."),
			}, []string{"topic"}),
			Risk:       RiskL0,
			ReadOnly:   true,
			Idempotent: true,
			Presets:    allPresets,
			CLIOnly:    true,
		},
	}
}

func scopedReadSchema(props map[string]any, required ...string) map[string]any {
	merged := cloneMap(props)
	if merged == nil {
		merged = make(map[string]any)
	}
	addScopeProps(merged)
	return objSchema(merged, required)
}

func scopedMutationSchema(props map[string]any, required []string) map[string]any {
	merged := cloneMap(props)
	if merged == nil {
		merged = make(map[string]any)
	}
	addScopeProps(merged)
	merged["client_mutation_id"] = strProp("Optional idempotency key for safe retry-request replays.")
	merged["replay_only"] = boolProp("Return an existing recorded receipt without executing a new mutation.")
	return objSchema(merged, required)
}

func addScopeProps(props map[string]any) {
	props["project_id"] = strProp("Optional target project identifier (cross-project requires confirmation).")
	props["workspace_id"] = strProp("Optional target workspace identifier (cross-project requires confirmation).")
}

func objSchema(props map[string]any, required []string) map[string]any {
	s := map[string]any{
		"type":                 "object",
		"properties":           props,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func strProp(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

func intProp(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}

func numProp(desc string) map[string]any {
	return map[string]any{"type": "number", "description": desc}
}

func boolProp(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}

func objProp(desc string) map[string]any {
	return map[string]any{"type": "object", "description": desc}
}

func enumProp(desc string, values []string) map[string]any {
	return map[string]any{"type": "string", "description": desc, "enum": values}
}

func strArrayProp(desc string) map[string]any {
	return map[string]any{
		"type":        "array",
		"items":       map[string]any{"type": "string"},
		"description": desc,
	}
}
