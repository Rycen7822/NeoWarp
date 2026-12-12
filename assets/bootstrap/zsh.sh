# shellcheck shell=bash
# NeoWarp lightweight non-intrusive Zsh shell integration (OSC 7 + OSC 133).

if [[ -z "${ZSH_VERSION:-}" || -n "${NEOWARP_SHELL_INTEGRATION_LOADED:-}" ]]; then
    return 0
fi
NEOWARP_SHELL_INTEGRATION_LOADED=1

__neowarp_host="${HOST:-}"
if [[ -z "$__neowarp_host" ]]; then
    __neowarp_host="$(command -p hostname 2>/dev/null || command -p uname -n 2>/dev/null || printf 'localhost')"
fi

__neowarp_cmd_executed=0

__neowarp_urlencode_path() {
    # shellcheck disable=SC2034
    local LC_ALL=C
    # Disable multibyte indexing inside this function so UTF-8 bytes encode cleanly.
    setopt localoptions nomultibyte 2>/dev/null || true
    local str="$1"
    local i len=${#str} ch hex out=""
    for ((i = 0; i < len; i++)); do
        ch="${str:i:1}"
        case "$ch" in
            [a-zA-Z0-9.~_/-]|:)
                out+="$ch"
                ;;
            *)
                printf -v hex '%%%02X' "'$ch"
                out+="$hex"
                ;;
        esac
    done
    printf '%s' "$out"
}

__neowarp_emit_osc7() {
    local dir="${PWD:-}"
    if [[ -z "$dir" ]]; then
        return 0
    fi
    if [[ "$dir" != /* ]]; then
        dir="/$dir"
    fi
    local encoded
    encoded="$(__neowarp_urlencode_path "$dir")"
    printf '\033]7;file://%s%s\007' "$__neowarp_host" "$encoded"
}

__neowarp_wrap_prompt() {
    if [[ "${NEOWARP_INPUT_MODE:-}" == "warp" ]]; then
        PROMPT=$'%{\033[?25l\033]133;A\007\033]133;B\007%}'
        RPROMPT=""
        return 0
    fi
    local current="${PROMPT:-}"
    if [[ "$current" != *']133;A'* ]]; then
        current=$'%{\033]133;A\007%}'"$current"
    fi
    if [[ "$current" != *']133;B'* ]]; then
        current="$current"$'%{\033]133;B\007%}'
    fi
    PROMPT="$current"
}

__neowarp_precmd() {
    local exit_code=$?
    if [[ "${__neowarp_cmd_executed:-0}" == "1" ]]; then
        printf '\033]133;D;%d\007' "$exit_code"
        __neowarp_cmd_executed=0
    fi
    __neowarp_emit_osc7
    __neowarp_wrap_prompt
    return "$exit_code"
}

__neowarp_preexec() {
    __neowarp_cmd_executed=1
    if [[ "${NEOWARP_INPUT_MODE:-}" == "warp" ]]; then
        printf '\033[?25h'
    fi
    printf '\033]133;C\007'
}

__neowarp_chpwd() {
    __neowarp_emit_osc7
}

if autoload -Uz add-zsh-hook 2>/dev/null; then
    add-zsh-hook precmd __neowarp_precmd
    add-zsh-hook preexec __neowarp_preexec
    add-zsh-hook chpwd __neowarp_chpwd
fi
