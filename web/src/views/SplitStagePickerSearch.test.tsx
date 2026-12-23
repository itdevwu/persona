// @vitest-environment jsdom
// The Split Stage picker finds every session, not only the sidebar's loaded page: a session outside that page, a side
// session folded under its parent, an archived Agent and an archived Persona chat (views/shell/overlays/SplitStage.tsx).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../i18n";
import { useArchived } from "../lib/agent-archives";
import { setSideFold } from "../lib/side-fold";
import { collectPanes, getSplitStageState, reloadSplitStageForTests, resetSplitStageForTests } from "../lib/split-stage";
import { getState } from "../lib/store";
import type { Session } from "../lib/types";
import { SplitStage } from "./shell/overlays/SplitStage";

const api = vi.hoisted(() => vi.fn());
vi.mock("../lib/api", async (load) => ({ ...await load<typeof import("../lib/api")>(), api: (path: string, init?: RequestInit) => api(path, init) }));
vi.mock("./shell/chat/ChatView", () => ({
  ChatView: ({ mid, sid, assistant }: { mid: string; sid: string; assistant?: boolean }) => (
    <div data-chat={sid} data-assistant={assistant} data-archived={Boolean(useArchived(mid, sid))} />
  ),
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const state = getState();
const before = { ...state };
const originalScroll = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "scrollIntoView");
let host: HTMLDivElement;
let root: Root;

const HOUR = 3_600_000;
const at = (hoursAgo: number) => new Date(Date.now() - hoursAgo * HOUR).toISOString();
function session(id: string, title: string, extra: Partial<Session> = {}): Session {
  return { machine_id: "studio", session_id: id, title, cwd: "/demo", status: "idle", updated_at: at(1), ...extra };
}

// on the sidebar's loaded page
const recent = session("recent", "Tidy the readme");
// only the hub knows these
const older = session("older", "Setup demo lane", { updated_at: at(18), completed_todo: { id: "todo_1", title: "Demo lane" } });
const shelved = session("shelved", "Setup old parser", { updated_at: at(40), archived: true });
// a side session folded under its parent: in the store, never a row of its own
const parent = session("parent", "Fix the login form", { children: { sides: 1 } } as Partial<Session>);
const side = session("side", "Setup notes", { folded_under: "parent", folded_as: "side", parent_agent_id: "parent" } as Partial<Session>);

const key = (s: Session) => JSON.stringify([s.machine_id, s.session_id]);
function searchPage(rows: { s: Session; score: number; side?: string }[]) {
  return {
    sessions: rows.map((r) => r.s),
    search_hits: Object.fromEntries(rows.map((r) => [key(r.s), { score: r.score, ...(r.side ? { hit_session_id: r.side } : {}) }])),
    has_more: false,
    revision: "r1",
    total: rows.length,
  };
}

function serve(handlers: { search?: (q: string) => unknown; chats?: (q: string) => unknown }) {
  api.mockImplementation(async (path: string) => {
    const url = new URL(path, "http://hub.invalid");
    if (url.pathname === "/sessions" && url.searchParams.has("search")) {
      if (!handlers.search) throw new Error("unexpected search");
      return handlers.search(url.searchParams.get("search")!);
    }
    if (url.pathname === "/assistant/search") {
      if (!handlers.chats) throw new Error("unexpected chat search");
      return handlers.chats(url.searchParams.get("q")!);
    }
    return new Promise(() => {}); // nothing else answers in these tests
  });
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date"] });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  resetSplitStageForTests();
  api.mockReset();
  Object.assign(state, {
    loaded: true,
    conn: "online",
    sessions: { studio: [recent] },
    sessionSummaries: [recent],
    features: ["sessions_list", "sessions_search", "assistant_search"],
    machines: [{ id: "studio", name: "Studio", online: true }],
    assistant: { machine_id: "studio", conversations: [] },
  });
  Object.defineProperty(HTMLElement.prototype, "scrollIntoView", { configurable: true, value: vi.fn() });
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  Object.assign(state, before);
  setSideFold(false);
  resetSplitStageForTests();
  vi.useRealTimers();
  if (originalScroll) Object.defineProperty(HTMLElement.prototype, "scrollIntoView", originalScroll);
  else Reflect.deleteProperty(HTMLElement.prototype, "scrollIntoView");
  await initI18n("zh-Hans");
});

const picker = () => host.querySelector<HTMLElement>("[data-split-session-picker]");
const input = () => picker()!.querySelector("input")!;
const options = () => [...picker()!.querySelectorAll<HTMLElement>('[role="option"]')];
const firstPane = () => collectPanes(getSplitStageState().layout)[0];

function openPicker() {
  act(() => root.render(<SplitStage onToggleSidebar={vi.fn()} />));
  act(() => host.querySelector<HTMLButtonElement>("[data-split-pane-picker-trigger]")!.click());
}

function search(value: string) {
  const field = input();
  act(() => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(field, value);
    field.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

async function settle(ms = 300) {
  await act(async () => { await vi.advanceTimersByTimeAsync(ms); });
}

function press(key: string) {
  act(() => input().dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true })));
}

describe("Split stage picker searches every session", () => {
  it("finds a session outside the sidebar's loaded page and titles its pane, after a reload too", async () => {
    serve({ search: () => searchPage([{ s: older, score: 100 }]), chats: () => ({ results: [] }) });
    openPicker();
    search("setup");
    await settle();
    expect(api.mock.calls.some(([path]) => String(path).includes("search=setup"))).toBe(true);
    expect(options().map((o) => o.textContent)).toEqual([expect.stringContaining(older.title)]);
    press("Enter");
    expect(firstPane().target).toMatchObject({ mid: older.machine_id, sid: older.session_id });
    expect(host.querySelector(`[data-chat="${older.session_id}"]`)).not.toBeNull();
    expect(host.querySelector("[data-split-pane-title]")?.textContent).toBe(older.title);
    // the page reloads: the row is still not on the loaded page
    act(() => root.unmount());
    reloadSplitStageForTests();
    root = createRoot(host);
    act(() => root.render(<SplitStage onToggleSidebar={vi.fn()} />));
    expect(firstPane().target).toMatchObject({ sid: older.session_id });
    expect(host.querySelector("[data-split-pane-title]")?.textContent).toBe(older.title);
  });

  it("finds a side session folded under its parent and opens the side itself", async () => {
    setSideFold(true);
    Object.assign(state, { sessions: { studio: [recent, parent, side] }, sessionSummaries: [recent, parent, side] });
    serve({ search: () => searchPage([{ s: parent, score: 105, side: side.session_id }]), chats: () => ({ results: [] }) });
    openPicker();
    search("setup notes");
    await settle();
    expect(options()).toHaveLength(1);
    press("Enter");
    expect(firstPane().target).toMatchObject({ mid: side.machine_id, sid: side.session_id });
    expect(host.querySelector("[data-split-pane-title]")?.textContent).toBe(side.title);
  });

  it("finds an archived Agent and an archived Persona chat, marked archived, and opens each as what it is", async () => {
    serve({
      search: () => searchPage([{ s: shelved, score: 99 }]),
      chats: () => ({ results: [{ session_id: "trip", machine_id: "studio", title: "Setup the trip plan", archived: true, title_match: true, hits: [] }] }),
    });
    openPicker();
    search("setup");
    await settle();
    const rows = options();
    expect(rows.map((o) => o.textContent)).toEqual([expect.stringContaining("Setup the trip plan"), expect.stringContaining(shelved.title)]);
    expect(rows.every((o) => o.querySelector("[data-archived-badge]")?.textContent === t("palette.archived"))).toBe(true);
    act(() => rows[0].click());
    expect(host.querySelector('[data-chat="trip"]')?.getAttribute("data-assistant")).toBe("true");
    expect(host.querySelector("[data-split-pane-title]")?.textContent).toBe("Setup the trip plan");
    act(() => host.querySelector<HTMLButtonElement>("[data-split-pane-picker-trigger]")!.click());
    search("setup");
    await settle();
    act(() => options()[1].click());
    expect(host.querySelector(`[data-chat="${shelved.session_id}"]`)?.getAttribute("data-archived")).toBe("true");
    expect(host.querySelector("[data-split-pane-title]")?.textContent).toBe(shelved.title);
  });

  it("keeps the highlighted local match where it is while the hub's finds are added below it", async () => {
    const local = session("local", "Setup the readme", { updated_at: at(0.5) });
    Object.assign(state, { sessions: { studio: [local] }, sessionSummaries: [local] });
    let answer!: (page: unknown) => void;
    api.mockImplementation(async (path: string) => {
      if (String(path).startsWith("/assistant/search")) return { results: [] };
      return String(path).includes("search=") ? new Promise((resolve) => { answer = resolve; }) : new Promise(() => {});
    });
    openPicker();
    search("setup");
    expect(options().map((o) => o.textContent)).toEqual([expect.stringContaining(local.title)]);
    expect(picker()!.querySelector("[data-split-picker-searching]")?.textContent).toBe(t("split-stage.searching_all"));
    await settle();
    await act(async () => { answer(searchPage([{ s: older, score: 105 }, { s: local, score: 85 }])); });
    expect(options().map((o) => o.textContent)).toEqual([expect.stringContaining(local.title), expect.stringContaining(older.title)]);
    expect(options()[0].getAttribute("aria-selected")).toBe("true");
    expect(picker()!.querySelector("[data-split-picker-searching]")).toBeNull();
    press("Enter");
    expect(firstPane().target).toMatchObject({ sid: local.session_id });
  });

  it("asks nothing while nothing is typed, waits for typing to settle, and stops when the picker closes", async () => {
    serve({ search: () => new Promise(() => {}), chats: () => new Promise(() => {}) });
    openPicker();
    await settle(1_000);
    expect(api.mock.calls.filter(([path]) => /search=|\/assistant\/search/.test(String(path)))).toEqual([]);
    search("se");
    await settle(100);
    search("setup");
    await settle();
    const asked = api.mock.calls.filter(([path]) => String(path).includes("search="));
    expect(asked.map(([path]) => new URL(String(path), "http://hub.invalid").searchParams.get("search"))).toEqual(["setup"]);
    const signal = (asked[0][1] as RequestInit).signal!;
    expect(signal.aborted).toBe(false);
    press("Escape");
    expect(picker()).toBeNull();
    expect(signal.aborted).toBe(true);
  });

  it("says the search failed and asks again by itself, waiting longer each time, the loaded matches staying to pick", async () => {
    const local = session("local", "Setup the readme");
    Object.assign(state, { sessions: { studio: [local] }, sessionSummaries: [local] });
    let fail = true;
    serve({ search: () => { if (fail) throw new Error("offline"); return searchPage([{ s: older, score: 100 }]); }, chats: () => ({ results: [] }) });
    const asked = () => api.mock.calls.filter(([path]) => String(path).includes("search=")).length;
    openPicker();
    search("setup");
    await settle();
    expect(asked()).toBe(1);
    expect(options().map((o) => o.textContent)).toEqual([expect.stringContaining(local.title)]);
    expect(picker()!.querySelector("[data-split-picker-search-failed]")?.textContent).toBe(t("split-stage.search_retrying"));
    expect(picker()!.querySelector("button[data-testid], [role='alert']")).toBeNull();
    // the time to the next request, in steps of 100 ms
    const nextAsk = async () => {
      const before = asked();
      let waited = 0;
      while (asked() === before && waited < 60_000) { await settle(100); waited += 100; }
      expect(asked()).toBe(before + 1);
      return waited;
    };
    // 5, 10 and 20 seconds, then every 30
    for (const wait of [5_000, 10_000, 20_000, 30_000, 30_000]) {
      expect(Math.abs(await nextAsk() - wait)).toBeLessThanOrEqual(200);
      expect(picker()!.querySelector("[data-split-picker-search-failed]")?.textContent).toBe(t("split-stage.search_retrying"));
      expect(picker()!.querySelector("[data-split-picker-searching]")).toBeNull();
    }
    // nothing is asked while the tab is in the background
    const visibility = Object.getOwnPropertyDescriptor(Document.prototype, "visibilityState")!;
    Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "hidden" });
    act(() => { document.dispatchEvent(new Event("visibilitychange")); });
    const hidden = asked();
    await settle(120_000);
    expect(asked()).toBe(hidden);
    Object.defineProperty(document, "visibilityState", visibility);
    Reflect.deleteProperty(document, "visibilityState");
    act(() => { document.dispatchEvent(new Event("visibilitychange")); });
    expect(Math.abs(await nextAsk() - 30_000)).toBeLessThanOrEqual(200);
    expect(asked()).toBe(hidden + 1);
    // another query asks at once, and its waits start again at 5 seconds; nothing found, nothing says there is none
    search("setup lane");
    await settle();
    expect(asked()).toBe(hidden + 2);
    expect(options()).toHaveLength(0);
    expect(picker()!.querySelector("[data-split-picker-search-failed]")?.textContent).toBe(t("split-stage.search_retrying"));
    expect(picker()!.textContent).not.toContain(t("split-stage.no_matching_sessions"));
    fail = false;
    expect(Math.abs(await nextAsk() - 5_000)).toBeLessThanOrEqual(400);
    expect(asked()).toBe(hidden + 3);
    expect(picker()!.querySelector("[data-split-picker-search-failed]")).toBeNull();
    expect(options().map((o) => o.textContent)).toEqual([expect.stringContaining(older.title)]);
  });

  it("stops asking again once the picker is closed, and keeps the loaded match to pick while the hub fails", async () => {
    const local = session("local", "Setup the readme");
    Object.assign(state, { sessions: { studio: [local] }, sessionSummaries: [local] });
    serve({ search: () => { throw new Error("offline"); }, chats: () => ({ results: [] }) });
    const asked = () => api.mock.calls.filter(([path]) => String(path).includes("search=")).length;
    openPicker();
    search("setup");
    await settle();
    await settle(5_100);
    expect(asked()).toBe(2);
    press("Enter");
    expect(picker()).toBeNull();
    expect(firstPane().target).toMatchObject({ sid: local.session_id });
    await settle(120_000);
    expect(asked()).toBe(2);
  });

  it("searches the complete list on a hub without the ranked search, not the loaded page alone", async () => {
    Object.assign(state, { features: ["sessions_list"] });
    let list!: (page: unknown) => void;
    api.mockImplementation((path: string) => {
      const url = new URL(String(path), "http://hub.invalid");
      if (url.searchParams.has("search")) throw new Error("unexpected search");
      if (url.pathname === "/sessions" && url.searchParams.get("limit") === "200") return new Promise((resolve) => { list = resolve; });
      return new Promise(() => {});
    });
    openPicker();
    expect(list).toBeUndefined();
    search("setup");
    await settle();
    expect(picker()!.querySelector("[data-split-picker-searching]")?.textContent).toBe(t("split-stage.searching_all"));
    await act(async () => { list({ sessions: [recent, older], remove: [], revision: "r1", has_more: false, total: 2 }); });
    expect(options().map((o) => o.textContent)).toEqual([expect.stringContaining(older.title)]);
    expect(picker()!.querySelector("[data-split-picker-searching]")).toBeNull();
    expect(picker()!.querySelector('[role="alert"]')).toBeNull();
  });
});
