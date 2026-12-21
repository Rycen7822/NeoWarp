import { assert, choice, expect, test, type Choice } from "@anomaly/tear/mbt";
import { createGoHost } from "../../go_bridge";

type Act =
  | { op: "start" }
  | { op: "stop"; cancelStopCtx: boolean }
  | {
      op: "register";
      id: "tr0" | "tr1" | "tr2" | "tr3";
      kind: "schedule" | "webhook";
      schedule: "@every 1m" | "@every 2m" | "@every 5m";
      enabled: boolean;
      optIn: boolean;
      wakeMech: "none" | "windows_task_scheduler";
    }
  | { op: "unregister"; id: "tr0" | "tr1" | "tr2" | "tr3" }
  | { op: "advance_mono_and_tick"; seconds: 30 | 60 | 120 | 600 }
  | { op: "jump_wall_and_tick"; seconds: -3600 | 3600 }
  | { op: "jump_mono_backward_and_tick"; seconds: 120 }
  | { op: "probe_canceled_stop_restart" }
  | {
      op: "dispatch_webhook";
      id: "tr2" | "tr3";
      deliveryId: "del0" | "del1" | "del2" | "del3";
      localAuth: boolean;
      failHandler: boolean;
    };

interface Reply {
  ok: boolean;
  panicked?: boolean;
  panic?: string;
  error?: string;
  fired?: number;
  monoUnchanged?: boolean;
  accepted?: boolean;
  duplicate?: boolean;
  activeAfter?: number;
  daemonsAfter?: number;
}

interface Snap {
  started: boolean;
  activeWorkers: number;
  daemonCount: number;
  adapterLiveCount: number;
  enabledOptInScheds: number;
  totalFired: number;
}

interface State {
  sawScheduleFire: boolean;
  sawWebhookDup: boolean;
  sawWallJumpSafe: boolean;
}

const trigHost = createGoHost<Act, Reply, Snap>("triggers_deadline_dispatch");

export default test<Act, State, { trig: typeof trigHost }>({
  id: "triggers-deadline-timer-dispatch",
  description:
    "Verify Dispatcher deadline timer loop, Start/Stop/Register/Unregister concurrency, " +
    "canceled-Stop single-worker drainage, zero idle workers/daemons, monotonic jump coalescing, wall-jump immunity, and webhook dedup",
  bug: "wall_jump_false_fire",
  maxSteps: 16,
  concurrency: 3,
  hosts: { trig: trigHost },
  state: () => ({ sawScheduleFire: false, sawWebhookDup: false, sawWallJumpSafe: false }),
  choices(w): Choice<Act>[] {
    const s = w.snapshots.trig;
    const out: Choice<Act>[] = [
      choice<Act>({ op: "start" }, s.started ? 1 : 4),
      choice<Act>({ op: "stop", cancelStopCtx: false }, s.started ? 3 : 1),
      ...(s.started ? [choice<Act>({ op: "stop", cancelStopCtx: true }, 1)] : []),
      choice<Act>(
        { op: "register", id: "tr0", kind: "schedule", schedule: "@every 5m", enabled: true, optIn: true, wakeMech: "windows_task_scheduler" },
        3,
      ),
      choice<Act>({ op: "register", id: "tr0", kind: "schedule", schedule: "@every 1m", enabled: true, optIn: true, wakeMech: "none" }, 3),
      choice<Act>(
        { op: "register", id: "tr1", kind: "schedule", schedule: "@every 2m", enabled: true, optIn: true, wakeMech: "windows_task_scheduler" },
        3,
      ),
      choice<Act>({ op: "register", id: "tr1", kind: "schedule", schedule: "@every 2m", enabled: false, optIn: false, wakeMech: "none" }, 2),
      choice<Act>({ op: "register", id: "tr2", kind: "webhook", schedule: "", enabled: true, optIn: true, wakeMech: "none" }, 3),
      choice<Act>({ op: "unregister", id: "tr0" }, 2),
      choice<Act>({ op: "unregister", id: "tr1" }, 2),
      choice<Act>({ op: "unregister", id: "tr2" }, 1),
      choice<Act>({ op: "advance_mono_and_tick", seconds: 30 }, 2),
      choice<Act>({ op: "advance_mono_and_tick", seconds: 60 }, 3),
      choice<Act>({ op: "advance_mono_and_tick", seconds: 600 }, 2),
      choice<Act>({ op: "jump_wall_and_tick", seconds: 3600 }, 2),
      choice<Act>({ op: "jump_wall_and_tick", seconds: -3600 }, 1),
      choice<Act>({ op: "jump_mono_backward_and_tick", seconds: 120 }, 1),
      ...(s.started && s.enabledOptInScheds > 0 ? [choice<Act>({ op: "probe_canceled_stop_restart" }, 2)] : []),
      choice<Act>({ op: "dispatch_webhook", id: "tr2", deliveryId: "del0", localAuth: true, failHandler: false }, 2),
      choice<Act>({ op: "dispatch_webhook", id: "tr2", deliveryId: "del1", localAuth: true, failHandler: true }, 2),
      choice<Act>({ op: "dispatch_webhook", id: "tr2", deliveryId: "del2", localAuth: true, failHandler: false }, 2),
      choice<Act>({ op: "dispatch_webhook", id: "tr2", deliveryId: "del3", localAuth: false, failHandler: false }, 1),
    ];
    return out;
  },
  act(w, a) {
    w.hosts.trig.send(a);
  },
  reply(w, sent, raw) {
    const r = raw as Reply;
    const a = sent.action;
    assert(!r.panicked, "triggers-no-panic", `${a.op} panicked: ${r.panic ?? ""}`);

    if (a.op === "probe_canceled_stop_restart" && r.ok) {
      assert(
        (r.activeAfter ?? 0) <= 1,
        "canceled-stop-restart-single-worker",
        `Stop(canceledCtx)+Start() spawned duplicate schedule workers: activeAfter=${r.activeAfter}`,
      );
    }
    if (a.op === "advance_mono_and_tick" && r.ok) {
      assert((r.fired ?? 0) <= 4, "mono-jump-coalesces-to-at-most-one-per-trigger", `fired=${r.fired}`);
      if ((r.fired ?? 0) > 0) w.state.sawScheduleFire = true;
    }
    if (a.op === "jump_wall_and_tick" && r.ok) {
      if (r.monoUnchanged) {
        expect(r.fired ?? 0, "wall-jump-no-false-fire").toEqual(0);
      }
      w.state.sawWallJumpSafe = true;
    }
    if (a.op === "dispatch_webhook") {
      if (!a.localAuth) {
        assert(!r.ok, "unauth-webhook-rejected", "webhook without localAuth accepted");
      }
      if (r.ok && r.duplicate) {
        w.state.sawWebhookDup = true;
      }
    }
  },
  cover: {
    "schedule-fired": 15,
    "webhook-dedup-seen": 10,
    "zero-idle-workers": 30,
  },
  check(w) {
    const s = w.snapshots.trig;
    expect(s.adapterLiveCount, "wake-adapter-matches-daemon-count").toEqual(s.daemonCount);
    if (!s.started) {
      expect(s.daemonCount, "zero-daemons-when-stopped").toEqual(0);
      expect(s.activeWorkers, "zero-workers-when-stopped").toEqual(0);
      w.collect("zero-idle-workers");
    } else {
      const wantWorkers = s.enabledOptInScheds > 0 ? 1 : 0;
      expect(s.activeWorkers, "active-workers-matches-enabled-schedules").toEqual(wantWorkers);
      if (wantWorkers === 0) w.collect("zero-idle-workers");
    }
    if (w.state.sawScheduleFire) w.collect("schedule-fired");
    if (w.state.sawWebhookDup) w.collect("webhook-dedup-seen");
  },
});
