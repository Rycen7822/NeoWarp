import { assert, choice, expect, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type Act =
  | { op: "launch_fast_or_verify" }
  | { op: "tamper_size"; file: "exe" | "vt" | "conpty" }
  | { op: "tamper_mtime_only"; file: "exe" | "vt" | "conpty" }
  | { op: "tamper_content_new_mtime"; file: "vt" | "conpty" }
  | { op: "replace_conpty_with_dir" }
  | { op: "swap_filename_same_stat" }
  | { op: "corrupt_stamp"; kind: "truncated" | "garbage" | "wrong_ver" | "zero_mtime" }
  | { op: "restore_valid"; ver: "1.0.0" | "1.0.1"; conptyMode: "hashed" | "unhashed" | "omitted" };

interface Reply {
  ok: boolean;
  panicked?: boolean;
  panic?: string;
  fastExitCode: number;
  fullExitCode: number;
  fastStderr?: string;
  fullStderr?: string;
  fastStdoutVer?: string;
  stampExistedBefore: boolean;
  stampExistsAfter: boolean;
  stampValidJson: boolean;
  stampRewritten: boolean;
  wasTampered: boolean;
  wasConptyDir: boolean;
  wasFilenameSwap: boolean;
  wasStampCorrupt: boolean;
}

interface Snap {
  activeVer: string;
  conptyMode: string;
  tampered: boolean;
  stampExists: boolean;
  launchCount: number;
  fastHitCount: number;
}

interface State {
  sawFastHit: boolean;
  sawTamperReject: boolean;
  sawCorruptRecover: boolean;
}

const shimHost = createGoHost<Act, Reply, Snap>("shim_fast_verify");

export default test<Act, State, { shim: typeof shimHost }>({
  id: "shim-resolve-fast-or-verify",
  description:
    "Differential verification of cmd/neowarp-shim ResolveFastOrVerify vs ResolveAndVerify (--shim-info) " +
    "under fast-verify stamp hits, size/mtime/content tampering, filename swaps, ConPTY dir traps, and corrupt stamp recovery",
  bug: "shim_accept_tampered",
  maxSteps: 14,
  concurrency: 2,
  hosts: { shim: shimHost },
  state: () => ({ sawFastHit: false, sawTamperReject: false, sawCorruptRecover: false }),
  choices(w): Choice<Act>[] {
    const s = w.snapshots.shim;
    const out: Choice<Act>[] = [
      choice<Act>({ op: "launch_fast_or_verify" }, 6),
      choice<Act>({ op: "tamper_mtime_only", file: "exe" }, 2),
      choice<Act>({ op: "tamper_mtime_only", file: "vt" }, 2),
      choice<Act>({ op: "tamper_size", file: "exe" }, 2),
      choice<Act>({ op: "tamper_size", file: "vt" }, 2),
      choice<Act>({ op: "tamper_size", file: "conpty" }, 1),
      choice<Act>({ op: "tamper_content_new_mtime", file: "vt" }, 2),
      choice<Act>({ op: "tamper_content_new_mtime", file: "conpty" }, 1),
      choice<Act>({ op: "corrupt_stamp", kind: "truncated" }, 2),
      choice<Act>({ op: "corrupt_stamp", kind: "garbage" }, 1),
      choice<Act>({ op: "corrupt_stamp", kind: "wrong_ver" }, 1),
      choice<Act>({ op: "corrupt_stamp", kind: "zero_mtime" }, 1),
      choice<Act>({ op: "replace_conpty_with_dir" }, 2),
      choice<Act>({ op: "swap_filename_same_stat" }, 2),
      choice<Act>({ op: "restore_valid", ver: "1.0.0", conptyMode: "hashed" }, 2),
      choice<Act>({ op: "restore_valid", ver: "1.0.1", conptyMode: "unhashed" }, 2),
      choice<Act>({ op: "restore_valid", ver: "1.0.0", conptyMode: "omitted" }, 1),
    ];
    if (s.tampered) {
      out.push(choice<Act>({ op: "restore_valid", ver: "1.0.0", conptyMode: "hashed" }, 4));
    }
    return out;
  },
  act(w, a) {
    w.hosts.shim.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as Reply;
    assert(!r.panicked, "shim-no-panic", `${sent.action.op} panicked: ${r.panic ?? ""}`);
    assert(r.ok, "shim-op-ok", `${sent.action.op} failed: ${r.fastStderr ?? ""}`);

    if (sent.action.op === "launch_fast_or_verify") {
      if (r.wasTampered) {
        assert(
          r.fastExitCode !== 0,
          "tampered-payload-rejected",
          `ResolveFastOrVerify accepted tampered payload: fast=${r.fastExitCode} full=${r.fullExitCode} err=${r.fastStderr}`,
        );
        w.state.sawTamperReject = true;
      }
      expect(r.fastExitCode, "fast-matches-full-verify-oracle").toEqual(r.fullExitCode);
      if (r.fastExitCode === 0) {
        assert(r.stampExistsAfter && r.stampValidJson, "valid-stamp-after-success", "stamp missing or invalid after launch");
        if (r.stampExistedBefore && !r.stampRewritten && !r.wasStampCorrupt) {
          w.state.sawFastHit = true;
        }
        if (r.wasStampCorrupt) {
          assert(r.stampRewritten, "corrupt-stamp-repaired", "corrupt stamp was not rewritten");
          w.state.sawCorruptRecover = true;
        }
      }
    }
  },
  cover: {
    "fast-hit-seen": 10,
    "tamper-reject-seen": 15,
    "corrupt-recover-seen": 5,
  },
  check(w) {
    if (w.state.sawFastHit) w.collect("fast-hit-seen");
    if (w.state.sawTamperReject) w.collect("tamper-reject-seen");
    if (w.state.sawCorruptRecover) w.collect("corrupt-recover-seen");
  },
});
