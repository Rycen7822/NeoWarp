# NeoWarp lightweight non-intrusive Fish shell integration (OSC 7 + OSC 133).

if set -q __neowarp_shell_integration_loaded
    return 0
end
set -g __neowarp_shell_integration_loaded 1
set -g __neowarp_cmd_executed 0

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

function __neowarp_on_prompt --on-event fish_prompt
    __neowarp_emit_osc7
end

function __neowarp_on_pwd --on-variable PWD
    __neowarp_emit_osc7
end

function __neowarp_on_preexec --on-event fish_preexec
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
