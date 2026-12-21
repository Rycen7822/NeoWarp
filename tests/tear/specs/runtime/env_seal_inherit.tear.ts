import { assert, choice, expect, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type EnvSealAct =
  | { op: "seal_direct"; mode: "d7_off" | "d7_on_local" | "d7_on_wsl" | "dup_wslenv_in_base" }
  | { op: "tab_manager_seal"; mode: "default_wsl_distro" | "reopen_after_d7_off" }
  | { op: "pty_merge_env"; mode: "plain" | "with_wslenv_extra" }
  | {
      op: "resolve_inherited";
      mode: "wsl_win_paths" | "wsl_npm_uv_secrets" | "wsl_existing_wslenv" | "local_from_wsl_live" | "wsl_clean" | "local_project_autodetect";
    };

interface EnvSealReply {
  ok: boolean;
  panicked?: boolean;
  panic?: string;
  error?: string;
  leakedKeys?: string[];
  missingKeys?: string[];
  cliPathAbs?: boolean;
  mutatedBase?: boolean;
  doubleSlashFound?: boolean;
  duplicateKeys?: string[];
  wslenv?: string;
  detail?: string;
}

interface EnvSealSnap {
  secretLeaks: number;
  d7Violations: number;
  crossOsLeaks: number;
  wslenvViolations: number;
}

interface EnvSealState {
  sealDirectChecked: number;
  tabMgrChecked: number;
  ptyMergeChecked: number;
  inheritChecked: number;
}

const envSealHost = createGoHost<EnvSealAct, EnvSealReply, EnvSealSnap>("env_seal_inherit");

export default test<EnvSealAct, EnvSealState, { sealer: typeof envSealHost }>({
  id: "env-seal-merge-inherit",
  description:
    "Concurrent verification of SealTerminalEnv D7 gate & secret scrubbing, TabManager local & named/default WSL sealing, " +
    "mergeTerminalEnv PTY host scrubbing & WSLENV preservation, and ResolveInheritedEnv cross-OS isolation",
  maxSteps: 16,
  concurrency: 3,
  bug: "env-seal-plant-bug",
  hosts: { sealer: envSealHost },
  state: () => ({
    sealDirectChecked: 0,
    tabMgrChecked: 0,
    ptyMergeChecked: 0,
    inheritChecked: 0,
  }),
  choices(): Choice<EnvSealAct>[] {
    return [
      choice<EnvSealAct>({ op: "seal_direct", mode: "d7_off" }, 5),
      choice<EnvSealAct>({ op: "seal_direct", mode: "d7_on_local" }, 4),
      choice<EnvSealAct>({ op: "seal_direct", mode: "d7_on_wsl" }, 4),
      choice<EnvSealAct>({ op: "seal_direct", mode: "dup_wslenv_in_base" }, 2),
      choice<EnvSealAct>({ op: "tab_manager_seal", mode: "default_wsl_distro" }, 3),
      choice<EnvSealAct>({ op: "tab_manager_seal", mode: "reopen_after_d7_off" }, 4),
      choice<EnvSealAct>({ op: "pty_merge_env", mode: "plain" }, 1),
      choice<EnvSealAct>({ op: "pty_merge_env", mode: "with_wslenv_extra" }, 1),
      choice<EnvSealAct>({ op: "resolve_inherited", mode: "wsl_clean" }, 4),
      choice<EnvSealAct>({ op: "resolve_inherited", mode: "local_project_autodetect" }, 4),
      choice<EnvSealAct>({ op: "resolve_inherited", mode: "wsl_win_paths" }, 3),
      choice<EnvSealAct>({ op: "resolve_inherited", mode: "wsl_npm_uv_secrets" }, 3),
      choice<EnvSealAct>({ op: "resolve_inherited", mode: "wsl_existing_wslenv" }, 3),
      choice<EnvSealAct>({ op: "resolve_inherited", mode: "local_from_wsl_live" }, 3),
    ];
  },
  act(w, a) {
    w.hosts.sealer.send(a);
  },
  reply(w, sent, raw) {
    const a = sent.action;
    const r = raw as EnvSealReply;
    assert(!r.panicked, "env-seal-no-panic", `panic in ${a.op}: ${r.panic}`);

    if (a.op === "seal_direct") {
      w.state.sealDirectChecked++;
      assert(!r.mutatedBase, "env-seal-no-base-mutation", "SealTerminalEnv mutated base slice");
      assert(!r.doubleSlashFound, "env-seal-single-slash-wslenv", `double slash in sealed WSLENV: ${r.wslenv}`);
      if (a.mode === "d7_off") {
        assert(
          (r.leakedKeys?.length ?? 0) === 0,
          "env-seal-d7-off-scrubs-secrets-and-context",
          `leaked under D7 off: ${JSON.stringify(r.leakedKeys)}`,
        );
      } else if (a.mode === "d7_on_local" || a.mode === "d7_on_wsl") {
        assert((r.leakedKeys?.length ?? 0) === 0, `env-seal-${a.mode}-no-secrets`, `secrets leaked: ${JSON.stringify(r.leakedKeys)}`);
        assert((r.missingKeys?.length ?? 0) === 0, `env-seal-${a.mode}-emits-context`, `missing: ${JSON.stringify(r.missingKeys)}`);
        assert(r.cliPathAbs === true, `env-seal-${a.mode}-cli-path-abs`, "NEOWARP_CLI_PATH is not absolute");
      } else if (a.mode === "dup_wslenv_in_base") {
        assert(
          (r.duplicateKeys?.length ?? 0) === 0 && (r.missingKeys?.length ?? 0) === 0,
          "env-seal-dedup-base-wslenv",
          `dup/lost WSLENV in SealTerminalEnv: dups=${JSON.stringify(r.duplicateKeys)} missing=${JSON.stringify(r.missingKeys)}`,
        );
      }
    }

    if (a.op === "tab_manager_seal") {
      w.state.tabMgrChecked++;
      if (a.mode === "default_wsl_distro") {
        assert(
          r.ok && (r.missingKeys?.length ?? 0) === 0,
          "env-seal-default-wsl-distro-propagates-wslenv",
          `default WSL distro missing WSLENV propagation: missing=${JSON.stringify(r.missingKeys)} wslenv=${r.wslenv}`,
        );
      } else if (a.mode === "reopen_after_d7_off") {
        assert(
          r.ok && (r.leakedKeys?.length ?? 0) === 0,
          "env-seal-reopen-d7-off-strips-stale",
          `stale self-control vars leaked after D7 off: ${JSON.stringify(r.leakedKeys)}`,
        );
      }
    }

    if (a.op === "pty_merge_env") {
      w.state.ptyMergeChecked++;
      assert(!r.error, `env-pty-merge-${a.mode}-no-err`, `pty_merge_env error: ${r.error}`);
      assert((r.leakedKeys?.length ?? 0) === 0, `env-pty-merge-${a.mode}-no-secret-leak`, `host secrets leaked: ${JSON.stringify(r.leakedKeys)}`);
      assert(
        (r.missingKeys?.length ?? 0) === 0,
        `env-pty-merge-${a.mode}-preserves-host-wslenv-and-sealed`,
        `mergeTerminalEnv dropped expected env/WSLENV: missing=${JSON.stringify(r.missingKeys)} wslenv=${r.wslenv}`,
      );
    }

    if (a.op === "resolve_inherited") {
      w.state.inheritChecked++;
      if (a.mode === "wsl_win_paths") {
        assert(
          r.ok && (r.leakedKeys?.length ?? 0) === 0,
          "env-inherit-wsl-blocks-win-paths-and-tab-local",
          `Windows paths or tab-local vars leaked into WSL: ${JSON.stringify(r.leakedKeys)}`,
        );
      } else if (a.mode === "wsl_npm_uv_secrets") {
        assert(
          r.ok && (r.leakedKeys?.length ?? 0) === 0,
          "env-inherit-blocks-npm-uv-auth-tokens",
          `NPM_CONFIG_*/UV_* auth tokens leaked across tabs: ${JSON.stringify(r.leakedKeys)}`,
        );
      } else if (a.mode === "wsl_existing_wslenv") {
        assert(
          r.ok && (r.duplicateKeys?.length ?? 0) === 0 && !r.doubleSlashFound,
          "env-inherit-wsl-wslenv-no-dup",
          `resolveInheritedWSLEnv produced duplicate WSLENV: dups=${JSON.stringify(r.duplicateKeys)} wslenv=${r.wslenv}`,
        );
      } else if (a.mode === "local_from_wsl_live") {
        assert(
          r.ok && (r.leakedKeys?.length ?? 0) === 0,
          "env-inherit-local-blocks-wsl-posix-paths",
          `WSL POSIX paths or tab-local vars leaked into local Windows tab: ${JSON.stringify(r.leakedKeys)}`,
        );
      } else if (a.mode === "wsl_clean") {
        assert(
          r.ok && (r.leakedKeys?.length ?? 0) === 0,
          "env-inherit-wsl-clean-isolation",
          `WSL clean inherit failed: leaked=${JSON.stringify(r.leakedKeys)}`,
        );
      } else if (a.mode === "local_project_autodetect") {
        assert(
          r.ok && (r.leakedKeys?.length ?? 0) === 0,
          "env-inherit-local-autodetect-clean",
          `local autodetect failed: leaked=${JSON.stringify(r.leakedKeys)} detail=${r.detail}`,
        );
      }
    }
  },
  cover: {
    "seal-direct": 25,
    "tab-mgr": 20,
    "pty-merge": 10,
    "inherit": 25,
  },
  check(w) {
    const s = w.snapshots.sealer;
    expect(s.secretLeaks, "env-seal-zero-secret-leaks").toEqual(0);
    expect(s.d7Violations, "env-seal-zero-d7-violations").toEqual(0);
    expect(s.crossOsLeaks, "env-seal-zero-cross-os-leaks").toEqual(0);
    expect(s.wslenvViolations, "env-seal-zero-wslenv-violations").toEqual(0);

    if (w.state.sealDirectChecked > 0) w.collect("seal-direct");
    if (w.state.tabMgrChecked > 0) w.collect("tab-mgr");
    if (w.state.ptyMergeChecked > 0) w.collect("pty-merge");
    if (w.state.inheritChecked > 0) w.collect("inherit");
  },
});
