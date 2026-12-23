// @vitest-environment jsdom
import { act, useEffect, useReducer } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Outgoing } from "../shell/chat/Composer";
import type { Item, Session } from "../../lib/types";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

vi.mock("../../lib/edge-auth", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/edge-auth")>(),
  reloadForSignIn: vi.fn(() => true),
}));

const captured = vi.hoisted(() => ({
  onSend: undefined as ((out: Outgoing) => Promise<boolean>) | undefined,
  session: { machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", state: "idle", status: "idle" } as Session | undefined,
}));

vi.mock("../shell/chat/Composer", async (importOriginal) => ({
  ...await importOriginal<typeof import("../shell/chat/Composer")>(),
  Composer: ({ onSend, top }: { onSend: (out: Outgoing) => Promise<boolean>; top?: React.ReactNode }) => {
    captured.onSend = onSend;
    return top ?? null;
  },
}));

const transcript = vi.hoisted(() => ({
  items: [] as Item[],
  loading: false,
  firstRead: true,
  error: "",
  hasMore: false,
  streaming: "",
  reloading: false,
  retrying: false,
  reload: vi.fn(),
  history: undefined as string | undefined,
  clearFloorSeq: undefined as number | undefined,
}));
vi.mock("./useTranscript", () => ({ useTranscript: () => transcript }));

vi.mock("../../lib/store", async (importOriginal) => {
  const store = await importOriginal<typeof import("../../lib/store")>();
  return {
    ...store,
    getSession: () => captured.session,
    useStore: <T,>(select: (s: ReturnType<typeof store.getState>) => T) => {
      const [, changed] = useReducer((n: number) => n + 1, 0);
      useEffect(() => store.subscribe(changed), []);
      return select({
        ...store.getState(),
        conn: "online" as const,
        sessions: { hub: captured.session ? [captured.session] : [] },
      });
    },
  };
});

vi.mock("../../lib/panel", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/panel")>(),
  usePanel: () => null,
}));
const sessionRoute = { name: "session", mid: "hub", sid: "c1" } as const;
vi.mock("../../lib/router", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/router")>(),
  useRoute: () => sessionRoute,
}));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));
vi.mock("../assistant/AssistantChat", () => ({
  AssistantFace: () => null,
  CompactionStrip: () => null,
  useAssistantMenu: () => ({ items: [], dialogs: null }),
}));
vi.mock("../assistant/Tasks", () => ({
  DayLine: () => null,
  FeedLineView: () => null,
  QuickResultCard: () => null,
  RouteChip: () => null,
  AssistantActionBar: () => null,
}));
vi.mock("../../ui/atoms", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../ui/atoms")>(),
  toast: vi.fn(),
}));

const { ChatView } = await import("../shell/chat/ChatView");
const { toast } = await import("../../ui/atoms");
const { t } = await import("../../i18n");
const { reloadForSignIn } = await import("../../lib/edge-auth");
const { setToken } = await import("../../lib/api");
const { applyCompleteSessions, getSession, onHubEvent, send, setOutbox, subscribe } = await import("../../lib/store");
const { outboxKey, resetOutboxClaimsForTests, resetRestoredForTests, SENT_GRACE_MS } = await import("../../lib/outbox");
const { beginMessageSend, configureMessageFeedback, receiveMessageSend, resetMessageFeedback } = await import("../../lib/message-send");

configureMessageFeedback({ getSession, send, onHubEvent, subscribe, receiptsAllowed: () => true });
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });
let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(() => {
  localStorage.clear();
  sessionStorage.clear();
  setToken("synthetic-token");
  resetMessageFeedback();
  resetOutboxClaimsForTests();
  resetRestoredForTests();
  setOutbox(outboxKey("hub", "c1"), []);
  vi.mocked(toast).mockClear();
  vi.mocked(reloadForSignIn).mockClear();
  transcript.items = [];
  transcript.streaming = "";
  transcript.reloading = false;
  transcript.retrying = false;
  transcript.reload.mockClear();
  captured.onSend = undefined;
  captured.session = { machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", state: "idle", status: "idle" } as Session;
  applyCompleteSessions([captured.session]);
  vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(json({}))));
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  setToken("");
});

describe("ChatView edge auth interception and delivery feedback", () => {
  it.each([
    { label: "302 redirect", reply: () => new Response(null, { status: 302 }) },
    { label: "511 auth page", reply: () => new Response("<html>sign in</html>", { status: 511, headers: { "Content-Type": "text/html" } }) },
  ])("handles edge auth $label without persisting a red failed bubble while preserving the draft", async ({ reply }) => {
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) =>
      String(input).endsWith("/messages") ? Promise.resolve(reply()) : Promise.resolve(json({}))));

    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();

    let ok!: boolean;
    await act(async () => {
      ok = await captured.onSend!({ text: "Keep this unsent draft", images: [] });
    });
    await flush();

    expect(ok).toBe(false);
    expect(reloadForSignIn).toHaveBeenCalledOnce();
    expect(toast).toHaveBeenCalledWith(t("lib-api.edge_auth_expired"), "error");
    expect(host.querySelector("[data-outbox]")).toBeNull();
    expect(Object.keys(localStorage).filter((k) => k.startsWith("outbox-msg:"))).toEqual([]);
    expect(localStorage.getItem("draft:hub/c1")).toBe("Keep this unsent draft");
  });

  it("does not override active live streaming output with an unknown delivery banner", async () => {
    vi.useFakeTimers();
    transcript.items = [
      { id: "u1", seq: 1, role: "user", kind: "text", text: "Please summarize" },
    ];
    transcript.streaming = "Streaming answer in progress";
    captured.session = { machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", state: "working", status: "working" } as Session;
    applyCompleteSessions([captured.session]);

    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();

    act(() => {
      beginMessageSend("hub", "c1", "m-live", "Please summarize");
      receiveMessageSend({ machine_id: "hub", session_id: "c1", client_msg_id: "m-live", state: "unknown", at: "2026-11-12T10:00:00Z" });
    });
    await flush();

    expect(host.querySelector('[data-message-feedback="unknown"]')).toBeNull();
    expect(host.textContent).not.toContain(t("lib-outbox.delivery_unknown"));
  });

  it.each(["idle", "working"] as const)(
    "degrades an HTTP 200 OK un-echoed message at 60s in %s state instead of vanishing and reconciles before resending",
    async (sessionState) => {
      vi.useFakeTimers({ toFake: ["Date", "setTimeout", "clearTimeout"] });
      const posted: Array<{ client_msg_id: string; text: string }> = [];
      let opState: "done" | "failed" | "pending" = "done";
      vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url.endsWith("/messages")) {
          posted.push(JSON.parse(String(init?.body ?? "{}")) as { client_msg_id: string; text: string });
          return Promise.resolve(json({ ok: true, queued: false }));
        }
        if (url.includes("/ops/")) {
          const id = decodeURIComponent(url.slice(url.indexOf("/ops/") + 5));
          return Promise.resolve(json({
            id,
            kind: "message",
            state: opState,
            target: { path: "/api/v1/sessions/hub/c1/messages" },
          }));
        }
        return Promise.resolve(json({}));
      }));
      captured.session = {
        machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code",
        state: sessionState, status: sessionState,
      } as Session;
      applyCompleteSessions([captured.session]);

      act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
      await flush();

      await act(async () => {
        expect(await captured.onSend!({ text: "Must not vanish past 60s", images: [] })).toBe(true);
      });
      await flush();
      expect(posted).toHaveLength(1);
      expect(host.querySelector("[data-user-bubble]")?.textContent).toContain("Must not vanish past 60s");

      // Advance past SENT_GRACE_MS (60s) with no items echo: bubble must NOT vanish in either idle or working state.
      await act(async () => { await vi.advanceTimersByTimeAsync(SENT_GRACE_MS + 100); });
      await flush();

      const outboxRow = host.querySelector("[data-outbox]");
      expect(outboxRow).not.toBeNull();
      expect(outboxRow?.textContent).toContain("Must not vanish past 60s");
      expect(outboxRow?.querySelector('[data-in-doubt="unknown"]')).not.toBeNull();
      expect(outboxRow?.querySelector('[data-testid="outbox-copy"]')?.textContent).toBe(t("chat-outboxbubbles.copy"));
      const resendBtn = outboxRow?.querySelector<HTMLButtonElement>('[data-testid="outbox-resend"]');
      expect(resendBtn?.textContent).toBe(t("chat-outboxbubbles.resend"));
      // No redundant second unknown status row below the unconfirmed outbox bubble.
      expect(host.querySelector('[data-message-feedback="unknown"]')).toBeNull();

      if (sessionState === "idle") {
        expect(outboxRow?.textContent).toContain(t("lib-outbox.delivery_unknown"));
        expect(outboxRow?.textContent).toContain(t("chat-outboxbubbles.check"));
        // When the transcript eventually echoes the message, the unconfirmed bubble settles cleanly.
        transcript.items = [
          { id: "u-late", seq: 1, role: "user", kind: "text", text: "Must not vanish past 60s", client_msg_id: posted[0].client_msg_id },
        ];
        act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
        await flush();
        expect(host.querySelector("[data-outbox]")).toBeNull();
      } else {
        // Working + delivered uses neutral copy and does not preset checkFailed (no Check button upfront).
        expect(outboxRow?.textContent).toContain(t("lib-outbox.delivered_waiting_echo"));
        expect(outboxRow?.textContent).not.toContain(t("lib-outbox.delivery_unknown"));
        expect(outboxRow?.textContent).not.toContain(t("chat-outboxbubbles.check"));

        // resend-after-delivered: clicking Resend checks /ops/:id first, sees done, converts to sent, and NEVER duplicates POST.
        opState = "done";
        await act(async () => { resendBtn!.click(); });
        await flush();
        expect(posted).toHaveLength(1);
        expect(host.querySelector('[data-in-doubt="unknown"]')).toBeNull();
      }
    },
  );

  it("refuses silent duplicate resend on pending receipt and re-posts with a fresh id only after confirmed failed receipt", async () => {
    vi.useFakeTimers({ toFake: ["Date", "setTimeout", "clearTimeout"] });
    const posted: Array<{ client_msg_id: string; text: string }> = [];
    let opState: "pending" | "failed" = "pending";
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/messages")) {
        posted.push(JSON.parse(String(init?.body ?? "{}")) as { client_msg_id: string; text: string });
        return Promise.resolve(json({ ok: true, queued: false }));
      }
      if (url.includes("/ops/")) {
        const id = decodeURIComponent(url.slice(url.indexOf("/ops/") + 5));
        return Promise.resolve(json({
          id,
          kind: "message",
          state: opState,
          target: { path: "/api/v1/sessions/hub/c1/messages" },
        }));
      }
      return Promise.resolve(json({}));
    }));
    captured.session = {
      machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code",
      state: "working", status: "working",
    } as Session;
    applyCompleteSessions([captured.session]);

    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();

    await act(async () => {
      expect(await captured.onSend!({ text: "Check before resend", images: [] })).toBe(true);
    });
    await flush();
    await act(async () => { await vi.advanceTimersByTimeAsync(SENT_GRACE_MS + 100); });
    await flush();

    // Pending receipt: clicking Resend must NOT re-POST; it surfaces Check and toasts still_unknown.
    const resendBtn = host.querySelector<HTMLButtonElement>('[data-testid="outbox-resend"]');
    await act(async () => { resendBtn!.click(); });
    await flush();
    expect(posted).toHaveLength(1);
    expect(toast).toHaveBeenCalledWith(t("lib-outbox.still_unknown"), "info");
    expect(host.querySelector("[data-outbox]")?.textContent).toContain(t("chat-outboxbubbles.check"));

    // Confirmed failed receipt: clicking Resend re-posts under a fresh client_msg_id.
    opState = "failed";
    await act(async () => { host.querySelector<HTMLButtonElement>('[data-testid="outbox-resend"]')!.click(); });
    await flush();
    expect(posted).toHaveLength(2);
    expect(posted[1].client_msg_id).not.toBe(posted[0].client_msg_id);
    expect(posted[1].text).toBe("Check before resend");
  });

  it("fast-settles a slash command past 60s without leaving an unconfirmed bubble", async () => {
    vi.useFakeTimers({ toFake: ["Date", "setTimeout", "clearTimeout"] });
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) =>
      String(input).endsWith("/messages") ? Promise.resolve(json({ ok: true })) : Promise.resolve(json({}))));

    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();

    await act(async () => {
      expect(await captured.onSend!({ text: "/compact", images: [] })).toBe(true);
    });
    await flush();

    await act(async () => { await vi.advanceTimersByTimeAsync(SENT_GRACE_MS + 100); });
    await flush();
    expect(host.querySelector("[data-outbox]")).toBeNull();
    expect(host.querySelector("[data-user-bubble]")).toBeNull();
  });

  it("shows accurate delivered-waiting copy and a real Refresh button that reloads items", async () => {
    vi.useFakeTimers();
    const onRefresh = vi.fn();
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant onRefresh={onRefresh} />));
    await flush();

    const flight = beginMessageSend("hub", "c1", "m-quiet", "Waiting for echo");
    act(() => {
      flight.finish("delivered");
      vi.advanceTimersByTime(60_000);
    });
    await flush();

    const row = host.querySelector('[data-message-feedback="unknown"]');
    expect(row).not.toBeNull();
    expect(row?.textContent).toContain(t("chat-chatview.delivery_waiting_echo"));
    expect(row?.textContent).not.toContain(t("lib-outbox.delivery_unknown"));

    const refresh = host.querySelector<HTMLButtonElement>('[data-testid="delivery-feedback-refresh"]');
    expect(refresh).not.toBeNull();
    expect(refresh?.textContent).toBe(t("chat-chatview.delivery_refresh"));

    act(() => refresh!.click());
    expect(transcript.reload).toHaveBeenCalledTimes(1);
    expect(onRefresh).toHaveBeenCalledTimes(1);
  });

  it("shows unconfirmed-refresh copy with Refresh button for an explicit hub unknown receipt", async () => {
    const onRefresh = vi.fn();
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant onRefresh={onRefresh} />));
    await flush();

    act(() => {
      beginMessageSend("hub", "c1", "m-hub-unknown", "Uncertain send");
      receiveMessageSend({ machine_id: "hub", session_id: "c1", client_msg_id: "m-hub-unknown", state: "unknown", at: "2026-11-12T10:00:00Z" });
    });
    await flush();

    const row = host.querySelector('[data-message-feedback="unknown"]');
    expect(row).not.toBeNull();
    expect(row?.textContent).toContain(t("chat-chatview.delivery_unconfirmed_refresh"));
    expect(row?.textContent).not.toContain(t("lib-outbox.delivery_unknown"));

    const refresh = host.querySelector<HTMLButtonElement>('[data-testid="delivery-feedback-refresh"]');
    expect(refresh).not.toBeNull();
    act(() => refresh!.click());
    expect(transcript.reload).toHaveBeenCalledTimes(1);
    expect(onRefresh).toHaveBeenCalledTimes(1);
  });
});
