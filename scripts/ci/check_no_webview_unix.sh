#!/usr/bin/env bash
# Verifies a macOS or Linux NeoWarp binary (and optional runtime module list)
# links and embeds zero WebKit / WebKitGTK libraries.
set -euo pipefail

usage() {
  echo "Usage: $0 [--platform darwin|linux] [--modules-file <path>] <binary-path>" >&2
}

platform=""
modules_file=""
bin_path=""

while [[ $# -gt 0 ]]; do
  case "$1" in
    --platform)
      if [[ $# -lt 2 ]]; then
        echo "check_no_webview_unix: missing argument for --platform" >&2
        usage
        exit 1
      fi
      platform="$2"
      shift 2
      ;;
    --modules-file)
      if [[ $# -lt 2 ]]; then
        echo "check_no_webview_unix: missing argument for --modules-file" >&2
        usage
        exit 1
      fi
      modules_file="$2"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    -*)
      echo "check_no_webview_unix: unknown option: $1" >&2
      usage
      exit 1
      ;;
    *)
      if [[ -n "$bin_path" ]]; then
        echo "check_no_webview_unix: unexpected extra argument: $1" >&2
        usage
        exit 1
      fi
      bin_path="$1"
      shift
      ;;
  esac
done

if [[ -z "$bin_path" ]]; then
  echo "check_no_webview_unix: missing binary path" >&2
  usage
  exit 1
fi

if [[ ! -f "$bin_path" || ! -s "$bin_path" ]]; then
  echo "check_no_webview_unix: FAIL: binary missing or empty: $bin_path" >&2
  exit 1
fi

if [[ -z "$platform" ]]; then
  case "$(uname -s)" in
    Darwin) platform="darwin" ;;
    Linux) platform="linux" ;;
    *)
      echo "check_no_webview_unix: FAIL: unsupported host OS: $(uname -s)" >&2
      exit 1
      ;;
  esac
fi

violations=0
report_violation() {
  echo "  - $1" >&2
  violations=$((violations + 1))
}

scan_binary_strings() {
  local pattern="$1"
  local label="$2"
  local rc=0
  if LC_ALL=C grep -Eia -- "$pattern" "$bin_path" >/dev/null 2>&1; then
    report_violation "binary string scan matched forbidden ${label} pattern (${pattern})"
  else
    rc=$?
    if [[ "$rc" -gt 1 ]]; then
      report_violation "grep failed scanning ${bin_path} (exit ${rc})"
    fi
  fi
}

link_mode="dynamic"

case "$platform" in
  darwin)
    if ! command -v otool >/dev/null 2>&1; then
      echo "check_no_webview_unix: FAIL: otool not found on macOS" >&2
      exit 1
    fi
    otool_out=""
    if ! otool_out="$(otool -L "$bin_path" 2>&1)"; then
      echo "check_no_webview_unix: FAIL: otool -L failed on ${bin_path}:" >&2
      echo "$otool_out" >&2
      exit 1
    fi
    if printf '%s\n' "$otool_out" | LC_ALL=C grep -Ei 'WebKit\.framework|JavaScriptCore\.framework|WebCore\.framework' >/dev/null; then
      report_violation "otool -L linked forbidden WebKit framework"
      printf '%s\n' "$otool_out" | LC_ALL=C grep -Ei 'WebKit\.framework|JavaScriptCore\.framework|WebCore\.framework' >&2 || true
    fi
    scan_binary_strings 'WebKit\.framework' 'macOS WebKit'
    ;;

  linux)
    if ! command -v ldd >/dev/null 2>&1; then
      echo "check_no_webview_unix: FAIL: ldd not found on Linux" >&2
      exit 1
    fi
    ldd_out=""
    ldd_rc=0
    ldd_out="$(ldd "$bin_path" 2>&1)" || ldd_rc=$?
    if [[ "$ldd_rc" -eq 0 ]]; then
      if printf '%s\n' "$ldd_out" | LC_ALL=C grep -Ei 'libwebkit|webkit2gtk|libjavascriptcoregtk' >/dev/null; then
        report_violation "ldd linked forbidden WebKitGTK shared library"
        printf '%s\n' "$ldd_out" | LC_ALL=C grep -Ei 'libwebkit|webkit2gtk|libjavascriptcoregtk' >&2 || true
      fi
    elif printf '%s\n' "$ldd_out" | LC_ALL=C grep -Ei 'not a dynamic executable|statically linked' >/dev/null; then
      link_mode="static"
    else
      echo "check_no_webview_unix: FAIL: ldd failed on ${bin_path} (exit ${ldd_rc}):" >&2
      echo "$ldd_out" >&2
      exit 1
    fi
    # Match actual Linux WebKitGTK library/package names without false-matching
    # MyGo's benign unreferenced Go symtab symbol internal/linux.libWebKit.
    scan_binary_strings 'libwebkit2?gtk|webkit2gtk|libjavascriptcoregtk|libwebkit[0-9a-z._-]*\.so' 'Linux WebKitGTK'
    ;;

  *)
    echo "check_no_webview_unix: FAIL: invalid --platform '${platform}' (expected darwin or linux)" >&2
    exit 1
    ;;
esac

modules_status="skipped"
if [[ -n "$modules_file" ]]; then
  if [[ ! -f "$modules_file" ]]; then
    echo "check_no_webview_unix: FAIL: modules file not found: $modules_file" >&2
    exit 1
  fi
  modules_status="file"
  if LC_ALL=C grep -Ei 'WebKit\.framework|JavaScriptCore\.framework|libwebkit|webkit2gtk|libjavascriptcoregtk' "$modules_file" >/dev/null; then
    report_violation "runtime modules file referenced forbidden WebKit library"
    LC_ALL=C grep -Ein 'WebKit\.framework|JavaScriptCore\.framework|libwebkit|webkit2gtk|libjavascriptcoregtk' "$modules_file" >&2 || true
  fi
fi

if [[ "$violations" -gt 0 ]]; then
  echo "check_no_webview_unix: FAIL (${violations} violation(s)) for ${bin_path}" >&2
  exit 1
fi

echo "check_no_webview_unix: PASS (platform=${platform}, binary=$(basename "$bin_path"), link=${link_mode}, runtime=${modules_status})"
