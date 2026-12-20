# shellcheck shell=bash

if [[ -z "${ZSH_VERSION:-}" || -n "${NEOWARP_SHELL_INTEGRATION_LOADED:-}" ]]; then
    return 0
fi
NEOWARP_SHELL_INTEGRATION_LOADED=1

__neowarp_host="${HOST:-}"
if [[ -z "$__neowarp_host" ]]; then
    __neowarp_host="$(command -p hostname 2>/dev/null || command -p uname -n 2>/dev/null || printf 'localhost')"
fi

__neowarp_cmd_executed=0
__neowarp_block_count=0
__neowarp_env_last_payload=""
__neowarp_env_last_b64=""

__neowarp_urlencode_path() {
    # shellcheck disable=SC2034
    local LC_ALL=C
    setopt localoptions nomultibyte no_ksh_arrays 2>/dev/null || true
    local str="$1" ch hex out=""
    local -i i len=${#str}
    for ((i = 1; i <= len; i++)); do
        ch="${str[i]}"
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
        [[ "$d" == "/" ]] && break
        d="${d:h}"
    done
    [[ -n "$head" ]] || return 0
    IFS= read -r ref < "$head" 2>/dev/null || return 0
    if [[ "$ref" == "ref: refs/heads/"* ]]; then
        printf '%s' "${ref#ref: refs/heads/}"
    elif [[ -n "$ref" ]]; then
        printf '%s' "${ref[1,7]}"
    fi
}

__neowarp_compact_path() {
    local dir="${1:-${PWD:-}}"
    if [[ -n "${HOME:-}" ]]; then
        if [[ "$dir" == "$HOME" ]]; then
            printf '~'
            return 0
        elif [[ "$dir" == "$HOME/"* ]]; then
            printf '~/%s' "${dir#$HOME/}"
            return 0
        fi
    fi
    printf '%s' "$dir"
}

__neowarp_node_version() {
    local src="${NVM_BIN:-${FNM_MULTISHELL_PATH:-}}"
    [[ -n "$src" ]] || return 0
    local part=""
    local -a parts
    parts=("${(@s:/:)src}")
    for part in "${parts[@]}"; do
        if [[ "$part" == v[0-9]*.* ]]; then
            printf '%s' "$part"
            return 0
        fi
    done
}

__neowarp_python_env() {
    if [[ -n "${CONDA_DEFAULT_ENV:-}" ]]; then
        printf '%s' "$CONDA_DEFAULT_ENV"
        return 0
    fi
    local venv="${VIRTUAL_ENV:-${UV_PROJECT_ENVIRONMENT:-}}"
    if [[ -n "$venv" ]]; then
        printf '%s' "${venv:t}"
    fi
}

__neowarp_decode_b64() {
    local val="${1:-}"
    [[ -n "$val" ]] || return 0
    if command -p -v base64 >/dev/null 2>&1; then
        printf '%s' "$val" | command -p base64 -d 2>/dev/null || true
    else
        printf '%s' "$val" | command base64 -d 2>/dev/null || true
    fi
}

__neowarp_write_block_header() {
    local cmd="$1"
    local branch="${2:-}"
    local trimmed="${cmd#"${cmd%%[![:space:]]*}"}"
    trimmed="${trimmed%"${trimmed##*[![:space:]]}"}"
    case "${trimmed:l}" in
        clear|cls)
            __neowarp_block_count=0
            return 0
            ;;
    esac
    if [[ -z "$branch" ]]; then
        branch="$(__neowarp_fast_git_branch)"
    fi
    local py_env node_ver dir_disp meta=""
    py_env="$(__neowarp_python_env)"
    node_ver="$(__neowarp_node_version)"
    dir_disp="$(__neowarp_compact_path "${PWD:-}")"
    [[ -n "$py_env" ]] && meta+="${py_env} "
    [[ -n "$node_ver" ]] && meta+="${node_ver} "
    [[ -n "$dir_disp" ]] && meta+="${dir_disp}"
    [[ -n "$branch" ]] && meta+=" git:(${branch})"
    meta="${meta% }"
    if (( __neowarp_block_count > 0 )); then
        local -i cols="${COLUMNS:-80}"
        (( cols < 20 )) && cols=80
        local rule=""
        printf -v rule '%*s' "$cols" ''
        rule="${rule// /─}"
        printf '\033[38;5;238m%s\033[0m\r\n' "$rule" >/dev/tty
    fi
    __neowarp_block_count=$(( __neowarp_block_count + 1 ))
    if [[ -n "$meta" ]]; then
        printf '\033[2m%s\033[0m\r\n' "$meta" >/dev/tty
    fi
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

__neowarp_emit_env() {
    local k v payload="" b64="" branch=""
    payload+="NEOWARP_SHELL=zsh"$'\n'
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
        v="${(P)k:-}"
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

__neowarp_teardown_external_prompts() {
    if (( $+functions[prompt_powerlevel9k_teardown] )); then
        prompt_powerlevel9k_teardown 2>/dev/null || true
    fi
    if autoload -Uz add-zsh-hook 2>/dev/null; then
        add-zsh-hook -D precmd '(_p9k_|powerlevel9k_|starship_|_omp_|prompt_pure_)*' 2>/dev/null || true
        add-zsh-hook -D preexec '(_p9k_|powerlevel9k_|starship_|_omp_|prompt_pure_)*' 2>/dev/null || true
    fi
}

__neowarp_wrap_prompt() {
    if [[ "${NEOWARP_INPUT_MODE:-}" == "warp" ]]; then
        PROMPT=$'%{\033[?25l\033]133;A\007\033]133;B\007%}'
        PS1="$PROMPT"
        RPROMPT=""
        RPS1=""
        PROMPT2=""
        PS2=""
        PROMPT_EOL_MARK=""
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

__neowarp_zle_line_init() {
    [[ "${NEOWARP_INPUT_MODE:-}" == "warp" ]] || return 0
    local raw="" trimmed="" cmd="" branch="" rest="" b64_branch="" b64_cmd=""
    while [[ "${NEOWARP_INPUT_MODE:-}" == "warp" ]]; do
        if ! IFS= read -r -s raw </dev/tty; then
            BUFFER=""
            zle send-break
            return 0
        fi
        raw="${raw%$'\r'}"
        trimmed="${raw#"${raw%%[![:space:]]*}"}"
        trimmed="${trimmed%"${trimmed##*[![:space:]]}"}"
        if [[ "$trimmed" == "NW_MODE:shell" ]]; then
            export NEOWARP_INPUT_MODE="shell"
            if (( $+functions[prompt_powerlevel9k_setup] )); then
                prompt_powerlevel9k_setup 2>/dev/null || true
            fi
            printf '\033[?25h' >/dev/tty
            BUFFER=""
            zle .accept-line
            return 0
        fi
        if [[ "$trimmed" == "NW_MODE:warp" ]]; then
            export NEOWARP_INPUT_MODE="warp"
            printf '\033[?25l' >/dev/tty
            continue
        fi
        if [[ -z "$trimmed" ]]; then
            continue
        fi
        if [[ "$raw" == NW_V1:* ]]; then
            rest="${raw#NW_V1:}"
            b64_branch="${rest%%:*}"
            b64_cmd="${rest#*:}"
            branch="$(__neowarp_decode_b64 "$b64_branch")"
            cmd="$(__neowarp_decode_b64 "$b64_cmd")"
        else
            cmd="$raw"
            branch=""
        fi
        if [[ -z "${cmd//[[:space:]]/}" ]]; then
            continue
        fi
        zle -I
        __neowarp_write_block_header "$cmd" "$branch"
        BUFFER="$cmd"
        CURSOR=${#BUFFER}
        if (( $+functions[_zsh_highlight] )); then
            _zsh_highlight 2>/dev/null || true
        fi
        zle .accept-line
        return 0
    done
}

__neowarp_precmd() {
    local exit_code=$?
    if [[ "${__neowarp_cmd_executed:-0}" == "1" ]]; then
        printf '\033]133;D;%d\007' "$exit_code"
        __neowarp_cmd_executed=0
    fi
    __neowarp_emit_osc7
    __neowarp_emit_env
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

if [[ "${NEOWARP_INPUT_MODE:-}" == "warp" ]]; then
    __neowarp_teardown_external_prompts
    __neowarp_wrap_prompt
    zle -N zle-line-init __neowarp_zle_line_init 2>/dev/null || true
    printf '\033[?25l'
fi

if autoload -Uz add-zsh-hook 2>/dev/null; then
    add-zsh-hook precmd __neowarp_precmd
    add-zsh-hook preexec __neowarp_preexec
    add-zsh-hook chpwd __neowarp_chpwd
fi
