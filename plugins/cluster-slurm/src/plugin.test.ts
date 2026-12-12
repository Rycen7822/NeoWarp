import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { PassThrough } from "node:stream";
import test from "node:test";
import {
  JSONRPC_VERSION,
  RPC_ERROR_CODES,
  RPC_METHODS,
  validatePluginManifest,
} from "./sdk.ts";
import { isSameModulePath } from "./index.ts";
import { ClusterSlurmPlugin } from "./plugin.ts";
import type { SlurmCommandExecutor, SlurmCommandRequest, SlurmCommandResponse, SlurmJobSpec } from "./slurm.ts";

class MockSlurmExecutor implements SlurmCommandExecutor {
  readonly calls: SlurmCommandRequest[] = [];
  sbatchCount = 0;
  failNextSbatch = false;
  squeueOut = "842109|RUNNING|gpu-node-01|2026-12-12T10:00:00|None\n";
  sacctOut = "842109|COMPLETED|0:0|gpu-node-01|2026-12-12T10:00:00|2026-12-12T10:15:00|None\n";

  async exec(req: SlurmCommandRequest): Promise<SlurmCommandResponse> {
    this.calls.push(req);
    const cmd = req.argv[0];
    if (cmd === "sbatch") {
      this.sbatchCount += 1;
      if (this.failNextSbatch) {
        this.failNextSbatch = false;
        return { exitCode: 1, stdout: "", stderr: "sbatch: rejected" };
      }
      return { exitCode: 0, stdout: "842109;gpu-cluster\n", stderr: "" };
    }
    if (cmd === "squeue") {
      return { exitCode: 0, stdout: this.squeueOut, stderr: "" };
    }
    if (cmd === "sacct") {
      return { exitCode: 0, stdout: this.sacctOut, stderr: "" };
    }
    if (cmd === "scancel") {
      return { exitCode: 0, stdout: "", stderr: "" };
    }
    return { exitCode: 1, stdout: "", stderr: `unexpected command: ${String(cmd)}` };
  }
}

function sendRpc(
  stream: PassThrough,
  id: number,
  method: string,
  params?: unknown,
): void {
  const frame =
    params === undefined
      ? { jsonrpc: JSONRPC_VERSION, id, method }
      : { jsonrpc: JSONRPC_VERSION, id, method, params };
  stream.write(`${JSON.stringify(frame)}\n`);
}

function sampleJobSpec(): SlurmJobSpec {
  return {
    jobId: "job-exp-99",
    operationId: "op-exp-99",
    fenceToken: 2,
    argv: ["python3", "eval.py", "--seed", "7"],
    cwd: "/scratch/exp",
    resources: {
      partition: "gpu-h100",
      nodes: 1,
      cpusPerTask: 4,
      memoryMb: 16384,
      gpus: 1,
      wallTimeSeconds: 3600,
    },
  };
}

test("neowarp-plugin.json satisfies @neowarp/plugin-sdk manifest contract", () => {
  const raw = readFileSync(new URL("../neowarp-plugin.json", import.meta.url), "utf8");
  const manifest = JSON.parse(raw) as unknown;
  const errors = validatePluginManifest(manifest);
  assert.deepEqual(errors, []);
});

test("ClusterSlurmPlugin lifecycle, idempotent submit, status, cancel, reconcile, and zero background tasks when deactivated", async () => {
  const hostToPlugin = new PassThrough();
  const pluginToHost = new PassThrough();
  const stderr = new PassThrough();
  const responses = new Map<number, { result?: unknown; error?: { code: number; message: string } }>();

  pluginToHost.on("data", (buf: Buffer) => {
    for (const line of buf.toString("utf8").split("\n")) {
      if (line.trim().length === 0) {
        continue;
      }
      const msg = JSON.parse(line) as { id?: number; result?: unknown; error?: { code: number; message: string } };
      if (typeof msg.id === "number") {
        responses.set(msg.id, msg);
      }
    }
  });

  const exec = new MockSlurmExecutor();
  const plugin = new ClusterSlurmPlugin({
    input: hostToPlugin,
    output: pluginToHost,
    logStream: stderr,
    executor: exec,
    now: () => "2026-12-12T10:30:00Z",
  });
  plugin.start();

  const waitResp = async (id: number) => {
    for (let i = 0; i < 40; i += 1) {
      const hit = responses.get(id);
      if (hit !== undefined) {
        return hit;
      }
      await new Promise((r) => setImmediate(r));
    }
    throw new Error(`timed out waiting for rpc response ${id}`);
  };

  // Initialize & activate.
  sendRpc(hostToPlugin, 1, RPC_METHODS.PLUGIN_INITIALIZE);
  assert.equal((await waitResp(1)).result !== undefined, true);
  sendRpc(hostToPlugin, 2, RPC_METHODS.PLUGIN_ACTIVATE);
  assert.deepEqual((await waitResp(2)).result, { state: "active", activeBackgroundTasks: 0 });

  // Submit twice with same operationId -> second call deduplicated without re-running sbatch.
  sendRpc(hostToPlugin, 3, RPC_METHODS.PLUGIN_INVOKE_COMMAND, {
    command: "cluster.slurm.submit",
    args: sampleJobSpec(),
  });
  const submit1 = (await waitResp(3)).result as { remoteJobId: string; deduplicated: boolean };
  assert.equal(submit1.remoteJobId, "842109");
  assert.equal(submit1.deduplicated, false);

  sendRpc(hostToPlugin, 4, RPC_METHODS.PLUGIN_INVOKE_COMMAND, {
    command: "cluster.slurm.submit",
    args: sampleJobSpec(),
  });
  const submit2 = (await waitResp(4)).result as { remoteJobId: string; deduplicated: boolean };
  assert.equal(submit2.remoteJobId, "842109");
  assert.equal(submit2.deduplicated, true);
  assert.equal(exec.sbatchCount, 1);

  // Poll status via squeue, then fallback to sacct.
  sendRpc(hostToPlugin, 5, RPC_METHODS.PLUGIN_INVOKE_COMMAND, {
    command: "cluster.slurm.status",
    args: { remoteJobId: "842109", jobId: "job-exp-99" },
  });
  const stLive = (await waitResp(5)).result as { state: string };
  assert.equal(stLive.state, "running");

  exec.squeueOut = "";
  sendRpc(hostToPlugin, 6, RPC_METHODS.PLUGIN_INVOKE_COMMAND, {
    command: "cluster.slurm.status",
    args: { remoteJobId: "842109", jobId: "job-exp-99" },
  });
  const stDone = (await waitResp(6)).result as { state: string; exitCode: number };
  assert.equal(stDone.state, "completed");
  assert.equal(stDone.exitCode, 0);

  // Stale fence cancel rejected; valid fence cancel succeeds.
  sendRpc(hostToPlugin, 7, RPC_METHODS.PLUGIN_INVOKE_COMMAND, {
    command: "cluster.slurm.cancel",
    args: { jobId: "job-exp-99", remoteJobId: "842109", fenceToken: 1 },
  });
  assert.equal((await waitResp(7)).error?.code, RPC_ERROR_CODES.STALE_FENCE);

  sendRpc(hostToPlugin, 8, RPC_METHODS.PLUGIN_INVOKE_COMMAND, {
    command: "cluster.slurm.cancel",
    args: { jobId: "job-exp-99", remoteJobId: "842109", fenceToken: 3 },
  });
  const cancelRes = (await waitResp(8)).result as { cancelled: boolean; state: string };
  assert.equal(cancelRes.cancelled, true);
  assert.equal(cancelRes.state, "cancelled");

  // Reconcile PID reuse false-positive prevention + ambiguous disconnect -> outcome_unknown.
  plugin.journal.upsert({
    jobId: "job-pid-check",
    operationId: "op-pid-check",
    fenceToken: 2,
    pid: 4242,
    processStartTime: 100001,
    state: "running",
  });
  plugin.journal.upsert({
    jobId: "job-ambiguous",
    operationId: "op-ambiguous",
    fenceToken: 2,
    pid: 5151,
    processStartTime: 200002,
    state: "running",
  });

  sendRpc(hostToPlugin, 9, RPC_METHODS.PLUGIN_INVOKE_COMMAND, {
    command: "cluster.slurm.reconcile",
    args: {
      remoteRecords: [
        {
          jobId: "job-pid-check",
          operationId: "op-pid-check",
          fenceToken: 2,
          pid: 4242,
          processStartTime: 999999,
          state: "running",
        },
        {
          jobId: "job-ambiguous",
          operationId: "op-ambiguous",
          fenceToken: 2,
          pid: 5151,
          processStartTime: 200002,
          state: "running",
        },
      ],
    },
  });
  const recRep = (await waitResp(9)).result as { hasConflicts: boolean };
  assert.equal(recRep.hasConflicts, true);
  assert.equal(plugin.journal.get("job-pid-check")?.state, "lost");
  assert.equal(plugin.journal.get("job-ambiguous")?.state, "running");

  sendRpc(hostToPlugin, 10, RPC_METHODS.PLUGIN_INVOKE_COMMAND, {
    command: "cluster.slurm.reconcile",
    args: { disconnectCause: "ssh tunnel EOF", markLostOnUnreachable: true },
  });
  const disc = (await waitResp(10)).result as {
    disposition: string;
    shouldBlindRetry: boolean;
    markedLostJobIds: string[];
  };
  assert.equal(disc.disposition, "outcome_unknown");
  assert.equal(disc.shouldBlindRetry, false);
  assert.deepEqual(disc.markedLostJobIds, ["job-ambiguous"]);
  assert.equal(plugin.journal.get("job-ambiguous")?.state, "lost");

  // Declarative Table view renders cleanly.
  sendRpc(hostToPlugin, 11, RPC_METHODS.PLUGIN_INVOKE_COMMAND, { command: "cluster.slurm.view" });
  const view = (await waitResp(11)).result as { kind: string; payload: { rows: unknown[] } };
  assert.equal(view.kind, "Table");
  assert.equal(view.payload.rows.length, 3);

  // Failed sbatch must NOT turn a retry into fake-success deduplicated: true with empty remoteJobId.
  exec.failNextSbatch = true;
  const failSpec: SlurmJobSpec = {
    ...sampleJobSpec(),
    jobId: "job-exp-fail",
    operationId: "op-exp-fail",
  };
  sendRpc(hostToPlugin, 14, RPC_METHODS.PLUGIN_INVOKE_COMMAND, {
    command: "cluster.slurm.submit",
    args: failSpec,
  });
  assert.equal((await waitResp(14)).error?.code, RPC_ERROR_CODES.INTERNAL_ERROR);

  sendRpc(hostToPlugin, 15, RPC_METHODS.PLUGIN_INVOKE_COMMAND, {
    command: "cluster.slurm.submit",
    args: failSpec,
  });
  assert.equal((await waitResp(15)).error?.code, RPC_ERROR_CODES.OPERATION_CONFLICT);

  // Malformed cancel/submit RPC payloads must return INVALID_PARAMS rather than TypeError.
  sendRpc(hostToPlugin, 16, RPC_METHODS.PLUGIN_INVOKE_COMMAND, {
    command: "cluster.slurm.cancel",
    args: null,
  });
  assert.equal((await waitResp(16)).error?.code, RPC_ERROR_CODES.INVALID_PARAMS);

  sendRpc(hostToPlugin, 17, RPC_METHODS.PLUGIN_INVOKE_COMMAND, {
    command: "cluster.slurm.submit",
    args: { jobId: 123 },
  });
  assert.equal((await waitResp(17)).error?.code, RPC_ERROR_CODES.INVALID_PARAMS);

  assert.equal(
    isSameModulePath("C:\\Work\\dist\\index.js", "c:\\work\\dist\\index.js", "win32"),
    true,
  );

  // Deactivate guarantees zero background processes and rejects further commands.
  sendRpc(hostToPlugin, 12, RPC_METHODS.PLUGIN_DEACTIVATE);
  assert.deepEqual((await waitResp(12)).result, { state: "stopped", activeBackgroundTasks: 0 });
  assert.equal(plugin.backgroundProcessCount, 0);

  sendRpc(hostToPlugin, 13, RPC_METHODS.PLUGIN_INVOKE_COMMAND, {
    command: "cluster.slurm.status",
    args: { remoteJobId: "842109" },
  });
  assert.equal((await waitResp(13)).error?.code, RPC_ERROR_CODES.PLUGIN_UNAVAILABLE);

  plugin.close();
});
