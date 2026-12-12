package bootstrap

import "embed"

// Scripts contains the embedded non-intrusive shell integration scripts.
//
//go:embed pwsh.ps1 bash.sh zsh.sh fish.fish wsl_zsh_init.sh
var Scripts embed.FS
