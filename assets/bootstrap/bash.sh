# shellcheck shell=bash

if [[ -z "${BASH_VERSION:-}" || ( -n "${NEOWARP_SHELL_INTEGRATION_LOADED:-}" && "${__neowarp_reloading:-0}" != "1" ) ]]; then
    return 0
fi
__neowarp_first_load=0
if [[ -z "${NEOWARP_SHELL_INTEGRATION_LOADED:-}" ]]; then
    __neowarp_first_load=1
fi
NEOWARP_SHELL_INTEGRATION_LOADED=1
__neowarp_script_ver='__NEOWARP_SCRIPT_VER__'
if [[ -n "${BASH_SOURCE[0]:-}" && -r "${BASH_SOURCE[0]}" ]]; then
    __neowarp_script_path="${BASH_SOURCE[0]}"
elif [[ -n "${NEOWARP_BASH_INIT:-}" && -r "${NEOWARP_BASH_INIT}" ]]; then
    __neowarp_script_path="${NEOWARP_BASH_INIT}"
fi

__neowarp_host="${HOSTNAME:-}"
if [[ -z "$__neowarp_host" ]]; then
    __neowarp_host="$(command -p hostname 2>/dev/null || command -p uname -n 2>/dev/null || printf 'localhost')"
fi

if [[ "$__neowarp_first_load" == "1" ]]; then
    __neowarp_in_precmd=0
    __neowarp_cmd_ready=0
    __neowarp_cmd_executed=0
    __neowarp_block_count=0
    __neowarp_last_exit=0
    __neowarp_prompt_saved=0
    __neowarp_orig_ps1=""
fi
__neowarp_env_last_payload=""
__neowarp_env_last_b64=""
__neowarp_warp_ps1='\[\033[?25l\033]133;A\007\033]133;B\007\]'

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

__neowarp_fast_git_branch() {
    local d="${PWD:-}" head="" ref="" gd=""
    while [[ -n "$d" ]]; do
        if [[ -f "$d/.git/HEAD" ]]; then
            head="$d/.git/HEAD"
            break
        elif [[ -f "$d/.git" ]]; then
            IFS= read -r gd < "$d/.git" 2>/dev/null || true
            if [[ "$gd" == "gitdir: "* ]]; then
                gd="${gd#gitdir: }"
                [[ "$gd" != /* ]] && gd="$d/$gd"
                if [[ -f "$gd/HEAD" ]]; then
                    head="$gd/HEAD"
                    break
                fi
            fi
        fi
        [[ "$d" == "/" || "$d" != */* ]] && break
        d="${d%/*}"
        [[ -z "$d" ]] && d="/"
    done
    [[ -n "$head" ]] || return 0
    IFS= read -r ref < "$head" 2>/dev/null || return 0
    if [[ "$ref" == "ref: refs/heads/"* ]]; then
        printf '%s' "${ref#ref: refs/heads/}"
    elif [[ -n "$ref" ]]; then
        printf '%s' "${ref:0:7}"
    fi
}

__neowarp_emit_env() {
    local k v payload="" b64="" branch=""
    payload+="NEOWARP_SHELL=bash"$'\n'
    if [[ -n "${__neowarp_script_ver:-}" ]]; then
        payload+="NEOWARP_SHELL_INTEGRATION_VER=${__neowarp_script_ver}"$'\n'
    fi
    if [[ -n "${HOME:-}" ]]; then
        payload+="HOME=${HOME}"$'\n'
    fi
    branch="$(__neowarp_fast_git_branch)"
    if [[ -n "$branch" ]]; then
        payload+="NEOWARP_GIT_BRANCH=${branch}"$'\n'
    fi
    for k in CONDA_DEFAULT_ENV CONDA_PREFIX CONDA_SHLVL CONDA_PROMPT_MODIFIER \
        VIRTUAL_ENV UV_PROJECT_ENVIRONMENT UV_PYTHON NVM_BIN NVM_DIR NODE_ENV \
        NPM_CONFIG_PREFIX NPM_CONFIG_CACHE PNPM_HOME FNM_MULTISHELL_PATH \
        VOLTA_HOME PYENV_VERSION GOROOT GOPATH RUSTUP_TOOLCHAIN; do
        v="${!k:-}"
        if [[ -n "$v" ]]; then
            v="${v//$'\r'/ }"
            v="${v//$'\n'/ }"
            payload+="${k}=${v}"$'\n'
        fi
    done
    if [[ "$payload" == "${__neowarp_env_last_payload:-}" ]]; then
        return 0
    fi
    if [[ -n "$payload" ]]; then
        if command -p -v base64 >/dev/null 2>&1; then
            b64="$(printf '%s' "$payload" | command -p base64 2>/dev/null)" || return 0
        else
            b64="$(printf '%s' "$payload" | command base64 2>/dev/null)" || return 0
        fi
        b64="${b64//$'\r'/}"
        b64="${b64//$'\n'/}"
        __neowarp_env_last_payload="$payload"
        __neowarp_env_last_b64="$b64"
        if [[ -n "${__neowarp_env_last_b64:-}" ]]; then
            printf '\033]1337;NeoWarpEnv=%s\007' "$__neowarp_env_last_b64"
        fi
    else
        __neowarp_env_last_payload=""
        __neowarp_env_last_b64=""
        printf '\033]1337;NeoWarpEnv=\007'
    fi
}

__neowarp_save_shell_ps1() {
    if [[ "${__neowarp_prompt_saved:-0}" == "1" ]]; then
        return 0
    fi
    if [[ "${PS1:-}" != "$__neowarp_warp_ps1" ]]; then
        __neowarp_orig_ps1="${PS1:-}"
        __neowarp_prompt_saved=1
    fi
}

__neowarp_wrap_ps1() {
    if [[ "${NEOWARP_INPUT_MODE:-}" == "warp" ]]; then
        if [[ "${PS1:-}" != "$__neowarp_warp_ps1" ]]; then
            __neowarp_orig_ps1="${PS1:-}"
            __neowarp_prompt_saved=1
        fi
        PS1="$__neowarp_warp_ps1"
        return 0
    fi
    local current="${PS1:-}"
    if [[ "$current" == "$__neowarp_warp_ps1" ]]; then
        if [[ "${__neowarp_prompt_saved:-0}" == "1" ]]; then
            current="$__neowarp_orig_ps1"
        else
            current='\u@\h:\w\$ '
        fi
    fi
    if [[ "$current" != *']133;A'* ]]; then
        current='\[\033]133;A\007\]'"$current"
    fi
    if [[ "$current" != *']133;B'* ]]; then
        current="$current"'\[\033]133;B\007\]'
    fi
    PS1="$current"
}

__neowarp_drop_mode_history() {
    local last
    last="$(HISTTIMEFORMAT='' history 1 2>/dev/null || true)"
    case "$last" in
        *NW_MODE:warp|*NW_MODE:shell|*NW_RELOAD)
            local num="${last#"${last%%[! ]*}"}"
            num="${num%% *}"
            if [[ "$num" =~ ^[0-9]+$ ]]; then
                history -d "$num" 2>/dev/null || true
            fi
            ;;
    esac
}

__neowarp_enter_warp_mode() {
    __neowarp_save_shell_ps1
    export NEOWARP_INPUT_MODE="warp"
    __neowarp_wrap_ps1
}

__neowarp_enter_shell_mode() {
    export NEOWARP_INPUT_MODE="shell"
    if [[ "${__neowarp_prompt_saved:-0}" == "1" ]]; then
        PS1="$__neowarp_orig_ps1"
    elif [[ "${PS1:-}" == "$__neowarp_warp_ps1" ]]; then
        PS1='\u@\h:\w\$ '
    fi
    __neowarp_wrap_ps1
}

NW_MODE:warp() {
    local rc=$?
    __neowarp_drop_mode_history
    __neowarp_enter_warp_mode
    printf '\033[1A\033[2K\r\033[?25l'
    return "$rc"
}

NW_MODE:shell() {
    local rc=$?
    __neowarp_drop_mode_history
    __neowarp_enter_shell_mode
    printf '\033[1A\033[2K\r\033[?25h'
    return "$rc"
}

NW_RELOAD() {
    local rc=$?
    __neowarp_drop_mode_history
    if [[ -n "${__neowarp_script_path:-}" && -r "${__neowarp_script_path}" ]]; then
        __neowarp_reloading=1
        . "${__neowarp_script_path}"
        __neowarp_reloading=0
    fi
    printf '\033[1A\033[2K\r'
    return "$rc"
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
    __neowarp_emit_env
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
        NW_MODE:warp|NW_MODE:shell|NW_MODE:warp[[:space:]]*|NW_MODE:shell[[:space:]]*|NW_RELOAD|NW_RELOAD[[:space:]]*)
            __neowarp_cmd_ready=0
            return "$rc"
            ;;
    esac
    if [[ "${__neowarp_cmd_ready:-0}" == "1" ]]; then
        __neowarp_cmd_ready=0
        __neowarp_cmd_executed=1
        if [[ "${NEOWARP_INPUT_MODE:-}" == "warp" ]]; then
            local cmd="${BASH_COMMAND:-}"
            local lower="${cmd,,}"
            if [[ "$lower" == "clear" || "$lower" == "cls" ]]; then
                __neowarp_block_count=0
            elif [[ "$cmd" != *$'\n'* ]]; then
                local dir="${PWD:-}" branch="" py_env="" node_ver="" meta="" rule="" cols="${COLUMNS:-80}"
                if [[ -n "${HOME:-}" && "$dir" == "$HOME" ]]; then
                    dir="~"
                elif [[ -n "${HOME:-}" && "$dir" == "$HOME/"* ]]; then
                    dir="~/${dir#$HOME/}"
                fi
                branch="$(__neowarp_fast_git_branch)"
                py_env="${CONDA_DEFAULT_ENV:-}"
                if [[ -z "$py_env" && -n "${VIRTUAL_ENV:-}" ]]; then
                    py_env="${VIRTUAL_ENV##*/}"
                fi
                if [[ -n "${NVM_BIN:-}" ]]; then
                    local old_ifs="$IFS" seg=""
                    IFS='/'
                    for seg in $NVM_BIN; do
                        if [[ "$seg" == v[0-9]*.* ]]; then
                            node_ver="$seg"
                            break
                        fi
                    done
                    IFS="$old_ifs"
                fi
                [[ -n "$py_env" ]] && meta+="${py_env} "
                [[ -n "$node_ver" ]] && meta+="${node_ver} "
                [[ -n "$dir" ]] && meta+="${dir}"
                [[ -n "$branch" ]] && meta+=" git:(${branch})"
                meta="${meta% }"
                printf '\033[1A\033[2K\r'
                if (( __neowarp_block_count > 0 )); then
                    (( cols < 20 )) && cols=80
                    printf -v rule '%*s' "$cols" ''
                    rule="${rule// /─}"
                    printf '\r\n\033[38;5;238m%s\033[0m\r\n' "$rule"
                fi
                __neowarp_block_count=$(( __neowarp_block_count + 1 ))
                [[ -n "$meta" ]] && printf '\033[2m%s\033[0m\r\n' "$meta"
                printf '\033[1m%s\033[0m\r\n' "$cmd"
            fi
            printf '\033[?25h'
        fi
        printf '\033]133;C\007'
    fi
    return "$rc"
}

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
if [[ "${NEOWARP_INPUT_MODE:-}" == "warp" ]]; then
    __neowarp_enter_warp_mode
    printf '\033[?25l'
fi
