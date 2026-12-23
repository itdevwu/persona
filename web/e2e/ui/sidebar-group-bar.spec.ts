import { expect, test } from "./fixtures/mock-hub";

// A conversation group's colored bar is never covered, and its rows stay in line with the rows outside it (#39536).
const AT = "2026-12-04T08:00:00Z";
const chat = (id: string, title: string, tags: string[] = []) => ({
  machine_id: "demo", session_id: id, title, tags, cwd: "", status: "idle", state: "idle", assistant: true, origin: "user", updated_at: AT, seen_at: AT,
});
const PROFILE = {
  machine_id: "demo", manager: "assistant", main: "main-chat", tasks: [], memory: [],
  conversation_groups_conditional: true, conversation_groups: [{ tag: "Travel", color: "blue" }],
  conversations: [
    chat("main-chat", "Main chat"), chat("kyoto", "Kyoto plans", ["Travel"]), chat("osaka", "Where to stay", ["Travel"]),
    chat("nara", "One day in Nara", ["Travel"]), chat("recipes", "Dinner recipes"),
  ],
};

for (const derived of [false, true]) {
  test(`the open chat's fill, hover and focus leave the group's bar whole (three-column sidebar: ${derived})`, async ({ openApp }) => {
    const page = await openApp({
      path: "/persona/osaka",
      storage: { "persona.labs.sidebar_derived_nav": derived ? "1" : "0" },
      apiOverride: (path) => (path === "/assistant" ? PROFILE : undefined),
    });
    const group = page.locator('[data-tag-group="Travel"]');
    await expect(group.locator('a[href^="/persona/osaka"]')).toHaveAttribute("aria-current", "page");
    const measured = () => page.evaluate(() => {
      const row = (id: string) => document.querySelector<HTMLElement>(`[data-sidebar-root] a[href^="/persona/${id}"]`)!;
      const title = (id: string) => {
        const words = document.createTreeWalker(row(id), NodeFilter.SHOW_TEXT);
        for (let n = words.nextNode(); n; n = words.nextNode()) if (n.textContent!.trim().length > 1) { const r = document.createRange(); r.selectNodeContents(n); return r.getBoundingClientRect().left; }
        return NaN;
      };
      const box = (e: Element) => { const { left, right, top, bottom } = e.getBoundingClientRect(); return { left, right, top, bottom }; };
      return {
        bar: box(document.querySelector("[data-tag-group-bar]")!),
        rows: ["kyoto", "osaka", "nara"].map((id) => box(row(id))),
        titles: ["kyoto", "osaka", "nara", "recipes"].map(title),
        outside: box(row("recipes")),
      };
    });
    const { bar, rows, titles, outside } = await measured();
    for (const r of rows) expect(r.left).toBeGreaterThanOrEqual(bar.right + 3);
    expect(bar.top).toBeLessThan(rows[0]!.top + 4);
    expect(bar.bottom).toBeGreaterThan(rows[2]!.bottom - 4);
    // the fill moves, the words do not
    for (const x of titles) expect(x).toBeCloseTo(titles[3]!, 1);
    expect(rows[0]!.right).toBeCloseTo(outside.right, 1);

    // a focus ring is drawn inside the row, clear of the bar and of the fold's clipping edge
    await page.locator('[data-sidebar-root] a[href^="/persona/kyoto"]').focus();
    await page.keyboard.press("Shift+Tab");
    await page.keyboard.press("Tab");
    const ring = await page.evaluate(() => { const s = getComputedStyle(document.activeElement!); return { style: s.outlineStyle, offset: Number.parseFloat(s.outlineOffset), width: Number.parseFloat(s.outlineWidth) }; });
    expect(ring.style).toBe("solid");
    expect(ring.offset + ring.width).toBeLessThanOrEqual(0);
  });
}
