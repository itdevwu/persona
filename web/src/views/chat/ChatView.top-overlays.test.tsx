// @vitest-environment jsdom
import { act, useSyncExternalStore } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { setToken } from "../../lib/api";
import { applyCompleteSessions, getState, patchAssistant, reset } from "../../lib/store";
import type { Item, Session } from "../../lib/types";
import { forgetExpanded } from "./expanded";

await initI18n("en");

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

const transcript = vi.hoisted(() => ({
  items: [] as Item[],
  hasMore: false,
  loadingEarlier: false,
  notLive: false,
  cacheRefreshing: false,
  error: "",
  loadEarlier: vi.fn(async () => undefined),
  lastOptions: undefined as Record<string, unknown> | undefined,
  optionHistory: [] as Record<string, unknown>[],
}));

vi.mock("./useTranscript", () => ({
  useTranscript: (_mid: string, _sid: string, options?: Record<string, unknown>) => {
    transcript.lastOptions = options;
    if (options) transcript.optionHistory.push(options);
    return {
      items: transcript.items,
      loading: false,
      firstRead: true,
      error: transcript.error,
      hasMore: transcript.hasMore,
      loadingEarlier: transcript.loadingEarlier,
      notLive: transcript.notLive,
      cacheRefreshing: transcript.cacheRefreshing,
      streaming: "",
      history: "leader-history",
      reload: vi.fn(),
      loadEarlier: transcript.loadEarlier,
      expandFold: vi.fn(),
      expandBackgroundFold: vi.fn(),
      expandBackgroundInnerFold: vi.fn(),
      backgroundFoldCache: new Map(),
    };
  },
}));
vi.mock("../shell/chat/Composer", async (load) => ({ ...await load<typeof import("../shell/chat/Composer")>(), Composer: () => null }));
vi.mock("../../lib/panel", async (load) => ({ ...await load<typeof import("../../lib/panel")>(), usePanel: () => null }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));

const placements = vi.hoisted(() => {
  type Snapshot = ReturnType<typeof import("../../lib/ui-placements-client").usePublicUIPlacements>;
  let current: Snapshot = undefined;
  const listeners = new Set<() => void>();
  return {
    get value() { return current; },
    set value(next: Snapshot) {
      current = next;
      listeners.forEach((fn) => fn());
    },
    subscribe(listener: () => void) {
      listeners.add(listener);
      return () => { listeners.delete(listener); };
    },
  };
});
vi.mock("../../lib/ui-placements-client", async (original) => ({
  ...(await original<typeof import("../../lib/ui-placements-client")>()),
  usePublicUIPlacements: () => useSyncExternalStore(placements.subscribe, () => placements.value, () => placements.value),
}));

const { ChatView } = await import("../shell/chat/ChatView");
const MID = "hub";
const MAIN = "main-chat";
const SID = "direction-leader";
const NORMAL = "s1";
const mainRow: Session = { machine_id: MID, session_id: MAIN, title: "Persona", cwd: "/example", status: "idle", state: "idle", assistant: true };
const leaderRow: Session = { machine_id: MID, session_id: SID, title: "Direction", cwd: "/example", status: "idle", state: "idle", assistant: true };
const normalRow: Session = { machine_id: MID, session_id: NORMAL, title: "Regular chat", cwd: "/example", status: "idle", state: "idle", assistant: true };
const at = "2026-12-15T12:00:00Z";
const ownerItem: Item = { id: "o1#0", seq: 10, ts: at, role: "user", kind: "text", text: "Hello", client_msg_id: "o1" };
const replyItem: Item = { id: "a1#0", seq: 11, ts: at, role: "assistant", kind: "text", text: "Hi there" };

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  setToken("");
  localStorage.clear();
  forgetExpanded();
  transcript.items = [ownerItem, replyItem];
  transcript.hasMore = false;
  transcript.loadingEarlier = false;
  transcript.notLive = false;
  transcript.cacheRefreshing = false;
  transcript.error = "";
  transcript.loadEarlier = vi.fn(async () => undefined);
  transcript.lastOptions = undefined;
  transcript.optionHistory = [];
  placements.value = undefined;
  reset();
  Object.assign(getState(), {
    loaded: true,
    features: ["assistant_timeline_v1"],
    assistant: { machine_id: MID, main: MAIN, leaders: [SID], conversations: [mainRow, leaderRow, normalRow] },
  });
  applyCompleteSessions([mainRow, leaderRow, normalRow]);
  history.replaceState(null, "", `/persona/${SID}`);
  vi.stubGlobal("fetch", vi.fn(async () => Response.json({})));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  history.replaceState(null, "", "/");
  reset();
  placements.value = undefined;
  forgetExpanded();
  setToken("");
  localStorage.clear();
  vi.unstubAllGlobals();
});

async function open(sid = SID) {
  history.replaceState(null, "", `/persona/${sid}`);
  await act(async () => { root.render(<ChatView mid={MID} sid={sid} assistant />); });
  for (let i = 0; i < 6; i++) await act(async () => { await vi.dynamicImportSettled(); });
}

describe("ChatView Phase 2A top overlay Flex stack, fold_background routing, and auto-earlier cap (#35466)", () => {
  it("stacks data-loading-earlier, chat-not-live, and chat-cache-updating inside one pointer-events-none vertical Flex container with zero hardcoded top ladders", async () => {
    transcript.hasMore = true;
    transcript.loadingEarlier = true;
    transcript.notLive = true;
    transcript.cacheRefreshing = true;

    await open();

    const stack = host.querySelector<HTMLElement>("[data-chat-top-overlays]");
    expect(stack).not.toBeNull();
    expect(stack?.className).toContain("pointer-events-none");
    expect(stack?.className).toContain("flex-col");

    const loadingEarlier = stack!.querySelector("[data-loading-earlier]");
    const notLive = stack!.querySelector('[data-testid="chat-not-live"]');
    const cacheUpdating = stack!.querySelector('[data-testid="chat-cache-updating"]');
    expect(loadingEarlier).not.toBeNull();
    expect(notLive).not.toBeNull();
    expect(cacheUpdating).not.toBeNull();

    for (const child of [loadingEarlier!, notLive!, cacheUpdating!]) {
      expect(child.className).not.toMatch(/\b(top-14|top-16|top-28|top-40|absolute)\b/);
    }
    expect(notLive!.className).toContain("pointer-events-auto");
  });

  it("does not mount the removed conversation outline for a direction or the main chat", async () => {
    await open(SID);
    expect(host.querySelector("[data-pinned-outline]")).toBeNull();
    expect(host.querySelector("[data-direction-outline]")).toBeNull();

    await open(MAIN);
    expect(host.querySelector("[data-pinned-outline]")).toBeNull();
    expect(host.querySelector("[data-direction-outline]")).toBeNull();
  });

  it("passes foldBackground=true for main and direction leader chats, respects main_background_folded=false, and disables it for ordinary chats", async () => {
    await open(MAIN);
    expect(transcript.lastOptions?.foldBackground).toBe(true);
    expect(transcript.lastOptions?.skipCacheSave).toBe(false);

    await open(SID);
    expect(transcript.lastOptions?.foldBackground).toBe(true);

    await open(NORMAL);
    expect(transcript.lastOptions?.foldBackground).toBe(false);

    await act(async () => { patchAssistant({ main_background_folded: false }); });
    await open(MAIN);
    expect(transcript.lastOptions?.foldBackground).toBe(false);
  });

  it("keeps the legacy fold preference until the timeline is adopted, then applies the exact adopted policy", async () => {
    const timelineBucket = {
      scope: "global",
      entries: [
        { class_id: "mode_change", position: "inside" },
        { class_id: "patrol_followup", position: "outside" },
      ],
      initial_disclosure: "collapsed",
      grouping: "same_class",
      style: "compact",
    };
    const snapshot = (adopted: boolean | undefined, entries = timelineBucket.entries) => ({
      layout: {
        owner: { kind: "hub_public", hub_scope: "hub-a", manager_id: "manager-a" },
        revision: "rev-1",
        baseline: [],
        overrides: [],
        timeline: { adopted, baseline: [timelineBucket], overrides: [] },
      },
      recommendation: { digest: "rec-1", baseline: [] },
      effective_timeline: [{ ...timelineBucket, entries }],
      effective: [],
    });

    // Explicitly unfolded background rounds stay unfolded even though the server recommends a timeline.
    await act(async () => { patchAssistant({ main_background_folded: false }); });
    placements.value = snapshot(false) as never;
    await open(MAIN);
    expect(transcript.lastOptions?.foldBackground).toBe(false);
    expect(transcript.lastOptions?.timeline).toEqual({ meta: true });

    // Undefined adoption (never adopted) behaves the same as explicit false.
    placements.value = snapshot(undefined) as never;
    await open(MAIN);
    expect(transcript.lastOptions?.foldBackground).toBe(false);
    expect(transcript.lastOptions?.timeline).toEqual({ meta: true });

    await act(async () => { patchAssistant({ main_background_folded: true }); });
    placements.value = snapshot(true) as never;
    await open(MAIN);
    expect(transcript.lastOptions?.foldBackground).toBe(true);
    const timeline = transcript.lastOptions?.timeline as { foldClasses?: string; cacheKey?: string };
    expect(timeline.foldClasses).toBe("mode_change");
    expect(timeline.cacheKey).toContain("hub-a");

    // Every class outside: no class query and no legacy fold_background request.
    placements.value = snapshot(true, [{ class_id: "mode_change", position: "outside" }]) as never;
    await open(MAIN);
    expect(transcript.lastOptions?.foldBackground).toBe(false);
    const allOutside = transcript.lastOptions?.timeline as { foldClasses?: string; cacheKey?: string };
    expect(allOutside.foldClasses).toBe("");
    expect(allOutside.cacheKey).toBeTruthy();

    // Adopted timeline policy applies to ordinary non-main, non-leader assistant conversations too.
    placements.value = snapshot(true) as never;
    await open("side-assistant-chat");
    expect(transcript.lastOptions?.foldBackground).toBe(true);
    expect((transcript.lastOptions?.timeline as { foldClasses?: string }).foldClasses).toBe("mode_change");
  });

  it("computes the adopted policy synchronously on remount once the lazy module is cached", async () => {
    const timelineBucket = {
      scope: "global",
      entries: [{ class_id: "mode_change", position: "inside" }],
    };
    placements.value = {
      layout: {
        owner: { kind: "hub_public", hub_scope: "hub-a", manager_id: "manager-a" },
        revision: "rev-1", baseline: [], overrides: [],
        timeline: { adopted: true, baseline: [timelineBucket], overrides: [] },
      },
      recommendation: { digest: "rec-1", baseline: [] },
      effective_timeline: [timelineBucket],
    } as never;

    await open(MAIN);
    expect((transcript.lastOptions?.timeline as { foldClasses?: string }).foldClasses).toBe("mode_change");

    // A synchronous second render (no dynamic-import wait) must already carry the same policy.
    await act(async () => { root.render(<ChatView mid={MID} sid={MAIN} assistant />); });
    expect((transcript.lastOptions?.timeline as { cacheKey?: string }).cacheKey).toBeTruthy();
    const firstKey = (transcript.lastOptions?.timeline as { cacheKey: string }).cacheKey;
    await act(async () => { root.unmount(); });
    root = createRoot(host);
    const historyAtRemount = transcript.optionHistory.length;
    await act(async () => { root.render(<ChatView mid={MID} sid={MAIN} assistant />); });
    // The very first render of the remount already has the policy: no effect-driven fold-key change can force a
    // second /items read after the first one.
    const firstRenderOptions = transcript.optionHistory[historyAtRemount];
    expect(firstRenderOptions?.foldBackground).toBe(true);
    expect((firstRenderOptions?.timeline as { cacheKey?: string }).cacheKey).toBe(firstKey);
  });

  it("caps automatic top-fill paging at 4 consecutive fills when the viewport stays short", async () => {
    transcript.hasMore = true;
    transcript.loadingEarlier = false;
    let loadCalls = 0;
    transcript.loadEarlier = vi.fn(async () => {
      loadCalls += 1;
      transcript.items = [
        { id: `bg-${loadCalls}#0`, seq: 10 - loadCalls, ts: at, role: "assistant", kind: "fold", fold: { items: 2, tools: 0, thoughts: 0, through_seq: 10 - loadCalls, scope: "background", rounds: 1 } },
        ...transcript.items,
      ];
      return undefined;
    });

    await open();
    const scroller = host.querySelector<HTMLElement>("[data-chat-scroll]");
    expect(scroller).not.toBeNull();
    Object.defineProperty(scroller!, "clientHeight", { configurable: true, value: 600 });
    Object.defineProperty(scroller!, "scrollHeight", { configurable: true, value: 200 });
    for (let i = 0; i < 8; i++) {
      await act(async () => {
        scroller!.dispatchEvent(new Event("scroll"));
        await Promise.resolve();
      });
      await act(async () => {
        root.render(<ChatView mid={MID} sid={SID} assistant />);
      });
    }

    expect(loadCalls).toBe(4);
  });
});
