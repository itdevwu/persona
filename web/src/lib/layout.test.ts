// @vitest-environment jsdom
// The sidebar folded to its rail (#2524) is each window's own: a reload comes back as that window left it, a window
// opened next starts from the last fold chosen anywhere, and an open window never follows another. Maximizing still
// hides it outright for the page only. Its width, dragged on a wide screen, is kept in this browser and followed.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const load = async () => {
  vi.resetModules();
  return import("./layout");
};

/** A window's own sessionStorage: each browser window (tab) has one, all of them share localStorage. */
class WindowStorage implements Storage {
  private items = new Map<string, string>();
  get length() { return this.items.size; }
  clear() { this.items.clear(); }
  getItem(key: string) { return this.items.get(key) ?? null; }
  key(index: number) { return [...this.items.keys()][index] ?? null; }
  removeItem(key: string) { this.items.delete(key); }
  setItem(key: string, value: string) { this.items.set(key, String(value)); }
}

/** Loads the module as a window does, with that window's sessionStorage (a reload passes the same one again). */
const open = async (own: Storage = new WindowStorage()) => {
  vi.stubGlobal("sessionStorage", own);
  return { l: await load(), own };
};

beforeEach(() => {
  localStorage.clear();
  sessionStorage.clear();
});
afterEach(() => vi.unstubAllGlobals());

describe("the sidebar's fold", () => {
  it("is open by default and kept in localStorage once folded", async () => {
    const l = await load();
    expect(l.getLayout().sidebarCollapsed).toBe(false);
    l.toggleSidebarColumn();
    expect(l.getLayout().sidebarCollapsed).toBe(true);
    expect(localStorage.getItem(l.COLLAPSED_KEY)).toBe("1");
    l.toggleSidebarColumn();
    expect(localStorage.getItem(l.COLLAPSED_KEY)).toBeNull();
  });

  it("comes back after a reload", async () => {
    (await load()).setSidebarCollapsed(true);
    const after = await load();
    expect(after.getLayout().sidebarCollapsed).toBe(true);
    expect(after.sidebarRail(after.getLayout())).toBe(true);
  });

  it("draws the rail, not nothing; maximizing hides the column and is not kept", async () => {
    const l = await load();
    l.setSidebarCollapsed(true);
    expect(l.sidebarShown(l.getLayout())).toBe(true);
    l.toggleMaximized();
    expect(l.sidebarShown(l.getLayout())).toBe(false);
    expect(l.sidebarRail(l.getLayout())).toBe(false);
    expect((await load()).getLayout().maximized).toBe(false);
  });

  it("is each window's own: folding it in one window leaves another window's open", async () => {
    const a = await open();
    const b = await open();
    b.l.toggleSidebarColumn();
    expect(b.l.getLayout().sidebarCollapsed).toBe(true);
    // the browser tells every other window that localStorage changed
    dispatchEvent(new StorageEvent("storage", { key: a.l.COLLAPSED_KEY, newValue: "1" }));
    dispatchEvent(new StorageEvent("storage", { key: null }));
    expect(a.l.getLayout().sidebarCollapsed).toBe(false);
  });

  it("comes back after a reload as this window left it, not as another window last chose", async () => {
    const a = await open();
    a.l.setSidebarCollapsed(true);
    const b = await open();
    expect(b.l.getLayout().sidebarCollapsed).toBe(true);
    b.l.toggleSidebarColumn();
    expect(b.l.getLayout().sidebarCollapsed).toBe(false);
    const reloadedA = await open(a.own);
    expect(reloadedA.l.getLayout().sidebarCollapsed).toBe(true);
    const reloadedB = await open(b.own);
    expect(reloadedB.l.getLayout().sidebarCollapsed).toBe(false);
  });

  it("starts a window opened next from the last fold chosen in any window", async () => {
    const a = await open();
    a.l.setSidebarCollapsed(true);
    expect((await open()).l.getLayout().sidebarCollapsed).toBe(true);
    a.l.revealSidebar();
    expect((await open()).l.getLayout().sidebarCollapsed).toBe(false);
  });

  it("keeps the locate reveal like a fold chosen in this window", async () => {
    const a = await open();
    a.l.setSidebarCollapsed(true);
    a.l.toggleMaximized();
    a.l.revealSidebar();
    expect(a.l.getLayout()).toMatchObject({ sidebarCollapsed: false, maximized: false });
    expect((await open(a.own)).l.getLayout().sidebarCollapsed).toBe(false);
  });

  it("keeps a passing fold (persist: false) in no storage at all", async () => {
    const a = await open();
    a.l.setSidebarCollapsed(true, { persist: false });
    expect(a.l.getLayout().sidebarCollapsed).toBe(true);
    expect(localStorage.getItem(a.l.COLLAPSED_KEY)).toBeNull();
    expect(a.own.getItem(a.l.COLLAPSED_KEY)).toBeNull();
    a.l.setSidebarCollapsed(false, { persist: false });
    expect(a.own.length).toBe(0);
    expect(localStorage.length).toBe(0);
  });

  it("still folds for this page when the browser refuses storage (private mode)", async () => {
    const refused = new WindowStorage();
    refused.setItem = () => { throw new DOMException("refused", "QuotaExceededError"); };
    const a = await open(refused);
    const setItem = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new DOMException("refused", "QuotaExceededError"); });
    try {
      expect(() => a.l.toggleSidebarColumn()).not.toThrow();
      expect(a.l.getLayout().sidebarCollapsed).toBe(true);
      expect(() => a.l.revealSidebar()).not.toThrow();
      expect(a.l.getLayout().sidebarCollapsed).toBe(false);
    } finally {
      setItem.mockRestore();
    }
  });
});

describe("the sidebar's width", () => {
  it("is the old 284px until dragged, then kept in localStorage and back after a reload", async () => {
    const l = await load();
    expect(l.getSidebarWidth()).toBe(l.SIDEBAR_DEFAULT);
    expect(l.SIDEBAR_DEFAULT).toBe(284);
    l.setSidebarWidth(360.4);
    expect(l.getSidebarWidth()).toBe(360);
    expect(localStorage.getItem(l.SIDEBAR_WIDTH_KEY)).toBe("360");
    expect((await load()).getSidebarWidth()).toBe(360);
  });

  it("stays within its bounds, whatever is asked or was stored", async () => {
    const l = await load();
    l.setSidebarWidth(10);
    expect(l.getSidebarWidth()).toBe(l.SIDEBAR_MIN);
    l.setSidebarWidth(5000);
    expect(l.getSidebarWidth()).toBe(l.SIDEBAR_MAX);
    localStorage.setItem(l.SIDEBAR_WIDTH_KEY, "9999");
    expect((await load()).getSidebarWidth()).toBe(l.SIDEBAR_MAX);
    localStorage.setItem(l.SIDEBAR_WIDTH_KEY, "nonsense");
    expect((await load()).getSidebarWidth()).toBe(l.SIDEBAR_DEFAULT);
  });

  it("forgets the width on reset", async () => {
    const l = await load();
    l.setSidebarWidth(400);
    l.resetSidebarWidth();
    expect(l.getSidebarWidth()).toBe(l.SIDEBAR_DEFAULT);
    expect(localStorage.getItem(l.SIDEBAR_WIDTH_KEY)).toBeNull();
  });

  it("follows another tab dragging it", async () => {
    const l = await load();
    localStorage.setItem(l.SIDEBAR_WIDTH_KEY, "420");
    dispatchEvent(new StorageEvent("storage", { key: l.SIDEBAR_WIDTH_KEY }));
    expect(l.getSidebarWidth()).toBe(420);
  });

  it("is drawn within the room the window leaves, but the room never takes it under the old width", async () => {
    const { sidebarWidth, SIDEBAR_DEFAULT, SIDEBAR_MIN, SIDEBAR_MAX } = await load();
    // plenty of room: what was asked for
    expect(sidebarWidth(400, 1000)).toBe(400);
    expect(sidebarWidth(Infinity, 1000)).toBe(SIDEBAR_MAX);
    // a tighter window gives way, down to the width it always had
    expect(sidebarWidth(400, 320)).toBe(320);
    expect(sidebarWidth(400, 100)).toBe(SIDEBAR_DEFAULT);
    // dragged narrower than that is still honoured
    expect(sidebarWidth(250, 100)).toBe(250);
    expect(sidebarWidth(0, 1000)).toBe(SIDEBAR_MIN);
  });
});
