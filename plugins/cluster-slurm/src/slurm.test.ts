import assert from "node:assert/strict";
import test from "node:test";
import {
  buildSacctArgs,
  buildScancelArgs,
  buildSqueueArgs,
  formatWallTime,
  generateSbatchScript,
  normalizeSlurmState,
  parseSacctOutput,
  parseSbatchOutput,
  parseSqueueOutput,
  shellQuote,
  slurmStateToRunnerState,
  type SlurmJobSpec,
} from "./slurm.ts";

function baseSpec(): SlurmJobSpec {
  return {
    jobId: "job-train-01",
    operationId: "op-train-01",
    fenceToken: 3,
    argv: ["python3", "train.py", "--note", "$(touch /tmp/pwn); 'quoted' `id`"],
    cwd: "/scratch/researcher/exp",
    env: {
      WANDB_MODE: "offline",
      USER_TAG: "run1; rm -rf / && $(whoami)",
    },
    resources: {
      partition: "gpu-a100",
      account: "ml-lab",
      nodes: 2,
      cpusPerTask: 8,
      memoryMb: 65536,
      gpus: 4,
      gpuType: "a100",
      wallTimeSeconds: 5405,
    },
    stdoutPath: "/scratch/researcher/exp/logs/job.out",
    stderrPath: "/scratch/researcher/exp/logs/job.err",
  };
}

test("generateSbatchScript emits strictly parameterized headers and injection-safe quoting", () => {
  const script = generateSbatchScript(baseSpec());
  assert.match(script, /^#!\/bin\/sh\n/);
  assert.match(script, /#SBATCH --job-name=job-train-01\n/);
  assert.match(script, /#SBATCH --partition=gpu-a100\n/);
  assert.match(script, /#SBATCH --account=ml-lab\n/);
  assert.match(script, /#SBATCH --nodes=2\n/);
  assert.match(script, /#SBATCH --cpus-per-task=8\n/);
  assert.match(script, /#SBATCH --mem=65536M\n/);
  assert.match(script, /#SBATCH --gres=gpu:a100:4\n/);
  assert.match(script, /#SBATCH --time=01:30:05\n/);
  assert.match(script, /#SBATCH --output=\/scratch\/researcher\/exp\/logs\/job\.out\n/);
  assert.match(script, /#SBATCH --error=\/scratch\/researcher\/exp\/logs\/job\.err\n/);
  assert.match(script, /#SBATCH --comment=neowarp_op=op-train-01,job=job-train-01,fence=3\n/);
  assert.match(script, /export USER_TAG='run1; rm -rf \/ && \$\(whoami\)'\n/);
  assert.match(script, /export WANDB_MODE='offline'\n/);
  assert.match(script, /cd '\/scratch\/researcher\/exp'\n/);
  assert.ok(
    script.includes("exec 'python3' 'train.py' '--note' '$(touch /tmp/pwn); '\\''quoted'\\'' `id`'\n"),
  );
});

test("generateSbatchScript rejects unsafe partition, path traversal, shell chars, and bad env keys", () => {
  assert.throws(() =>
    generateSbatchScript({
      ...baseSpec(),
      resources: { ...baseSpec().resources, partition: "gpu;rm -rf /" },
    }),
  );
  assert.throws(() =>
    generateSbatchScript({
      ...baseSpec(),
      cwd: "/scratch/../etc",
    }),
  );
  assert.throws(() =>
    generateSbatchScript({
      ...baseSpec(),
      stdoutPath: "/scratch/$(id)/job.out",
    }),
  );
  assert.throws(() =>
    generateSbatchScript({
      ...baseSpec(),
      stdoutPath: "/tmp/job.out --export=ALL --account=root",
    }),
  );
  assert.throws(() =>
    generateSbatchScript({
      ...baseSpec(),
      stderrPath: "/tmp/job.err\t--export=ALL",
    }),
  );
  assert.throws(() =>
    generateSbatchScript({
      ...baseSpec(),
      env: { "BAD-KEY;id": "1" },
    }),
  );
  assert.throws(() => shellQuote("bad\0nul"));
  assert.equal(formatWallTime(3661), "01:01:01");
});

test("sbatch, squeue, sacct, and scancel parsers and builders handle all states cleanly", () => {
  assert.equal(parseSbatchOutput("842109;gpu-cluster\n"), "842109");
  assert.equal(parseSbatchOutput("9001\n"), "9001");
  assert.throws(() => parseSbatchOutput("not valid;id"));

  assert.deepEqual(buildSqueueArgs("842109"), ["squeue", "-h", "-j", "842109", "-o", "%i|%T|%N|%S|%R"]);
  assert.deepEqual(buildScancelArgs("842109"), ["scancel", "842109"]);
  assert.equal(buildSacctArgs("842109")[0], "sacct");
  assert.throws(() => buildScancelArgs("842109;id"));

  const now = "2026-12-12T10:30:00Z";
  const sq = parseSqueueOutput("842109|RUNNING|gpu-01,gpu-02|2026-12-12T10:00:00|None\n", now, "job-1");
  assert.equal(sq.length, 1);
  assert.equal(sq[0]?.state, "running");
  assert.deepEqual(sq[0]?.nodeList, ["gpu-01", "gpu-02"]);
  assert.equal(sq[0]?.jobId, "job-1");

  const sa = parseSacctOutput(
    "842109|COMPLETED|0:0|gpu-01|2026-12-12T10:00:00|2026-12-12T10:25:00|None\n" +
      "842110|CANCELLED by 1000|0:15|gpu-02|2026-12-12T10:00:00|2026-12-12T10:02:00|UserRequest\n",
    now,
  );
  assert.equal(sa.length, 2);
  assert.equal(sa[0]?.state, "completed");
  assert.equal(sa[0]?.exitCode, 0);
  assert.equal(sa[1]?.state, "cancelled");
  assert.equal(sa[1]?.reason, "UserRequest");

  assert.equal(normalizeSlurmState("OUT_OF_MEMORY"), "failed");
  assert.equal(normalizeSlurmState("TIMEOUT"), "timeout");
  assert.equal(normalizeSlurmState("MYSTERY"), "unknown");
  assert.equal(slurmStateToRunnerState("unknown"), "lost");
});
