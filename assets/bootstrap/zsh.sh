if [[ -z "${ZSH_VERSION:-}" || ( -n "${NEOWARP_SHELL_INTEGRATION_LOADED:-}" && "${__neowarp_reloading:-0}" != "1" ) ]]; then
    return 0
fi
__neowarp_first_load=0
if [[ -z "${NEOWARP_SHELL_INTEGRATION_LOADED:-}" ]]; then
    __neowarp_first_load=1
fi
NEOWARP_SHELL_INTEGRATION_LOADED=1
__neowarp_script_ver='__NEOWARP_SCRIPT_VER__'
__neowarp_src_cand="${(%):-%x}"
if [[ -n "$__neowarp_src_cand" && -r "$__neowarp_src_cand" ]]; then
    __neowarp_script_path="$__neowarp_src_cand"
elif [[ -n "${NEOWARP_ZSH_INIT:-}" && -r "${NEOWARP_ZSH_INIT}" ]]; then
    __neowarp_script_path="${NEOWARP_ZSH_INIT}"
fi
unset __neowarp_src_cand

__neowarp_host="${HOST:-}"
if [[ -z "$__neowarp_host" ]]; then
    __neowarp_host="$(command -p hostname 2>/dev/null || command -p uname -n 2>/dev/null || printf 'localhost')"
fi

if [[ "$__neowarp_first_load" == "1" ]]; then
    __neowarp_cmd_executed=0
    __neowarp_block_count=0
    __neowarp_fzf_tab_disabled=0
    __neowarp_comp_hooks_installed=0
    __neowarp_comp_override=0
    __neowarp_prompt_saved=0
    __neowarp_zle_widgets_bound=0
    __neowarp_has_orig_line_init=0
    __neowarp_has_orig_accept_line=0
fi
__neowarp_env_last_payload=""
__neowarp_env_last_b64=""

__neowarp_urlencode_path() {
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

__neowarp_install_comp_hooks() {
    if (( __neowarp_comp_hooks_installed )); then
        return 0
    fi
    if (( $+functions[disable-fzf-tab] )); then
        disable-fzf-tab 2>/dev/null || true
        __neowarp_fzf_tab_disabled=1
    fi
    compadd() {
        if [[ "${__neowarp_comp_override:-0}" != "1" || ${@[1,(i)(-|--)]} == *-(O|A|D)\ * ]]; then
            builtin compadd "$@"
            return $?
        fi
        typeset -a __hits __dscr __tmp
        setopt localoptions extendedglob
        local -a __flags
        __flags=(${@[1,(i)(-|--)]})
        local __d_idx=${__flags[(I)-[a-zA-Z]#d]}
        if (( __d_idx )); then
            __tmp=${@[$[__d_idx+1]]}
            if [[ $__tmp == \(* ]]; then
                eval "__dscr=$__tmp"
            else
                __dscr=( "${(@P)__tmp}" )
            fi
        fi
        builtin compadd -A __hits -D __dscr "$@"
        setopt localoptions norcexpandparam extendedglob
        typeset -A apre hpre hsuf asuf
        zparseopts -E -a extra_args - f=dirsuf P:=apre p:=hpre S:=asuf s:=hsuf a k q Q e n U l 1 2 C
        integer dirsuf=${#dirsuf}
        [[ -n $__hits ]] || return 0
        local __hint_prefix="${(v)apre}${(v)hpre}"
        local __replaced_prefix="$PREFIX"
        if [[ -n $__hint_prefix && $PREFIX == "${__hint_prefix}"* ]]; then
            __replaced_prefix="${PREFIX#$__hint_prefix}"
        fi
        local LC_ALL=C
        local __span_start=$(( ${#__neowarp_comp_line} - ${#__replaced_prefix} ))
        local __span_len=${#__replaced_prefix}
        if (( __neowarp_comp_span_start < 0 )); then
            __neowarp_comp_span_start=$__span_start
            __neowarp_comp_span_len=$__span_len
        fi
        local asuf_str="${(v)asuf}" dsuf dscr match kind key i
        for i in {1..$#__hits}; do
            if (( ${#__neowarp_comp_items} >= 100 )); then
                break
            fi
            (( dirsuf )) && [[ -d ${~__hint_prefix}$__hits[$i] ]] && dsuf=/ || dsuf=
            (( $#__dscr >= $i )) && dscr="${${__dscr[$i]}##$__hits[$i] #}" || dscr=""
            match="$__hits[$i]$dsuf$asuf_str"
            match="${match//$'\t'/ }"
            match="${match//$'\r'/}"
            match="${match//$'\n'/ }"
            dscr="${dscr//$'\t'/ }"
            dscr="${dscr//$'\r'/}"
            dscr="${dscr//$'\n'/ }"
            key="${match}"$'\x1f'"${dscr}"
            if (( ${+__neowarp_comp_seen[$key]} )); then
                continue
            fi
            __neowarp_comp_seen[$key]=1
            kind="sh"
            if [[ "$dsuf" == "/" ]]; then
                kind="dir"
            elif [[ "$match" == -* ]]; then
                kind="flag"
            fi
            __neowarp_comp_items+=("C"$'\t'"${match}"$'\t'"${match}"$'\t'"${dscr}"$'\t'"${kind}")
        done
    }
    __neowarp_main_completer() {
        (( ${+functions[_generic]} )) || return 0
        compstate[list_max]=-1
        COLUMNS=500 _generic
    }
    zle -C __neowarp_comp_widget list-choices __neowarp_main_completer 2>/dev/null || true
    zstyle ':completion:zle-line-init:*' list-grouped false 2>/dev/null || true
    zstyle ':completion:zle-line-init:*' insert-tab false 2>/dev/null || true
    zstyle ':completion:zle-line-init:*' verbose yes 2>/dev/null || true
    zstyle ':completion:zle-line-init:*' list-separator '' 2>/dev/null || true
    __neowarp_comp_hooks_installed=1
}

__neowarp_handle_comp() {
    local req_id="$1"
    local b64_line="$2"
    local line="" payload="" b64="" item=""
    line="$(__neowarp_decode_b64 "$b64_line")"
    typeset -ga __neowarp_comp_items=()
    typeset -gA __neowarp_comp_seen=()
    typeset -g __neowarp_comp_line="$line"
    typeset -g __neowarp_comp_span_start=-1
    typeset -g __neowarp_comp_span_len=0
    if [[ -n "${line//[[:space:]]/}" ]] && (( $+functions[_generic] )); then
        __neowarp_install_comp_hooks
        local saved_prompt="${PROMPT:-}" saved_ps1="${PS1:-}"
        PROMPT=""
        PS1=""
        __neowarp_comp_override=1
        BUFFER="$line"
        CURSOR=${#BUFFER}
        zle __neowarp_comp_widget 2>/dev/null || true
        __neowarp_comp_override=0
        BUFFER=""
        CURSOR=0
        PROMPT="$saved_prompt"
        PS1="$saved_ps1"
        printf '\r\033[2K' >/dev/tty
    fi
    payload="ID=${req_id}"$'\t'"START=${__neowarp_comp_span_start}"$'\t'"LEN=${__neowarp_comp_span_len}"$'\n'
    for item in "${__neowarp_comp_items[@]}"; do
        payload+="${item}"$'\n'
    done
    if command -p -v base64 >/dev/null 2>&1; then
        b64="$(printf '%s' "$payload" | command -p base64 2>/dev/null)" || return 0
    else
        b64="$(printf '%s' "$payload" | command base64 2>/dev/null)" || return 0
    fi
    b64="${b64//$'\r'/}"
    b64="${b64//$'\n'/}"
    if [[ -n "$b64" ]]; then
        printf '\033]1337;NeoWarpComp=%s\007' "$b64" >/dev/tty
    fi
}

__neowarp_save_shell_prompt() {
    if (( __neowarp_prompt_saved )); then
        return 0
    fi
    __neowarp_orig_prompt="${PROMPT:-}"
    __neowarp_orig_ps1="${PS1:-}"
    __neowarp_orig_rprompt="${RPROMPT:-}"
    __neowarp_orig_rps1="${RPS1:-}"
    __neowarp_orig_prompt2="${PROMPT2:-}"
    __neowarp_orig_ps2="${PS2:-}"
    __neowarp_orig_prompt_eol_mark="${PROMPT_EOL_MARK:-}"
    __neowarp_prompt_saved=1
}

__neowarp_enter_warp_mode() {
    __neowarp_save_shell_prompt
    export NEOWARP_INPUT_MODE="warp"
    __neowarp_teardown_external_prompts
    __neowarp_wrap_prompt
    __neowarp_install_comp_hooks
}

__neowarp_enter_shell_mode() {
    export NEOWARP_INPUT_MODE="shell"
    if (( __neowarp_fzf_tab_disabled )) && (( $+functions[enable-fzf-tab] )); then
        enable-fzf-tab 2>/dev/null || true
        __neowarp_fzf_tab_disabled=0
        __neowarp_comp_hooks_installed=0
    fi
    if (( __neowarp_prompt_saved )); then
        PROMPT="$__neowarp_orig_prompt"
        PS1="$__neowarp_orig_ps1"
        RPROMPT="$__neowarp_orig_rprompt"
        RPS1="$__neowarp_orig_rps1"
        PROMPT2="$__neowarp_orig_prompt2"
        PS2="$__neowarp_orig_ps2"
        PROMPT_EOL_MARK="$__neowarp_orig_prompt_eol_mark"
    fi
    if (( $+functions[prompt_powerlevel9k_setup] )); then
        prompt_powerlevel9k_setup 2>/dev/null || true
    fi
}

__neowarp_bind_zle_widgets() {
    if (( __neowarp_zle_widgets_bound )); then
        return 0
    fi
    if zle -A zle-line-init __neowarp_orig_zle_line_init 2>/dev/null; then
        __neowarp_has_orig_line_init=1
    fi
    zle -N zle-line-init __neowarp_zle_line_init 2>/dev/null || true
    if zle -A accept-line __neowarp_orig_accept_line 2>/dev/null; then
        __neowarp_has_orig_accept_line=1
    fi
    zle -N accept-line __neowarp_accept_line 2>/dev/null || true
    __neowarp_zle_widgets_bound=1
}

__neowarp_reload_integration() {
    if [[ -n "${__neowarp_script_path:-}" && -r "${__neowarp_script_path}" ]]; then
        __neowarp_reloading=1
        source "${__neowarp_script_path}"
        __neowarp_reloading=0
    fi
}

__neowarp_accept_line() {
    local raw="$BUFFER" trimmed="" rest="" req_id="" b64_line="" b64_branch="" b64_cmd="" branch="" cmd=""
    if [[ "$raw" == NW_COMP:* ]]; then
        rest="${raw#NW_COMP:}"
        req_id="${rest%%:*}"
        b64_line="${rest#*:}"
        __neowarp_enter_warp_mode
        __neowarp_handle_comp "$req_id" "$b64_line"
        BUFFER=""
        CURSOR=0
        printf '\r\033[2K\033[?25l' >/dev/tty
        zle .accept-line
        return 0
    fi
    trimmed="${raw#"${raw%%[![:space:]]*}"}"
    trimmed="${trimmed%"${trimmed##*[![:space:]]}"}"
    if [[ "$trimmed" == "NW_MODE:warp" ]]; then
        __neowarp_enter_warp_mode
        BUFFER=""
        CURSOR=0
        printf '\r\033[2K\033[?25l' >/dev/tty
        zle .accept-line
        return 0
    fi
    if [[ "$trimmed" == "NW_MODE:shell" ]]; then
        __neowarp_enter_shell_mode
        BUFFER=""
        CURSOR=0
        printf '\r\033[2K\033[?25h' >/dev/tty
        zle .accept-line
        return 0
    fi
    if [[ "$trimmed" == "NW_RELOAD" ]]; then
        __neowarp_reload_integration
        BUFFER=""
        CURSOR=0
        printf '\r\033[2K' >/dev/tty
        zle .accept-line
        return 0
    fi
    if [[ "$raw" == NW_V1:* ]]; then
        rest="${raw#NW_V1:}"
        b64_branch="${rest%%:*}"
        b64_cmd="${rest#*:}"
        branch="$(__neowarp_decode_b64 "$b64_branch")"
        cmd="$(__neowarp_decode_b64 "$b64_cmd")"
        __neowarp_enter_warp_mode
        if [[ -z "${cmd//[[:space:]]/}" ]]; then
            BUFFER=""
            CURSOR=0
            printf '\r\033[2K\033[?25l' >/dev/tty
            zle .accept-line
            return 0
        fi
        printf '\r\033[2K' >/dev/tty
        zle -I
        __neowarp_write_block_header "$cmd" "$branch"
        BUFFER="$cmd"
        CURSOR=${#BUFFER}
        if (( $+functions[_zsh_highlight] )); then
            _zsh_highlight 2>/dev/null || true
        fi
        zle .accept-line
        return 0
    fi
    if (( __neowarp_has_orig_accept_line )); then
        zle __neowarp_orig_accept_line "$@"
    else
        zle .accept-line "$@"
    fi
}

__neowarp_zle_line_init() {
    if [[ "${NEOWARP_INPUT_MODE:-}" != "warp" ]]; then
        if (( __neowarp_has_orig_line_init )); then
            zle __neowarp_orig_zle_line_init "$@"
        fi
        return 0
    fi
    local raw="" trimmed="" cmd="" branch="" rest="" b64_branch="" b64_cmd="" req_id="" b64_line=""
    while [[ "${NEOWARP_INPUT_MODE:-}" == "warp" ]]; do
        if ! IFS= read -r -s raw </dev/tty; then
            BUFFER=""
            zle send-break
            return 0
        fi
        raw="${raw%$'\r'}"
        if [[ "$raw" == NW_COMP:* ]]; then
            rest="${raw#NW_COMP:}"
            req_id="${rest%%:*}"
            b64_line="${rest#*:}"
            __neowarp_handle_comp "$req_id" "$b64_line"
            continue
        fi
        trimmed="${raw#"${raw%%[![:space:]]*}"}"
        trimmed="${trimmed%"${trimmed##*[![:space:]]}"}"
        if [[ "$trimmed" == "NW_MODE:shell" ]]; then
            __neowarp_enter_shell_mode
            printf '\033[?25h' >/dev/tty
            BUFFER=""
            zle .accept-line
            return 0
        fi
        if [[ "$trimmed" == "NW_MODE:warp" ]]; then
            __neowarp_enter_warp_mode
            printf '\033[?25l' >/dev/tty
            continue
        fi
        if [[ "$trimmed" == "NW_RELOAD" ]]; then
            __neowarp_reload_integration
            __neowarp_emit_env >/dev/tty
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

__neowarp_bind_zle_widgets
if [[ "${NEOWARP_INPUT_MODE:-}" == "warp" ]]; then
    __neowarp_enter_warp_mode
    printf '\033[?25l'
fi

if autoload -Uz add-zsh-hook 2>/dev/null; then
    add-zsh-hook precmd __neowarp_precmd
    add-zsh-hook preexec __neowarp_preexec
    add-zsh-hook chpwd __neowarp_chpwd
fi
