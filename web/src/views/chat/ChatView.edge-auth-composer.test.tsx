// @vitest-environment jsdom
import { act, useEffect, useReducer } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item, Session } from "../../lib/types";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: true, addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

vi.mock("../../lib/edge-auth", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/edge-auth")>(),
  reloadForSignIn: vi.fn(() => true),
}));

const state = vi.hoisted(() => ({
  sessions: {} as Record<string, Session[]>,
  route: { name: "session", mid: "hub", sid: "c1" } as { name: "session"; mid: string; sid: string },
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
    getSession: (mid: string, sid: string) => (state.sessions[mid] ?? []).find((s) => s.session_id === sid),
    useStore: <T,>(select: (s: ReturnType<typeof store.getState>) => T) => {
      const [, changed] = useReducer((n: number) => n + 1, 0);
      useEffect(() => store.subscribe(changed), []);
      return select({
        ...store.getState(),
        conn: "online" as const,
        sessions: state.sessions,
      });
    },
  };
});

vi.mock("../../lib/panel", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/panel")>(),
  usePanel: () => null,
}));
vi.mock("../../lib/router", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/router")>(),
  useRoute: () => state.route,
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
const { applyCompleteSessions, getSession, getState, onHubEvent, send, setOutbox, subscribe } = await import("../../lib/store");
const { outboxKey, resetOutboxClaimsForTests, resetRestoredForTests, restoreOutbox } = await import("../../lib/outbox");
const { configureMessageFeedback, resetMessageFeedback } = await import("../../lib/message-send");
const { addContext, getContexts, newContext, removeContext } = await import("../../lib/links");
const { getComposerFiles, removeFile, restoreFiles } = await import("../../lib/composer-files");
const { addComposerPasted, getComposerPasted, removeComposerPasted } = await import("../../lib/composer-pasted");
const { addQuote, getQuotes, setQuotes, storeDraft } = await import("../../lib/drafts");

configureMessageFeedback({ getSession, send, onHubEvent, subscribe, receiptsAllowed: () => true });
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });
const makeSession = (sid: string): Session =>
  ({ machine_id: "hub", session_id: sid, title: `Conversation ${sid}`, cwd: "/code", state: "idle", status: "idle" }) as Session;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

const textarea = () => host.querySelector<HTMLTextAreaElement>("textarea")!;
const sendButton = () => host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!;
const typeText = (text: string) => act(() => {
  const el = textarea();
  Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(el, text);
  el.dispatchEvent(new Event("input", { bubbles: true }));
});

const clearComposerArtifacts = (key: string) => {
  for (const ref of getContexts(key)) removeContext(key, ref.id);
  for (const f of getComposerFiles(key)) removeFile(key, f.id);
  for (const block of getComposerPasted(key)) removeComposerPasted(key, block.id);
  setQuotes(key, []);
};

beforeEach(() => {
  localStorage.clear();
  sessionStorage.clear();
  setToken("synthetic-token");
  resetMessageFeedback();
  resetOutboxClaimsForTests();
  resetRestoredForTests();
  clearComposerArtifacts("hub/c1");
  clearComposerArtifacts("hub/c2");
  setOutbox(outboxKey("hub", "c1"), []);
  setOutbox(outboxKey("hub", "c2"), []);
  vi.mocked(toast).mockClear();
  vi.mocked(reloadForSignIn).mockReset().mockReturnValue(true);
  transcript.items = [];
  transcript.streaming = "";
  transcript.reload.mockClear();
  state.route = { name: "session", mid: "hub", sid: "c1" };
  state.sessions = { hub: [makeSession("c1"), makeSession("c2")] };
  applyCompleteSessions(state.sessions.hub);
  vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(json({}))));
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  clearComposerArtifacts("hub/c1");
  clearComposerArtifacts("hub/c2");
  vi.unstubAllGlobals();
  setToken("");
});

describe("ChatView + real Composer edge-auth recovery", () => {
  it("keeps plain-text sends out of the failed outbox and immediately restores them to the real composer and storage", async () => {
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) =>
      String(input).endsWith("/messages") ? Promise.resolve(new Response(null, { status: 302 })) : Promise.resolve(json({}))));

    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();

    typeText("Plain unsent message");
    await act(async () => { sendButton().click(); });
    await flush();

    expect(reloadForSignIn).toHaveBeenCalledOnce();
    expect(toast).toHaveBeenCalledWith(t("lib-api.edge_auth_expired"), "error");
    expect(textarea().value).toBe("Plain unsent message");
    expect(localStorage.getItem("draft:hub/c1")).toBe("Plain unsent message");
    expect(getState().outbox["hub/c1"] ?? []).toEqual([]);
    expect(Object.keys(localStorage).filter((k) => k.startsWith("outbox-msg:"))).toEqual([]);
  });

  it("preserves context references in a retryable outbox entry across reload instead of dropping them on edge auth", async () => {
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) =>
      String(input).endsWith("/messages") ? Promise.resolve(new Response(null, { status: 302 })) : Promise.resolve(json({}))));

    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();

    act(() => {
      addContext("hub/c1", newContext("context", "Design doc", "/notes/design", "Key architectural excerpt"));
    });
    typeText("Summarize this section");
    await act(async () => { sendButton().click(); });
    await flush();

    expect(reloadForSignIn).toHaveBeenCalledOnce();
    expect(toast).toHaveBeenCalledWith(t("lib-api.edge_auth_expired"), "error");
    expect(textarea().value).toBe("");
    expect(getContexts("hub/c1")).toEqual([]);
    expect(localStorage.getItem("draft:hub/c1")).toBeNull();
    const kept = getState().outbox["hub/c1"] ?? [];
    expect(kept).toHaveLength(1);
    expect(kept[0]).toMatchObject({ state: "failed", code: "edge_auth_required", newId: false });
    expect(kept[0].text).toContain("<persona-context");
    expect(kept[0].text).toContain("Key architectural excerpt");
    expect(kept[0].text).toContain("Summarize this section");

    // Simulate page reload after sign-in: restoreOutbox brings the full context-bearing bubble back.
    setOutbox("hub/c1", []);
    resetRestoredForTests();
    restoreOutbox("hub", "c1");
    expect(getState().outbox["hub/c1"]).toMatchObject([
      { state: "failed", code: "edge_auth_required", text: kept[0].text },
    ]);
  });

  it("preserves uploaded file attachments in a retryable outbox entry across reload on edge auth", async () => {
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) =>
      String(input).endsWith("/messages") ? Promise.resolve(new Response(null, { status: 302 })) : Promise.resolve(json({}))));

    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();

    act(() => {
      restoreFiles("hub/c1", [{ kind: "file", path: "/uploads/report.pdf", name: "report.pdf", size: 2048 }]);
    });
    typeText("Review the uploaded file");
    await act(async () => { sendButton().click(); });
    await flush();

    expect(reloadForSignIn).toHaveBeenCalledOnce();
    expect(textarea().value).toBe("");
    expect(getComposerFiles("hub/c1")).toEqual([]);
    expect(localStorage.getItem("draft:hub/c1")).toBeNull();
    const kept = getState().outbox["hub/c1"] ?? [];
    expect(kept).toHaveLength(1);
    expect(kept[0]).toMatchObject({ state: "failed", code: "edge_auth_required", newId: false });
    expect(kept[0].text).toContain("<persona-file");
    expect(kept[0].text).toContain("/uploads/report.pdf");

    setOutbox("hub/c1", []);
    resetRestoredForTests();
    restoreOutbox("hub", "c1");
    expect(getState().outbox["hub/c1"]).toMatchObject([
      { state: "failed", code: "edge_auth_required", text: kept[0].text },
    ]);
  });

  it.each([
    {
      label: "trailing whitespace",
      typed: "Check the logs   ",
      preExistingDraft: "",
      quote: "",
      expectedDraft: "Check the logs   ",
      expectedQuote: null as string | null,
    },
    {
      label: "pre-existing stored draft",
      typed: "First unsent prompt",
      preExistingDraft: "Draft written meanwhile",
      quote: "",
      expectedDraft: "First unsent prompt\nDraft written meanwhile",
      expectedQuote: null as string | null,
    },
    {
      label: "quoted message",
      typed: "Reply to the quoted passage",
      preExistingDraft: "",
      quote: "Original quoted passage",
      expectedDraft: "Reply to the quoted passage",
      expectedQuote: "Original quoted passage",
    },
  ])("recovers once without duplicating when switching away mid-flight on edge auth ($label)", async ({
    typed, preExistingDraft, quote, expectedDraft, expectedQuote,
  }) => {
    let answerPost!: (res: Response) => void;
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      if (String(input).endsWith("/messages")) {
        return new Promise<Response>((resolve) => { answerPost = resolve; });
      }
      return Promise.resolve(json({}));
    }));

    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();

    if (quote) {
      act(() => { addQuote("hub/c1", { text: quote }, false); });
    }
    typeText(typed);
    act(() => { sendButton().click(); });
    await flush();

    // Switch to another conversation while c1's POST is still in flight.
    state.route = { name: "session", mid: "hub", sid: "c2" };
    act(() => root.render(<ChatView mid="hub" sid="c2" assistant />));
    await flush();
    if (preExistingDraft) storeDraft("hub/c1", preExistingDraft);

    await act(async () => { answerPost(new Response(null, { status: 302 })); });
    await flush();

    expect(localStorage.getItem("draft:hub/c1")).toBe(expectedDraft);
    expect(getState().outbox["hub/c1"] ?? []).toEqual([]);
    if (expectedQuote) {
      expect(getQuotes("hub/c1").list.map((q) => q.text)).toEqual([expectedQuote]);
    }
  });

  it("delivers non-composer persona:say edge-auth recovery into the open composer so further typing does not overwrite it", async () => {
    vi.mocked(reloadForSignIn).mockReturnValue(false); // simulate 60s reload guard active
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) =>
      String(input).endsWith("/messages") ? Promise.resolve(new Response(null, { status: 302 })) : Promise.resolve(json({}))));

    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();

    act(() => {
      window.dispatchEvent(new CustomEvent("persona:say", { detail: { mid: "hub", sid: "c1", text: "Show today's plan" } }));
    });
    await flush();

    expect(textarea().value).toBe("Show today's plan");
    expect(localStorage.getItem("draft:hub/c1")).toBe("Show today's plan");
    expect(getState().outbox["hub/c1"] ?? []).toEqual([]);

    // Continuing to type builds on the visible recovered text instead of silently overwriting localStorage.
    typeText("Show today's plan and blockers");
    expect(textarea().value).toBe("Show today's plan and blockers");
  });

  it("keeps retryEmpty image messages in a retryable outbox entry instead of dropping images on edge auth", async () => {
    const imgData = "iVBORw0KGgo=";
    transcript.items = [
      { id: "1#0", seq: 1, role: "user", kind: "text", text: "Inspect this diagram", ts: "2026-01-02T12:00:00Z" },
      { id: "1#1", seq: 1, role: "user", kind: "image", image: { mime: "image/png", data: imgData }, ts: "2026-01-02T12:00:00Z" },
      { id: "2#0", seq: 2, role: "assistant", kind: "thinking", text: "Checking", ts: "2026-01-02T12:00:04Z" },
      { id: "2#1", seq: 2, role: "assistant", kind: "text", text: "\n", ts: "2026-01-02T12:00:04Z" },
    ];
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) =>
      String(input).endsWith("/messages") ? Promise.resolve(new Response(null, { status: 302 })) : Promise.resolve(json({}))));

    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();
    await act(async () => vi.dynamicImportSettled());
    await flush();

    const retryBtn = [...host.querySelectorAll("button")].find((b) => b.textContent === t("chat-lines.retry"));
    expect(retryBtn).toBeDefined();
    await act(async () => { retryBtn!.click(); });
    await act(async () => vi.dynamicImportSettled());
    await flush();

    await vi.waitFor(() => expect(reloadForSignIn).toHaveBeenCalledOnce());
    const kept = getState().outbox["hub/c1"] ?? [];
    expect(kept).toHaveLength(1);
    expect(kept[0]).toMatchObject({
      state: "failed",
      code: "edge_auth_required",
      newId: false,
      images: [{ mime: "image/png", data: imgData }],
    });
    expect(localStorage.getItem("draft:hub/c1")).toBeNull();
  });

  it("persists just-sent typed text plus collapsed pasted block immediately on edge auth even without pagehide", async () => {
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) =>
      String(input).endsWith("/messages") ? Promise.resolve(new Response(null, { status: 302 })) : Promise.resolve(json({}))));

    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();

    typeText("Explain these error lines");
    await act(async () => { addComposerPasted("hub/c1", "Collapsed long trace output"); });
    await act(async () => { sendButton().click(); });
    await flush();

    // Even before any pagehide event fires (e.g. mobile WebView reload), full content is already persisted in storage.
    expect(localStorage.getItem("draft:hub/c1")).toBe("Collapsed long trace output\n\nExplain these error lines");
    expect(textarea().value).toBe("Explain these error lines");
    expect(getComposerPasted("hub/c1").map((b) => b.text)).toEqual(["Collapsed long trace output"]);
    expect(getState().outbox["hub/c1"] ?? []).toEqual([]);

    // A subsequent pagehide + unmount stays idempotent and keeps the exact merged draft once.
    act(() => { window.dispatchEvent(new Event("pagehide")); });
    expect(localStorage.getItem("draft:hub/c1")).toBe("Collapsed long trace output\n\nExplain these error lines");
    act(() => root.unmount());
    expect(localStorage.getItem("draft:hub/c1")).toBe("Collapsed long trace output\n\nExplain these error lines");
    root = createRoot(host);
  });

  it("folds just-sent collapsed pasted block into draft when the composer unmounted before edge auth arrived", async () => {
    let answerPost!: (res: Response) => void;
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      if (String(input).endsWith("/messages")) {
        return new Promise<Response>((resolve) => { answerPost = resolve; });
      }
      return Promise.resolve(json({}));
    }));

    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();

    typeText("Follow up on this log");
    await act(async () => { addComposerPasted("hub/c1", "Long pasted log body"); });
    act(() => { sendButton().click(); });
    await flush();

    // Unmount ChatView completely (e.g. navigated away to Settings while POST was in flight).
    act(() => root.unmount());
    root = createRoot(host);

    await act(async () => { answerPost(new Response(null, { status: 302 })); });
    await flush();

    expect(localStorage.getItem("draft:hub/c1")).toBe("Long pasted log body\n\nFollow up on this log");
    expect(getComposerPasted("hub/c1")).toEqual([]);
    expect(getState().outbox["hub/c1"] ?? []).toEqual([]);
  });
});
