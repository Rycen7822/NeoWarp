# shellcheck shell=bash
# NeoWarp lightweight non-intrusive Bash shell integration (OSC 7 + OSC 133).

if [[ -z "${BASH_VERSION:-}" || -n "${NEOWARP_SHELL_INTEGRATION_LOADED:-}" ]]; then
    return 0
fi
NEOWARP_SHELL_INTEGRATION_LOADED=1

__neowarp_host="${HOSTNAME:-}"
if [[ -z "$__neowarp_host" ]]; then
    __neowarp_host="$(command -p hostname 2>/dev/null || command -p uname -n 2>/dev/null || printf 'localhost')"
fi

__neowarp_in_precmd=0
__neowarp_cmd_ready=0
__neowarp_cmd_executed=0
__neowarp_last_exit=0

__neowarp_urlencode_path() {
    local LC_ALL=C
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

__neowarp_wrap_ps1() {
    if [[ "${NEOWARP_INPUT_MODE:-}" == "warp" ]]; then
        PS1='\[\033[?25l\033]133;A\007\033]133;B\007\]'
        return 0
    fi
    local current="${PS1:-}"
    if [[ "$current" != *']133;A'* ]]; then
        current='\[\033]133;A\007\]'"$current"
    fi
    if [[ "$current" != *']133;B'* ]]; then
        current="$current"'\[\033]133;B\007\]'
    fi
    PS1="$current"
}

__neowarp_precmd_start() {
    __neowarp_last_exit=$?
    __neowarp_in_precmd=1
    return "$__neowarp_last_exit"
}

__neowarp_precmd_end() {
    if [[ "${__neowarp_cmd_executed:-0}" == "1" ]]; then
        printf '\033]133;D;%d\007' "${__neowarp_last_exit:-0}"
        __neowarp_cmd_executed=0
    fi
    __neowarp_emit_osc7
    __neowarp_wrap_ps1
    __neowarp_in_precmd=0
    __neowarp_cmd_ready=1
}

__neowarp_debug_trap() {
    local rc=$?
    if [[ "${__neowarp_in_precmd:-0}" == "1" ]]; then
        return "$rc"
    fi
    case "${BASH_COMMAND:-}" in
        __neowarp_precmd_start*|__neowarp_precmd_end*)
            return "$rc"
            ;;
    esac
    if [[ "${__neowarp_cmd_ready:-0}" == "1" ]]; then
        __neowarp_cmd_ready=0
        __neowarp_cmd_executed=1
        if [[ "${NEOWARP_INPUT_MODE:-}" == "warp" ]]; then
            printf '\033[?25h'
        fi
        printf '\033]133;C\007'
    fi
    return "$rc"
}

# Inspect ALL elements of PROMPT_COMMAND (both scalar string and Bash 5.1+ array),
# never assuming element 0 is non-empty.
__neowarp_prompt_command_is_array() {
    local decl
    decl="$(declare -p PROMPT_COMMAND 2>/dev/null || true)"
    [[ "$decl" =~ ^declare[[:space:]]+-[a-zA-Z]*a ]]
}

__neowarp_prompt_command_has_any() {
    if ! declare -p PROMPT_COMMAND >/dev/null 2>&1; then
        return 1
    fi
    local entry
    for entry in "${PROMPT_COMMAND[@]}"; do
        if [[ -n "${entry//[[:space:]]/}" ]]; then
            return 0
        fi
    done
    return 1
}

__neowarp_prompt_command_contains() {
    local needle="$1"
    if ! declare -p PROMPT_COMMAND >/dev/null 2>&1; then
        return 1
    fi
    local entry
    for entry in "${PROMPT_COMMAND[@]}"; do
        if [[ "$entry" == *"$needle"* ]]; then
            return 0
        fi
    done
    return 1
}

__neowarp_install_prompt_command() {
    if __neowarp_prompt_command_contains "__neowarp_precmd_start"; then
        return 0
    fi
    if __neowarp_prompt_command_is_array; then
        local existing=()
        local entry
        for entry in "${PROMPT_COMMAND[@]}"; do
            if [[ -n "${entry//[[:space:]]/}" ]]; then
                existing+=("$entry")
            fi
        done
        if (( ${#existing[@]} > 0 )); then
            PROMPT_COMMAND=(__neowarp_precmd_start "${existing[@]}" __neowarp_precmd_end)
        else
            PROMPT_COMMAND=(__neowarp_precmd_start __neowarp_precmd_end)
        fi
        return 0
    fi

    if __neowarp_prompt_command_has_any; then
        local trimmed="${PROMPT_COMMAND:-}"
        while [[ "$trimmed" == *$'\n' || "$trimmed" == *';' || "$trimmed" == *' ' ]]; do
            trimmed="${trimmed%?}"
        done
        # shellcheck disable=SC2178
        PROMPT_COMMAND="__neowarp_precmd_start"$'\n'"${trimmed}"$'\n'"__neowarp_precmd_end"
    else
        # shellcheck disable=SC2178
        PROMPT_COMMAND="__neowarp_precmd_start"$'\n'"__neowarp_precmd_end"
    fi
}

__neowarp_install_debug_trap() {
    local existing cmd
    existing="$(trap -p DEBUG 2>/dev/null || true)"
    if [[ "$existing" == *"__neowarp_debug_trap"* ]]; then
        return 0
    fi
    if [[ -z "$existing" ]]; then
        trap '__neowarp_debug_trap' DEBUG
        return 0
    fi
    cmd="${existing#trap -- \'}"
    cmd="${cmd%\' DEBUG}"
    cmd="${cmd//\'\\\'\'/\'}"
    # shellcheck disable=SC2064
    trap "${cmd}; __neowarp_debug_trap" DEBUG
}

__neowarp_install_prompt_command
__neowarp_install_debug_trap
