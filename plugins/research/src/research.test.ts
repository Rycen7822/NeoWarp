import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { PassThrough } from "node:stream";
import test from "node:test";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import {
  JSONRPC_VERSION,
  PluginHostClient,
  RPC_ERROR_CODES,
  RPC_METHODS,
  validatePluginManifest,
  type ViewEnvelope,
} from "./sdk.ts";
import {
  ConclusionValidationError,
  DirtyPatchRejectedError,
  EXP_REF_PREFIX,
  ResearchPlugin,
  captureCodeSnapshot,
  collectEnvFingerprint,
  collectRunMetrics,
  containsForbiddenHtml,
  formatExpSnapshotRef,
  validateCodeSnapshot,
  type ExperimentSpec,
  type Hypothesis,
  type ResearchQuestion,
} from "./index.ts";

const __dirname = dirname(fileURLToPath(import.meta.url));

test("research plugin manifest conforms to PluginManifest v1 schema", () => {
  const raw = readFileSync(join(__dirname, "..", "neowarp-plugin.json"), "utf8");
  assert.deepEqual(validatePluginManifest(JSON.parse(raw)), []);
});

test("reproducible code snapshot rejects dirty patches and allows clean worktree or exp ref", async () => {
  assert.throws(
    () => validateCodeSnapshot({ mode: "dirty_patch", commitSha: "abc123", dirty: true }),
    DirtyPatchRejectedError,
  );
  assert.throws(
    () => validateCodeSnapshot({ mode: "clean_worktree", commitSha: "abc123", dirty: true }),
    DirtyPatchRejectedError,
  );
  assert.doesNotThrow(() =>
    validateCodeSnapshot({ mode: "clean_worktree", commitSha: "abc1234", dirty: false }),
  );
  assert.equal(formatExpSnapshotRef("run-001"), `${EXP_REF_PREFIX}run-001`);
  assert.doesNotThrow(() =>
    validateCodeSnapshot({
      mode: "exp_ref",
      commitSha: "def5678",
      ref: `${EXP_REF_PREFIX}run-001`,
      dirty: false,
    }),
  );

  // Dirty worktree rejected when allowExpRefSnapshot is false.
  await assert.rejects(
    captureCodeSnapshot({
      runId: "run-dirty",
      workspaceRoot: "/repo",
      allowExpRefSnapshot: false,
      exec: async (argv) => {
        if (argv[1] === "status") {
          return { exitCode: 0, stdout: " M train.py\n", stderr: "" };
        }
        return { exitCode: 0, stdout: "1111111111111111111111111111111111111111\n", stderr: "" };
      },
    }),
    DirtyPatchRejectedError,
  );

  // Dirty worktree promoted to isolated refs/neowarp/exp/<run_id> when enabled.
  const capturedCommands: { argv: string[]; env?: Readonly<Record<string, string>> }[] = [];
  const expSnap = await captureCodeSnapshot({
    runId: "run-42",
    workspaceRoot: "/repo",
    allowExpRefSnapshot: true,
    exec: async (argv, _cwd, env) => {
      capturedCommands.push({ argv: [...argv], ...(env !== undefined ? { env } : {}) });
      if (argv[1] === "status") {
        return { exitCode: 0, stdout: " M train.py\n", stderr: "" };
      }
      if (argv[1] === "rev-parse") {
        return { exitCode: 0, stdout: "aaaa1111\n", stderr: "" };
      }
      if (argv[1] === "read-tree" || argv[1] === "add") {
        assert.ok(env?.["GIT_INDEX_FILE"] !== undefined);
        return { exitCode: 0, stdout: "", stderr: "" };
      }
      if (argv[1] === "write-tree") {
        assert.ok(env?.["GIT_INDEX_FILE"] !== undefined);
        return { exitCode: 0, stdout: "bbbb2222\n", stderr: "" };
      }
      if (argv[1] === "commit-tree") {
        return { exitCode: 0, stdout: "cccc3333\n", stderr: "" };
      }
      if (argv[1] === "update-ref") {
        return { exitCode: 0, stdout: "", stderr: "" };
      }
      return { exitCode: 1, stdout: "", stderr: "unexpected" };
    },
  });
  assert.equal(expSnap.mode, "exp_ref");
  assert.equal(expSnap.ref, "refs/neowarp/exp/run-42");
  assert.equal(expSnap.commitSha, "cccc3333");
  assert.equal(expSnap.dirty, false);
  assert.ok(
    capturedCommands.some((c) => c.argv[1] === "update-ref" && c.argv[2] === "refs/neowarp/exp/run-42"),
  );
});

const execFileAsync = promisify(execFile);

test("captureCodeSnapshot captures unstaged edits and untracked files in real git repo without touching HEAD or index", async () => {
  const repoDir = mkdtempSync(join(tmpdir(), "neowarp-real-git-snap-"));
  const realExec = async (
    argv: readonly string[],
    cwd?: string,
    env?: Readonly<Record<string, string>>,
  ) => {
    try {
      const { stdout, stderr } = await execFileAsync(argv[0]!, argv.slice(1), {
        cwd: cwd ?? repoDir,
        env: env !== undefined ? { ...process.env, ...env } : process.env,
      });
      return { exitCode: 0, stdout, stderr };
    } catch (err) {
      const e = err as { code?: number; stdout?: string; stderr?: string };
      return {
        exitCode: typeof e.code === "number" ? e.code : 1,
        stdout: e.stdout ?? "",
        stderr: e.stderr ?? String(err),
      };
    }
  };

  try {
    assert.equal((await realExec(["git", "init"])).exitCode, 0);
    assert.equal((await realExec(["git", "config", "user.email", "test@neowarp.local"])).exitCode, 0);
    assert.equal((await realExec(["git", "config", "user.name", "NeoWarp Test"])).exitCode, 0);
    assert.equal((await realExec(["git", "config", "commit.gpgsign", "false"])).exitCode, 0);
    writeFileSync(join(repoDir, "train.py"), "lr = 0.001\n", "utf8");
    assert.equal((await realExec(["git", "add", "train.py"])).exitCode, 0);
    assert.equal((await realExec(["git", "commit", "-m", "baseline"])).exitCode, 0);

    const headBefore = (await realExec(["git", "rev-parse", "HEAD"])).stdout.trim();

    // Introduce an unstaged modification AND an untracked file.
    writeFileSync(join(repoDir, "train.py"), "lr = 0.0005\n", "utf8");
    writeFileSync(join(repoDir, "untracked.txt"), "new hypothesis\n", "utf8");

    const snap = await captureCodeSnapshot({
      runId: "run-real-1",
      workspaceRoot: repoDir,
      exec: realExec,
      allowExpRefSnapshot: true,
    });
    assert.equal(snap.mode, "exp_ref");
    assert.equal(snap.ref, "refs/neowarp/exp/run-real-1");
    assert.equal(snap.dirty, false);

    // Snapshot ref MUST contain both the unstaged edit and the untracked file.
    const trainAtRef = await realExec(["git", "show", "refs/neowarp/exp/run-real-1:train.py"]);
    assert.equal(trainAtRef.exitCode, 0);
    assert.equal(trainAtRef.stdout.replace(/\r\n/g, "\n"), "lr = 0.0005\n");

    const untrackedAtRef = await realExec(["git", "show", "refs/neowarp/exp/run-real-1:untracked.txt"]);
    assert.equal(untrackedAtRef.exitCode, 0);
    assert.equal(untrackedAtRef.stdout.replace(/\r\n/g, "\n"), "new hypothesis\n");

    // HEAD and user's real Git index MUST remain completely untouched.
    const headAfter = (await realExec(["git", "rev-parse", "HEAD"])).stdout.trim();
    assert.equal(headAfter, headBefore);
    const stagedDiff = (await realExec(["git", "diff", "--cached", "--name-only"])).stdout.trim();
    assert.equal(stagedDiff, "");
    const statusAfter = (await realExec(["git", "status", "--porcelain=v1"])).stdout;
    assert.match(statusAfter, /M train\.py/);
    assert.match(statusAfter, /\?\? untracked\.txt/);
  } finally {
    rmSync(repoDir, { recursive: true, force: true });
  }
});

test("environment fingerprint collector captures interpreter, pip/conda freeze hash, and GPU stack", async () => {
  const fp = await collectEnvFingerprint({
    workspaceRoot: "/exp",
    interpreterPath: "/opt/venv/bin/python",
    envVars: { VIRTUAL_ENV: "/opt/venv" },
    exec: async (argv) => {
      const joined = argv.join(" ");
      if (joined.includes("sys.executable")) {
        return { exitCode: 0, stdout: "/opt/venv/bin/python3.12\n", stderr: "" };
      }
      if (joined.includes("pip freeze")) {
        return { exitCode: 0, stdout: "torch==2.6.0\nnumpy==2.1.0\n", stderr: "" };
      }
      if (argv[0] === "nvidia-smi") {
        return {
          exitCode: 0,
          stdout: "| NVIDIA-SMI 555.42.02    Driver Version: 555.42.02    CUDA Version: 12.5 |\n",
          stderr: "",
        };
      }
      if (joined.includes("cudnn")) {
        return { exitCode: 0, stdout: '{"cuda":"12.5","cudnn":"90100"}\n', stderr: "" };
      }
      return { exitCode: 1, stdout: "", stderr: "" };
    },
  });

  assert.equal(fp.interpreterPath, "/opt/venv/bin/python3.12");
  assert.equal(fp.venvOrConda, "venv:/opt/venv");
  assert.equal(fp.packagesFreezeHash.length, 64);
  assert.equal(fp.driverVersion, "555.42.02");
  assert.equal(fp.cudaVersion, "12.5");
  assert.equal(fp.cudnnVersion, "90100");
});

test("metrics collector prioritizes metrics.jsonl and summary.json, falls back to stdout regex, and flags all 4 anomalies", () => {
  const dir = mkdtempSync(join(tmpdir(), "neowarp-research-metrics-"));
  try {
    writeFileSync(
      join(dir, "metrics.jsonl"),
      [
        '{"name":"train_loss","step":1,"value":0.85}',
        '{"name":"train_loss","step":2,"value":NaN}',
      ].join("\n"),
      "utf8",
    );
    writeFileSync(
      join(dir, "summary.json"),
      '{"step":2,"metrics":{"val_acc":0.91}}',
      "utf8",
    );
    writeFileSync(join(dir, "model.pt"), "weights", "utf8");

    const structured = collectRunMetrics({
      runId: "r-anom",
      outputDir: dir,
      stdout: "step=99 legacy_loss=123.45\n",
      exitCode: 2,
      expectedFiles: ["model.pt", "confusion_matrix.png"],
      dataLeakCheck: { passed: false, overlappingKeys: ["sample-7"] },
      now: "2026-12-12T00:00:00Z",
    });

    // Structured files took priority -> stdout_regex was NOT used.
    assert.deepEqual(structured.usedSources, ["metrics_jsonl", "summary_json"]);
    assert.equal(structured.samples.length, 3);
    assert.equal(structured.samples[1]?.isNaN, true);
    assert.equal(structured.samples[1]?.value, 0);
    assert.deepEqual(structured.missingFiles, ["confusion_matrix.png"]);
    assert.deepEqual(structured.anomalyFlags, [
      "AbnormalExit",
      "MissingFile",
      "NaNMetric",
      "DataLeakageFailed",
    ]);

    // Legacy stdout regex fallback when no structured files exist.
    const legacy = collectRunMetrics({
      runId: "r-legacy",
      stdout: "epoch=1 loss=0.55 val_acc=0.80\nepoch=2 loss=0.41 val_acc=0.87\n",
      exitCode: 0,
      now: "2026-12-12T00:00:00Z",
    });
    assert.deepEqual(legacy.usedSources, ["stdout_regex"]);
    assert.equal(legacy.samples.length, 4);
    assert.equal(legacy.samples[3]?.name, "val_acc");
    assert.equal(legacy.samples[3]?.step, 2);
    assert.equal(legacy.samples[3]?.value, 0.87);
    assert.deepEqual(legacy.anomalyFlags, []);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("end-to-end Vibe Research chain via JSON-RPC produces plain-text Markdown notes and declarative views", async () => {
  const hostToPlugin = new PassThrough();
  const pluginToHost = new PassThrough();
  const stderr = new PassThrough();

  const client = new PluginHostClient({
    input: hostToPlugin,
    output: pluginToHost,
    logStream: stderr,
  });

  const plugin = new ResearchPlugin({
    client,
    exec: async () => ({
      exitCode: 0,
      stdout: "training complete\n",
      stderr: "",
    }),
  });
  client.start();

  const responses = new Map<number, { result?: unknown; error?: { code: number; message: string } }>();
  const openedViews: ViewEnvelope[] = [];
  let buf = "";
  pluginToHost.on("data", (chunk: Buffer) => {
    buf += chunk.toString("utf8");
    const lines = buf.split("\n");
    buf = lines.pop() ?? "";
    for (const line of lines) {
      if (line.trim().length === 0) {
        continue;
      }
      const msg = JSON.parse(line) as {
        id?: number;
        method?: string;
        params?: unknown;
        result?: unknown;
        error?: { code: number; message: string };
      };
      if (msg.method === RPC_METHODS.VIEW_OPEN) {
        openedViews.push(msg.params as ViewEnvelope);
        if (msg.id !== undefined) {
          hostToPlugin.write(`${JSON.stringify({ jsonrpc: JSONRPC_VERSION, id: msg.id, result: { ok: true } })}\n`);
        }
      } else if (msg.id !== undefined) {
        responses.set(msg.id, {
          ...(msg.result !== undefined ? { result: msg.result } : {}),
          ...(msg.error !== undefined ? { error: msg.error } : {}),
        });
      }
    }
  });

  const sendRpc = async (id: number, method: string, params?: unknown) => {
    const req =
      params === undefined
        ? { jsonrpc: JSONRPC_VERSION, id, method }
        : { jsonrpc: JSONRPC_VERSION, id, method, params };
    hostToPlugin.write(`${JSON.stringify(req)}\n`);
    for (let i = 0; i < 100; i += 1) {
      if (responses.has(id)) {
        return responses.get(id)!;
      }
      await new Promise((r) => setTimeout(r, 5));
    }
    throw new Error(`timeout waiting for rpc id=${id}`);
  };

  await sendRpc(1, RPC_METHODS.PLUGIN_INITIALIZE, { apiVersion: "1" });
  await sendRpc(2, RPC_METHODS.PLUGIN_ACTIVATE);
  assert.equal(plugin.pluginState, "active");

  const question: ResearchQuestion = {
    questionId: "q-1",
    goalId: "g-1",
    title: "Cosine LR Warmup Effect",
    statement: "Does 500-step cosine warmup reduce validation perplexity?",
    createdAt: "2026-12-12T00:00:00Z",
  };
  const hypothesis: Hypothesis = {
    hypothesisId: "h-1",
    questionId: "q-1",
    statement: "Cosine warmup lowers val_loss by >= 0.05 without divergence.",
    baselineRef: "refs/neowarp/exp/baseline-0",
    createdAt: "2026-12-12T00:00:00Z",
  };
  const spec: ExperimentSpec = {
    specId: "spec-1",
    goalId: "g-1",
    questionId: "q-1",
    hypothesisId: "h-1",
    controlledVariable: "warmup_steps=500",
    falsificationCriteria: "val_loss fails to drop below 1.20 or NaNMetric occurs",
    stopRule: "stop at 1000 steps or on first NaN",
    snapshot: {
      mode: "exp_ref",
      commitSha: "99887766",
      ref: "refs/neowarp/exp/run-1",
      dirty: false,
    },
    env: {
      interpreterPath: "/opt/venv/bin/python",
      packagesFreezeHash: "a".repeat(64),
      cudaVersion: "12.5",
    },
    datasets: [
      {
        datasetId: "ds-1",
        path: "/data/wiki-ro",
        manifestChecksum: "b".repeat(64),
        readOnly: true,
      },
    ],
    checkpoints: { mode: "best+last", maxCheckpoints: 2 },
    command: ["python", "train.py", "--warmup", "500"],
    expectedFiles: ["metrics.jsonl", "ckpt_best.pt"],
    createdAt: "2026-12-12T00:00:00Z",
  };

  // Dirty-patch spec must be rejected over RPC.
  const dirtyResp = await sendRpc(3, RPC_METHODS.RESEARCH_SPEC_CREATE, {
    question,
    hypothesis,
    spec: { ...spec, snapshot: { mode: "dirty_patch", dirty: true } },
  });
  assert.equal(dirtyResp.error?.code, RPC_ERROR_CODES.INVALID_PARAMS);

  // Valid spec succeeds.
  const specResp = await sendRpc(4, RPC_METHODS.RESEARCH_SPEC_CREATE, {
    question,
    hypothesis,
    spec,
  });
  assert.equal(specResp.error, undefined);

  // Start run with runner-injected metrics.jsonl and real artifact.
  const artifact = {
    artifactId: "art-1",
    runId: "run-1",
    kind: "json",
    path: "artifacts/run-1/metrics.jsonl",
    sha256: "c".repeat(64),
    sizeBytes: 256,
  };
  const runResp = await sendRpc(5, RPC_METHODS.RESEARCH_RUN_START, {
    runId: "run-1",
    specId: "spec-1",
    workspaceRoot: "/repo",
    artifacts: [artifact],
    existingFiles: ["metrics.jsonl", "ckpt_best.pt"],
    metricsJsonlContent: [
      '{"name":"val_loss","step":500,"value":1.35}',
      '{"name":"val_loss","step":1000,"value":1.12}',
    ].join("\n"),
    dataLeakCheck: { passed: true },
  });
  assert.equal(runResp.error, undefined);

  // Reject HTML injection in research conclusion note.
  const htmlResp = await sendRpc(6, RPC_METHODS.RESEARCH_CONCLUSION_RECORD, {
    conclusion: {
      conclusionId: "c-bad",
      questionId: "q-1",
      hypothesisId: "h-1",
      runIds: ["run-1"],
      artifactRefs: [artifact],
      experimentalObservation: "<div>val_loss dropped to 1.12</div>",
      modelInterpretation: "Warmup stabilized gradients.",
      createdAt: "2026-12-12T01:00:00Z",
    },
  });
  assert.equal(htmlResp.error?.code, RPC_ERROR_CODES.INVALID_PARAMS);

  // Record valid conclusion and verify plain-text Markdown separation + views.
  const concResp = await sendRpc(7, RPC_METHODS.RESEARCH_CONCLUSION_RECORD, {
    conclusion: {
      conclusionId: "c-1",
      questionId: "q-1",
      hypothesisId: "h-1",
      runIds: ["run-1"],
      artifactRefs: [artifact],
      experimentalObservation: "Run run-1 reached val_loss=1.12 at step 1000 with zero anomalies.",
      modelInterpretation: "Warmup likely prevented early Adam momentum spikes.",
      createdAt: "2026-12-12T01:00:00Z",
    },
    primaryMetric: "val_loss",
  });
  assert.equal(concResp.error, undefined);
  const concData = concResp.result as { markdown: string };
  assert.equal(containsForbiddenHtml(concData.markdown), false);
  assert.match(concData.markdown, /## Experimental Observation/);
  assert.match(concData.markdown, /## Model Interpretation/);
  assert.ok(
    concData.markdown.indexOf("## Experimental Observation") <
      concData.markdown.indexOf("## Model Interpretation"),
  );

  // Declarative views published: Markdown note + Table runs + Chart metric curve.
  const kinds = openedViews.map((v) => v.kind);
  assert.ok(kinds.includes("Markdown"));
  assert.ok(kinds.includes("Table"));
  assert.ok(kinds.includes("Chart"));

  // Missing artifact ref rejected locally by store.
  assert.throws(
    () =>
      plugin.store.recordConclusion({
        conclusionId: "c-no-art",
        questionId: "q-1",
        hypothesisId: "h-1",
        runIds: ["run-1"],
        artifactRefs: [],
        experimentalObservation: "Observed loss 1.12",
        modelInterpretation: "Looks good",
        createdAt: "2026-12-12T01:00:00Z",
      }),
    ConclusionValidationError,
  );

  client.close();
});
