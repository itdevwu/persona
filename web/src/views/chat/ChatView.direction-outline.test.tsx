// @vitest-environment jsdom
// The direction question outline (#38708) is never pinned above a conversation: with its Labs switch off or on, the
// chat draws neither the outline nor its Open outline bar and reads nothing about it. The switch still gates the
// Overview, direction detail and message action elsewhere.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item, Session } from "../../lib/types";
import { initI18n } from "../../i18n";

await initI18n("en");

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (q: string) => ({ matches: q.includes("pointer: fine"), addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

vi.mock("../shell/chat/Composer", async (importOriginal) => ({ ...await importOriginal<typeof import("../shell/chat/Composer")>(), Composer: () => null }));
const transcript = vi.hoisted(() => ({
  items: [] as Item[],
  history: "h1" as string | undefined,
  replaceEpoch: 0,
  reconcileEpoch: 0,
  pageEpoch: 0,
  replacing: false,
  loading: false,
  firstRead: true,
  error: "",
  hasMore: false,
  loadingEarlier: false,
  earlierPage: undefined as symbol | undefined,
  streaming: "",
  loadEarlier: (() => Promise.resolve(undefined)) as () => Promise<symbol | undefined>,
}));
vi.mock("./useTranscript", () => ({ useTranscript: () => transcript }));
vi.mock("./NavRail", async (importOriginal) => ({
  ...await importOriginal<typeof import("./NavRail")>(),
  NavRail: () => null,
}));
vi.mock("../../lib/panel", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/panel")>(), usePanel: () => null }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));

import { openFirstScreenGateForRoute } from "../../lib/first-screen-gate";
import { DIRECTION_OUTLINE_LAB_KEY } from "../../lib/labs";
import { resetRoster, setRoster } from "../../lib/managers";
import { applyCompleteSessions, getState, reset, setOutbox } from "../../lib/store";
const { ChatView } = await import("../shell/chat/ChatView");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const MID = "mac";
const SID = "outline-main";

let host: HTMLDivElement;
let root: Root;

const row = {
  machine_id: MID,
  session_id: SID,
  title: "Main conversation",
  cwd: "/code",
  status: "idle",
  state: "idle",
  assistant: true,
} as Session;

const flush = async (rounds = 6) => {
  for (let i = 0; i < rounds; i++) {
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
  }
};

const outlineReads = () => (fetch as unknown as { mock: { calls: [RequestInfo | URL][] } }).mock.calls
  .map(([input]) => typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url)
  .filter((url) => url.includes("overview-outline"));

beforeEach(() => {
  localStorage.clear();
  vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }))));
  vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => window.setTimeout(() => cb(performance.now()), 0));
  vi.stubGlobal("cancelAnimationFrame", (id: number) => window.clearTimeout(id));
  for (const key of Object.keys(getState().outbox)) setOutbox(key, []);
  openFirstScreenGateForRoute({ name: "persona" });
  getState().assistant = { machine_id: MID, main: SID, conversations: [] };
  applyCompleteSessions([row]);
  setRoster({ default: "assistant", managers: [{ id: "assistant", name: "Assistant", online: true, feed_tail: true }] });
  transcript.items = [
    { id: "u1#0", seq: 1, ts: "2026-12-07T07:02:00Z", role: "user", kind: "text", text: "What should I do today?" },
    { id: "a1#0", seq: 2, ts: "2026-12-07T07:02:10Z", role: "assistant", kind: "text", text: "Here is the plan." },
  ];
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  reset();
  resetRoster();
  localStorage.clear();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

const renderChat = async () => {
  act(() => root.render(<ChatView mid={MID} sid={SID} assistant inPage />));
  await act(async () => { await vi.dynamicImportSettled(); });
  await flush();
};

describe("ChatView without a pinned direction outline", () => {
  it("draws no outline and no Open outline bar, and reads no outline, while the switch is off", async () => {
    await renderChat();
    expect(host.textContent).toContain("Here is the plan.");
    expect(host.querySelector("[data-pinned-outline]")).toBeNull();
    expect(host.querySelector("[data-open-outline]")).toBeNull();
    expect(outlineReads()).toHaveLength(0);
  });

  it("still draws no outline and no Open outline bar, and reads no outline, with the switch on", async () => {
    localStorage.setItem(DIRECTION_OUTLINE_LAB_KEY, "1");
    await renderChat();
    expect(host.textContent).toContain("Here is the plan.");
    expect(host.querySelector("[data-pinned-outline]")).toBeNull();
    expect(host.querySelector("[data-open-outline]")).toBeNull();
    expect(outlineReads()).toHaveLength(0);
  });
});
