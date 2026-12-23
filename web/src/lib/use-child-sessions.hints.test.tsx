// @vitest-environment jsdom
// An open chat's list of children on a paging hub, and the hub's hints: every update of any Agent is one, and with a
// list for each open chat each was read for all of them (#39497).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { applyCompleteSessions, connect, reset } from "./store";
import type { Session } from "./types";
import { useChildSessions } from "./use-child-sessions";

class Socket {
  static OPEN = 1;
  static last: Socket;
  readyState = 1;
  onopen?: () => void;
  onmessage?: (event: { data: string }) => void;
  constructor(public url: string) { Socket.last = this; }
  send() {}
  close() { this.readyState = 3; }
  push(value: unknown) { this.onmessage?.({ data: JSON.stringify(value) }); }
}
const row = (sid: string, extra: Partial<Session> = {}): Session => ({ machine_id: "demo", session_id: sid, title: sid, cwd: "/demo", status: "idle", state: "idle", updated_at: "2026-11-12T10:00:00Z", ...extra });
const kid = (sid: string, extra: Partial<Session> = {}) => row(sid, { folded_under: "parent", ...extra });
let root: Root;
let shown: string[];
let reads: URLSearchParams[];
let at: number;
let kids: Session[];
function Children() {
  shown = useChildSessions("demo", "parent", true).rows.map((s) => `${s.session_id}:${s.title}`);
  return null;
}
const settle = () => act(() => vi.advanceTimersByTimeAsync(5_000)); // past the window whose hints share one read
const parent = (total: number) => act(() => applyCompleteSessions([row("parent", { children: { total } })]));
/** The hub's list moved on by the change of `changed`. */
const hint = async (...changed: string[]) => {
  const since = `r${at++}`;
  act(() => Socket.last.push({ type: "sessions_list", since, revision: `r${at}`, changed: changed.map((sid) => ["demo", sid]) }));
  await settle();
};

beforeEach(async () => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  vi.useFakeTimers();
  reads = [];
  at = 1;
  kids = [kid("one")];
  vi.stubGlobal("WebSocket", Socket);
  vi.stubGlobal("localStorage", { getItem: () => "demo-token", setItem: () => {}, removeItem: () => {} });
  vi.stubGlobal("fetch", vi.fn(async (path: string) => {
    const url = new URL(path, "http://demo");
    if (!url.pathname.endsWith("/api/v1/sessions") || !url.searchParams.has("parent_session_id")) return Response.json({});
    reads.push(url.searchParams);
    return Response.json({ sessions: kids, remove: [], total: kids.length, has_more: false, revision: `r${at}` });
  }));
  connect();
  Socket.last.onopen?.();
  Socket.last.push({ type: "hello", features: ["sessions_list", "sessions_hierarchy"] });
  root = createRoot(document.createElement("div"));
});
afterEach(() => { act(() => root.unmount()); reset(); vi.useRealTimers(); vi.unstubAllGlobals(); });

describe("an open chat's children and sessions_list hints", () => {
  it("are read again for a hint that names one of them, not for the other Agents'", async () => {
    parent(1);
    act(() => root.render(<Children />));
    await settle();
    expect(reads).toHaveLength(1);
    expect(reads[0].has("counts")).toBe(false);
    for (let n = 0; n < 10; n++) await hint(`other-${n}`);
    expect(reads).toHaveLength(1);
    kids = [kid("one", { title: "moved" })];
    await hint("other", "one");
    expect(reads).toHaveLength(2);
    expect(reads[1].get("since")).toBe("r1");
    expect(shown).toEqual(["one:moved"]);
  });

  it("take in a child that joins: the parent's own row counts it", async () => {
    parent(1);
    act(() => root.render(<Children />));
    await settle();
    kids = [kid("one"), kid("two")];
    await hint("two", "parent");
    parent(2);
    await settle();
    expect(shown).toEqual(["one:one", "two:two"]);
    expect(reads).toHaveLength(2);
  });

  it("are read for every hint while the parent's row is not here to count them", async () => {
    act(() => root.render(<Children />));
    await settle();
    kids = [kid("one"), kid("two")];
    await hint("two");
    expect(shown).toEqual(["one:one", "two:two"]);
    expect(reads).toHaveLength(2);
  });
});
