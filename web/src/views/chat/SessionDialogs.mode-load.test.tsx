// @vitest-environment jsdom
// The mode writes load as a chunk of their own (session-mode-writes.ts). A change whose chunk does not load says so and
// leaves the session as it was; the banner's switch answers the click at once while the chunk loads.
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { Session } from "../../lib/types";

const toast = vi.hoisted(() => vi.fn());
const load = vi.hoisted(() => ({ fail: false, gate: null as Promise<void> | null }));
vi.mock("../../ui/atoms", async (original) => ({ ...await original<typeof import("../../ui/atoms")>(), toast }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const session = { machine_id: "m", session_id: "s", title: "Probe", status: "idle", agent: "claude", permission_mode: "default", model: "old-model" } as Session;

// Each case loads the modules afresh (vi.resetModules), so the mocked chunk's outcome is decided per case; the store
// and the words are those fresh copies too.
let t: typeof import("../../i18n").t;
let getSession: typeof import("../../lib/store").getSession;
let store: typeof import("../../lib/store");
let api: typeof import("../../lib/api");
let modeTitle: typeof import("../../lib/session-actions").modeTitle;
beforeEach(async () => {
  vi.resetModules();
  // Registered again for every case: a hoisted vi.mock keeps its first module across resetModules, and that module
  // would write into an earlier case's store.
  vi.doUnmock("./session-mode-writes");
  vi.doMock("./session-mode-writes", async (original) => {
    if (load.gate) await load.gate;
    if (load.fail) throw new TypeError("Failed to fetch dynamically imported module: /assets/session-mode-writes.js");
    return original();
  });
  toast.mockClear();
  load.fail = false;
  load.gate = null;
  const i18n = await import("../../i18n");
  await i18n.initI18n("en");
  t = i18n.t;
  api = await import("../../lib/api");
  api.setToken("synthetic-mode-owner");
  store = await import("../../lib/store");
  store.reset();
  store.upsertSession(session);
  getSession = store.getSession;
  modeTitle = (await import("../../lib/session-actions")).modeTitle;
});

afterEach(() => {
  vi.unstubAllGlobals();
});

it("says a change did not happen when its code does not load, sends nothing and leaves the session as it was", async () => {
  const fetch = vi.fn();
  vi.stubGlobal("fetch", fetch);
  load.fail = true;
  const { applyModes } = await import("./SessionDialogs");
  await expect(applyModes(() => session, { permission_mode: "acceptEdits" })).resolves.toBe(false);
  expect(fetch).not.toHaveBeenCalled();
  expect(getSession("m", "s")).toMatchObject({ permission_mode: "default", model: "old-model" });
  expect(getSession("m", "s")?.pending_permission_mode).toBeUndefined();
  expect(toast).toHaveBeenCalledWith(t("chat-sessiondialogs.change_not_loaded"), "error");
});

it("says the same for a model or launcher change that did not load", async () => {
  vi.stubGlobal("fetch", vi.fn());
  load.fail = true;
  const { applyModes, useModeSet } = await import("./SessionDialogs");
  await expect(applyModes(() => session, { model: "new-model" })).resolves.toBe(false);
  expect(getSession("m", "s")?.model).toBe("old-model");
  let set!: ReturnType<typeof useModeSet>;
  function Probe() { set = useModeSet(session); return null; }
  const root = createRoot(document.createElement("div"));
  act(() => root.render(<Probe />));
  await expect(set.switchLauncher({ launcher: "other" })).resolves.toBe(false);
  expect(getSession("m", "s")?.pending_switch).toBeUndefined();
  expect(toast).toHaveBeenCalledTimes(2);
  expect(toast).toHaveBeenLastCalledWith(t("chat-sessiondialogs.change_not_loaded"), "error");
  act(() => root.unmount());
});

it("still draws a permission change ahead and puts it back when the Persona server refuses it", async () => {
  let answer!: (r: Response) => void;
  vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>((resolve) => { answer = resolve; })));
  const { applyModes } = await import("./SessionDialogs");
  const done = applyModes(() => session, { permission_mode: "acceptEdits" });
  await vi.waitFor(() => expect(getSession("m", "s")?.pending_permission_mode).toBe("acceptEdits"));
  expect(getSession("m", "s")?.permission_mode).toBe("default");
  answer(new Response(JSON.stringify({ code: "refused", error: "Refused" }), { status: 409, headers: { "Content-Type": "application/json" } }));
  await expect(done).resolves.toBe(false);
  expect(getSession("m", "s")?.pending_permission_mode).toBeUndefined();
  expect(getSession("m", "s")?.permission_mode).toBe("default");
  expect(toast).toHaveBeenCalledWith(expect.stringContaining("Couldn't change"), "error");
});

it("shows the banner's switch as busy at once while the change's code loads", async () => {
  const fetch = vi.fn(async () => Response.json({ applied: "now", permission_mode: "default" }));
  vi.stubGlobal("fetch", fetch);
  let release!: () => void;
  load.gate = new Promise((resolve) => { release = resolve; });
  const { AutoClassifierBanner } = await import("./AutoClassifierBanner");
  const host = document.body.appendChild(document.createElement("div"));
  const root = createRoot(host);
  act(() => root.render(<AutoClassifierBanner session={{ ...session, permission_mode: "auto" }} canSwitch onDismiss={() => {}} />));
  const button = host.querySelectorAll("button")[0];
  expect(button.textContent).toBe(t("chat-auto-classifier.switch_action", { mode: modeTitle("default") }));
  act(() => button.click());
  expect(button.getAttribute("aria-busy")).toBe("true");
  expect(button.disabled).toBe(true);
  await act(async () => {});
  expect(fetch).not.toHaveBeenCalled();
  expect(getSession("m", "s")?.pending_permission_mode).toBeUndefined();
  release();
  await vi.waitFor(async () => {
    await act(async () => {});
    expect(button.getAttribute("aria-busy")).toBeNull();
  });
  act(() => root.unmount());
  host.remove();
});

// A change is aimed when it is made: the conversation and the account / Assistant it goes to are those of the click,
// even when another conversation shows by the time the writes' code is in.
const gate = () => {
  let release!: () => void;
  load.gate = new Promise<void>((resolve) => { release = resolve; });
  return () => release();
};
const other = { ...session, session_id: "other", title: "Other" } as Session;
const pathOf = (call: unknown[]) => String(call[0]);

it("writes a permission change to the conversation it was made in, on top of what that conversation shows by then", async () => {
  const fetch = vi.fn(async () => Response.json({ applied: "now", permission_mode: "acceptEdits" }));
  vi.stubGlobal("fetch", fetch);
  store.upsertSession(other);
  const release = gate();
  const { applyModes } = await import("./SessionDialogs");
  let shown = session;
  const done = applyModes(() => shown, { permission_mode: "acceptEdits" });
  shown = other;
  store.upsertSession({ ...session, title: "Renamed meanwhile" });
  release();
  await expect(done).resolves.toBe(true);
  expect(fetch).toHaveBeenCalledTimes(1);
  expect(pathOf(fetch.mock.calls[0])).toContain("/sessions/m/s/modes");
  expect(getSession("m", "s")).toMatchObject({ permission_mode: "acceptEdits", title: "Renamed meanwhile" });
  expect(getSession("m", "other")).toMatchObject({ permission_mode: "default", title: "Other" });
});

it("switches the launcher of the conversation it was made in, and leaves the hook on the conversation it shows now", async () => {
  const fetch = vi.fn(async () => Response.json({}));
  vi.stubGlobal("fetch", fetch);
  store.upsertSession(other);
  const release = gate();
  const { useModeSet } = await import("./SessionDialogs");
  let set!: ReturnType<typeof useModeSet>;
  function Probe({ s }: { s: Session }) { set = useModeSet(s); return null; }
  const root = createRoot(document.createElement("div"));
  act(() => root.render(<Probe s={session} />));
  const done = set.switchLauncher({ launcher: "synthetic-other-launcher" });
  act(() => root.render(<Probe s={other} />));
  release();
  await expect(done).resolves.toBe(true);
  expect(fetch).toHaveBeenCalledTimes(1);
  expect(pathOf(fetch.mock.calls[0])).toContain("/sessions/m/s/modes");
  expect(getSession("m", "s")?.pending_switch?.launcher).toBe("synthetic-other-launcher");
  expect(getSession("m", "other")?.pending_switch).toBeUndefined();
  expect(set.latest.current.session_id).toBe("other");
  act(() => root.unmount());
});

it("sends nothing and says so when the account changed while the writes' code loaded", async () => {
  const fetch = vi.fn(async () => Response.json({ applied: "now", permission_mode: "acceptEdits" }));
  vi.stubGlobal("fetch", fetch);
  const release = gate();
  const { applyModes } = await import("./SessionDialogs");
  const done = applyModes(() => session, { permission_mode: "acceptEdits" });
  api.setToken("synthetic-other-owner");
  release();
  await expect(done).resolves.toBe(false);
  expect(fetch).not.toHaveBeenCalled();
  expect(getSession("m", "s")).toMatchObject({ permission_mode: "default" });
  expect(getSession("m", "s")?.pending_permission_mode).toBeUndefined();
  expect(toast).toHaveBeenCalledWith(t("chat-sessiondialogs.change_scope_moved"), "error");
});

it("sends only the later of two permission picks made while the writes' code loaded", async () => {
  const fetch = vi.fn(async (_url: string, init?: RequestInit) => Response.json({ applied: "now", permission_mode: JSON.parse(String(init?.body)).permission_mode }));
  vi.stubGlobal("fetch", fetch);
  const release = gate();
  const { applyModes } = await import("./SessionDialogs");
  const first = applyModes(() => session, { permission_mode: "acceptEdits" });
  const second = applyModes(() => session, { permission_mode: "plan" });
  release();
  await expect(Promise.all([first, second])).resolves.toEqual([false, true]);
  expect(fetch.mock.calls.map(([, init]) => JSON.parse(String(init?.body)).permission_mode)).toEqual(["plan"]);
  expect(getSession("m", "s")?.permission_mode).toBe("plan");
});

it("calls a change off when its code takes too long, and sends nothing when the code arrives after that", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  try {
    const fetch = vi.fn(async () => Response.json({ applied: "now", permission_mode: "acceptEdits" }));
    vi.stubGlobal("fetch", fetch);
    const release = gate();
    const { applyModes } = await import("./SessionDialogs");
    const done = applyModes(() => session, { permission_mode: "acceptEdits" });
    await vi.advanceTimersByTimeAsync(15_000);
    await expect(done).resolves.toBe(false);
    expect(toast).toHaveBeenCalledWith(t("chat-sessiondialogs.change_not_loaded"), "error");
    release();
    await vi.advanceTimersByTimeAsync(10);
    expect(fetch).not.toHaveBeenCalled();
    expect(getSession("m", "s")?.pending_permission_mode).toBeUndefined();
  } finally {
    vi.useRealTimers();
  }
});

it("drops a Plan toggle whose conversation left the mode it was toggled from while the code loaded", async () => {
  const fetch = vi.fn(async () => Response.json({ applied: "now", permission_mode: "default" }));
  vi.stubGlobal("fetch", fetch);
  const inPlan = { ...session, permission_mode: "plan" } as Session;
  store.upsertSession(inPlan);
  const release = gate();
  const { applyModes } = await import("./SessionDialogs");
  const done = applyModes(() => inPlan, { permission_mode: "default" }, { permission_mode: "plan" });
  store.upsertSession({ ...inPlan, permission_mode: "acceptEdits" });
  release();
  await expect(done).resolves.toBe(false);
  expect(fetch).not.toHaveBeenCalled();
  expect(getSession("m", "s")?.permission_mode).toBe("acceptEdits");
  expect(toast).toHaveBeenCalledWith(t("chat-sessiondialogs.change_mode_moved"), "error");
});

it("sends a change made before the Assistant list answered once it answers while the code loads (the same account)", async () => {
  const fetch = vi.fn(async () => Response.json({ applied: "now", permission_mode: "acceptEdits" }));
  vi.stubGlobal("fetch", fetch);
  const release = gate();
  const { applyModes } = await import("./SessionDialogs");
  const done = applyModes(() => session, { permission_mode: "acceptEdits" });
  (await import("../../lib/manager-choice")).settleRosterDefault();
  release();
  await expect(done).resolves.toBe(true);
  expect(fetch).toHaveBeenCalledTimes(1);
  expect(getSession("m", "s")?.permission_mode).toBe("acceptEdits");
  expect(toast).not.toHaveBeenCalled();
});

it("builds a launcher switch on the row as it is now when the hook moved on while the code loaded", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => Response.json({})));
  store.upsertSession(other);
  const release = gate();
  const { useModeSet } = await import("./SessionDialogs");
  let set!: ReturnType<typeof useModeSet>;
  function Probe({ s }: { s: Session }) { set = useModeSet(s); return null; }
  const root = createRoot(document.createElement("div"));
  act(() => root.render(<Probe s={session} />));
  const done = set.switchLauncher({ launcher: "synthetic-other-launcher" });
  act(() => root.render(<Probe s={other} />));
  store.upsertSession({ ...session, title: "Renamed meanwhile" });
  release();
  await expect(done).resolves.toBe(true);
  expect(getSession("m", "s")).toMatchObject({ title: "Renamed meanwhile", pending_switch: expect.objectContaining({ launcher: "synthetic-other-launcher" }) });
  act(() => root.unmount());
});
