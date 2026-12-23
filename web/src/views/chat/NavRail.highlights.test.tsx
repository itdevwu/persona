// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { NavRailTick } from "../../lib/nav-rail";
import type { UserInputPosition } from "../../lib/user-input-index";
import { NAV_RAIL_METRICS as M } from "../../ui/nav-rail-metrics";
import { t } from "../../i18n";

const finePointer = vi.hoisted(() => {
  const state = { matches: true };
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (query: string) => ({
    get matches() { return query === "(pointer: coarse)" ? false : query === "(any-pointer: fine)" ? state.matches : true; },
    addEventListener() {},
    removeEventListener() {},
  });
  g.ResizeObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  };
  return state;
});

const { NavRail } = await import("./NavRail");
const { TimelineHighlightsDrawer } = await import("./TimelineHighlightsDrawer");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const scrollerWith = (width: number, height: number, contentWidth = Math.min(width, 500)) => {
  const el = document.createElement("div");
  Object.defineProperty(el, "clientWidth", { value: width, configurable: true });
  Object.defineProperty(el, "clientHeight", { value: height, configurable: true });
  const content = el.appendChild(document.createElement("div"));
  content.dataset.chatContent = "";
  Object.defineProperty(content, "clientWidth", { value: contentWidth, configurable: true });
  return el;
};

const settle = async () => {
  for (let i = 0; i < 3; i++) await act(async () => { await new Promise((r) => setTimeout(r, 20)); });
};

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  finePointer.matches = true;
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
});

const mixedTicks: NavRailTick[] = [
  { id: "seg:1", seq: 1, ordinal: 1, preview: "Ordinary question", answerExcerpt: "Ordinary reply." },
  { id: "seg:2", seq: 3, ordinal: 2, preview: "Deploy check", answerExcerpt: "Waiting for approval.", marks: ["needs_you", "starred"], origin: "supervision" },
  { id: "seg:3", seq: 5, ordinal: 3, preview: "Switch itinerary to Arashiyama", answerExcerpt: "Updated Day 3 plan.", marks: ["decision"], origin: "scheduled_task" },
  { id: "seg:4", seq: 7, ordinal: 4, preview: "Split rollout plan", answerExcerpt: "Split into three PRs.", marks: ["starred", "decision", "conclusion"] },
  { id: "seg:5", seq: 9, ordinal: 5, preview: "Final wrap-up", answerExcerpt: "Root cause fixed and verified.", marks: ["conclusion"] },
];

describe("NavRail timeline highlights", () => {
  it("renders zero highlight chrome when highlights is off (pixel-identical baseline)", async () => {
    act(() => root.render(<NavRail ticks={mixedTicks} total={5} scroller={scrollerWith(1000, 600)} onJump={() => {}} reset="off" highlights={false} />));
    await settle();
    expect(host.querySelector("[data-nav-rail]")).not.toBeNull();
    expect(host.querySelector("[data-nav-highlights]")).toBeNull();
    expect(host.querySelector("[data-nav-controls]")).toBeNull();
    expect(host.querySelector("[data-nav-shape]")).toBeNull();
    expect(host.querySelector("[data-nav-active-bar]")).toBeNull();
  });

  it("draws 4-way visual encoding, dashed non-user ticks, star overlay, and semantic preview tags when enabled", async () => {
    const sc = scrollerWith(1000, 600);
    act(() => root.render(<NavRail ticks={mixedTicks} total={5} scroller={sc} onJump={() => {}} reset="on" highlights />));
    await settle();

    expect(host.querySelector('[data-nav-highlights="true"]')).not.toBeNull();
    expect(host.querySelector('[data-nav-shape="diamond"]')).not.toBeNull();
    expect(host.querySelector('[data-nav-shape="diamond-open"]')).not.toBeNull();
    expect(host.querySelector('[data-nav-shape="star"]')).not.toBeNull();
    expect(host.querySelector('[data-nav-shape="square"]')).not.toBeNull();
    expect(host.querySelectorAll('[data-nav-dashed="true"]')).toHaveLength(2);
    expect(host.querySelector("[data-nav-star-overlay]")).not.toBeNull();

    // Hover supervision + needs_you + starred tick: preview card shows origin + pills.
    const supBtn = host.querySelector<HTMLButtonElement>('[data-highlight-origin="supervision"]')!;
    act(() => supBtn.dispatchEvent(new MouseEvent("mouseover", { bubbles: true })));
    expect(host.querySelector("[data-nav-preview-origin]")?.textContent).toBe(t("chat-navrail.origin_supervision"));
    expect([...host.querySelectorAll("[data-nav-mark-pill]")].map((el) => el.getAttribute("data-nav-mark-pill")))
      .toEqual(["needs_you", "starred"]);

    // Hover multi-mark tick: shows up to 3 importance pills (starred, decision, conclusion).
    const starBtn = host.querySelector<HTMLButtonElement>('[data-highlight-primary="starred"]')!;
    act(() => starBtn.dispatchEvent(new MouseEvent("mouseover", { bubbles: true })));
    const pills = [...host.querySelectorAll("[data-nav-mark-pill]")];
    expect(pills.map((el) => el.getAttribute("data-nav-mark-pill"))).toEqual(["starred", "decision", "conclusion"]);
    expect(pills[2].textContent).toContain(t("chat-navrail.mark_conclusion"));
  });

  it("supports prev/next important jump buttons, Shift+Arrow shortcuts, and category filter popover without hiding chat body", async () => {
    const jumped: string[] = [];
    act(() => root.render(<NavRail ticks={mixedTicks} total={5} scroller={scrollerWith(1000, 600)} onJump={(id) => { jumped.push(id); }} reset="ctl" highlights />));
    await settle();

    // Next important button jumps to first important tick (seg:2), then next (seg:3).
    const nextBtn = host.querySelector<HTMLButtonElement>("[data-nav-jump-next]")!;
    act(() => nextBtn.click());
    expect(jumped.at(-1)).toBe("seg:2");
    act(() => nextBtn.click());
    expect(jumped.at(-1)).toBe("seg:3");

    // Shift+ArrowUp jumps back to seg:2.
    const rail = host.querySelector<HTMLElement>("[data-nav-rail]")!;
    act(() => rail.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowUp", shiftKey: true, bubbles: true })));
    expect(jumped.at(-1)).toBe("seg:2");

    // Open filter popover and filter by "starred" (2 matching ticks: seg:2 and seg:4).
    const filterBtn = host.querySelector<HTMLButtonElement>("[data-nav-filter-btn]")!;
    act(() => filterBtn.click());
    const popover = host.querySelector<HTMLElement>("[data-nav-filter-popover]")!;
    expect(popover).not.toBeNull();
    const starredOpt = popover.querySelector<HTMLButtonElement>('[data-nav-filter-option="starred"]')!;
    expect(starredOpt.textContent).toContain("2");
    act(() => starredOpt.click());

    expect(host.querySelectorAll("button[data-tick]")).toHaveLength(2);
    const chip = host.querySelector<HTMLButtonElement>("[data-nav-filter-chip]")!;
    expect(chip).not.toBeNull();
    // Clearing chip restores all 5 ticks.
    act(() => chip.click());
    expect(host.querySelectorAll("button[data-tick]")).toHaveLength(5);
  });

  it("compresses >120 turns into buckets while keeping all important turns and supports LOD toggle", async () => {
    const longTicks: NavRailTick[] = Array.from({ length: 180 }, (_, i) => ({
      id: `seg:${i + 1}`,
      seq: i * 2 + 1,
      ordinal: i + 1,
      preview: `Turn ${i + 1}`,
      ...(i === 20 ? { marks: ["starred"] } : i === 95 ? { marks: ["decision"] } : i === 140 ? { marks: ["conclusion"] } : {}),
    }));
    act(() => root.render(<NavRail ticks={longTicks} total={180} scroller={scrollerWith(1000, 480)} onJump={() => {}} reset="long" highlights />));
    await settle();

    expect(host.querySelectorAll("[data-bucket]").length).toBeGreaterThan(0);
    expect(host.querySelector('[data-highlight-primary="starred"]')).not.toBeNull();
    expect(host.querySelector('[data-highlight-primary="decision"]')).not.toBeNull();
    expect(host.querySelector('[data-highlight-primary="conclusion"]')).not.toBeNull();

    // LOD toggle switches to All turns (no buckets).
    const lod = host.querySelector<HTMLButtonElement>("[data-nav-lod-toggle]")!;
    expect(lod).not.toBeNull();
    act(() => lod.click());
    expect(host.querySelectorAll("[data-bucket]")).toHaveLength(0);
  });

  it("renders the mobile Important turns bottom drawer with pending hint, category filtering, and jump-to-turn", async () => {
    const jumped: string[] = [];
    const closed = vi.fn();
    act(() => root.render(
      <TimelineHighlightsDrawer
        open
        onClose={closed}
        ticks={mixedTicks}
        onJump={(id) => { jumped.push(id); }}
        pending
      />,
    ));
    expect(host.querySelector("[data-timeline-highlights-drawer]")).not.toBeNull();
    expect(host.querySelector("[data-drawer-pending]")?.textContent).toBe(t("chat-navrail.important_turns_pending"));
    // 4 important turns (seg:2, seg:3, seg:4, seg:5).
    expect(host.querySelectorAll("[data-drawer-turn]")).toHaveLength(4);

    // Filter to conclusion only -> 2 turns (seg:4, seg:5).
    act(() => host.querySelector<HTMLButtonElement>('[data-drawer-filter="conclusion"]')!.click());
    expect(host.querySelectorAll("[data-drawer-turn]")).toHaveLength(2);

    // Tap row -> closes drawer and jumps.
    act(() => host.querySelector<HTMLButtonElement>('[data-drawer-turn="seg:5"]')!.click());
    expect(closed).toHaveBeenCalledOnce();
    expect(jumped).toEqual(["seg:5"]);
  });

  it("shows one-click Star / Unstar in the preview card and drawer only when timeline_highlights is enabled", async () => {
    const toggled: string[] = [];
    const jumped: string[] = [];
    const turnStar = (tick: NavRailTick) => ({
      starred: Boolean(tick.marks?.includes("starred")),
      pending: false,
      disabled: false,
      toggle: () => { toggled.push(tick.id); },
    });

    // When highlights is off, even if turnStar is passed, zero star button appears in the preview card.
    act(() => root.render(
      <NavRail ticks={mixedTicks} total={5} scroller={scrollerWith(1000, 600)} onJump={(id) => { jumped.push(id); }} reset="off-star" highlights={false} turnStar={turnStar} />,
    ));
    await settle();
    act(() => host.querySelector<HTMLButtonElement>('button[data-tick="0"]')!.dispatchEvent(new MouseEvent("mouseover", { bubbles: true })));
    expect(host.querySelector("[data-nav-preview]")).not.toBeNull();
    expect(host.querySelector("[data-nav-preview-star]")).toBeNull();

    // When highlights is on, hovering a turn exposes Star / Unstar without jumping on click or Enter.
    act(() => root.render(
      <NavRail ticks={mixedTicks} total={5} scroller={scrollerWith(1000, 600)} onJump={(id) => { jumped.push(id); }} reset="on-star" highlights turnStar={turnStar} />,
    ));
    await settle();
    act(() => host.querySelector<HTMLButtonElement>('button[data-tick="2"]')!.dispatchEvent(new MouseEvent("mouseover", { bubbles: true })));
    const starBtn = host.querySelector<HTMLButtonElement>("[data-nav-preview-star]")!;
    expect(starBtn).not.toBeNull();
    expect(starBtn.getAttribute("aria-pressed")).toBe("false");
    expect(starBtn.getAttribute("aria-label")).toBe(t("chat-navrail.star_turn"));
    act(() => starBtn.click());
    expect(toggled).toEqual(["seg:3"]);
    expect(jumped).toEqual([]);
    // Enter on the focused star button must not trigger rail jump; Escape dismisses the preview.
    act(() => starBtn.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
    expect(jumped).toEqual([]);
    act(() => starBtn.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
    expect(host.querySelector("[data-nav-preview]")).toBeNull();

    // Hovering an already-starred tick shows aria-pressed="true" and Remove star label.
    act(() => host.querySelector<HTMLButtonElement>('[data-highlight-primary="starred"]')!.dispatchEvent(new MouseEvent("mouseover", { bubbles: true })));
    const unstarBtn = host.querySelector<HTMLButtonElement>("[data-nav-preview-star]")!;
    expect(unstarBtn.getAttribute("aria-pressed")).toBe("true");
    expect(unstarBtn.getAttribute("aria-label")).toBe(t("chat-navrail.unstar_turn"));

    // Drawer renders sibling star buttons (not nested inside jump button) that toggle without closing or jumping.
    const closed = vi.fn();
    act(() => root.render(
      <TimelineHighlightsDrawer open onClose={closed} ticks={mixedTicks} onJump={(id) => { jumped.push(id); }} turnStar={turnStar} />,
    ));
    const drawerStar = host.querySelector<HTMLButtonElement>('[data-drawer-star="seg:4"]')!;
    expect(drawerStar).not.toBeNull();
    expect(drawerStar.closest("[data-drawer-turn]")).toBeNull();
    expect(drawerStar.getAttribute("aria-pressed")).toBe("true");
    act(() => drawerStar.click());
    expect(toggled).toEqual(["seg:3", "seg:4"]);
    expect(closed).not.toHaveBeenCalled();
    expect(jumped).toEqual([]);
  });

  it("renders needs_you ticks without infinite pulse animation and preserves mounted rail DOM across in-place highlight updates", async () => {
    const sc = scrollerWith(1000, 600);
    act(() => root.render(<NavRail ticks={mixedTicks} total={5} scroller={sc} onJump={() => {}} reset="stable-scope" highlights />));
    await settle();

    // needs_you bar must NOT carry any infinite pulse class, and nav-rail.css must not define nav-hl-needs-pulse.
    const needsBtn = host.querySelector<HTMLButtonElement>('[data-highlight-primary="needs_you"]')!;
    expect(needsBtn).not.toBeNull();
    expect(needsBtn.querySelector(".nav-hl-pulse")).toBeNull();
    const css = readFileSync(resolve(import.meta.dirname, "./nav-rail.css"), "utf8");
    expect(css).not.toContain("nav-hl-needs-pulse");
    expect(css).not.toContain("nav-hl-pulse");

    // Pick a filter and capture the exact <nav> DOM element reference.
    const navEl = host.querySelector<HTMLElement>("[data-nav-rail]")!;
    expect(navEl).not.toBeNull();
    act(() => host.querySelector<HTMLButtonElement>("[data-nav-filter-btn]")!.click());
    act(() => host.querySelector<HTMLButtonElement>('[data-nav-filter-option="decision"]')!.click());
    expect(host.querySelectorAll("button[data-tick]")).toHaveLength(2);

    // Simulate an in-place highlight refresh with the SAME reset scope (as fixed in useUserInputs):
    // the exact <nav> DOM node stays mounted with zero unmount flash and preserves the active filter.
    const refreshedTicks: NavRailTick[] = mixedTicks.map((tk) =>
      tk.id === "seg:1" ? { ...tk, marks: ["decision"] } : tk,
    );
    act(() => root.render(<NavRail ticks={refreshedTicks} total={5} scroller={sc} onJump={() => {}} reset="stable-scope" highlights />));
    expect(host.querySelector("[data-nav-rail]")).toBe(navEl);
    expect(host.querySelector("[data-nav-filter-chip]")).not.toBeNull();
    expect(host.querySelectorAll("button[data-tick]")).toHaveLength(3);
  });

  it("mirrors highlights ticks, bucket previews, and CSS selectors when side is left", async () => {
    const sc = scrollerWith(1000, 600);
    const many: NavRailTick[] = Array.from({ length: 130 }, (_, i) => ({
      id: `seg:${i + 1}`,
      ordinal: i + 1,
      preview: `Turn ${i + 1}`,
      answerExcerpt: `Reply ${i + 1}`,
      marks: i === 0 ? ["needs_you"] : i === 129 ? ["decision"] : undefined,
    }));
    act(() => root.render(<NavRail ticks={many} total={130} scroller={sc} onJump={() => {}} reset="hl-left" highlights side="left" />));
    await settle();

    const rail = host.querySelector<HTMLElement>("[data-nav-rail]")!;
    expect(rail.dataset.navSide).toBe("left");
    expect(rail.style.left).toBe("16px");
    expect(rail.style.right).toBe("");

    const tickBtn = host.querySelector<HTMLButtonElement>('button[data-highlight-primary="needs_you"]')!;
    expect(tickBtn.className).not.toContain("flex-row-reverse");
    expect(tickBtn.style.paddingLeft).toBe("11px");
    expect(tickBtn.style.paddingRight).toBe("");

    const buckets = [...host.querySelectorAll<HTMLButtonElement>("button[data-bucket]")];
    const bucketBtn = buckets.at(-1)!;
    expect(bucketBtn.className).not.toContain("flex-row-reverse");
    expect(bucketBtn.style.paddingLeft).toBe("11px");
    act(() => bucketBtn.dispatchEvent(new MouseEvent("mouseover", { bubbles: true, relatedTarget: document.body })));
    const bucketPreview = host.querySelector<HTMLElement>("[data-nav-bucket-preview]")!;
    expect(bucketPreview.style.left).toBe("44px");
    expect(bucketPreview.style.paddingLeft).toBe("12px");
    expect(bucketPreview.style.right).toBe("");

    const css = readFileSync(resolve(import.meta.dirname, "./nav-rail.css"), "utf8");
    for (const selector of [
      '[data-nav-side="left"] .nav-hl-active-bar',
      '[data-nav-side="left"] .nav-hl-shape',
      '[data-nav-side="left"] .nav-hl-star-dot',
      '[data-nav-side="left"] .nav-hl-controls',
      '[data-nav-side="left"] .nav-hl-popover',
      '[data-nav-side="left"] .nav-hl-filter-chip',
      '[data-nav-side="left"] .nav-hl-lod',
    ]) {
      expect(css, selector).toContain(selector);
    }
  });
});

describe("NavRail merged stretch card", () => {
  type Read = { excerpt?: UserInputPosition; loading: boolean; failed?: boolean; settled?: boolean };
  const compact: NavRailTick[] = Array.from({ length: 180 }, (_, i) => ({ id: `seg:${i + 1}`, seq: i * 2 + 1, ordinal: i + 1, preview: "", loadPreview: true }));
  const reads = new Map<number, Read>();
  const previewAt = (at: number): Read => reads.get(at) ?? { loading: true, failed: false, settled: false };
  let sc: HTMLDivElement;
  const show = (props: Partial<Parameters<typeof NavRail>[0]> = {}) => {
    act(() => root.render(<NavRail ticks={compact} total={180} scroller={sc} onJump={() => {}} previewAt={previewAt} reset="stretch" highlights {...props} />));
    act(() => vi.advanceTimersByTime(50));
  };
  const buckets = () => [...host.querySelectorAll<HTMLButtonElement>("button[data-bucket]")];
  const hover = (el: Element) => act(() => el.dispatchEvent(new MouseEvent("mouseover", { bubbles: true, relatedTarget: document.body })));
  const rows = () => [...host.querySelectorAll<HTMLButtonElement>("[data-nav-bucket-row]")];

  beforeEach(() => {
    reads.clear();
    sc = scrollerWith(1000, 480);
    vi.useFakeTimers();
  });
  afterEach(() => vi.useRealTimers());

  it("lists the first turn, the dot's own and the last, and reads them once the pointer rests", () => {
    const onPreviews = vi.fn();
    const onJump = vi.fn();
    show({ onPreviews, onJump });
    expect(buckets().length).toBeGreaterThan(2);
    hover(buckets()[10]);
    act(() => vi.advanceTimersByTime(100));
    hover(buckets()[12]);
    act(() => vi.advanceTimersByTime(M.bucketRestMs - 1));
    expect(onPreviews).not.toHaveBeenCalled();
    act(() => vi.advanceTimersByTime(1));
    expect(onPreviews).toHaveBeenCalledTimes(1);
    const [start, mid, end] = onPreviews.mock.calls[0][0] as number[];
    expect(start).toBeLessThan(mid);
    expect(mid).toBeLessThan(end);

    const card = host.querySelector<HTMLElement>("[data-nav-bucket-preview]")!;
    expect(card.querySelector("[data-nav-preview-title]")!.textContent).toBe(t("chat-navrail.bucket_range", { start: start + 1, end: end + 1, count: end - start + 1 }));
    expect(rows().map((row) => row.textContent)).toEqual([String(start + 1), String(mid + 1), String(end + 1)]);
    expect(card.querySelectorAll("[data-nav-bucket-skeleton]")).toHaveLength(3);
    expect(card.querySelector('[role="status"]')!.textContent).toBe(t("chat-navrail.loading_preview"));
    expect(rows().some((row) => row.textContent?.includes("…"))).toBe(false);

    // The row the dot itself opens starts selected, like a menu's default item; the pointer moves the selection.
    expect(rows()[1].dataset.selected).toBe("true");
    expect(rows()[1].getAttribute("aria-description")).toBe(t("chat-navrail.bucket_dot_opens"));
    expect(rows()[0].getAttribute("aria-description")).toBeNull();
    hover(rows()[0]);
    expect(rows()[0].dataset.selected).toBe("true");
    expect(rows()[1].dataset.selected).toBeUndefined();
    act(() => rows()[2].click());
    expect(onJump).toHaveBeenCalledWith(`seg:${end + 1}`);
  });

  it("waits while the transcript or its history loads", () => {
    const onPreviews = vi.fn();
    show({ onPreviews, previewsWait: true });
    hover(buckets()[12]);
    act(() => vi.advanceTimersByTime(M.bucketRestMs * 3));
    expect(onPreviews).not.toHaveBeenCalled();
    show({ onPreviews, previewsWait: false });
    act(() => vi.advanceTimersByTime(M.bucketRestMs));
    expect(onPreviews).toHaveBeenCalledTimes(1);
  });

  it("shows words, attachments, no text and a failed read with a retry", () => {
    const onPreviews = vi.fn();
    show({ onPreviews });
    hover(buckets()[12]);
    act(() => vi.advanceTimersByTime(M.bucketRestMs));
    const [start, mid, end] = onPreviews.mock.calls[0][0] as number[];
    reads.set(start, { excerpt: { id: `${start}`, seq: compact[start].seq!, preview: "Pack for the trip" }, loading: false, failed: false, settled: true });
    reads.set(mid, { excerpt: { id: `${mid}`, seq: compact[mid].seq!, attachments: 2 }, loading: false, failed: false, settled: true });
    reads.set(end, { loading: false, failed: true, settled: false });
    show({ onPreviews });
    expect(rows()[0].textContent).toBe(`${start + 1}Pack for the trip`);
    expect(rows()[1].textContent).toBe(`${mid + 1}${t("chat-navrail.attachments", { count: 2 })}`);
    expect(rows()[2].textContent).toBe(`${end + 1}…`);
    const card = host.querySelector<HTMLElement>("[data-nav-bucket-preview]")!;
    expect(card.querySelector("[data-nav-bucket-skeleton]")).toBeNull();
    expect(card.textContent).toContain(t("chat-navrail.bucket_failed"));
    act(() => card.querySelector<HTMLButtonElement>("[data-nav-bucket-retry]")!.click());
    expect(onPreviews).toHaveBeenLastCalledWith([start, mid, end]);

    reads.set(end, { loading: false, failed: false, settled: true });
    show({ onPreviews });
    expect(rows()[2].textContent).toBe(`${end + 1}${t("chat-navrail.bucket_no_words")}`);
    expect(rows()[2].getAttribute("aria-label")).toBe(`${t("chat-navrail.bucket_turn", { index: end + 1 })}: ${t("chat-navrail.bucket_no_words")}`);
    expect(card.querySelector("[data-nav-bucket-retry]")).toBeNull();
  });

  it("keeps the card while the pointer crosses other dots on its way to it", () => {
    show();
    const title = () => host.querySelector("[data-nav-bucket-preview] [data-nav-preview-title]")?.textContent;
    const track = host.querySelector<HTMLElement>("[data-nav-track]")!;
    const move = (x: number, y: number) => act(() => track.dispatchEvent(new MouseEvent("mousemove", { bubbles: true, clientX: x, clientY: y })));
    hover(buckets()[12]);
    const first = title();
    host.querySelector<HTMLElement>("[data-nav-bucket-preview]")!.getBoundingClientRect = () => ({ left: 528, right: 900, top: 150, bottom: 450 } as DOMRect);
    move(930, 300);
    move(922, 302);
    move(915, 305);
    hover(buckets()[13]);
    expect(title()).toBe(first);
    hover(host.querySelector("[data-nav-bucket-preview]")!);
    act(() => vi.advanceTimersByTime(M.cardAimMs * 2));
    expect(title()).toBe(first);

    // Moving along the rail, not toward the card, previews each dot at once; a held-back switch lands if the pointer stops.
    move(930, 300);
    move(930, 310);
    hover(buckets()[14]);
    expect(title()).not.toBe(first);
    const third = title();
    host.querySelector<HTMLElement>("[data-nav-bucket-preview]")!.getBoundingClientRect = () => ({ left: 528, right: 900, top: 150, bottom: 450 } as DOMRect);
    move(930, 300);
    move(915, 305);
    hover(buckets()[15]);
    expect(title()).toBe(third);
    act(() => vi.advanceTimersByTime(M.cardAimMs));
    expect(title()).not.toBe(third);
  });

  it("takes Tab into the rows at the selected one, and arrow keys and Enter stay with the rows", () => {
    const onJump = vi.fn();
    show({ onJump });
    const rail = host.querySelector<HTMLElement>("[data-nav-rail]")!;
    act(() => rail.focus());
    const key = (target: Element, k: string) => act(() => target.dispatchEvent(new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true })));
    for (let i = 0; i < 12; i++) key(rail, "ArrowUp");
    expect(host.querySelector("[data-nav-bucket-preview]")).not.toBeNull();
    key(rail, "Tab");
    expect(document.activeElement).toBe(rows()[1]);
    key(rows()[1], "ArrowDown");
    expect(document.activeElement).toBe(rows()[2]);
    expect(rows()[2].dataset.selected).toBe("true");
    key(rows()[2], "Enter");
    expect(onJump).not.toHaveBeenCalled();
    expect(host.querySelector("[data-nav-bucket-preview]")).not.toBeNull();
  });

  it("keeps a touch-held card open after the finger lifts, and a quick tap still jumps", () => {
    finePointer.matches = false;
    const onJump = vi.fn();
    show({ onJump });
    const track = host.querySelector<HTMLElement>("[data-nav-track]")!;
    track.setPointerCapture = vi.fn();
    track.releasePointerCapture = vi.fn();
    track.getBoundingClientRect = () => ({ top: 0, left: 900, right: 944 } as DOMRect);
    const pointer = (type: string, target: Element = track) => {
      const e = new MouseEvent(type, { bubbles: true, cancelable: true, button: 0, clientX: 930, clientY: 1 });
      Object.defineProperty(e, "pointerId", { value: 3 });
      Object.defineProperty(e, "pointerType", { value: "touch" });
      act(() => target.dispatchEvent(e));
    };
    pointer("pointerdown");
    act(() => vi.advanceTimersByTime(M.bucketHoldMs));
    pointer("pointerup");
    expect(onJump).not.toHaveBeenCalled();
    expect(host.querySelector("[data-nav-bucket-preview]")).not.toBeNull();
    act(() => document.body.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true })));
    expect(host.querySelector("[data-nav-bucket-preview]")).toBeNull();

    pointer("pointerdown");
    act(() => vi.advanceTimersByTime(M.bucketHoldMs / 4));
    pointer("pointerup");
    expect(onJump).toHaveBeenCalledTimes(1);
    expect(host.querySelector("[data-nav-bucket-preview]")).toBeNull();
  });
});
