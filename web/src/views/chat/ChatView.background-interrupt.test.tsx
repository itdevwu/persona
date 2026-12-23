// @vitest-environment jsdom
// Real backend interrupt/background-task contract & STOP_SETTLE_MS request-sequence isolation (#32423):
// 1. Background-only states without a live foreground turn never render a fake Stop button or fire plain /interrupt
//    (preserving #17647/#28623 and matching runtime turn_over_background rejections).
// 2. Queued or undelivered messages blocked by background tasks stay recoverable via the real backend contracts:
//    POST .../queue/send-now (with stop_background: true confirmation) and POST .../undelivered/{msg}/stop-background-and-send.
// 3. Foreground turns held by background commands expose Stop waiting unless offline (conn === "offline" or offline prop).
// 4. STOP_SETTLE_MS timers and in-flight interrupt responses are strictly isolated by request sequence across rapid
//    re-stops, late responses, session switches, and unmount.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import type { BackgroundTask, Item, Session, UndeliveredMessage } from "../../lib/types";
import { NARROW } from "../../lib/viewport";

await initI18n("zh-Hans");

const media = vi.hoisted(() => new Set<string>());
const confirmMock = vi.hoisted(() => vi.fn<(req: { title: string; message?: string; confirmLabel: string }) => Promise<boolean>>());
const toastMock = vi.hoisted(() => vi.fn<(msg: string, tone?: "ok" | "error") => void>());

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (query: string) => ({
    get matches() { return media.has(query); },
    addEventListener() {},
    removeEventListener() {},
  });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

const captured = vi.hoisted(() => ({
  sessions: {} as Record<string, Session>,
  conn: "online" as "online" | "connecting" | "offline",
  readOnlySession: false,
}));
const transcript = vi.hoisted(() => ({
  items: [] as Item[],
  loading: false,
  error: "",
  hasMore: false,
  streaming: "",
  streamEnded: false,
  streamEndedThrough: undefined as number | undefined,
}));

vi.mock("../../lib/panel", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/panel")>(), usePanel: () => null }));
vi.mock("../../lib/router", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/router")>(), useRoute: () => ({ name: "session", mid: "hub", id: "c1" }) }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));
vi.mock("../../ui/confirm", () => ({ askConfirm: confirmMock }));
vi.mock("../../ui/atoms", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ui/atoms")>();
  return { ...actual, toast: toastMock };
});

const store = await import("../../lib/store");
const feed = await import("./useTranscript");
const { ChatView } = await import("../shell/chat/ChatView");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  await act(() => vi.dynamicImportSettled());
  for (let i = 0; i < 6; i++) {
    await act(async () => { await Promise.resolve(); });
  }
  if (!vi.isFakeTimers()) {
    for (let i = 0; i < 4; i++) {
      await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
    }
  }
};

const timerTask: BackgroundTask = {
  id: "timer-1",
  kind: "monitor",
  description: "Timer: 30m",
  started_at: "2026-12-23T06:35:26Z",
};

const shellTask: BackgroundTask = {
  id: "shell-1",
  kind: "shell",
  description: "Build release",
  command: "make release",
  started_at: "2026-12-23T06:40:00Z",
};

const sessionKey = (mid: string, sid: string) => `${mid}/${sid}`;
const setSession = (s: Session) => {
  captured.sessions[sessionKey(s.machine_id, s.session_id)] = s;
};
const stopBtn = () => host.querySelector<HTMLButtonElement>('[data-testid="composer-stop"]');
const visible = (el: Element | null) => el !== null && !el.closest('[hidden], [aria-hidden="true"]');
const pressEscape = (target: EventTarget = window) => act(() => {
  target.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
});

function deferred<T>() {
  let resolve!: (v: T) => void;
  let reject!: (e: unknown) => void;
  const promise = new Promise<T>((res, rej) => { resolve = res; reject = rej; });
  return { promise, resolve, reject };
}

beforeEach(() => {
  media.clear();
  localStorage.clear();
  confirmMock.mockReset();
  toastMock.mockReset();
  captured.conn = "online";
  captured.readOnlySession = false;
  captured.sessions = {};
  setSession({
    machine_id: "hub",
    session_id: "c1",
    title: "Conversation",
    cwd: "/code",
    status: "idle",
    state: "idle",
  } as Session);
  transcript.items = [
    { id: "u1#0", seq: 1, role: "user", kind: "text", text: "Schedule a 30m check", ts: "2026-12-23T06:35:00Z" },
    { id: "a1#0", seq: 2, role: "assistant", kind: "text", text: "Scheduled a 30m timer.", ts: "2026-12-23T06:35:27Z" },
  ];
  transcript.loading = false;
  transcript.streaming = "";
  transcript.streamEnded = false;
  transcript.streamEndedThrough = undefined;
  vi.spyOn(feed, "useTranscript").mockReturnValue(transcript as ReturnType<typeof feed.useTranscript>);
  vi.spyOn(store, "getSession").mockImplementation((mid, sid) => captured.sessions[sessionKey(mid, sid)]);
  // The interrupt callback gates on the live connection state, not on a render's snapshot: read it through the same knob.
  const realGetState = store.getState;
  vi.spyOn(store, "getState").mockImplementation(() => ({ ...realGetState(), conn: captured.conn }));
  vi.spyOn(store, "useStore").mockImplementation((select) =>
    select({
      ...store.getState(),
      conn: captured.conn,
      readOnlySession: captured.readOnlySession,
      sessions: { hub: Object.values(captured.sessions) },
    }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  await flush();
  host.remove();
  vi.useRealTimers();
  vi.restoreAllMocks();
  store.reset();
  vi.unstubAllGlobals();
});

describe("Background-task recovery and real interrupt contracts (#32423)", () => {
  it("keeps plain /interrupt Stop and Esc hidden during pure background-only wait/work states (#17647/#28623)", async () => {
    const interrupts: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: string | URL | Request) => {
      const url = String(input);
      if (url.endsWith("/interrupt")) {
        interrupts.push(url);
        return Response.json({ code: "turn_over_background", error: "This turn had already ended" }, { status: 409 });
      }
      return Response.json({});
    }));

    setSession({
      machine_id: "hub",
      session_id: "c1",
      title: "Agent",
      cwd: "/code",
      agent: "agy",
      source_kind: "runtime",
      status: "working",
      state: "working",
      state_since: "2026-12-23T06:35:27Z",
      background_working: true,
      background_waiting: true,
      background: [timerTask],
      capabilities: { send: true, interrupt: true, queue_edit: true, queue_send_now: true },
    } as Session);

    await act(async () => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();

    expect(stopBtn()).toBeNull();
    pressEscape();
    await flush();
    expect(interrupts).toEqual([]);

    // Narrow viewport keeps PR #38984 collapsed composer controls without fabricating a collapsed Stop button.
    media.add(NARROW);
    setSession({
      ...captured.sessions["hub/c1"]!,
      model: "gemini-2.5-pro",
      permission_mode: "default",
      available_models: [{ id: "gemini-2.5-pro", label: "Gemini 2.5 Pro", efforts: ["low", "medium", "high"] }],
      available_modes: ["default", "plan", "auto"],
      capabilities: { send: true, interrupt: true, modes: true, queue_edit: true, queue_send_now: true },
    } as Session);
    await act(async () => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();

    expect(host.querySelector("[data-composer-collapsed-bar]")).not.toBeNull();
    expect(stopBtn()).toBeNull();
    expect(host.textContent).toContain("Gemini 2.5 Pro");
    pressEscape();
    await flush();
    expect(interrupts).toEqual([]);
  });

  it("recovers queued agy messages behind a background timer via queue/send-now + stop_background confirmation without calling /interrupt", async () => {
    const requests: { url: string; body?: unknown }[] = [];
    const reason = "This message can't join the work in progress, and 1 background task is still running (Timer: 30m).";
    let sendNowAttempts = 0;

    vi.stubGlobal("fetch", vi.fn(async (input: string | URL | Request, init?: RequestInit) => {
      const url = String(input);
      const body = typeof init?.body === "string" && init.body ? JSON.parse(init.body) : undefined;
      requests.push({ url, body });
      if (url.endsWith("/queue/send-now")) {
        sendNowAttempts += 1;
        if (sendNowAttempts === 1) {
          return Response.json({
            code: "busy",
            delivered: "none",
            retryable: true,
            reason: "background_tasks",
            error: reason,
            background_tasks: [{ description: "Timer: 30m" }],
            background_tasks_count: 1,
          }, { status: 409 });
        }
        return Response.json({ sent: true });
      }
      return Response.json({});
    }));
    confirmMock.mockResolvedValue(true);

    setSession({
      machine_id: "hub",
      session_id: "c1",
      title: "Assistant",
      cwd: "/code",
      assistant: true,
      agent: "agy",
      source_kind: "runtime",
      status: "working",
      state: "working",
      state_since: "2026-12-23T06:35:27Z",
      background_working: true,
      background_waiting: true,
      background: [timerTask],
      queued: ["Follow-up message"],
      capabilities: { send: true, interrupt: true, queue_edit: true, queue_send_now: true },
    } as Session);

    await act(async () => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();

    // Background-ended turn never exposes plain /interrupt Stop or Esc, avoiding turn_over_background and queue drop.
    expect(stopBtn()).toBeNull();
    pressEscape();
    await flush();

    const waitToggle = host.querySelector<HTMLButtonElement>("[data-queue-wait-toggle]");
    expect(waitToggle).not.toBeNull();
    await act(async () => waitToggle!.click());
    await flush();
    expect(host.querySelector("[data-queue-wait-inspector]")).not.toBeNull();
    expect(host.querySelector("[data-queue-wait-stop]")).toBeNull();

    // Send now follows the real stop_background confirmation contract.
    const sendNowBtn = host.querySelector<HTMLButtonElement>("[data-send-now]");
    expect(sendNowBtn).not.toBeNull();
    await act(async () => sendNowBtn!.click());
    await flush();

    expect(confirmMock).toHaveBeenCalledTimes(1);
    expect(confirmMock.mock.calls[0]![0]).toMatchObject({
      title: t("chat-queuepanel.stop_background_title"),
      confirmLabel: t("chat-queuepanel.stop_background_confirm"),
    });
    expect(confirmMock.mock.calls[0]![0].message).toContain("Timer: 30m");

    const sendNowCalls = requests.filter((r) => r.url.endsWith("/queue/send-now"));
    expect(sendNowCalls).toHaveLength(2);
    expect(sendNowCalls[0]!.body).toEqual({});
    expect(sendNowCalls[1]!.body).toEqual({ stop_background: true });
    expect(requests.some((r) => r.url.endsWith("/interrupt"))).toBe(false);
  });

  it("reports QueuePanel send-now failures with send_now_failed rather than generic update failure", async () => {
    vi.stubGlobal("fetch", vi.fn(async (input: string | URL | Request) => {
      if (String(input).endsWith("/queue/send-now")) {
        return Response.json({ code: "busy", error: "The conversation is being rewound" }, { status: 409 });
      }
      return Response.json({});
    }));

    setSession({
      machine_id: "hub",
      session_id: "c1",
      title: "Assistant",
      cwd: "/code",
      assistant: true,
      agent: "agy",
      source_kind: "runtime",
      status: "working",
      state: "working",
      background_working: true,
      background_waiting: true,
      background: [timerTask],
      queued: ["Follow-up message"],
      capabilities: { send: true, interrupt: true, queue_edit: true, queue_send_now: true },
    } as Session);

    await act(async () => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();

    const sendNowBtn = host.querySelector<HTMLButtonElement>("[data-send-now]");
    expect(sendNowBtn).not.toBeNull();
    await act(async () => sendNowBtn!.click());
    await flush();

    expect(toastMock).toHaveBeenCalledWith(
      t("chat-queuepanel.send_now_failed", { error: "The conversation is being rewound" }),
      "error",
    );
    expect(toastMock).not.toHaveBeenCalledWith(
      t("chat-queuepanel.failed", { error: "The conversation is being rewound" }),
      "error",
    );
  });

  it("surfaces stop-background-and-send on both DeliveryBanner and UndeliveredBubble for blocker: background_tasks", async () => {
    const stopBgCalls: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: string | URL | Request) => {
      const url = String(input);
      if (url.includes("/stop-background-and-send")) {
        stopBgCalls.push(url);
        return Response.json({ ok: true });
      }
      return Response.json({});
    }));

    const blocked: UndeliveredMessage = {
      id: "u-bg-1",
      text: "Please check deployment status",
      at: "2026-12-23T06:40:00Z",
      state: "waiting",
      queued: true,
      blocker: "background_tasks",
      background_tasks: [{ description: "Timer: 30m", started_at: "2026-12-23T06:35:26Z" }],
      background_tasks_count: 1,
      error: "Waiting for 1 background task (Timer: 30m) — will send when it ends",
    };

    setSession({
      machine_id: "hub",
      session_id: "c1",
      title: "Assistant",
      cwd: "/code",
      assistant: true,
      agent: "agy",
      source_kind: "runtime",
      status: "working",
      state: "working",
      background_working: true,
      background_waiting: true,
      background: [timerTask],
      undelivered: [blocked],
      capabilities: { send: true, interrupt: true },
    } as Session);

    await act(async () => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();

    expect(stopBtn()).toBeNull();
    const bannerBtn = host.querySelector<HTMLButtonElement>('[data-delivery-stop-background="u-bg-1"]');
    const bubbleBtn = host.querySelector<HTMLButtonElement>('[data-undelivered-stop-background="u-bg-1"]');
    expect(bannerBtn).not.toBeNull();
    expect(bubbleBtn).not.toBeNull();

    await act(async () => bannerBtn!.click());
    await flush();

    expect(stopBgCalls).toHaveLength(1);
    expect(stopBgCalls[0]).toContain("/assistant/conversations/c1/undelivered/u-bg-1/stop-background-and-send");
  });

  it("hides QueuePanel Stop waiting and Composer Stop when offline (conn offline or offline prop) even on an open foreground turn", async () => {
    const interrupts: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: string | URL | Request) => {
      const url = String(input);
      if (url.endsWith("/interrupt")) interrupts.push(url);
      return Response.json({});
    }));

    setSession({
      machine_id: "hub",
      session_id: "c1",
      title: "Assistant",
      cwd: "/code",
      assistant: true,
      status: "working",
      state: "working",
      background: [shellTask],
      queued: ["Next step"],
      capabilities: { send: true, interrupt: true },
    } as Session);

    // Online foreground turn held by a background command shows Stop waiting and Composer Stop.
    await act(async () => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();
    expect(visible(stopBtn())).toBe(true);
    await act(async () => host.querySelector<HTMLButtonElement>("[data-queue-wait-toggle]")!.click());
    await flush();
    expect(host.querySelector("[data-queue-wait-stop]")).not.toBeNull();

    // Machine/line offline hides Stop waiting.
    await act(async () => root.render(<ChatView mid="hub" sid="c1" assistant offline="Machine offline" />));
    await flush();
    expect(host.querySelector("[data-queue-wait-stop]")).toBeNull();

    // Hub WebSocket offline disables canInterrupt everywhere (Composer Stop, Stop waiting, and Esc).
    captured.conn = "offline";
    await act(async () => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();
    expect(stopBtn()).toBeNull();
    expect(host.querySelector("[data-queue-wait-stop]")).toBeNull();
    pressEscape();
    await flush();
    expect(interrupts).toEqual([]);
  });
});

describe("Header overflow Interrupt follows the hub's connection (PR #39438 follow-up)", () => {
  const moreButton = () => host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-chatview.more_actions")}"]`);
  const interruptRow = () => [...document.querySelectorAll<HTMLElement>('[role="menu"] [role^="menuitem"]')]
    .find((row) => row.textContent?.includes(t("chat-chatview.interrupt")));
  const menuOpen = () => document.querySelector('[role="menu"]') !== null;
  const openMore = async () => {
    // A second click on More closes the menu it opened: start from closed so every call really opens it.
    if (menuOpen()) {
      await act(async () => { moreButton()!.click(); });
      await flush();
      expect(menuOpen()).toBe(false);
    }
    const more = moreButton();
    expect(more, "the header's More button should be reachable").toBeTruthy();
    await act(async () => { more!.click(); });
    await flush();
    await act(async () => { await vi.dynamicImportSettled(); });
    await flush();
    expect(menuOpen(), "the header menu should be open").toBe(true);
    expect(document.querySelectorAll('[role="menu"] [role^="menuitem"]').length).toBeGreaterThan(0);
  };
  // An agent row with interrupt, kept at its last working state while the hub goes away.
  const workingAgent = (): Session => ({
    machine_id: "hub",
    session_id: "c1",
    title: "Agent c1",
    cwd: "/code",
    agent: "agy",
    source_kind: "runtime",
    status: "working",
    state: "working",
    state_since: "2026-12-23T06:35:27Z",
    capabilities: { send: true, interrupt: true },
  } as Session);

  it("hides the ⋯ Interrupt row while the hub is offline and shows it again once connected", async () => {
    const interrupts: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: string | URL | Request) => {
      const url = String(input);
      if (url.endsWith("/interrupt")) interrupts.push(url);
      return Response.json({});
    }));
    setSession(workingAgent());

    // Online: the row is the one the turn's own Interrupt is.
    await act(async () => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    await openMore();
    expect(interruptRow()).toBeTruthy();

    // The hub drops while the row still reads working: the ⋯ Interrupt row goes with the composer's Stop.
    captured.conn = "offline";
    await act(async () => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    await openMore();
    expect(interruptRow()).toBeUndefined();
    expect(interrupts).toEqual([]);
  });

  it("never posts an interrupt once the hub drops after the menu opened", async () => {
    const interrupts: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: string | URL | Request) => {
      const url = String(input);
      if (url.endsWith("/interrupt")) interrupts.push(url);
      return Response.json({});
    }));
    setSession(workingAgent());

    await act(async () => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    await openMore();
    const row = interruptRow();
    expect(row).toBeTruthy();

    // The row was drawn while online; the connection drops before the click. The callback's own gate must hold.
    captured.conn = "offline";
    await act(async () => { row!.click(); });
    await flush();
    expect(interrupts).toEqual([]);
    expect(toastMock).not.toHaveBeenCalledWith(expect.stringContaining(t("chat-chatview.interrupt_failed", { error: "" })), "error");
  });
});

describe("STOP_SETTLE_MS and in-flight interrupt sequence isolation (P2)", () => {
  const workingSession = (sid: string): Session => ({
    machine_id: "hub",
    session_id: sid,
    title: `Agent ${sid}`,
    cwd: "/code",
    agent: "agy",
    source_kind: "runtime",
    status: "working",
    state: "working",
    state_since: "2026-12-23T06:35:27Z",
    background_working: false,
    capabilities: { send: true, interrupt: true },
  } as Session);

  const idleSession = (sid: string): Session => ({
    ...workingSession(sid),
    status: "idle",
    state: "idle",
  } as Session);

  it("never lets an earlier stop's late settled response unlock a newer stop in flight", async () => {
    const interruptMod = await import("../../lib/interrupt-agent");
    const first = deferred<{ settled?: boolean; state?: string }>();
    const second = deferred<{ settled?: boolean; state?: string }>();
    let callCount = 0;
    vi.spyOn(interruptMod, "interruptAgent").mockImplementation(() => {
      callCount += 1;
      return callCount === 1 ? first.promise : second.promise;
    });

    setSession(workingSession("p2-settled"));
    await act(async () => root.render(<ChatView mid="hub" sid="p2-settled" />));
    await flush();

    // Start Stop #1 (in flight).
    await act(async () => { stopBtn()!.click(); });
    await flush();
    expect(callCount).toBe(1);
    expect(stopBtn()?.disabled).toBe(true);

    // Session settles idle while Stop #1 is still in flight, then a new foreground turn starts.
    setSession(idleSession("p2-settled"));
    await act(async () => root.render(<ChatView mid="hub" sid="p2-settled" />));
    await flush();
    setSession(workingSession("p2-settled"));
    await act(async () => root.render(<ChatView mid="hub" sid="p2-settled" />));
    await flush();
    expect(stopBtn()?.disabled).toBe(false);

    // Start Stop #2 (also in flight).
    await act(async () => { stopBtn()!.click(); });
    await flush();
    expect(callCount).toBe(2);
    expect(stopBtn()?.disabled).toBe(true);

    // Stop #1 resolves late with settled: true — MUST NOT unlock Stop #2.
    await act(async () => {
      first.resolve({ settled: true });
      await Promise.resolve();
    });
    await flush();
    expect(stopBtn()?.disabled).toBe(true);

    // Clicking Stop again while Stop #2 is still in flight must remain deduplicated.
    await act(async () => { stopBtn()!.click(); });
    await flush();
    expect(callCount).toBe(2);

    // Only Stop #2 settling unlocks Stop.
    await act(async () => {
      second.resolve({ settled: true });
      await Promise.resolve();
    });
    await flush();
    expect(stopBtn()?.disabled).toBe(false);
  });

  it("never lets an earlier stop's late unsettled response arm a 5s timer that prematurely unlocks a newer stop", async () => {
    vi.useFakeTimers();
    const interruptMod = await import("../../lib/interrupt-agent");
    const first = deferred<{ settled?: boolean; state?: string }>();
    const second = deferred<{ settled?: boolean; state?: string }>();
    let callCount = 0;
    vi.spyOn(interruptMod, "interruptAgent").mockImplementation(() => {
      callCount += 1;
      return callCount === 1 ? first.promise : second.promise;
    });

    setSession(workingSession("p2-timer"));
    await act(async () => root.render(<ChatView mid="hub" sid="p2-timer" />));
    await flush();

    // Start Stop #1.
    await act(async () => { stopBtn()!.click(); });
    await flush();
    expect(callCount).toBe(1);

    // Turn settles early -> Stop #2 starts and remains in flight.
    setSession(idleSession("p2-timer"));
    await act(async () => root.render(<ChatView mid="hub" sid="p2-timer" />));
    await flush();
    setSession(workingSession("p2-timer"));
    await act(async () => root.render(<ChatView mid="hub" sid="p2-timer" />));
    await flush();

    await act(async () => { stopBtn()!.click(); });
    await flush();
    expect(callCount).toBe(2);
    expect(stopBtn()?.disabled).toBe(true);

    // Stop #1 resolves late WITHOUT settled: true (previously armed a 5s STOP_SETTLE_MS timer unconditionally).
    await act(async () => {
      first.resolve({});
      await Promise.resolve();
    });
    await flush();

    // Advance past STOP_SETTLE_MS (5_000ms): Stop #2 is STILL in flight and must stay locked.
    await act(async () => { vi.advanceTimersByTime(5_500); });
    await flush();
    expect(stopBtn()?.disabled).toBe(true);

    // Stop #2 finally resolves unsettled -> its own 5s timer unlocks after 5_000ms.
    await act(async () => {
      second.resolve({});
      await Promise.resolve();
    });
    await flush();
    expect(stopBtn()?.disabled).toBe(true);
    await act(async () => { vi.advanceTimersByTime(4_900); });
    expect(stopBtn()?.disabled).toBe(true);
    await act(async () => { vi.advanceTimersByTime(200); });
    await flush();
    expect(stopBtn()?.disabled).toBe(false);
  });

  it("never lets an earlier stop's late rejection unlock a newer stop in flight", async () => {
    const interruptMod = await import("../../lib/interrupt-agent");
    const first = deferred<{ settled?: boolean; state?: string }>();
    const second = deferred<{ settled?: boolean; state?: string }>();
    let callCount = 0;
    vi.spyOn(interruptMod, "interruptAgent").mockImplementation(() => {
      callCount += 1;
      return callCount === 1 ? first.promise : second.promise;
    });

    setSession(workingSession("p2-reject"));
    await act(async () => root.render(<ChatView mid="hub" sid="p2-reject" />));
    await flush();

    await act(async () => { stopBtn()!.click(); });
    await flush();

    setSession(idleSession("p2-reject"));
    await act(async () => root.render(<ChatView mid="hub" sid="p2-reject" />));
    await flush();
    setSession(workingSession("p2-reject"));
    await act(async () => root.render(<ChatView mid="hub" sid="p2-reject" />));
    await flush();

    await act(async () => { stopBtn()!.click(); });
    await flush();
    expect(stopBtn()?.disabled).toBe(true);

    // Stop #1 rejects late — MUST NOT unlock Stop #2.
    await act(async () => {
      first.reject(new Error("stale error"));
      await Promise.resolve();
    });
    await flush();
    expect(stopBtn()?.disabled).toBe(true);

    await act(async () => {
      second.resolve({ settled: true });
      await Promise.resolve();
    });
    await flush();
    expect(stopBtn()?.disabled).toBe(false);
  });

  it("resets stopping lock and isolates timers when switching sessions and on unmount", async () => {
    vi.useFakeTimers();
    const first = deferred<Response>();
    const second = deferred<Response>();
    const urls: string[] = [];

    vi.stubGlobal("fetch", vi.fn((input: string | URL | Request) => {
      const url = String(input);
      if (url.endsWith("/interrupt")) {
        urls.push(url);
        return urls.length === 1 ? first.promise : second.promise;
      }
      return Promise.resolve(Response.json({}));
    }));

    setSession(workingSession("p2-switch-1"));
    setSession(workingSession("p2-switch-2"));
    await act(async () => root.render(<ChatView mid="hub" sid="p2-switch-1" />));
    await flush();

    // Start Stop on session 1.
    await act(async () => { stopBtn()!.click(); });
    await flush();
    expect(stopBtn()?.disabled).toBe(true);

    // Switch to session 2: session 2 must not inherit session 1's stopping lock.
    await act(async () => root.render(<ChatView mid="hub" sid="p2-switch-2" />));
    await flush();
    expect(stopBtn()?.disabled).toBe(false);

    // Start Stop on session 2.
    await act(async () => { stopBtn()!.click(); });
    await flush();
    expect(urls).toEqual(["/api/v1/sessions/hub/p2-switch-1/interrupt", "/api/v1/sessions/hub/p2-switch-2/interrupt"]);
    expect(stopBtn()?.disabled).toBe(true);

    // Session 1's stop resolves late with settled: true -> MUST NOT unlock session 2.
    await act(async () => {
      first.resolve(Response.json({ ok: true, settled: true }));
      await Promise.resolve();
    });
    await flush();
    expect(stopBtn()?.disabled).toBe(true);

    // Session 2 resolves unsettled (arms 5s timer), then unmount clears pending timer cleanly.
    const clearSpy = vi.spyOn(globalThis, "clearTimeout");
    await act(async () => {
      second.resolve(Response.json({ ok: true }));
      await Promise.resolve();
    });
    await flush();
    const clearsBeforeUnmount = clearSpy.mock.calls.length;
    await act(async () => root.unmount());
    expect(clearSpy.mock.calls.length).toBeGreaterThan(clearsBeforeUnmount);
    await act(async () => { vi.advanceTimersByTime(6_000); });
  });
});
