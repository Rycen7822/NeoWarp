import { assert, choice, expect, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type WarpCompAct =
  | { op: "tokenize_cases"; mode: "adversarial_batch" | "quoted_env_assign" }
  | {
      op: "native_comp";
      mode: "stale_then_valid" | "empty_fallback" | "rapid_type_stale_and_filter" | "mid_utf8_offset" | "quoted_native_lcp";
    }
  | { op: "native_timeout" }
  | { op: "neowarp_spaces_lcp" }
  | {
      op: "env_switcher_conda";
      mode: "select_ml" | "select_space" | "select_metachar" | "select_pwsh_quote" | "check_root_not_listed";
    }
  | { op: "env_switcher_node"; mode: "local_nvm" | "wsl_nvm" | "active_fnm_with_nvm_dir" | "active_volta_with_nvm_dir" };

interface WarpCompReply {
  ok: boolean;
  panicked?: boolean;
  panic?: string;
  error?: string;
  detail?: string;
  editorText?: string;
  utf8Valid?: boolean;
  compOpen?: boolean;
  compSource?: string;
  writtenCmd?: string;
  orderedItems?: string[];
  semanticOk?: boolean;
  spanInvariant?: boolean;
  doubleQuoted?: boolean;
  unquotedSpaces?: boolean;
  managerChosen?: string;
}

interface WarpCompSnap {
  tokViolations: number;
  utf8Corrupt: number;
  staleAccepted: number;
}

interface WarpCompState {
  tokChecked: number;
  nativeChecked: number;
  timeoutChecked: number;
  condaChecked: number;
  nodeChecked: number;
}

const warpCompHost = createGoHost<WarpCompAct, WarpCompReply, WarpCompSnap>("warp_input_completion");

export const warpInputCompletionModelTest = test<WarpCompAct, WarpCompState, { warp: typeof warpCompHost }>({
  id: "warp-highlight-completion-env-switcher",
  description:
    "Verify WarpCommand tokenizer invariants, native-first completion reqID/timeout/UTF-8/LCP, and Conda/Node env switchers",
  maxSteps: 12,
  concurrency: 2,
  bug: "warp-comp-plant-bug",
  hosts: { warp: warpCompHost },
  state: () => ({
    tokChecked: 0,
    nativeChecked: 0,
    timeoutChecked: 0,
    condaChecked: 0,
    nodeChecked: 0,
  }),
  choices(w): Choice<WarpCompAct>[] {
    const out: Choice<WarpCompAct>[] = [
      choice<WarpCompAct>({ op: "tokenize_cases", mode: "adversarial_batch" }, 10),
      choice<WarpCompAct>({ op: "tokenize_cases", mode: "quoted_env_assign" }, 6),
      choice<WarpCompAct>({ op: "native_comp", mode: "stale_then_valid" }, 10),
      choice<WarpCompAct>({ op: "native_comp", mode: "empty_fallback" }, 8),
      choice<WarpCompAct>({ op: "native_comp", mode: "rapid_type_stale_and_filter" }, 10),
      choice<WarpCompAct>({ op: "native_comp", mode: "mid_utf8_offset" }, 8),
      choice<WarpCompAct>({ op: "native_comp", mode: "quoted_native_lcp" }, 8),
      choice<WarpCompAct>({ op: "neowarp_spaces_lcp" }, 8),
      choice<WarpCompAct>({ op: "env_switcher_conda", mode: "select_ml" }, 6),
      choice<WarpCompAct>({ op: "env_switcher_conda", mode: "select_space" }, 6),
      choice<WarpCompAct>({ op: "env_switcher_conda", mode: "select_metachar" }, 6),
      choice<WarpCompAct>({ op: "env_switcher_conda", mode: "select_pwsh_quote" }, 5),
      choice<WarpCompAct>({ op: "env_switcher_conda", mode: "check_root_not_listed" }, 5),
      choice<WarpCompAct>({ op: "env_switcher_node", mode: "local_nvm" }, 6),
      choice<WarpCompAct>({ op: "env_switcher_node", mode: "wsl_nvm" }, 6),
      choice<WarpCompAct>({ op: "env_switcher_node", mode: "active_fnm_with_nvm_dir" }, 6),
      choice<WarpCompAct>({ op: "env_switcher_node", mode: "active_volta_with_nvm_dir" }, 6),
    ];
    if (w.state.timeoutChecked === 0) {
      out.push(choice<WarpCompAct>({ op: "native_timeout" }, 1));
    }
    return out;
  },
  act(w, a) {
    w.hosts.warp.send(a);
  },
  reply(w, sent, raw) {
    const a = sent.action;
    const r = raw as WarpCompReply;
    assert(!r.panicked, "warp-comp-no-panic", `panic in ${a.op}: ${r.panic}`);

    if (a.op === "tokenize_cases") {
      w.state.tokChecked++;
      assert(r.spanInvariant === true, `warp-tok-spans-${a.mode}`, `tokenizer span invariant violated: ${r.error}`);
      if (a.mode === "quoted_env_assign") {
        assert(r.semanticOk === true, "warp-tok-quoted-env-assign-cmd", `quoted env assign mis-tokenized: ${r.detail}`);
      }
    }

    if (a.op === "native_comp") {
      w.state.nativeChecked++;
      if (a.mode === "stale_then_valid") {
        assert(r.ok && r.compSource === "zsh", "warp-native-stale-drop-and-valid-accept", `stale/valid failed: ${r.detail}`);
      } else if (a.mode === "empty_fallback") {
        assert(r.ok && r.compSource === "neowarp", "warp-native-empty-fallback", `empty fallback failed: ${r.detail}`);
      } else if (a.mode === "rapid_type_stale_and_filter") {
        assert(r.ok && r.utf8Valid === true, "warp-native-rapid-type-filter", `rapid type/filter failed: ${r.detail}`);
      } else if (a.mode === "mid_utf8_offset") {
        assert(r.ok && r.utf8Valid === true, "warp-native-mid-utf8-safe", `mid-UTF8 offset failed: ${r.detail}`);
      } else if (a.mode === "quoted_native_lcp") {
        assert(r.ok && !r.doubleQuoted, "warp-native-quoted-lcp-no-double-quote", `quoted LCP failed: ${r.editorText}`);
      }
    }

    if (a.op === "native_timeout") {
      w.state.timeoutChecked++;
      assert(r.ok && r.compSource === "neowarp", "warp-native-450ms-timeout-fallback", `timeout fallback failed: ${r.detail}`);
    }

    if (a.op === "neowarp_spaces_lcp") {
      assert(r.ok && !r.unquotedSpaces, "warp-neowarp-spaces-lcp-quoted", `unquoted space LCP broke token: ${r.editorText}`);
    }

    if (a.op === "env_switcher_conda") {
      w.state.condaChecked++;
      if (a.mode === "select_ml") {
        assert(r.ok, "warp-conda-select-ml", `conda select_ml failed: cmd=${r.writtenCmd}`);
      } else if (a.mode === "select_space") {
        assert(r.ok, "warp-conda-select-space-quoted", `conda space quoting failed: cmd=${r.writtenCmd}`);
      } else if (a.mode === "select_metachar") {
        assert(r.ok, "warp-conda-metachar-escaped", `conda metachar quoting failed: cmd=${r.writtenCmd}`);
      } else if (a.mode === "select_pwsh_quote") {
        assert(r.ok, "warp-conda-pwsh-quote-escaped", `conda pwsh quote escaping failed: cmd=${r.writtenCmd}`);
      } else if (a.mode === "check_root_not_listed") {
        assert(r.ok, "warp-conda-root-dir-not-bogus-env", `conda root leaked: items=${JSON.stringify(r.orderedItems)}`);
      }
    }

    if (a.op === "env_switcher_node") {
      w.state.nodeChecked++;
      assert(r.semanticOk === true, `warp-node-semver-desc-${a.mode}`, `semver ordering wrong: ${JSON.stringify(r.orderedItems)}`);
      assert(r.ok, `warp-node-mgr-and-cmd-${a.mode}`, `node switcher mismatch: ${r.detail}`);
    }
  },
  cover: {
    "tok": 25,
    "native-comp": 25,
    "native-timeout": 5,
    "conda-switcher": 20,
    "node-switcher": 20,
  },
  check(w) {
    const s = w.snapshots.warp;
    expect(s.tokViolations, "warp-zero-tok-violations").toEqual(0);
    expect(s.utf8Corrupt, "warp-zero-utf8-corrupt").toEqual(0);
    expect(s.staleAccepted, "warp-zero-stale-accepted").toEqual(0);

    if (w.state.tokChecked > 0) w.collect("tok");
    if (w.state.nativeChecked > 0) w.collect("native-comp");
    if (w.state.timeoutChecked > 0) w.collect("native-timeout");
    if (w.state.condaChecked > 0) w.collect("conda-switcher");
    if (w.state.nodeChecked > 0) w.collect("node-switcher");
  },
});
