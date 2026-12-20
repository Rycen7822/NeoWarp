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
    local k v payload="" b64=""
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
    if [[ -n "$payload" ]]; then
        if [[ "$payload" != "${__neowarp_env_last_payload:-}" ]]; then
            if command -p -v base64 >/dev/null 2>&1; then
                b64="$(printf '%s' "$payload" | command -p base64 2>/dev/null)" || return 0
            else
                b64="$(printf '%s' "$payload" | command base64 2>/dev/null)" || return 0
            fi
            b64="${b64//$'\r'/}"
            b64="${b64//$'\n'/}"
            __neowarp_env_last_payload="$payload"
            __neowarp_env_last_b64="$b64"
        fi
        if [[ -n "${__neowarp_env_last_b64:-}" ]]; then
            printf '\033]1337;NeoWarpEnv=%s\007' "$__neowarp_env_last_b64"
        fi
    elif [[ -n "${__neowarp_env_last_payload:-}" ]]; then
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
    printf '\033[?25l'
fi

if autoload -Uz add-zsh-hook 2>/dev/null; then
    add-zsh-hook precmd __neowarp_precmd
    add-zsh-hook preexec __neowarp_preexec
    add-zsh-hook chpwd __neowarp_chpwd
fi
