# shellcheck shell=bash
# NeoWarp WSL Zsh fast-startup init (leading spaces keep commands out of history).
# Designed to be flattened onto one canonical tty line (< 1024B macOS, < 4096B WSL).
 unsetopt ZLE 2>/dev/null || true
 _nw_host="${HOST:-$(command -p hostname 2>/dev/null || command -p uname -n 2>/dev/null || printf 'localhost')}"
 _nw_pwd="${PWD:-/}"
 _nw_pwd="${_nw_pwd//\%/%25}"
 _nw_pwd="${_nw_pwd// /%20}"
 printf '\033]7;file://%s%s\007\033]133;A;neowarp_init=1\007' "$_nw_host" "$_nw_pwd"
 _nw_from_file=0
 _nw_bp="${_neowarp_bootstrap_path:-}"
 # shellcheck disable=SC1090
 if [[ -n "$_nw_bp" && -f "$_nw_bp" && -r "$_nw_bp" ]]; then source "$_nw_bp" && _nw_from_file=1; fi
 if [[ "$_nw_from_file" != "1" ]]; then printf '\033]133;A;neowarp_init=stream\007'; fi
 setopt ZLE 2>/dev/null || true
 unset _nw_host _nw_pwd _nw_from_file _nw_bp _neowarp_bootstrap_path
