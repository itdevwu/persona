// @vitest-environment jsdom
// @ an Agent beyond the loaded page (#39500, review follow-ups #39534): what is typed after @ also asks the hub's ranked search (sessions_search),
// whose finds come after the panel's own rows, with "Searching all Agents…" while it is asked; a path asks nothing.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { loadPages } from "../../lib/lazy-page";
import { runtimeSessions } from "../../lib/runtime-list";
import { getState, reset } from "../../lib/store";
import type { Session } from "../../lib/types";
import { Composer } from "../shell/chat/Composer";
import type { MentionSource } from "../shell/chat/ComposerPanel";
import { changeComposerField, composerField } from "./composer-test-field";

const row = (id: string, extra: Partial<Session> = {}): Session => ({
  machine_id: "laptop", session_id: id, title: id, cwd: `/home/me/code/${id}`, status: "idle", state: "idle", agent: "claude",
  updated_at: "2026-11-20T10:00:00Z", waiting: false, ...extra,
});
// the Agents list's loaded page; "Weather station notes" is only on the hub
const LISTED: Session[] = [
  row("weather", { title: "Weather app redesign", updated_at: "2026-11-20T12:00:00Z" }),
  row("login", { title: "Fix the login page", updated_at: "2026-11-20T11:00:00Z" }),
];
const OLDER = row("station", { title: "Weather station notes", updated_at: "2026-10-01T09:00:00Z" });
const key = (s: Session) => JSON.stringify([s.machine_id, s.session_id]);
let answer: ((page: unknown) => void) | undefined;
const api = vi.fn(async (path: string, _init?: unknown): Promise<unknown> => {
  const url = new URL(path, "http://hub.invalid");
  if (url.pathname === "/sessions" && url.searchParams.has("search")) return new Promise((resolve) => { answer = resolve; });
  if (path.startsWith("/sessions?")) return { sessions: LISTED, remove: [], total: LISTED.length, has_more: false, revision: "r1" };
  return new Promise(() => {});
});
vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: (path: string, init?: unknown) => api(path, init),
}));
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

// an Agent's composer: its @ panel lists files and the other sessions (ComposerPanel)
const SOURCE: MentionSource = { self: "laptop/here", files: () => [] };
let host: HTMLDivElement;
let root: Root;
beforeAll(() => loadPages());
beforeEach(async () => {
  Element.prototype.scrollIntoView ??= () => {};
  api.mockClear();
  answer = undefined;
  localStorage.clear();
  runtimeSessions.setSummary(true);
  await act(async () => { await runtimeSessions.load(); });
  getState().features = ["sessions_list", "sessions_search"];
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
});

const box = () => composerField(host);
const wait = (ms: number) => act(async () => { await new Promise((r) => setTimeout(r, ms)); });
async function type(text: string) {
  await act(async () => changeComposerField(box(), text, {}));
  await act(async () => {});
}
const options = () => [...host.querySelectorAll('[role="option"]:not([data-panel-action])')].map((o) => o.textContent ?? "");
const searches = () => api.mock.calls.filter(([path]) => String(path).includes("search="));

describe("@ an Agent beyond the loaded page (#39500)", () => {
  it("lists the page's match at once and the hub's find after it, saying it searches meanwhile", async () => {
    act(() => root.render(<Composer draftKey="laptop/here" placeholder="" mention={SOURCE} onSend={async () => true} />));
    await type("@weather");
    expect(options()).toEqual([expect.stringContaining("Weather app redesign")]);
    await wait(300);
    expect(searches().map(([path]) => new URL(String(path), "http://hub.invalid").searchParams.get("search"))).toEqual(["weather"]);
    expect(host.textContent).toContain(t("runtime-search.searching"));
    await act(async () => answer!({ sessions: [LISTED[0], OLDER], search_hits: { [key(LISTED[0])]: { score: 105 }, [key(OLDER)]: { score: 85 } }, has_more: false, revision: "r1", total: 2 }));
    expect(options()).toEqual([expect.stringContaining("Weather app redesign"), expect.stringContaining("Weather station notes")]);
    expect(host.textContent).not.toContain(t("runtime-search.searching"));
  });

  it("shows an archived Agent only for a typed query and after the live ones, whether the page holds it or the hub found it", async () => {
    const shelved = row("shelved", { title: "Weather backup", archived: true, updated_at: "2026-11-20T12:30:00Z" });
    const oldShelved = row("old-shelved", { title: "Weather log", archived: true, updated_at: "2026-10-02T09:00:00Z" });
    LISTED.push(shelved);
    try {
      await act(async () => { await runtimeSessions.load(); });
      act(() => root.render(<Composer draftKey="laptop/here" placeholder="" mention={SOURCE} onSend={async () => true} />));
      await type("@");
      expect(options().join("|")).not.toContain("Weather backup");
      await type("@weather");
      expect(options()).toEqual([expect.stringContaining("Weather app redesign"), expect.stringContaining("Weather backup")]);
      await wait(300);
      // the hub ranks the archived one higher; the panel puts it after the live find, as it does the rows it holds
      await act(async () => answer!({
        sessions: [oldShelved, OLDER],
        search_hits: { [key(oldShelved)]: { score: 99 }, [key(OLDER)]: { score: 85 } },
        has_more: false, revision: "r1", total: 2,
      }));
      expect(options()).toEqual([
        expect.stringContaining("Weather app redesign"),
        expect.stringContaining("Weather backup"),
        expect.stringContaining("Weather station notes"),
        expect.stringContaining("Weather log"),
      ]);
    } finally {
      LISTED.pop();
    }
  });

  it("keeps the panel's own \"N more\" when the hub's finds are added after its rows", async () => {
    const many = Array.from({ length: 21 }, (_, i) => row(`w${i}`, { title: `Weather ${String(i).padStart(2, "0")}`, updated_at: `2026-11-19T${String(i).padStart(2, "0")}:00:00Z` }));
    LISTED.push(...many);
    try {
      await act(async () => { await runtimeSessions.load(); });
      act(() => root.render(<Composer draftKey="laptop/here" placeholder="" mention={SOURCE} onSend={async () => true} />));
      await type("@weather");
      const hint = () => host.querySelector("[data-picker-more-hint]")?.textContent ?? "";
      // 22 Agents on the page match: the panel ranks 20, two more to type for
      expect(hint()).toBe(t("chat-composerpanel.more_keep_typing", { count: 2 }));
      await wait(300);
      await act(async () => answer!({ sessions: [OLDER], search_hits: { [key(OLDER)]: { score: 85 } }, has_more: false, revision: "r1", total: 1 }));
      expect(options().at(-1)).toContain("Weather station notes");
      expect(hint()).toBe(t("chat-composerpanel.more_keep_typing", { count: 2 }));
    } finally {
      LISTED.splice(LISTED.length - many.length, many.length);
    }
  });

  it("announces that it searches, not that nothing matches, until the hub answers", async () => {
    act(() => root.render(<Composer draftKey="laptop/here" placeholder="" mention={SOURCE} onSend={async () => true} />));
    const live = () => host.querySelector<HTMLElement>("[data-mention-live]")?.textContent ?? "";
    await type("@station");
    await wait(400);
    expect(live()).toBe(t("runtime-search.searching"));
    await act(async () => answer!({ sessions: [], search_hits: {}, has_more: false, revision: "r1", total: 0 }));
    await wait(400);
    expect(live()).toBe(t("chat-composerpanel.no_match"));
  });

  it("asks nothing for a path typed after @", async () => {
    act(() => root.render(<Composer draftKey="laptop/here" placeholder="" mention={SOURCE} onSend={async () => true} />));
    await type("@src/");
    await wait(300);
    expect(searches()).toEqual([]);
  });
});
