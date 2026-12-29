package rpcv1

import "github.com/Rycen7822/NeoWarp/protocol/botpluginv1"

// BotPluginSummary describes one discovered external Bot plugin and its live status.
type BotPluginSummary struct {
	ID           string                    `json:"id"`
	DisplayName  string                    `json:"display_name"`
	Description  string                    `json:"description,omitempty"`
	Enabled      bool                      `json:"enabled"`
	State        string                    `json:"state"`
	Message      string                    `json:"message,omitempty"`
	Error        string                    `json:"error,omitempty"`
	Items        []botpluginv1.StatusItem  `json:"items,omitempty"`
	ConfigSchema []botpluginv1.ConfigField `json:"config_schema,omitempty"`
	Settings     map[string]any            `json:"settings,omitempty"`
}

type BotPluginListResult struct {
	BotsEnabled bool               `json:"bots_enabled"`
	Plugins     []BotPluginSummary `json:"plugins"`
}

type BotPluginStatusParams struct {
	PluginID string `json:"plugin_id"`
}

type BotPluginApplyParams struct {
	PluginID  string         `json:"plugin_id"`
	Enabled   *bool          `json:"enabled,omitempty"`
	Settings  map[string]any `json:"settings,omitempty"`
	Reinstall bool           `json:"reinstall,omitempty"`
}

type BotPluginApplyResult struct {
	OK     bool             `json:"ok"`
	Plugin BotPluginSummary `json:"plugin"`
}
