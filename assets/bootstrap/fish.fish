if set -q __neowarp_shell_integration_loaded; and not set -q __neowarp_reloading
    return 0
end
set -l __nw_first 0
if not set -q __neowarp_shell_integration_loaded
    set __nw_first 1
end
set -g __neowarp_shell_integration_loaded 1
set -g __neowarp_script_ver '__NEOWARP_SCRIPT_VER__'
set -l __nw_src (status filename 2>/dev/null)
if test -n "$__nw_src" -a -r "$__nw_src"
    set -g __neowarp_script_path "$__nw_src"
end
if test "$__nw_first" = "1"
    set -g __neowarp_cmd_executed 0
end
set -g __neowarp_env_last_key ""
set -g __neowarp_env_last_b64 ""

if set -q hostname
    set -g __neowarp_host "$hostname"
else
    set -g __neowarp_host (command hostname 2>/dev/null; or echo localhost)
end

function __neowarp_urlencode_path --argument-names p
    if test -z "$p"
        printf '/'
        return
    end
    if not string match -q '/*' -- "$p"
        set p "/$p"
    end
    if string escape --style=url -- / >/dev/null 2>&1
        set -l enc (string escape --style=url -- "$p")
        string replace -ai '%2f' '/' -- "$enc"
    else
        set -l enc (string replace -a '%' '%25' -- "$p")
        set enc (string replace -a ' ' '%20' -- "$enc")
        set enc (string replace -a '#' '%23' -- "$enc")
        set enc (string replace -a '?' '%3F' -- "$enc")
        printf '%s' "$enc"
    end
end

function __neowarp_emit_osc7
    set -l encoded (__neowarp_urlencode_path "$PWD")
    printf '\033]7;file://%s%s\007' "$__neowarp_host" "$encoded"
end

function __neowarp_fast_git_branch
    set -l d "$PWD"
    set -l head ""
    while test -n "$d"
        if test -f "$d/.git/HEAD"
            set head "$d/.git/HEAD"
            break
        else if test -f "$d/.git"
            set -l gd (head -n 1 "$d/.git" 2>/dev/null)
            if string match -q 'gitdir: *' -- "$gd"
                set gd (string replace 'gitdir: ' '' -- "$gd")
                if not string match -q '/*' -- "$gd"
                    set gd "$d/$gd"
                end
                if test -f "$gd/HEAD"
                    set head "$gd/HEAD"
                    break
                end
            end
        end
        if test "$d" = "/"
            break
        end
        set d (string replace -r '/[^/]+$' '' -- "$d")
        if test -z "$d"
            set d "/"
        end
    end
    if test -z "$head"
        return
    end
    set -l ref (head -n 1 "$head" 2>/dev/null)
    if string match -q 'ref: refs/heads/*' -- "$ref"
        string replace 'ref: refs/heads/' '' -- "$ref"
    else if test -n "$ref"
        string sub -l 7 -- "$ref"
    end
end

function __neowarp_emit_env
    set -l lines "NEOWARP_SHELL=fish"
    if set -q __neowarp_script_ver; and test -n "$__neowarp_script_ver"
        set lines $lines "NEOWARP_SHELL_INTEGRATION_VER=$__neowarp_script_ver"
    end
    if set -q HOME; and test -n "$HOME"
        set lines $lines "HOME=$HOME"
    end
    set -l branch (__neowarp_fast_git_branch)
    if test -n "$branch"
        set lines $lines "NEOWARP_GIT_BRANCH=$branch"
    end
    for k in CONDA_DEFAULT_ENV CONDA_PREFIX CONDA_SHLVL CONDA_PROMPT_MODIFIER \
        VIRTUAL_ENV UV_PROJECT_ENVIRONMENT UV_PYTHON NVM_BIN NVM_DIR NODE_ENV \
        NPM_CONFIG_PREFIX NPM_CONFIG_CACHE PNPM_HOME FNM_MULTISHELL_PATH \
        VOLTA_HOME PYENV_VERSION GOROOT GOPATH RUSTUP_TOOLCHAIN
        if set -q $k
            set -l v (string join ':' -- $$k)
            if test -n "$v"
                set v (string replace -ar '[\r\n]+' ' ' -- "$v")
                set lines $lines "$k=$v"
            end
        end
    end
    set -l key (string join \x1e -- $lines)
    if test "$key" = "$__neowarp_env_last_key"
        return
    end
    if test (count $lines) -gt 0
        set -l raw (printf '%s\n' $lines | command base64 2>/dev/null)
        set -l b64 (string join '' -- $raw)
        set b64 (string replace -ar '[\r\n]+' '' -- "$b64")
        set -g __neowarp_env_last_key "$key"
        set -g __neowarp_env_last_b64 "$b64"
        if test -n "$__neowarp_env_last_b64"
            printf '\033]1337;NeoWarpEnv=%s\007' "$__neowarp_env_last_b64"
        end
    else
        set -g __neowarp_env_last_key ""
        set -g __neowarp_env_last_b64 ""
        printf '\033]1337;NeoWarpEnv=\007'
    end
end

function __neowarp_on_prompt --on-event fish_prompt
    __neowarp_emit_osc7
    __neowarp_emit_env
end

function __neowarp_on_pwd --on-variable PWD
    __neowarp_emit_osc7
end

function __neowarp_on_preexec --on-event fish_preexec
    set -l cmd ""
    if set -q argv[1]
        set cmd (string trim -- "$argv[1]")
    end
    if test "$cmd" = "NW_MODE:warp"; or test "$cmd" = "NW_MODE:shell"; or test "$cmd" = "NW_RELOAD"
        return
    end
    set -g __neowarp_cmd_executed 1
    if test "$NEOWARP_INPUT_MODE" = "warp"
        printf '\033[?25h'
    end
    printf '\033]133;C\007'
end

function __neowarp_on_postexec --on-event fish_postexec
    set -l exit_code $status
    if test "$__neowarp_cmd_executed" = "1"
        printf '\033]133;D;%d\007' "$exit_code"
        set -g __neowarp_cmd_executed 0
    end
end

function __neowarp_set_status --argument-names code
    return $code
end

function __neowarp_enter_warp_mode
    set -gx NEOWARP_INPUT_MODE warp
end

function __neowarp_enter_shell_mode
    set -gx NEOWARP_INPUT_MODE shell
end

function NW_MODE:warp
    set -l last_status $status
    __neowarp_enter_warp_mode
    printf '\033[1A\033[2K\r\033[?25l'
    return $last_status
end

function NW_MODE:shell
    set -l last_status $status
    __neowarp_enter_shell_mode
    printf '\033[1A\033[2K\r\033[?25h'
    return $last_status
end

function NW_RELOAD
    set -l last_status $status
    if set -q __neowarp_script_path; and test -r "$__neowarp_script_path"
        set -g __neowarp_reloading 1
        source "$__neowarp_script_path"
        set -e __neowarp_reloading
    end
    printf '\033[1A\033[2K\r'
    return $last_status
end

if functions -q fish_prompt; and not functions -q __neowarp_original_fish_prompt
    functions -c fish_prompt __neowarp_original_fish_prompt
    function fish_prompt
        set -l last_status $status
        if test "$NEOWARP_INPUT_MODE" = "warp"
            printf '\033[?25l\033]133;A\007\033]133;B\007'
            return
        end
        printf '\033]133;A\007'
        __neowarp_set_status $last_status
        __neowarp_original_fish_prompt
        printf '\033]133;B\007'
    end
end

if functions -q fish_right_prompt; and not functions -q __neowarp_original_fish_right_prompt
    functions -c fish_right_prompt __neowarp_original_fish_right_prompt
    function fish_right_prompt
        set -l last_status $status
        if test "$NEOWARP_INPUT_MODE" = "warp"
            return
        end
        __neowarp_set_status $last_status
        __neowarp_original_fish_right_prompt
    end
end

if test "$NEOWARP_INPUT_MODE" = "warp"
    printf '\033[?25l'
end
