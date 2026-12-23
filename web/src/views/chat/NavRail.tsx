// The chat's gutter user-input navigator (right gutter by default, beside the user's messages, or mirrored to the left).
// Only this small component updates while scrolling; cached content offsets are rebuilt on transcript/layout changes,
// never once per tick on a scroll frame.
import { useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from "react";
import { activeNavRailOffset, navRailMark, NAV_RAIL_MIN_HEIGHT, planNavRailTicks, withInputPreview, type NavRailTick } from "../../lib/nav-rail";
import type { NavRailSide } from "../../lib/nav-rail-side";
import {
  buildNavRailSlots,
  computeSlotOverflow,
  countHighlightCategories,
  findAdjacentImportant,
  HIGHLIGHT_TIER_STYLE,
  navRailHighlightGeometry,
  normalizeHighlightMarks,
  tickMatchesFilter,
  type HighlightFilter,
  type HighlightMark,
  type NavRailSlot,
} from "../../lib/nav-rail-highlights";
import type { UserInputPosition } from "../../lib/user-input-index";
import { useFinePointer } from "../../lib/viewport";
import { NAV_RAIL_METRICS as M } from "../../ui/nav-rail-metrics";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { t } from "../../i18n";
import type { QuestionMark, QuestionState } from "../../lib/question-states";
import { HighlightMarkPills, HighlightShapeGlyph, highlightMarkLabel, highlightOriginLabel } from "./TimelineHighlightsShape";
import type { TurnStarControl } from "./timeline-star";
import "./nav-rail.css";

/** "hold": a touch press rested on a merged stretch's dot, so its card stays open after the finger lifts. */
interface PreviewSelection { id: string; origin: "pointer" | "keyboard" | "drag" | "hold" }
interface RailDrag {
  pointer: number;
  slots: NavRailSlot[];
  pitch: number;
  top: number;
  left: number;
  right: number;
  height: number;
  y: number;
  cancelled: boolean;
  /** The merged stretch a touch press has rested on long enough to keep its card open. */
  held?: string;
}

/** A question's state as its tick draws it (#13021): read keeps the plain rail's colors. */
const STATE_TICK: Record<QuestionState, string> = {
  pending: "bg-ink-3",
  running: "bg-accent animate-pulse busy-motion", // a busy indicator: slower, not frozen, under reduced motion (lib/busy-motion.ts)
  unread: "bg-ink",
  read: "",
};

const FILTER_OPTIONS: { id: HighlightFilter; labelKey: string; mark?: HighlightMark }[] = [
  { id: "all", labelKey: "filter_all" },
  { id: "important", labelKey: "filter_important" },
  { id: "needs_you", labelKey: "filter_needs_you", mark: "needs_you" },
  { id: "starred", labelKey: "filter_starred", mark: "starred" },
  { id: "decision", labelKey: "filter_decision", mark: "decision" },
  { id: "conclusion", labelKey: "filter_conclusion", mark: "conclusion" },
];

const stateWord = (state: QuestionState) => t(`chat-navrail.state_${state}`);

/** Controls inside the rail and its cards: focusing one keeps the preview, and they take their own keys. */
const OWN_KEYS = "[data-nav-controls], [data-nav-filter-popover], [data-nav-lod-toggle], [data-nav-overflow], [data-nav-preview-star], [data-nav-bucket-expand], [data-nav-bucket-row], [data-nav-bucket-retry]";

/** Throttle observer-driven re-measurements so streaming DOM growth does not force full layout every frame. */
export const NAV_RAIL_OBSERVER_MS = 250;

function labelOf(tick: NavRailTick): string {
  if (tick.preview) return tick.preview;
  if (tick.comments?.length) return tick.comments.join(" · ");
  if (tick.attachmentsOnly) return t("chat-navrail.attachments", { count: tick.attachmentsOnly });
  return !tick.answerExcerpt && tick.ordinal ? t("chat-navrail.input", { index: tick.ordinal }) : "";
}

function accessibleLabelOf(tick: NavRailTick): string {
  const comments = tick.comments ?? [];
  if (tick.preview && comments.length) {
    return `${tick.preview} (${t("chat-navrail.comment_count", { count: comments.length })}: ${comments.join(" · ")})`;
  }
  if (comments.length && !tick.preview) {
    return `${t("chat-navrail.comment_count", { count: comments.length })}: ${comments.join(" · ")}`;
  }
  return labelOf(tick);
}

function highlightSummaryWords(tick: NavRailTick): string {
  const parts: string[] = [];
  const origin = highlightOriginLabel(tick.origin);
  if (origin) parts.push(origin);
  for (const mark of normalizeHighlightMarks(tick.marks)) {
    parts.push(highlightMarkLabel(mark));
  }
  return parts.join(", ");
}

function bucketRunKey(slotId: string): string {
  const parts = slotId.split(":");
  return parts.length >= 2 ? `${parts[0]}:${parts[1]}` : slotId;
}

/** Where the chat's line wrappers (ChatLineView's `[data-line]` boxes) are: the content element's own children, or the
 *  scroller's when it has no content element. A measure reads those children instead of querying the whole transcript
 *  subtree, which grows with every message's markup. */
function lineParent(scroller: HTMLElement): Element {
  for (const el of scroller.children) if (el instanceof HTMLElement && el.dataset.chatContent !== undefined) return el;
  return scroller;
}

const EMPTY_TRACKED: ReadonlySet<string> = new Set();

function isTrackedLine(node: Node, trackedIds: ReadonlySet<string>): boolean {
  return node instanceof HTMLElement && node.dataset.line !== undefined && trackedIds.has(node.dataset.line);
}

function isAfter(lastLine: HTMLElement, node: Node, parent: Element): boolean {
  if (node.parentNode !== parent) return false;
  const pos = lastLine.compareDocumentPosition(node);
  return (pos & Node.DOCUMENT_POSITION_DISCONNECTED) === 0 && (pos & Node.DOCUMENT_POSITION_FOLLOWING) !== 0;
}

/** True when every mutation is strictly inside the last measured tick's body or in untracked tail siblings after it
 *  (including streaming assistant `[data-line]` replies below the last user tick), so no tracked tick offset can shift. */
function isTailOnlyMutation(
  records: MutationRecord[],
  parent: Element,
  lastLine: HTMLElement | null,
  trackedIds: ReadonlySet<string>,
): boolean {
  if (!lastLine || lastLine.parentElement !== parent) return false;
  for (const record of records) {
    if (record.target === parent) {
      for (const node of record.addedNodes) if (isTrackedLine(node, trackedIds)) return false;
      for (const node of record.removedNodes) if (isTrackedLine(node, trackedIds)) return false;
      const prev = record.previousSibling;
      if (!prev) return false;
      if (prev !== lastLine && !isAfter(lastLine, prev, parent)) return false;
      continue;
    }
    let child: Node | null = record.target;
    while (child && child.parentNode !== parent) child = child.parentNode;
    if (!child) return false;
    if (child === lastLine) {
      // Replacing the line wrapper's direct child swaps the measured row element itself.
      if (record.target === lastLine) return false;
      continue;
    }
    if (isTrackedLine(child, trackedIds)) return false;
    if (!isAfter(lastLine, child, parent)) return false;
  }
  return true;
}

export function NavRail({ ticks, total, scroller, onJump, onPreview, onPreviews, previewAt, previewsWait = false, reset, marks, highlights = false, turnStar, side = "right" }: {
  ticks: NavRailTick[];
  total?: number;
  scroller: HTMLDivElement | null;
  onJump: (id: string) => void | Promise<void>;
  onPreview?: (index: number) => void;
  /** Reads exactly these positions' excerpts: the rows a merged stretch's card shows. */
  onPreviews?: (indexes: readonly number[]) => void | Promise<void>;
  previewAt?: (index: number) => { excerpt?: UserInputPosition; loading: boolean; failed?: boolean; settled?: boolean } | undefined;
  /** The transcript or its history is loading: a merged stretch's card waits with its read rather than compete with it. */
  previewsWait?: boolean;
  reset: string;
  /** Each question's state by line id in Persona chats. A follow-up's tick is shorter. These marks also allow touch
   *  navigation when the gutter fits the rail. */
  marks?: ReadonlyMap<string, QuestionMark>;
  /** Experimental Labs timeline highlights (#18813, #18867). When false, renders pixel-identically to the baseline rail. */
  highlights?: boolean;
  /** Optional one-click Star / Unstar resolver for the preview card when timeline_highlights is enabled (#19893). */
  turnStar?: (tick: NavRailTick, nextTickSeq?: number) => TurnStarControl | undefined;
  /** Which gutter holds the rail (#22806). Defaults to "right", preserving PR #21154. */
  side?: NavRailSide;
}) {
  const isLeft = side === "left";
  const finePointer = useFinePointer();
  /** A touch screen's rail: with question states or when timeline highlights is enabled. */
  const touch = !finePointer && (Boolean(marks) || highlights);
  const enabled = finePointer || touch;
  const markOf = (tick: NavRailTick | undefined) => (tick ? marks?.get(tick.lineId ?? tick.retainedLineId ?? tick.id) : undefined);
  const [layout, setLayout] = useState<{ height: number; width: number; scrollbar: number } | null>(null);
  const [trackTop, setTrackTop] = useState(0);
  const [active, setActive] = useState<string | null>(null);
  const [pending, setPending] = useState<string | null>(null);
  const [preview, setPreview] = useState<PreviewSelection | null>(null);
  const [filter, setFilter] = useState<HighlightFilter>("all");
  const [filterOpen, setFilterOpen] = useState(false);
  const [forceAllLod, setForceAllLod] = useState(false);
  const [expandedBuckets, setExpandedBuckets] = useState<ReadonlySet<string>>(() => new Set());
  /** The row a merged stretch's card shows selected after the pointer or focus moved onto it (else the dot's own turn). */
  const [bucketRow, setBucketRow] = useState<{ bucket: string; row: number } | null>(null);
  const navRef = useRef<HTMLElement>(null);
  const card = useRef<HTMLDivElement>(null);
  const track = useRef<HTMLDivElement>(null);
  const frame = useRef(0);
  const dragFrame = useRef(0);
  const jumpRun = useRef(0);
  const hovered = useRef(false);
  const wheelUntil = useRef(0);
  const drag = useRef<RailDrag | null>(null);
  const selected = useRef<PreviewSelection | null>(null);
  const suppressClick = useRef(false);
  const keepActiveVisible = useRef<(index: number | null) => void>(() => {});
  const list = useRef(ticks);
  list.current = ticks;
  const anchorList = useRef<NavRailTick[]>([]);
  const dirty = useRef(true);
  const checkResize = useRef(false);
  const pendingObserver = useRef<"mutation" | "height" | null>(null);
  const lastContentWidth = useRef<number | null>(null);
  const lastTick = useRef<{ id: string; line: HTMLElement; row: HTMLElement; top: number } | null>(null);
  const trackedIds = useRef<ReadonlySet<string>>(EMPTY_TRACKED);
  const observerTimer = useRef(0);
  const lastObserverRun = useRef(-Infinity);
  const offsets = useRef<{ index: number; top: number }[]>([]);
  /** The pointer's last few positions over the track, and a preview switch held back while it heads for the open card. */
  const aim = useRef<{ points: { x: number; y: number }[]; timer: number }>({ points: [], timer: 0 });
  const holdTimer = useRef(0);
  const previewId = useId();

  const resetInteraction = useCallback(() => {
    hovered.current = false;
    wheelUntil.current = 0;
    drag.current = null;
    cancelAnimationFrame(dragFrame.current);
    dragFrame.current = 0;
    clearTimeout(aim.current.timer);
    clearTimeout(holdTimer.current);
    selected.current = null;
    suppressClick.current = false;
    setPreview(null);
    setTrackTop(0);
  }, []);

  const measure = useCallback(() => {
    frame.current = 0;
    if (!scroller || !enabled || !list.current.length) return;
    if (!dirty.current && checkResize.current) {
      checkResize.current = false;
      const tail = lastTick.current;
      const last = list.current[list.current.length - 1];
      const lastId = last?.lineId ?? last?.id;
      const content = lineParent(scroller);
      if (
        !tail || tail.id !== lastId || tail.line.parentElement !== content || tail.line.firstElementChild !== tail.row
        || Math.abs((tail.row.getBoundingClientRect().top - scroller.getBoundingClientRect().top + scroller.scrollTop) - tail.top) >= 0.5
      ) {
        dirty.current = true;
      }
    }
    if (dirty.current) {
      dirty.current = false;
      checkResize.current = false;
      pendingObserver.current = null;
      if (observerTimer.current) {
        clearTimeout(observerTimer.current);
        observerTimer.current = 0;
      }
      const content = lineParent(scroller);
      const availableHeight = scroller.clientHeight - M.padding * 2;
      // The centered column's outer margin is the available gutter, the same on either side. clientWidth excludes the
      // right scrollbar, which the rail sits clear of (0 for an overlay scrollbar). The rail shows only where that
      // margin holds its clearance, hit strip and gap to the text; a narrower pane hides it rather than narrowing the
      // transcript (#26432).
      const width = scroller.clientWidth;
      const scrollbar = Math.max(0, scroller.offsetWidth - width);
      const gutter = (width - content.clientWidth) / 2;
      if (gutter < M.edgeGap + M.width + M.contentGap || availableHeight < NAV_RAIL_MIN_HEIGHT) {
        offsets.current = [];
        lastTick.current = null;
        trackedIds.current = EMPTY_TRACKED;
        setLayout(null);
        setActive(null);
        resetInteraction();
        return;
      }
      setLayout((old) => old?.height === availableHeight && old.width === width && old.scrollbar === scrollbar ? old : { height: availableHeight, width, scrollbar });
      const rows = new Map<string, { line: HTMLElement; row: HTMLElement }>();
      for (const el of content.children) {
        const child = el.firstElementChild;
        if (el instanceof HTMLElement && el.dataset.line !== undefined && child instanceof HTMLElement) rows.set(el.dataset.line, { line: el, row: child });
      }
      const top = scroller.getBoundingClientRect().top;
      let nextLast: { id: string; line: HTMLElement; row: HTMLElement; top: number } | null = null;
      const tracked = new Set<string>();
      const last = list.current[list.current.length - 1];
      const lastId = last?.lineId ?? last?.id;
      offsets.current = list.current.flatMap((tick, index) => {
        const key = tick.lineId ?? tick.id;
        tracked.add(key);
        const found = rows.get(key);
        if (!found) return [];
        const offsetTop = found.row.getBoundingClientRect().top - top + scroller.scrollTop;
        if (key === lastId) nextLast = { id: key, line: found.line, row: found.row, top: offsetTop };
        return [{ index, top: offsetTop }];
      });
      trackedIds.current = tracked;
      lastTick.current = nextLast;
    }
    const index = activeNavRailOffset(offsets.current, scroller.scrollTop + M.activeOffset);
    setActive(index === null ? null : list.current[index]?.id ?? null);
    keepActiveVisible.current(index);
  }, [scroller, enabled, resetInteraction]);

  const schedule = useCallback(() => {
    if (!frame.current) frame.current = requestAnimationFrame(measure);
  }, [measure]);

  useLayoutEffect(() => {
    const previous = anchorList.current;
    anchorList.current = ticks;
    // Streaming and indexed previews can update the text without moving any anchor.
    if (previous.length === ticks.length && previous.every((tick, i) => tick.id === ticks[i].id && tick.lineId === ticks[i].lineId)) return;
    dirty.current = true;
    schedule();
  }, [ticks, schedule]);

  const hasTicks = ticks.length > 0;
  useEffect(() => {
    if (!scroller || !enabled || !hasTicks) return;
    const parent = lineParent(scroller);
    const content = parent === scroller ? scroller.firstElementChild : parent;
    const runObserver = () => {
      const pending = pendingObserver.current;
      pendingObserver.current = null;
      if (!pending) return;
      lastObserverRun.current = performance.now();
      if (pending === "mutation") dirty.current = true;
      else checkResize.current = true;
      schedule();
    };
    const armObserver = (immediate: boolean) => {
      const elapsed = performance.now() - lastObserverRun.current;
      if (immediate && elapsed >= NAV_RAIL_OBSERVER_MS) {
        if (observerTimer.current) {
          clearTimeout(observerTimer.current);
          observerTimer.current = 0;
        }
        runObserver();
        return;
      }
      if (observerTimer.current) return;
      const wait = immediate ? Math.max(0, NAV_RAIL_OBSERVER_MS - elapsed) : NAV_RAIL_OBSERVER_MS;
      observerTimer.current = window.setTimeout(() => {
        observerTimer.current = 0;
        runObserver();
      }, wait);
    };
    const onResize: ResizeObserverCallback = (entries) => {
      let structural = !entries.length;
      for (const entry of entries) {
        if (entry.target === scroller) structural = true;
        if (entry.target === content) {
          const width = entry.contentRect?.width;
          // Compare ResizeObserver content-box widths. clientWidth also includes the transcript's padding.
          if (width === undefined || lastContentWidth.current === null || Math.abs(width - lastContentWidth.current) >= 0.5) structural = true;
          lastContentWidth.current = width ?? null;
        }
      }
      if (structural) {
        dirty.current = true;
        schedule();
        return;
      }
      if (offsets.current.length) {
        if (pendingObserver.current !== "mutation") pendingObserver.current = "height";
        armObserver(false);
      }
    };
    const onMutation: MutationCallback = (records) => {
      if (!trackedIds.current.size) return;
      if (isTailOnlyMutation(records, parent, lastTick.current?.line ?? null, trackedIds.current)) return;
      pendingObserver.current = "mutation";
      armObserver(true);
    };
    const scroll = () => { if (offsets.current.length) schedule(); };
    scroller.addEventListener("scroll", scroll, { passive: true });
    const resize = new ResizeObserver(onResize);
    resize.observe(scroller);
    if (content) resize.observe(content);
    // Disclosure and equal-height replacements can change anchors without changing the outer content height.
    const mutations = new MutationObserver(onMutation);
    if (content) mutations.observe(content, { childList: true, subtree: true });
    schedule();
    return () => {
      scroller.removeEventListener("scroll", scroll);
      lastContentWidth.current = null;
      lastTick.current = null;
      trackedIds.current = EMPTY_TRACKED;
      checkResize.current = false;
      pendingObserver.current = null;
      resize.disconnect();
      mutations.disconnect();
      clearTimeout(observerTimer.current);
      observerTimer.current = 0;
      if (frame.current) cancelAnimationFrame(frame.current);
      frame.current = 0;
    };
  }, [scroller, enabled, hasTicks, schedule]);

  useLayoutEffect(() => {
    resetInteraction();
    jumpRun.current++;
    setActive(null);
    setPending(null);
    setLayout(null);
    setFilter("all");
    setFilterOpen(false);
    setForceAllLod(false);
    setExpandedBuckets(new Set());
    lastTick.current = null;
    trackedIds.current = EMPTY_TRACKED;
    checkResize.current = false;
    dirty.current = true;
    schedule();
  }, [reset, finePointer, highlights, schedule, resetInteraction]);

  useEffect(() => {
    if (!filterOpen) return;
    const onDocDown = (e: PointerEvent) => {
      if (!navRef.current?.contains(e.target as Node)) setFilterOpen(false);
    };
    document.addEventListener("pointerdown", onDocDown);
    return () => document.removeEventListener("pointerdown", onDocDown);
  }, [filterOpen]);

  useEffect(() => () => {
    clearTimeout(observerTimer.current);
    observerTimer.current = 0;
    jumpRun.current++;
    if (frame.current) cancelAnimationFrame(frame.current);
    frame.current = 0;
    cancelAnimationFrame(dragFrame.current);
    dragFrame.current = 0;
    clearTimeout(aim.current.timer);
    clearTimeout(holdTimer.current);
  }, []);

  const positions = useMemo(() => new Map(ticks.map((tick, i) => [tick.id, i])), [ticks]);
  const counts = useMemo(() => (highlights ? countHighlightCategories(ticks) : null), [highlights, ticks]);
  const filteredTicks = useMemo(() => {
    if (!highlights || filter === "all") return ticks;
    return ticks.filter((tick) => tickMatchesFilter(tick, filter));
  }, [highlights, filter, ticks]);

  const height = layout?.height ?? 0;
  const trackBudget = highlights ? Math.max(NAV_RAIL_MIN_HEIGHT, height - 64) : height;
  const slotResult = useMemo(() => {
    if (!highlights) {
      return {
        slots: ticks.map((tick, tickIndex): NavRailSlot => ({ kind: "tick", id: tick.id, tick, tickIndex })),
        compressed: false,
        compressible: false,
      };
    }
    return buildNavRailSlots(filteredTicks, trackBudget, active, expandedBuckets, forceAllLod || filter !== "all");
  }, [highlights, ticks, filteredTicks, trackBudget, active, expandedBuckets, forceAllLod, filter]);

  const displaySlots = drag.current?.slots ?? slotResult.slots;
  const displayPositions = useMemo(() => new Map(displaySlots.map((slot, i) => [slot.id, i])), [displaySlots]);
  const indexOf = (id: string | null | undefined) => id ? displayPositions.get(id) ?? -1 : -1;
  const plan = planNavRailTicks(displaySlots.length, highlights ? trackBudget : height, trackTop);
  const overflow = plan.content > plan.viewport;
  const shownSlots = displaySlots.slice(plan.start, plan.start + plan.count);
  const railHeight = height + M.padding * 2;
  const trackY = (railHeight - plan.viewport) / 2;
  // A classic scrollbar's width is added to the right edge's clearance; no native scrollbar sits on the left.
  const scrollbar = layout?.scrollbar ?? 0;
  const previewWidth = Math.min(M.previewWidth + M.previewGap, (layout?.width ?? 0) - M.edgeGap - M.width - M.previewGap);
  const previewIndex = indexOf(preview?.id);
  const previewY = (previewIndex + 0.5) * plan.pitch - trackTop;
  const previewSlot = previewIndex >= 0 && previewY >= 0 && previewY <= plan.viewport ? displaySlots[previewIndex] : undefined;
  const previewBase = previewSlot?.kind === "tick" ? previewSlot.tick : undefined;
  const previewBucket = previewSlot?.kind === "bucket" ? previewSlot : undefined;
  // A merged stretch only ever holds ordinary turns (marked, pinned, current and latest turns keep their own marks), so
  // its card shows the first, the one its dot opens, and the last. A scrub keeps its slots while the list may shrink.
  const bucketRows = previewBucket ? [...new Set([previewBucket.startIndex, previewBucket.midIndex, previewBucket.endIndex])].flatMap((at) => {
    if (!ticks[at]) return [];
    const read = previewAt?.(at);
    const tick = withInputPreview(ticks[at], read?.excerpt);
    const words = tick.preview || tick.comments?.join(" · ") || "";
    return [{ at, tick, read, words, attachments: words ? 0 : tick.attachmentsOnly ?? 0 }];
  }) : [];
  const bucketTarget = previewBucket ? bucketRows.findIndex((row) => row.at === previewBucket.midIndex) : -1;
  const selectedRow = previewBucket && bucketRow?.bucket === previewBucket.id ? bucketRow.row : bucketTarget;
  const bucketUnread = bucketRows.filter((row) => !row.words && !row.attachments);
  const bucketLoading = bucketUnread.some((row) => row.read?.loading);
  const bucketFailed = !bucketLoading && bucketUnread.some((row) => row.read?.failed);
  const bucketKey = bucketRows.map((row) => row.at).join(",");
  const bucketText = bucketRows.map((row) => row.words).join("\n");
  const requestAt = previewBase ? positions.get(previewBase.id) ?? -1 : -1;
  const previewRead = previewAt?.(requestAt);
  const previewTick = previewBase && withInputPreview(previewBase, previewRead?.excerpt);
  const previewNextSeq = requestAt >= 0 && requestAt + 1 < ticks.length ? ticks[requestAt + 1].seq : undefined;
  const previewStar = highlights && previewTick && turnStar ? turnStar(previewTick, previewNextSeq) : undefined;
  const currentIndex = indexOf(pending ?? active);
  const focusedIndex = previewSlot ? previewIndex : indexOf(pending);
  const focusTarget = previewSlot?.id ?? (shownSlots.some((slot) => slot.id === active) ? active : shownSlots.at(-1)?.id);
  const previewMark = markOf(previewTick);
  const previewComments = previewTick?.comments ?? [];
  const hasPreviewComments = previewComments.length > 0;
  const isCommentOnly = hasPreviewComments && !previewTick?.preview;
  const previewTitle = previewTick && !isCommentOnly ? labelOf(previewTick) : "";
  const previewAccessible = previewTick ? accessibleLabelOf(previewTick) : "";
  const previewAnswer = previewTick?.answerExcerpt ?? "";
  const previewHighlightWords = highlights && previewTick ? highlightSummaryWords(previewTick) : "";
  const announcement = preview?.origin === "keyboard"
    ? previewTick
      ? t("chat-navrail.selection", {
        index: previewTick.ordinal ?? previewIndex + 1, count: total ?? ticks.length,
        preview: previewAccessible || previewAnswer, answer: previewAccessible ? previewAnswer : "",
      })
      : previewBucket
        ? t("chat-navrail.bucket_range", { start: previewBucket.startOrdinal, end: previewBucket.endOrdinal, count: previewBucket.count })
        : ""
    : "";

  const overflowInfo = useMemo(() => {
    if (!highlights || !overflow) return null;
    const visStart = Math.max(0, Math.floor(trackTop / plan.pitch));
    const visEnd = Math.min(displaySlots.length, Math.ceil((trackTop + plan.viewport) / plan.pitch));
    return computeSlotOverflow(displaySlots, visStart, visEnd);
  }, [highlights, overflow, displaySlots, trackTop, plan.pitch, plan.viewport]);

  const scrollTrack = (top: number) => {
    const el = track.current;
    if (!el) return;
    const next = Math.max(0, Math.min(plan.content - plan.viewport, top));
    if (el.scrollTop !== next) el.scrollTop = next;
    setTrackTop(el.scrollTop);
  };
  const reveal = (index: number) => {
    const el = track.current;
    if (!el || !overflow || index < 0) return;
    const top = index * plan.pitch;
    const bottom = top + plan.pitch;
    if (top < el.scrollTop) scrollTrack(top);
    else if (bottom > el.scrollTop + plan.viewport) scrollTrack(bottom - plan.viewport);
  };
  keepActiveVisible.current = (index) => {
    if (!hovered.current && !drag.current && selected.current?.origin !== "keyboard" && performance.now() >= wheelUntil.current) {
      const slotIdx = index !== null && ticks[index] ? displayPositions.get(ticks[index].id) ?? null : null;
      reveal(slotIdx ?? displaySlots.length - 1);
    }
  };
  const revealSelection = useRef(reveal);
  revealSelection.current = reveal;
  const activeTickPos = active ? positions.get(active) ?? null : null;
  useLayoutEffect(() => { keepActiveVisible.current(activeTickPos); }, [activeTickPos, plan.viewport, plan.pitch, displaySlots.length]);
  useLayoutEffect(() => {
    if (preview?.origin === "keyboard") revealSelection.current(previewIndex);
  }, [preview, previewIndex, plan.viewport, plan.pitch]);

  const requestPreview = useRef(onPreview);
  requestPreview.current = onPreview;
  useEffect(() => {
    if (previewBase?.loadPreview && requestAt >= 0) requestPreview.current?.(requestAt);
  }, [previewBase?.id, previewBase?.loadPreview, requestAt]);
  const requestPreviews = useRef(onPreviews);
  requestPreviews.current = onPreviews;
  // A merged stretch's rows are read in one request once the pointer or keyboard rests on its dot, and not while the
  // transcript, its history or a jump is loading: the browser has few connections to the Persona server and those come first.
  const previewsHold = previewsWait || pending !== null;
  useEffect(() => {
    if (!bucketKey || previewsHold) return;
    const timer = window.setTimeout(() => { void requestPreviews.current?.(bucketKey.split(",").map(Number)); }, M.bucketRestMs);
    return () => clearTimeout(timer);
  }, [bucketKey, previewsHold]);
  /** Asks again for the stretch's rows after a failed read. */
  const retry = () => void requestPreviews.current?.(bucketRows.map((row) => row.at));

  useLayoutEffect(() => {
    if (!card.current || !previewSlot) return;
    const cardHeight = card.current.offsetHeight;
    card.current.style.top = `${Math.max(0, Math.min(trackY + previewY - cardHeight / 2, railHeight - cardHeight))}px`;
  }, [previewSlot, previewTick, previewBucket, previewRead?.loading, previewMark, railHeight, trackY, previewY, bucketText, bucketFailed]);

  const dismissPreview = () => {
    selected.current = null;
    setPreview(null);
  };
  const pick = (id: string, origin: PreviewSelection["origin"] = "pointer") => {
    if (selected.current?.id === id && selected.current.origin === origin) return;
    // A card opening on another mark starts on the turn its dot opens.
    if (selected.current?.id !== id) setBucketRow(null);
    selected.current = { id, origin };
    setPreview(selected.current);
  };
  const jump = async (id: string) => {
    if (!positions.has(id)) return;
    const run = ++jumpRun.current;
    setPending(id);
    try {
      const result = onJump(id);
      if (result) await result;
    } finally {
      if (run === jumpRun.current) setPending(null);
    }
  };
  const jumpAdjacentImportant = (direction: -1 | 1, origin: "pointer" | "keyboard" = "pointer") => {
    const anchorId = previewBase?.id ?? pending ?? active;
    const fromIdx = anchorId ? (positions.get(anchorId) ?? -1) : -1;
    const hit = findAdjacentImportant(ticks, fromIdx, direction, filter);
    if (!hit) return;
    const slotIdx = displayPositions.get(hit.tick.id);
    if (slotIdx !== undefined) reveal(slotIdx);
    pick(hit.tick.id, origin);
    void jump(hit.tick.id);
  };
  const pickInDrag = (scrub: RailDrag, el: HTMLElement) => {
    const y = Math.max(0, Math.min(scrub.height - 1, scrub.y - scrub.top));
    const i = Math.min(scrub.slots.length - 1, Math.floor((y + el.scrollTop) / scrub.pitch));
    const slot = scrub.slots[i];
    if (slot) pick(slot.id, "drag");
  };
  const glideDrag = () => {
    dragFrame.current = 0;
    const scrub = drag.current;
    const el = track.current;
    if (!scrub || !el || scrub.cancelled) return;
    const direction = scrub.y < scrub.top ? -1 : scrub.y >= scrub.top + scrub.height ? 1 : 0;
    if (!direction) return;
    const top = el.scrollTop;
    scrollTrack(top + direction * scrub.pitch);
    pickInDrag(scrub, el);
    if (el.scrollTop !== top) dragFrame.current = requestAnimationFrame(glideDrag);
  };
  const stopDrag = () => {
    const scrub = drag.current;
    drag.current = null;
    cancelAnimationFrame(dragFrame.current);
    dragFrame.current = 0;
    clearTimeout(holdTimer.current);
    if (scrub && track.current?.hasPointerCapture?.(scrub.pointer)) track.current.releasePointerCapture(scrub.pointer);
  };
  /** A touch press that rests on a merged stretch's dot keeps its card open after the finger lifts. */
  const armHold = () => {
    clearTimeout(holdTimer.current);
    const scrub = drag.current;
    const id = selected.current?.id;
    if (!scrub || !id) return;
    scrub.held = undefined;
    if (!scrub.slots.some((slot) => slot.id === id && slot.kind === "bucket")) return;
    holdTimer.current = window.setTimeout(() => {
      if (drag.current === scrub && !scrub.cancelled && selected.current?.id === id) scrub.held = id;
    }, M.bucketHoldMs);
  };
  const noteAim = (x: number, y: number) => {
    const points = aim.current.points;
    points.push({ x, y });
    if (points.length > 3) points.shift();
  };
  /** Whether the pointer is heading for the open card: moving toward it, inside the triangle from where it was a few
   *  moves ago to the card's two corners on the rail's side. */
  const towardCard = () => {
    const points = aim.current.points;
    const el = card.current;
    if (!previewSlot || !el || points.length < 2) return false;
    const from = points[0];
    const to = points[points.length - 1];
    if (isLeft ? to.x <= from.x : to.x >= from.x) return false;
    const box = el.getBoundingClientRect();
    const x = isLeft ? box.left : box.right;
    const side = (a: { x: number; y: number }, b: { x: number; y: number }) => (b.x - a.x) * (to.y - a.y) - (b.y - a.y) * (to.x - a.x);
    const top = { x, y: box.top };
    const bottom = { x, y: box.bottom };
    const turns = [side(from, top), side(top, bottom), side(bottom, from)];
    return !(turns.some((d) => d < 0) && turns.some((d) => d > 0));
  };
  /** Hovering a mark previews it, unless the pointer is on its way to the open card across other marks. */
  const hoverPick = (id: string) => {
    if (touch || drag.current) return;
    clearTimeout(aim.current.timer);
    if (selected.current?.id !== id && towardCard()) {
      aim.current.timer = window.setTimeout(() => { if (hovered.current && !drag.current) pick(id); }, M.cardAimMs);
      return;
    }
    pick(id);
  };
  const holding = preview?.origin === "hold";
  useEffect(() => {
    if (!holding) return;
    // A held card stays open until a row is chosen or the user touches somewhere else.
    const away = (e: PointerEvent) => {
      const target = e.target as Node;
      if (card.current?.contains(target) || track.current?.contains(target)) return;
      selected.current = null;
      setPreview(null);
    };
    document.addEventListener("pointerdown", away);
    return () => document.removeEventListener("pointerdown", away);
  }, [holding]);

  const hasVisibleContent = shownSlots.length > 0 || (highlights && filter !== "all" && layout !== null);
  if (!enabled || !hasVisibleContent) return null;

  const activeFilterOption = highlights && filter !== "all" ? FILTER_OPTIONS.find((o) => o.id === filter) : undefined;
  const hasAnyImportant = Boolean(counts && (filter === "all" ? counts.important > 0 : counts[filter] > 0));

  return (
    <nav
      ref={navRef}
      aria-label={t("chat-navrail.rail")}
      aria-description={t(highlights ? "chat-navrail.keys_highlights" : "chat-navrail.keys")}
      aria-describedby={previewSlot ? previewId : undefined}
      data-nav-rail
      data-nav-side={side}
      data-nav-highlights={highlights ? "true" : undefined}
      data-nav-total={total ?? ticks.length}
      data-nav-source={total === undefined ? "loaded" : "server"}
      tabIndex={0}
      data-nav-touch={touch || undefined}
      className="group/nav pointer-events-none absolute inset-y-0 z-10 flex flex-col justify-center focus-visible:outline-none"
      style={isLeft ? { left: M.edgeGap, width: M.width } : { right: M.edgeGap + scrollbar, width: M.width }}
      onMouseEnter={() => { if (!touch) hovered.current = true; }}
      onMouseLeave={() => {
        hovered.current = false;
        if (!drag.current && selected.current?.origin === "pointer") dismissPreview();
      }}
      onFocus={(e) => {
        if (selected.current || drag.current) return;
        const targetEl = e.target as HTMLElement;
        if (targetEl.closest(OWN_KEYS)) return;
        const button = targetEl.closest<HTMLElement>("[data-tick]");
        const id = (button && displaySlots[Number(button.dataset.tick)]?.id) || active || displaySlots.at(-1)?.id;
        if (id) pick(id, "keyboard");
      }}
      onBlur={(e) => {
        if (drag.current || e.currentTarget.contains(e.relatedTarget as Node | null)) return;
        if (hovered.current && selected.current) pick(selected.current.id, "pointer");
        else dismissPreview();
      }}
      onKeyDown={(e) => {
        if (e.nativeEvent.isComposing || e.altKey || e.ctrlKey || e.metaKey) return;
        if (highlights && e.shiftKey && (e.key === "ArrowUp" || e.key === "ArrowDown")) {
          e.preventDefault();
          e.stopPropagation();
          stopDrag();
          jumpAdjacentImportant(e.key === "ArrowUp" ? -1 : 1, "keyboard");
          return;
        }
        if (filterOpen && e.key === "Escape") {
          e.preventDefault();
          e.stopPropagation();
          setFilterOpen(false);
          return;
        }
        if (e.key === "Tab" && !e.shiftKey && previewBucket && e.target === e.currentTarget) {
          // Tab from the rail goes straight into the open stretch's rows, at the selected one.
          const row = card.current?.querySelectorAll<HTMLElement>("[data-nav-bucket-row]")[Math.max(0, selectedRow)];
          if (row) {
            e.preventDefault();
            e.stopPropagation();
            row.focus();
            return;
          }
        }
        if ((e.target as HTMLElement).closest(OWN_KEYS)) {
          const row = (e.target as HTMLElement).closest<HTMLElement>("[data-nav-bucket-row]");
          if (row && (e.key === "ArrowDown" || e.key === "ArrowUp")) {
            const rows = [...(card.current?.querySelectorAll<HTMLElement>("[data-nav-bucket-row]") ?? [])];
            const at = rows.indexOf(row) + (e.key === "ArrowDown" ? 1 : -1);
            e.preventDefault();
            e.stopPropagation();
            rows[Math.max(0, Math.min(rows.length - 1, at))]?.focus();
            return;
          }
          if (e.key === "Escape") {
            e.preventDefault();
            e.stopPropagation();
            stopDrag();
            dismissPreview();
          }
          return;
        }
        const old = indexOf(preview?.id ?? active);
        let next: number | undefined;
        if (e.key === "ArrowDown" || e.key === "ArrowRight") next = Math.min(displaySlots.length - 1, Math.max(0, old + 1));
        if (e.key === "ArrowUp" || e.key === "ArrowLeft") next = Math.max(0, old - 1);
        if (e.key === "Home") next = 0;
        if (e.key === "End") next = displaySlots.length - 1;
        if (next !== undefined && displaySlots[next]) {
          e.preventDefault();
          e.stopPropagation();
          stopDrag();
          pick(displaySlots[next].id, "keyboard");
        } else if (e.key === "Enter" || e.key === " ") {
          e.preventDefault();
          e.stopPropagation();
          const targetSlot = previewSlot ?? shownSlots.find((s) => s.id === active) ?? shownSlots.at(-1);
          if (targetSlot?.kind === "tick") void jump(targetSlot.tick.id);
          else if (targetSlot?.kind === "bucket") void jump(targetSlot.midTick.id);
        } else if (e.key === "Escape") {
          e.preventDefault();
          e.stopPropagation();
          stopDrag();
          dismissPreview();
        }
      }}
    >
      {pending && (
        <span
          role="status"
          data-nav-loading
          className={cx("pointer-events-none absolute top-0 whitespace-nowrap rounded-nav-preview border border-line bg-surface px-2 py-1 text-sm text-ink shadow-nav-preview", isLeft ? "left-full" : "right-full")}
        >
          {t("chat-navrail.loading_target")}
        </span>
      )}
      <span className="sr-only" aria-live="polite" aria-atomic="true">
        {announcement}
        {announcement && previewTick?.pin ? ` ${t("chat-navrail.pinned_anchor")}: ${previewTick.pin.excerpt}` : ""}
        {announcement && previewMark ? ` ${stateWord(previewMark.state)}` : ""}
        {announcement && previewHighlightWords ? ` ${previewHighlightWords}` : ""}
      </span>

      {highlights && (
        <div
          data-nav-controls
          data-open={filterOpen || filter !== "all" ? "true" : undefined}
          className="nav-hl-controls pointer-events-auto relative"
        >
          <div className="nav-hl-ctl-row">
            <button
              type="button"
              data-nav-jump-prev
              className="nav-hl-ctl-btn"
              disabled={!hasAnyImportant}
              aria-label={t("chat-navrail.jump_prev_important")}
              title={t("chat-navrail.jump_prev_important")}
              onClick={() => jumpAdjacentImportant(-1, "pointer")}
            >
              <Icon name="arrowUp" size={10} />
            </button>
            <button
              type="button"
              data-nav-jump-next
              className="nav-hl-ctl-btn"
              disabled={!hasAnyImportant}
              aria-label={t("chat-navrail.jump_next_important")}
              title={t("chat-navrail.jump_next_important")}
              onClick={() => jumpAdjacentImportant(1, "pointer")}
            >
              <Icon name="arrowDown" size={10} />
            </button>
            <button
              type="button"
              data-nav-filter-btn
              data-active={filter !== "all" ? "true" : undefined}
              className="nav-hl-ctl-btn"
              aria-label={t("chat-navrail.filter_button")}
              title={t("chat-navrail.filter_button")}
              aria-haspopup="menu"
              aria-expanded={filterOpen}
              onClick={() => {
                setFilterOpen((o) => {
                  const next = !o;
                  if (next) dismissPreview();
                  return next;
                });
              }}
            >
              <Icon name="filter" size={10} />
            </button>
          </div>

          {activeFilterOption && !filterOpen && counts && (
            <button
              type="button"
              data-nav-filter-chip
              className="nav-hl-filter-chip"
              aria-label={t("chat-navrail.filter_clear")}
              onClick={() => setFilter("all")}
            >
              {activeFilterOption.mark && (
                <HighlightShapeGlyph shape={HIGHLIGHT_TIER_STYLE[activeFilterOption.mark].shape} size={8} />
              )}
              <span>
                {t("chat-navrail.filter_active_chip", {
                  label: t(`chat-navrail.${activeFilterOption.labelKey}`),
                  count: counts[activeFilterOption.id],
                })}
              </span>
              <Icon name="x" size={10} />
            </button>
          )}

          {filterOpen && counts && (
            <div role="menu" data-nav-filter-popover className="nav-hl-popover">
              {FILTER_OPTIONS.map((opt) => (
                <button
                  key={opt.id}
                  type="button"
                  role="menuitemradio"
                  aria-checked={filter === opt.id}
                  data-nav-filter-option={opt.id}
                  className="nav-hl-filter-item"
                  onClick={() => {
                    setFilter(opt.id);
                    setFilterOpen(false);
                    setTrackTop(0);
                  }}
                >
                  <span className="nav-hl-filter-item-left">
                    {opt.mark && (
                      <HighlightShapeGlyph
                        shape={HIGHLIGHT_TIER_STYLE[opt.mark].shape}
                        size={8}
                        className={opt.mark === "decision" ? "nav-hl-shape-decision" : `nav-hl-shape-${HIGHLIGHT_TIER_STYLE[opt.mark].tone}`}
                      />
                    )}
                    <span>{t(`chat-navrail.${opt.labelKey}`)}</span>
                  </span>
                  <span className="nav-hl-filter-count">{counts[opt.id]}</span>
                </button>
              ))}
            </div>
          )}
        </div>
      )}

      {highlights && overflowInfo && overflowInfo.aboveCount > 0 && overflowInfo.nearestAboveId && (
        <button
          type="button"
          data-nav-overflow="above"
          className="nav-hl-overflow pointer-events-auto mb-1"
          aria-label={t("chat-navrail.overflow_above", { count: overflowInfo.aboveCount })}
          title={t("chat-navrail.overflow_above", { count: overflowInfo.aboveCount })}
          onClick={() => {
            const targetId = overflowInfo.nearestAboveId!;
            const idx = displayPositions.get(targetId);
            if (idx !== undefined) reveal(idx);
            pick(targetId, "pointer");
            void jump(targetId);
          }}
        >
          <span aria-hidden>▲</span>
          <span>{overflowInfo.aboveCount}</span>
        </button>
      )}

      {shownSlots.length > 0 && (
        <div ref={track} data-nav-track className="nav-rail-track pointer-events-auto"
          style={{ height: plan.viewport, touchAction: touch ? "none" : undefined }}
          onScroll={(e) => setTrackTop(e.currentTarget.scrollTop)}
          onMouseMove={(e) => noteAim(e.clientX, e.clientY)}
          onWheel={(e) => {
            if (!e.deltaY && !e.deltaX) return;
            if (overflow) {
              wheelUntil.current = performance.now() + M.wheelHoldMs;
              e.stopPropagation(); // the track's native wheel scroll owns this gesture
            } else if (scroller) {
              const unit = e.deltaMode === 1 ? M.tickPitch : e.deltaMode === 2 ? railHeight : 1;
              scroller.scrollBy({ top: e.deltaY * unit, left: e.deltaX * unit });
            }
          }}
          onPointerDown={(e) => {
            if (e.button !== 0 || drag.current) return;
            e.preventDefault();
            const el = e.currentTarget;
            const rect = el.getBoundingClientRect();
            drag.current = {
              pointer: e.pointerId,
              slots: displaySlots,
              pitch: plan.pitch,
              top: rect.top,
              left: rect.left,
              right: rect.right,
              height: plan.viewport,
              y: e.clientY,
              cancelled: false,
            };
            suppressClick.current = true;
            el.setPointerCapture(e.pointerId);
            pickInDrag(drag.current, el);
            if (e.pointerType === "touch" || e.pointerType === "pen") armHold();
          }}
          onPointerMove={(e) => {
            if (drag.current?.pointer !== e.pointerId) return;
            drag.current.y = e.clientY;
            const outsideTrack = isLeft
              ? e.clientX < drag.current.left - 36 || e.clientX > drag.current.right + 72
              : e.clientX < drag.current.left - 72 || e.clientX > drag.current.right + 36;
            if (highlights && touch && outsideTrack) {
              if (!drag.current.cancelled) {
                drag.current.cancelled = true;
                dismissPreview();
              }
              return;
            }
            drag.current.cancelled = false;
            const before = selected.current?.id;
            pickInDrag(drag.current, e.currentTarget);
            if ((e.pointerType === "touch" || e.pointerType === "pen") && selected.current?.id !== before) armHold();
            if (!dragFrame.current && overflow) dragFrame.current = requestAnimationFrame(glideDrag);
          }}
          onPointerUp={(e) => {
            if (drag.current?.pointer !== e.pointerId) return;
            const wasCancelled = drag.current.cancelled;
            drag.current.y = e.clientY;
            if (!wasCancelled) pickInDrag(drag.current, e.currentTarget);
            const id = wasCancelled ? undefined : selected.current?.id;
            const slot = id ? drag.current.slots.find((s) => s.id === id) : undefined;
            const held = id !== undefined && drag.current.held === id;
            stopDrag();
            if (held) {
              pick(id, "hold");
              return;
            }
            if (slot?.kind === "tick") void jump(slot.tick.id);
            else if (slot?.kind === "bucket") void jump(slot.midTick.id);
            if (id && hovered.current) pick(id);
            else dismissPreview();
          }}
          onPointerCancel={() => { stopDrag(); suppressClick.current = false; dismissPreview(); }}
          onLostPointerCapture={() => { if (drag.current) { stopDrag(); dismissPreview(); } }}
        >
          <div style={{ height: plan.content, paddingTop: plan.start * plan.pitch }}>
            {shownSlots.map((slot, k) => {
              const i = plan.start + k;
              if (slot.kind === "bucket") {
                const isPreview = i === focusedIndex;
                return (
                  <button
                    key={slot.id}
                    type="button"
                    data-tick={i}
                    data-bucket={slot.id}
                    data-preview={isPreview ? "true" : undefined}
                    tabIndex={-1}
                    aria-label={t("chat-navrail.bucket_range", { start: slot.startOrdinal, end: slot.endOrdinal, count: slot.count })}
                    aria-describedby={slot.id === previewSlot?.id ? previewId : undefined}
                    className={cx("nav-hl-bucket-btn relative flex w-full items-center", !isLeft && "flex-row-reverse", slot.id === focusTarget && "rounded-control group-focus-visible/nav:outline group-focus-visible/nav:-outline-offset-1 group-focus-visible/nav:outline-accent")}
                    style={isLeft ? { height: plan.pitch, paddingLeft: M.tickInset + 3 } : { height: plan.pitch, paddingRight: M.tickInset + 3 }}
                    onMouseEnter={() => hoverPick(slot.id)}
                    onClick={(e) => {
                      if (suppressClick.current && e.detail > 0) { suppressClick.current = false; return; }
                      void jump(slot.midTick.id);
                    }}
                  >
                    <span aria-hidden className="nav-hl-bucket-dot" />
                  </button>
                );
              }

              const base = slot.tick;
              const tick = withInputPreview(base, previewAt?.(positions.get(base.id) ?? -1)?.excerpt);
              const isCurrent = tick.id === active;
              const isPreview = i === focusedIndex;
              const emphasized = isCurrent || tick.id === pending;
              const q = markOf(tick);
              const isPinned = Boolean(tick.pin);
              const baseLabel = t("chat-navrail.jump", { index: tick.ordinal ?? i + 1, preview: accessibleLabelOf(tick) || tick.answerExcerpt || "" });
              const qLabel = q ? t(q.follows ? "chat-navrail.jump_follow_state" : "chat-navrail.jump_state", { label: baseLabel, state: stateWord(q.state) }) : baseLabel;
              const pinLabel = tick.pin ? `${qLabel}. ${t("chat-navrail.pinned_anchor")}: ${tick.pin.excerpt}` : qLabel;

              if (!highlights) {
                const mark = navRailMark(i, displaySlots.length, currentIndex < 0 ? null : currentIndex, focusedIndex < 0 ? null : focusedIndex);
                const stateTone = q && !emphasized && !isPreview ? STATE_TICK[q.state] : "";
                const tickWidth = q?.follows ? mark.width * M.followWidth : mark.width;
                return (
                  <button
                    key={tick.id}
                    type="button"
                    data-tick={i}
                    tabIndex={-1}
                    aria-label={pinLabel}
                    data-question-state={q?.state}
                    data-question-follow={q?.follows ? "" : undefined}
                    data-nav-pinned={isPinned ? "true" : undefined}
                    aria-current={isCurrent ? "true" : undefined}
                    aria-describedby={tick.id === previewTick?.id ? previewId : undefined}
                    className={cx("relative flex w-full items-center", !isLeft && "flex-row-reverse", tick.id === focusTarget && "rounded-control group-focus-visible/nav:outline group-focus-visible/nav:-outline-offset-1 group-focus-visible/nav:outline-accent")}
                    style={isLeft ? { height: plan.pitch, paddingLeft: M.tickInset } : { height: plan.pitch, paddingRight: M.tickInset }}
                    onMouseEnter={() => hoverPick(tick.id)}
                    onClick={(e) => {
                      if (suppressClick.current && e.detail > 0) { suppressClick.current = false; return; }
                      void jump(tick.id);
                    }}
                  >
                    <span
                      aria-hidden
                      data-nav-mark={mark.state}
                      className={cx(
                        "shrink-0 rounded-full transition-[width,height,background-color,opacity] duration-150 motion-reduce:transition-none",
                        isPinned ? "bg-accent" : (stateTone || (emphasized ? "bg-ink" : isPreview ? "bg-ink-2" : "bg-ink-3")),
                      )}
                      style={{
                        // a follow-up's tick is shorter, under the question it follows; pinned ticks stay clearly legible
                        width: isPinned ? Math.max(tickWidth, 14) : tickWidth,
                        height: isPinned ? Math.max(mark.height, 2) : mark.height,
                        opacity: isPinned || emphasized || isPreview ? 1 : q?.state === "pending" ? mark.opacity * M.pendingOpacity : q?.state === "running" || q?.state === "unread" ? Math.max(mark.opacity, M.stateOpacity) : mark.opacity,
                      }}
                    />
                    {isPinned && (
                      <span aria-hidden data-nav-pin-mark className="nav-pin-edge-mark">
                        <Icon name="pin" size={7} stroke={2.2} className="fill-current" />
                      </span>
                    )}
                    {!isPinned && q?.state === "unread" && <span aria-hidden data-question-dot className={cx("absolute top-1/2 -translate-y-1/2 rounded-full bg-red", isLeft ? "left-0" : "right-0")} style={{ width: M.dotSize, height: M.dotSize }} />}
                  </button>
                );
              }

              const geom = navRailHighlightGeometry(i, displaySlots.length, currentIndex < 0 ? null : currentIndex, focusedIndex < 0 ? null : focusedIndex, tick, Boolean(q?.follows));
              const spec = geom.primary ? HIGHLIGHT_TIER_STYLE[geom.primary] : null;
              const hlWords = highlightSummaryWords(tick);
              const ariaLabel = hlWords ? `${pinLabel}. ${hlWords}` : pinLabel;
              const stateTone = !spec && !isPinned && q && !emphasized && !isPreview ? STATE_TICK[q.state] : "";
              const barTone = spec
                ? `nav-hl-tone-${spec.tone}`
                : isPinned
                  ? "nav-hl-tone-accent"
                  : stateTone || (emphasized ? "bg-ink" : isPreview ? "bg-ink-2" : "bg-ink-3");
              const barWidth = !spec && isPinned ? Math.max(geom.width, 14) : geom.width;
              const barHeight = !spec && isPinned ? Math.max(geom.height, 2) : geom.height;
              const barOpacity = !spec && !isPinned && !emphasized && !isPreview
                ? q?.state === "pending" ? geom.opacity * M.pendingOpacity : q?.state === "running" || q?.state === "unread" ? Math.max(geom.opacity, M.stateOpacity) : geom.opacity
                : isPinned ? 1 : geom.opacity;
              return (
                <button
                  key={tick.id}
                  type="button"
                  data-tick={i}
                  tabIndex={-1}
                  aria-label={ariaLabel}
                  data-question-state={q?.state}
                  data-question-follow={q?.follows ? "" : undefined}
                  data-nav-pinned={isPinned ? "true" : undefined}
                  data-highlight-primary={geom.primary ?? undefined}
                  data-highlight-origin={tick.origin ?? undefined}
                  aria-current={isCurrent ? "true" : undefined}
                  aria-describedby={tick.id === previewTick?.id ? previewId : undefined}
                  className={cx("relative flex w-full items-center", !isLeft && "flex-row-reverse", tick.id === focusTarget && "rounded-control group-focus-visible/nav:outline group-focus-visible/nav:-outline-offset-1 group-focus-visible/nav:outline-accent")}
                  style={isLeft ? { height: plan.pitch, paddingLeft: M.tickInset + 3 } : { height: plan.pitch, paddingRight: M.tickInset + 3 }}
                  onMouseEnter={() => hoverPick(tick.id)}
                  onClick={(e) => {
                    if (suppressClick.current && e.detail > 0) { suppressClick.current = false; return; }
                    void jump(tick.id);
                  }}
                >
                  {geom.showActiveBar && <span aria-hidden data-nav-active-bar className="nav-hl-active-bar" />}
                  {spec ? (
                    <span
                      aria-hidden
                      data-nav-shape={spec.shape}
                      className={cx("nav-hl-shape", `nav-hl-shape-${spec.tone}`)}
                    >
                      <HighlightShapeGlyph shape={spec.shape} size={5} />
                    </span>
                  ) : isPinned && (
                    <span aria-hidden data-nav-pin-mark className="nav-hl-shape nav-hl-shape-accent">
                      <Icon name="pin" size={6} stroke={2.2} className="fill-current" />
                    </span>
                  )}
                  <span
                    aria-hidden
                    data-nav-mark={geom.state}
                    data-nav-dashed={geom.dashed ? "true" : undefined}
                    className={cx("nav-hl-bar", barTone, geom.dashed && "nav-hl-bar-dashed")}
                    style={{
                      width: barWidth,
                      height: barHeight,
                      opacity: barOpacity,
                    }}
                  />
                  {spec && isPinned && <span aria-hidden data-nav-pin-overlay className="nav-pin-overlay-dot" />}
                  {geom.starOverlay && <span aria-hidden data-nav-star-overlay className="nav-hl-star-dot" />}
                  {!spec && !isPinned && q?.state === "unread" && <span aria-hidden data-question-dot className={cx("absolute top-1/2 -translate-y-1/2 rounded-full bg-red", isLeft ? "left-0" : "right-0")} style={{ width: M.dotSize, height: M.dotSize }} />}
                </button>
              );
            })}
          </div>
        </div>
      )}

      {highlights && overflowInfo && overflowInfo.belowCount > 0 && overflowInfo.nearestBelowId && (
        <button
          type="button"
          data-nav-overflow="below"
          className="nav-hl-overflow pointer-events-auto mt-1"
          aria-label={t("chat-navrail.overflow_below", { count: overflowInfo.belowCount })}
          title={t("chat-navrail.overflow_below", { count: overflowInfo.belowCount })}
          onClick={() => {
            const targetId = overflowInfo.nearestBelowId!;
            const idx = displayPositions.get(targetId);
            if (idx !== undefined) reveal(idx);
            pick(targetId, "pointer");
            void jump(targetId);
          }}
        >
          <span aria-hidden>▼</span>
          <span>{overflowInfo.belowCount}</span>
        </button>
      )}

      {highlights && slotResult.compressible && filter === "all" && (
        <button
          type="button"
          data-nav-lod-toggle
          className="nav-hl-lod pointer-events-auto"
          aria-label={t(forceAllLod ? "chat-navrail.lod_switch_compressed" : "chat-navrail.lod_switch_all")}
          title={t(forceAllLod ? "chat-navrail.lod_switch_compressed" : "chat-navrail.lod_switch_all")}
          onClick={() => {
            setForceAllLod((v) => !v);
            setTrackTop(0);
          }}
        >
          {t(forceAllLod ? "chat-navrail.lod_all" : "chat-navrail.lod_compressed")}
        </button>
      )}

      {!filterOpen && previewTick && (
        <div
          ref={card}
          id={previewId}
          data-nav-preview
          data-nav-rail-preview
          className="pointer-events-auto absolute z-20"
          // The card opens toward the transcript; padding connects its hit box to the rail without a timer or an
          // unhoverable gap.
          style={isLeft ? { left: M.width, width: previewWidth, paddingLeft: M.previewGap } : { right: M.width, width: previewWidth, paddingRight: M.previewGap }}
          onMouseEnter={() => clearTimeout(aim.current.timer)}
        >
          <div data-nav-preview-surface className="overflow-hidden rounded-nav-preview border border-line bg-surface shadow-nav-preview" style={{ maxHeight: railHeight, padding: M.previewPadding }}>
            {highlights && previewTick.origin && (
              <div data-nav-preview-origin className="nav-hl-origin">
                <span>{highlightOriginLabel(previewTick.origin) ?? previewTick.origin}</span>
              </div>
            )}
            {previewTick.pin && (
              <div data-nav-preview-pin className="nav-preview-pin">
                <span data-nav-preview-pin-badge className="nav-preview-pin-badge">
                  <Icon name="pin" size={11} className="shrink-0 fill-current" />
                  <span>
                    {previewTick.pin.count > 1
                      ? t("chat-navrail.pinned_anchor_count", { count: previewTick.pin.count })
                      : t("chat-navrail.pinned_anchor")}
                  </span>
                </span>
                <p data-nav-preview-pin-excerpt className="nav-preview-pin-excerpt">
                  {previewTick.pin.excerpt}
                </p>
              </div>
            )}
            {isCommentOnly ? (
              <>
                <div className="nav-preview-comment-head">
                  <span data-nav-preview-comment-badge className="nav-preview-comment-badge">
                    <Icon name="chat" size={11} className="shrink-0" />
                    <span>{t("chat-navrail.comment_count", { count: previewComments.length })}</span>
                  </span>
                  {previewMark && <p data-nav-preview-state className="max-w-1/2 shrink-0 truncate text-xs text-ink-3">{previewMark.follows ? t("chat-navrail.follow_state", { state: stateWord(previewMark.state) }) : stateWord(previewMark.state)}</p>}
                  {previewStar && (
                    <button
                      type="button"
                      data-nav-preview-star
                      aria-pressed={previewStar.starred}
                      aria-busy={previewStar.pending || undefined}
                      aria-label={t(previewStar.starred ? "chat-navrail.unstar_turn" : "chat-navrail.star_turn")}
                      title={t(previewStar.starred ? "chat-navrail.unstar_turn" : "chat-navrail.star_turn")}
                      disabled={previewStar.pending || previewStar.disabled}
                      className="nav-hl-star-btn ml-auto"
                      onClick={(e) => {
                        e.stopPropagation();
                        previewStar.toggle();
                      }}
                    >
                      <Icon name="star" size={13} className={previewStar.starred ? "fill-current" : undefined} />
                    </button>
                  )}
                </div>
                {previewComments.length === 1 ? (
                  <p data-nav-preview-title className="nav-preview-comment-primary">{previewComments[0]}</p>
                ) : (
                  <div data-nav-preview-comments className="nav-preview-comments nav-preview-comments-solo">
                    <div className="nav-preview-comment-list">
                      {previewComments.slice(0, 2).map((note, idx) => (
                        <div key={idx} data-nav-preview-comment-item className="nav-preview-comment-item">
                          <span aria-hidden className="nav-preview-comment-index">{idx + 1}</span>
                          <p data-nav-preview-title={idx === 0 ? "" : undefined} className={cx("nav-preview-comment-text nav-preview-comment-clamp-1", idx === 0 && "nav-preview-comment-text-lead")}>{note}</p>
                        </div>
                      ))}
                    </div>
                    {previewComments.length > 2 && (
                      <p data-nav-preview-comment-more className="nav-preview-comment-more">{t("chat-navrail.comment_more", { count: previewComments.length - 2 })}</p>
                    )}
                  </div>
                )}
              </>
            ) : (
              <>
                {(previewTitle || previewMark || previewStar) && (
                  <div className="flex items-center gap-2">
                    {previewTitle && <p data-nav-preview-title className="min-w-0 flex-1 truncate text-sm font-semibold text-ink">{previewTitle}</p>}
                    {previewMark && <p data-nav-preview-state className="max-w-1/2 shrink-0 truncate text-xs text-ink-3">{previewMark.follows ? t("chat-navrail.follow_state", { state: stateWord(previewMark.state) }) : stateWord(previewMark.state)}</p>}
                    {previewStar && (
                      <button
                        type="button"
                        data-nav-preview-star
                        aria-pressed={previewStar.starred}
                        aria-busy={previewStar.pending || undefined}
                        aria-label={t(previewStar.starred ? "chat-navrail.unstar_turn" : "chat-navrail.star_turn")}
                        title={t(previewStar.starred ? "chat-navrail.unstar_turn" : "chat-navrail.star_turn")}
                        disabled={previewStar.pending || previewStar.disabled}
                        className={cx("nav-hl-star-btn shrink-0", !previewTitle && !previewMark && "ml-auto")}
                        onClick={(e) => {
                          e.stopPropagation();
                          previewStar.toggle();
                        }}
                      >
                        <Icon name="star" size={13} className={previewStar.starred ? "fill-current" : undefined} />
                      </button>
                    )}
                  </div>
                )}
                {hasPreviewComments && (
                  <div data-nav-preview-comments className="nav-preview-comments">
                    <div className="nav-preview-comment-head">
                      <span data-nav-preview-comment-badge className="nav-preview-comment-badge">
                        <Icon name="chat" size={11} className="shrink-0" />
                        <span>{t("chat-navrail.comment_count", { count: previewComments.length })}</span>
                      </span>
                      {previewComments.length > 2 && (
                        <span data-nav-preview-comment-more className="nav-preview-comment-more">{t("chat-navrail.comment_more", { count: previewComments.length - 2 })}</span>
                      )}
                    </div>
                    {previewComments.length === 1 ? (
                      <p data-nav-preview-comment-item className="nav-preview-comment-text nav-preview-comment-clamp-2">{previewComments[0]}</p>
                    ) : (
                      <div className="nav-preview-comment-list">
                        {previewComments.slice(0, 2).map((note, idx) => (
                          <div key={idx} data-nav-preview-comment-item className="nav-preview-comment-item">
                            <span aria-hidden className="nav-preview-comment-index">{idx + 1}</span>
                            <p className="nav-preview-comment-text nav-preview-comment-clamp-1">{note}</p>
                          </div>
                        ))}
                      </div>
                    )}
                  </div>
                )}
              </>
            )}
            {highlights && <HighlightMarkPills marks={previewTick.marks} max={3} />}
            {previewTick.answerExcerpt && <p data-nav-preview-excerpt className={cx("line-clamp-3 break-words text-sm leading-relaxed text-ink-2", Boolean(previewTitle || hasPreviewComments || previewMark || (highlights && previewTick.marks?.length)) && "mt-2")}>{previewTick.answerExcerpt}</p>}
            {previewRead?.loading && <p data-nav-preview-loading role="status" className="mt-2 text-sm text-ink-3">{t("chat-navrail.loading_preview")}</p>}
          </div>
        </div>
      )}

      {highlights && !filterOpen && previewBucket && (
        <div
          ref={card}
          id={previewId}
          data-nav-preview
          data-nav-rail-preview
          data-nav-bucket-preview
          className="pointer-events-auto absolute z-20"
          style={isLeft ? { left: M.width, width: previewWidth, paddingLeft: M.previewGap } : { right: M.width, width: previewWidth, paddingRight: M.previewGap }}
          onMouseEnter={() => clearTimeout(aim.current.timer)}
        >
          <div data-nav-preview-surface className="overflow-hidden rounded-nav-preview border border-line bg-surface shadow-nav-preview" style={{ maxHeight: railHeight, padding: M.previewPadding }}>
            <p data-nav-preview-title className="text-sm font-semibold text-ink">
              {t("chat-navrail.bucket_range", { start: previewBucket.startOrdinal, end: previewBucket.endOrdinal, count: previewBucket.count })}
            </p>
            <div data-nav-bucket-rows className="-mx-2 mt-2 flex flex-col">
              {bucketRows.map((row, i) => {
                const ordinal = row.tick.ordinal ?? row.at + 1;
                const aside = row.attachments ? t("chat-navrail.attachments", { count: row.attachments }) : "";
                const quiet = !row.words && !aside && !row.read?.loading && !row.read?.failed && (!row.read || row.read.settled);
                return (
                  <button
                    key={row.tick.id}
                    type="button"
                    data-nav-bucket-row={i}
                    data-selected={i === selectedRow ? "true" : undefined}
                    data-nav-bucket-target={i === bucketTarget ? "true" : undefined}
                    aria-label={[t("chat-navrail.bucket_turn", { index: ordinal }), row.words || aside || (quiet ? t("chat-navrail.bucket_no_words") : "")].filter(Boolean).join(": ")}
                    aria-description={i === bucketTarget ? t("chat-navrail.bucket_dot_opens") : undefined}
                    className={cx("flex w-full items-baseline gap-2 rounded-control px-2 py-1.5 text-left", i === selectedRow && "bg-hover")}
                    onMouseEnter={() => setBucketRow({ bucket: previewBucket.id, row: i })}
                    onFocus={() => setBucketRow({ bucket: previewBucket.id, row: i })}
                    onClick={() => {
                      if (selected.current?.origin === "hold") dismissPreview();
                      void jump(row.tick.id);
                    }}
                  >
                    <span aria-hidden className="shrink-0 text-right text-xs text-ink-3 tabular-nums" style={{ minWidth: `${String(previewBucket.endOrdinal).length}ch` }}>{ordinal}</span>
                    {row.words
                      ? <span aria-hidden className="line-clamp-2 min-w-0 flex-1 break-words text-sm text-ink">{row.words}</span>
                      : aside || quiet
                        ? <span aria-hidden className="min-w-0 flex-1 truncate text-sm text-ink-3">{aside || t("chat-navrail.bucket_no_words")}</span>
                        : row.read?.loading
                          ? <span aria-hidden data-nav-bucket-skeleton className="h-2.5 w-3/4 self-center animate-pulse busy-motion rounded-full bg-field" />
                          : <span aria-hidden className="min-w-0 flex-1 text-sm text-ink-3">…</span>}
                  </button>
                );
              })}
            </div>
            <div className="nav-hl-bucket-actions">
              <span className="flex min-w-0 items-center gap-2 text-xs text-ink-3">
                {bucketLoading && <span role="status" className="sr-only">{t("chat-navrail.loading_preview")}</span>}
                {bucketFailed && (
                  <>
                    <span role="status" className="min-w-0 truncate">{t("chat-navrail.bucket_failed")}</span>
                    <button
                      type="button"
                      data-nav-bucket-retry
                      className="nav-hl-bucket-expand shrink-0"
                      onClick={retry}
                    >
                      {t("chat-navrail.bucket_retry")}
                    </button>
                  </>
                )}
              </span>
              <button
                type="button"
                data-nav-bucket-expand
                className="nav-hl-bucket-expand"
                onClick={() => {
                  const key = bucketRunKey(previewBucket.id);
                  setExpandedBuckets((prev) => {
                    const next = new Set(prev);
                    next.add(key);
                    return next;
                  });
                  dismissPreview();
                }}
              >
                {t("chat-navrail.bucket_expand")}
              </button>
            </div>
          </div>
        </div>
      )}
    </nav>
  );
}
