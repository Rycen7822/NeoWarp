package bootstrap

import "embed"

//go:embed pwsh.ps1 bash.sh zsh.sh fish.fish wsl_zsh_init.sh
var Scripts embed.FS
