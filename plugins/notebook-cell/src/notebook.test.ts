import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { PassThrough } from "node:stream";
import test from "node:test";
import { fileURLToPath } from "node:url";
import {
  JsonRpcError,
  PluginHostClient,
  RPC_ERROR_CODES,
  RPC_METHODS,
  validatePluginManifest,
} from "../../../packages/plugin-sdk/src/index.ts";
import {
  deleteCell,
  insertCell,
  parseIpynb,
  serializeIpynb,
  updateCellSource,
} from "./ipynb.ts";
import {
  KernelLifecycleController,
  spawnIsolatedNodeKernel,
  type IsolatedKernelHandle,
  type KernelExecutionRequest,
  type KernelExecutionResponse,
} from "./kernel.ts";
import { NotebookCellPlugin } from "./plugin.ts";
import {
  isAllowedMimeType,
  isForbiddenWebOrWidgetMime,
  isSafeSvgContent,
  sanitizeRawOutputs,
  validateExternalJupyterHandoff,
  validateKernelIsolationSpec,
} from "./security.ts";
import {
  NotebookValidationError,
  UnsupportedWidgetError,
  type KernelIsolationSpec,
  type NotebookCell,
} from "./types.ts";

const HERE = dirname(fileURLToPath(import.meta.url));

function sampleSpec(id = "kern-py-1"): KernelIsolationSpec {
  return {
    kernel_id: id,
    language: "python",
    environment_ref: "conda:ml-env",
    isolated_process: true,
    allow_arbitrary_html_js: false,
    max_memory_mb: 512,
    execution_timeout_ms: 5000,
  };
}

test("manifest validates against plugin-sdk and enforces dedicated isolation", () => {
  const raw = readFileSync(join(HERE, "..", "neowarp-plugin.json"), "utf8");
  const manifest = JSON.parse(raw) as {
    lifecycle?: { isolation?: string };
    capabilities?: string[];
  };
  const errors = validatePluginManifest(manifest);
  assert.deepEqual(errors, []);
  assert.equal(manifest.lifecycle?.isolation, "dedicated");
  assert.ok(!manifest.capabilities?.includes("browser.verify"));
});

test("ipynb parse, edit, insert, delete, and round-trip serialize", () => {
  const raw = JSON.stringify({
    nbformat: 4,
    nbformat_minor: 5,
    metadata: { kernelspec: { name: "python3", language: "python" } },
    cells: [
      {
        id: "md-1",
        cell_type: "markdown",
        metadata: {},
        source: ["# Experiment Notes\n", "Checking loss curve."],
      },
      {
        id: "code-1",
        cell_type: "code",
        metadata: {},
        execution_count: 1,
        source: ["print(1 + 1)\n"],
        outputs: [
          { output_type: "stream", name: "stdout", text: ["2\n"] },
          {
            output_type: "display_data",
            data: {
              "text/plain": "{'loss': 0.42}",
              "application/json": { loss: 0.42 },
              "image/png": "iVBORw0KGgo=",
              "image/svg+xml": '<svg xmlns="http://www.w3.org/2000/svg"><rect width="10" height="10"/></svg>',
            },
            metadata: {},
          },
          {
            output_type: "error",
            ename: "ValueError",
            evalue: "bad batch size",
            traceback: ["Traceback (most recent call last):"],
          },
        ],
      },
    ],
  });

  const parsed = parseIpynb(raw, "notebooks/loss_check.ipynb");
  assert.equal(parsed.handoffs.length, 0);
  assert.equal(parsed.blockedMimeTypes.length, 0);
  assert.equal(parsed.document.cells.length, 2);
  assert.equal(parsed.document.cells[1]?.outputs?.length, 6);

  const edited = updateCellSource(parsed.document, "code-1", "print(2 + 2)\n");
  assert.equal(edited.cells[1]?.source, "print(2 + 2)\n");

  const inserted = insertCell(
    edited,
    { cell_id: "code-2", kind: "code", source: "x = 3" },
    1,
  );
  assert.equal(inserted.cells.length, 3);
  assert.equal(inserted.cells[1]?.cell_id, "code-2");

  const deleted = deleteCell(inserted, "code-2");
  assert.equal(deleted.cells.length, 2);

  const roundTripped = parseIpynb(serializeIpynb(deleted), "notebooks/loss_check.ipynb");
  assert.equal(roundTripped.document.cells.length, 2);
  assert.equal(roundTripped.document.cells[1]?.source, "print(2 + 2)\n");
});

test("strict security boundary blocks HTML/JS/ipywidgets and emits ExternalJupyterHandoff", () => {
  assert.equal(isAllowedMimeType("text/plain"), true);
  assert.equal(isAllowedMimeType("text/markdown"), true);
  assert.equal(isAllowedMimeType("image/png"), true);
  assert.equal(isAllowedMimeType("image/svg+xml"), true);
  assert.equal(isAllowedMimeType("application/json"), true);

  assert.equal(isForbiddenWebOrWidgetMime("text/html"), true);
  assert.equal(isForbiddenWebOrWidgetMime("application/javascript"), true);
  assert.equal(
    isForbiddenWebOrWidgetMime("application/vnd.jupyter.widget-view+json"),
    true,
  );
  assert.equal(isForbiddenWebOrWidgetMime("application/vnd.plotly.v1+json"), true);

  // Active SVG scripts/handlers must be blocked.
  assert.equal(
    isSafeSvgContent('<svg><script>alert(1)</script></svg>'),
    false,
  );
  assert.equal(
    isSafeSvgContent('<svg onload="fetch(\'http://evil\')"></svg>'),
    false,
  );
  assert.equal(
    isSafeSvgContent('<svg><foreignObject><body><iframe/></body></foreignObject></svg>'),
    false,
  );

  // Kernel spec forbidding arbitrary HTML/JS.
  assert.throws(
    () =>
      validateKernelIsolationSpec({
        ...sampleSpec(),
        allow_arbitrary_html_js: true,
      }),
    UnsupportedWidgetError,
  );
  assert.throws(
    () =>
      validateKernelIsolationSpec({
        ...sampleSpec(),
        isolated_process: false,
      }),
    NotebookValidationError,
  );

  // Cell with HTML + ipywidget + malicious SVG + safe text/plain fallback.
  const sanitized = sanitizeRawOutputs(
    [
      {
        output_type: "display_data",
        data: {
          "text/plain": "IntSlider(value=5)",
          "text/html": "<div id='w'><script>alert(1)</script></div>",
          "application/javascript": "window.pwned = true;",
          "application/vnd.jupyter.widget-view+json": {
            model_id: "abc123",
            version_major: 2,
          },
          "image/svg+xml": '<svg><script>alert(2)</script></svg>',
        },
      },
    ],
    {
      notebookPath: "notebooks/widgets.ipynb",
      cellId: "cell-widget-1",
      kernelSpecName: "python3",
    },
  );

  // Only safe text/plain survives; zero HTML/JS/widget payloads remain.
  assert.equal(sanitized.outputs.length, 1);
  assert.equal(sanitized.outputs[0]?.mime_type, "text/plain");
  assert.ok(sanitized.blockedMimeTypes.includes("text/html"));
  assert.ok(sanitized.blockedMimeTypes.includes("application/javascript"));
  assert.ok(
    sanitized.blockedMimeTypes.includes("application/vnd.jupyter.widget-view+json"),
  );
  assert.ok(sanitized.blockedMimeTypes.includes("image/svg+xml+active-script"));

  assert.equal(sanitized.handoffs.length, 1);
  const handoff = sanitized.handoffs[0]!;
  assert.equal(handoff.action, "external_jupyter_handoff");
  assert.equal(handoff.notebook_path, "notebooks/widgets.ipynb");
  assert.equal(handoff.kernel_spec_name, "python3");
  assert.equal(handoff.require_explicit_user_action, true);
  assert.equal(handoff.cell_id, "cell-widget-1");

  // Strict reject mode throws UnsupportedWidgetError carrying structured handoff.
  assert.throws(
    () =>
      sanitizeRawOutputs(
        [
          {
            output_type: "display_data",
            data: { "text/html": "<b>no webview</b>" },
          },
        ],
        {
          notebookPath: "notebooks/widgets.ipynb",
          cellId: "cell-strict",
          strictReject: true,
        },
      ),
    (err: unknown) => {
      assert.ok(err instanceof UnsupportedWidgetError);
      assert.equal(err.handoff?.action, "external_jupyter_handoff");
      assert.equal(err.handoff?.require_explicit_user_action, true);
      return true;
    },
  );

  // Unsafe handoff requests must be rejected.
  assert.throws(
    () =>
      validateExternalJupyterHandoff({
        notebook_path: "../escape.ipynb",
        reason: "widget",
        require_explicit_user_action: true,
      }),
    NotebookValidationError,
  );
  assert.throws(
    () =>
      validateExternalJupyterHandoff({
        notebook_path: "notebooks/a.ipynb; calc.exe",
        reason: "widget",
        require_explicit_user_action: true,
      }),
    NotebookValidationError,
  );
  assert.throws(
    () =>
      validateExternalJupyterHandoff({
        notebook_path: "notebooks/a.ipynb",
        reason: "widget",
        require_explicit_user_action: false,
      }),
    NotebookValidationError,
  );
  // Flag injection, URI schemes, non-WSL UNC, and SMIL SVG animation blocked.
  assert.throws(
    () =>
      validateExternalJupyterHandoff({
        notebook_path: "-flag.ipynb",
        reason: "widget",
        require_explicit_user_action: true,
      }),
    NotebookValidationError,
  );
  assert.throws(
    () =>
      validateExternalJupyterHandoff({
        notebook_path: "javascript:alert(1).ipynb",
        reason: "widget",
        require_explicit_user_action: true,
      }),
    NotebookValidationError,
  );
  assert.throws(
    () =>
      validateExternalJupyterHandoff({
        notebook_path: "\\\\evil\\share\\a.ipynb",
        reason: "widget",
        require_explicit_user_action: true,
      }),
    NotebookValidationError,
  );
  assert.equal(isSafeSvgContent('<svg><animate attributeName="x"/></svg>'), false);
  // Additional SVG hardening: animateTransform, animateMotion, DOCTYPE/ENTITY,
  // handler/listener, protocol-relative href, and external image/feImage URLs.
  assert.equal(isSafeSvgContent('<svg><animateTransform attributeName="transform"/></svg>'), false);
  assert.equal(isSafeSvgContent('<svg><animateMotion path="M0,0"/></svg>'), false);
  assert.equal(isSafeSvgContent('<!DOCTYPE svg [<!ENTITY xxe "bad">]><svg/>'), false);
  assert.equal(isSafeSvgContent('<svg><handler ev:event="click"/></svg>'), false);
  assert.equal(isSafeSvgContent('<svg><listener event="load"/></svg>'), false);
  assert.equal(isSafeSvgContent('<svg><a href="//evil.example/x"/></svg>'), false);
  assert.equal(isSafeSvgContent('<svg><image href="https://evil.example/a.png"/></svg>'), false);
  assert.equal(isSafeSvgContent('<svg><feImage xlink:href="http://evil.example/a.png"/></svg>'), false);
});

test("kernel lifecycle: on-demand start, timeout, interrupt, restart, deterministic shutdown to 0", async () => {
  let shutdownCount = 0;
  let interruptCount = 0;

  const controller = new KernelLifecycleController(async (): Promise<IsolatedKernelHandle> => ({
    pid: 4242,
    async execute(req: KernelExecutionRequest): Promise<KernelExecutionResponse> {
      if (req.source === "SLEEP") {
        return new Promise<KernelExecutionResponse>((resolve) => {
          const timer = setTimeout(() => {
            resolve({
              rawOutputs: [{ output_type: "stream", name: "stdout", text: "finished" }],
            });
          }, 2000);
          req.signal.addEventListener(
            "abort",
            () => {
              clearTimeout(timer);
              resolve({ rawOutputs: [], interrupted: true });
            },
            { once: true },
          );
        });
      }
      if (req.source === "WIDGET") {
        return {
          rawOutputs: [
            {
              output_type: "display_data",
              data: {
                "text/html": "<script>evil()</script>",
                "text/plain": "fallback text",
              },
            },
          ],
        };
      }
      return {
        rawOutputs: [{ output_type: "stream", name: "stdout", text: `ok:${req.source}` }],
      };
    },
    async interrupt(): Promise<void> {
      interruptCount += 1;
    },
    async shutdown(): Promise<void> {
      shutdownCount += 1;
    },
  }));

  // Starts with zero kernels.
  assert.equal(controller.activeKernelCount(), 0);

  const started = await controller.startKernel(sampleSpec("kern-1"));
  assert.equal(started.state, "idle");
  assert.equal(controller.activeKernelCount(), 1);

  const cell: NotebookCell = { cell_id: "c1", kind: "code", source: "1+1" };
  const execOk = await controller.executeCell("kern-1", cell, {
    notebookPath: "notebooks/demo.ipynb",
  });
  assert.equal(execOk.cell.execution_count, 1);
  assert.equal(execOk.cell.outputs?.[0]?.text, "ok:1+1");
  assert.equal(execOk.handoffs.length, 0);

  // Widget output during execution produces ExternalJupyterHandoff and blocks HTML.
  const execWidget = await controller.executeCell(
    "kern-1",
    { cell_id: "c-widget", kind: "code", source: "WIDGET" },
    { notebookPath: "notebooks/demo.ipynb" },
  );
  assert.equal(execWidget.handoffs.length, 1);
  assert.equal(execWidget.cell.outputs?.length, 1);
  assert.equal(execWidget.cell.outputs?.[0]?.mime_type, "text/plain");

  // Timeout triggers interrupt and returns structured TimeoutError output.
  const execTimeout = await controller.executeCell(
    "kern-1",
    { cell_id: "c-slow", kind: "code", source: "SLEEP" },
    { notebookPath: "notebooks/demo.ipynb", timeoutMs: 40 },
  );
  assert.equal(execTimeout.timedOut, true);
  assert.equal(execTimeout.cell.outputs?.[0]?.kind, "error");
  assert.equal(execTimeout.cell.outputs?.[0]?.error_trace?.ename, "TimeoutError");
  assert.ok(interruptCount >= 1);

  // Explicit interrupt on in-flight execution.
  const inFlight = controller.executeCell(
    "kern-1",
    { cell_id: "c-int", kind: "code", source: "SLEEP" },
    { notebookPath: "notebooks/demo.ipynb", timeoutMs: 5000 },
  );
  await new Promise((r) => setTimeout(r, 15));
  await controller.interruptKernel("kern-1");
  const execInt = await inFlight;
  assert.equal(execInt.interrupted, true);
  assert.equal(execInt.cell.outputs?.[0]?.error_trace?.ename, "KeyboardInterrupt");

  // Restart resets execution count.
  const restarted = await controller.restartKernel("kern-1");
  assert.equal(restarted.state, "idle");
  assert.equal(restarted.execution_count, 0);

  // Start second kernel and verify shutdownAll returns active count to 0.
  await controller.startKernel(sampleSpec("kern-2"));
  assert.equal(controller.activeKernelCount(), 2);

  const stopped = await controller.shutdownAll();
  assert.equal(stopped, 2);
  assert.equal(controller.activeKernelCount(), 0);
  assert.equal(shutdownCount, 3); // 1 from restart + 2 from shutdownAll
});

test("real isolated child-process kernel executes and shuts down cleanly to 0", async () => {
  const controller = new KernelLifecycleController(spawnIsolatedNodeKernel);
  assert.equal(controller.activeKernelCount(), 0);

  const snap = await controller.startKernel({
    kernel_id: "real-iso-1",
    language: "node",
    isolated_process: true,
    allow_arbitrary_html_js: false,
    max_memory_mb: 128,
    execution_timeout_ms: 5000,
  });
  assert.ok(typeof snap.pid === "number" && snap.pid > 0);
  assert.notEqual(snap.pid, process.pid);

  const res = await controller.executeCell(
    "real-iso-1",
    { cell_id: "c-real", kind: "code", source: "hello isolated world" },
    { notebookPath: "notebooks/real.ipynb" },
  );
  assert.equal(res.cell.outputs?.[0]?.text, "hello isolated world");

  await controller.shutdownAll();
  assert.equal(controller.activeKernelCount(), 0);
  assert.equal(controller.kernelStatus("real-iso-1").state, "stopped");
});

test("plugin RPC lifecycle shuts down all kernels to 0 on plugin.deactivate", async () => {
  const hostToPlugin = new PassThrough();
  const pluginToHost = new PassThrough();
  const logs = new PassThrough();

  const plugin = new NotebookCellPlugin({
    clientOptions: {
      input: hostToPlugin,
      output: pluginToHost,
      logStream: logs,
    },
    kernelLauncher: async () => ({
      pid: 9999,
      async execute(): Promise<KernelExecutionResponse> {
        return { rawOutputs: [{ output_type: "stream", name: "stdout", text: "ok" }] };
      },
      async interrupt(): Promise<void> {},
      async shutdown(): Promise<void> {},
    }),
  });
  plugin.start();

  const host = new PluginHostClient({
    input: pluginToHost,
    output: hostToPlugin,
    logStream: new PassThrough(),
  });
  host.start();

  try {
    const initRes = (await host.request(RPC_METHODS.PLUGIN_INITIALIZE)) as {
      isolation: string;
      activeKernels: number;
    };
    assert.equal(initRes.isolation, "dedicated");
    assert.equal(initRes.activeKernels, 0);

    await host.request(RPC_METHODS.PLUGIN_ACTIVATE);
    await host.request(RPC_METHODS.PLUGIN_INVOKE_COMMAND, {
      command: "notebook.startKernel",
      payload: { spec: sampleSpec("rpc-kern-1") },
    });
    assert.equal(plugin.kernels.activeKernelCount(), 1);

    const deactRes = (await host.request(RPC_METHODS.PLUGIN_DEACTIVATE)) as {
      stoppedKernels: number;
      activeKernels: number;
    };
    assert.equal(deactRes.stoppedKernels, 1);
    assert.equal(deactRes.activeKernels, 0);
    assert.equal(plugin.kernels.activeKernelCount(), 0);

    // Commands rejected after deactivate.
    await assert.rejects(() =>
      host.request(RPC_METHODS.PLUGIN_INVOKE_COMMAND, {
        command: "notebook.kernelStatus",
        payload: { kernelId: "rpc-kern-1" },
      }),
    );

    // Re-activate and verify malformed RPC payloads return INVALID_PARAMS (not TypeError).
    await host.request(RPC_METHODS.PLUGIN_ACTIVATE);
    await assert.rejects(
      () =>
        host.request(RPC_METHODS.PLUGIN_INVOKE_COMMAND, {
          command: "notebook.startKernel",
          payload: { spec: null },
        }),
      (err: unknown) => err instanceof JsonRpcError && err.code === RPC_ERROR_CODES.INVALID_PARAMS,
    );
    await assert.rejects(
      () =>
        host.request(RPC_METHODS.PLUGIN_INVOKE_COMMAND, {
          command: "notebook.serialize",
          payload: { document: "not-an-object" },
        }),
      (err: unknown) => err instanceof JsonRpcError && err.code === RPC_ERROR_CODES.INVALID_PARAMS,
    );
    await assert.rejects(
      () =>
        host.request(RPC_METHODS.PLUGIN_INVOKE_COMMAND, {
          command: "notebook.handoffJupyter",
          payload: { handoff: null },
        }),
      (err: unknown) => err instanceof JsonRpcError && err.code === RPC_ERROR_CODES.INVALID_PARAMS,
    );
  } finally {
    host.close();
    plugin.client.close();
  }
});

test("concurrent shutdownAll/shutdownKernel during in-flight startKernel and restartKernel leaks zero kernels", async () => {
  let releaseLaunch!: () => void;
  let launchCount = 0;
  const livePids = new Set<number>();

  const controller = new KernelLifecycleController(async (): Promise<IsolatedKernelHandle> => {
    launchCount += 1;
    const myLaunch = launchCount;
    const pid = 7000 + myLaunch;
    if (myLaunch === 1 || myLaunch === 3 || myLaunch === 5) {
      await new Promise<void>((resolve) => {
        releaseLaunch = resolve;
      });
    }
    livePids.add(pid);
    return {
      pid,
      async execute(): Promise<KernelExecutionResponse> {
        return { rawOutputs: [] };
      },
      async interrupt(): Promise<void> {},
      async shutdown(): Promise<void> {
        livePids.delete(pid);
      },
    };
  });

  // Race 1: shutdownAll() intervenes while startKernel() is awaiting launcher.
  const startPromise = controller.startKernel(sampleSpec("race-start-all"));
  await new Promise((r) => setTimeout(r, 5));
  await controller.shutdownAll();
  releaseLaunch();
  await assert.rejects(
    () => startPromise,
    (err: unknown) => err instanceof NotebookValidationError && err.code === "KERNEL_SHUTDOWN",
  );
  assert.equal(controller.activeKernelCount(), 0);
  assert.equal(livePids.size, 0);

  // Race 2: shutdownKernel(id) intervenes while startKernel(id) is awaiting launcher.
  // Launch #2 is immediate (setup), launch #3 blocks.
  await controller.startKernel(sampleSpec("keep-alive"));
  const startPromise2 = controller.startKernel(sampleSpec("race-start-one"));
  await new Promise((r) => setTimeout(r, 5));
  await controller.shutdownKernel("race-start-one");
  releaseLaunch();
  await assert.rejects(
    () => startPromise2,
    (err: unknown) => err instanceof NotebookValidationError && err.code === "KERNEL_SHUTDOWN",
  );
  assert.equal(controller.activeKernelCount(), 1);
  assert.equal(livePids.size, 1);

  // Race 3: shutdownKernel(id) intervenes while restartKernel(id) is awaiting launcher.
  // Launch #4 is immediate (setup), launch #5 blocks during restart.
  await controller.startKernel(sampleSpec("race-restart"));
  const restartPromise = controller.restartKernel("race-restart");
  await new Promise((r) => setTimeout(r, 5));
  await controller.shutdownKernel("race-restart");
  releaseLaunch();
  await assert.rejects(
    () => restartPromise,
    (err: unknown) => err instanceof NotebookValidationError && err.code === "KERNEL_SHUTDOWN",
  );
  assert.equal(controller.kernelStatus("race-restart").state, "stopped");
  assert.equal(livePids.size, 1);

  await controller.shutdownAll();
  assert.equal(controller.activeKernelCount(), 0);
  // Verify every single spawned handle was shut down (zero live orphan handles).
  assert.equal(livePids.size, 0);
});
