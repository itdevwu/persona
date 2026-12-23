import { useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { api } from "../../lib/api";
import { isMainFirstScreenPending, whenFirstMessages } from "../../lib/first-screen-gate";
import { ownerHeaders, useChosenManager, useShownManager } from "../../lib/manager-choice";
import { mainRuntimeSummary, type MainExecution } from "../../lib/main-runtime";
import { useStore } from "../../lib/store";
import { placeMenu } from "../../ui/overlay";

const TIP_MAX_W = 240;
const TIP_EDGE = 8;

function computeTipPlace(anchor: HTMLElement, tip: HTMLElement, inline?: boolean): { left: number; top: number } {
  const rect = anchor.getBoundingClientRect();
  const screenW = window.innerWidth;
  const screenH = window.innerHeight;
  const tipW = tip.offsetWidth || tip.getBoundingClientRect().width;
  const tipH = tip.offsetHeight || tip.getBoundingClientRect().height;
  const maxW = Math.max(0, screenW - TIP_EDGE * 2);
  const { left, top } = placeMenu(rect, tipH, {
    width: Math.min(tipW || TIP_MAX_W, maxW),
    align: inline ? "left" : "right",
    side: "bottom",
    screenW,
    screenH,
    gap: 4,
  });
  const maxLeft = Math.max(TIP_EDGE, screenW - tipW - TIP_EDGE);
  return { left: Math.max(TIP_EDGE, Math.min(left, maxLeft)), top };
}

function useMainExecution(main: string | undefined, machine: string | undefined): MainExecution | undefined {
  const manager = useShownManager();
  const chosen = useChosenManager();
  const conn = useStore((s) => s.conn);
  const [data, setData] = useState<{ manager: string; report: MainExecution }>();
  useEffect(() => {
    if (!main) return;
    const controller = new AbortController();
    let timer: ReturnType<typeof setTimeout> | undefined;
    let pending = false;
    const load = async () => {
      if (document.visibilityState === "hidden" || pending) return;
      if (timer) clearTimeout(timer);
      pending = true;
      try {
        const report = await api<MainExecution>("/assistant?view=main-runtime", {
          headers: ownerHeaders(chosen ?? undefined), signal: controller.signal,
        });
        if (!controller.signal.aborted) {
          setData(report.session_id === main && report.state ? { manager, report } : undefined);
        }
      } catch {
        if (!controller.signal.aborted) setData(undefined);
      } finally {
        pending = false;
        if (!controller.signal.aborted) timer = setTimeout(load, 15_000);
      }
    };
    const visible = () => {
      if (isMainFirstScreenPending()) return;
      if (document.visibilityState === "visible") void load();
    };
    const cancel = whenFirstMessages(() => { void load(); });
    document.addEventListener("visibilitychange", visible);
    return () => {
      cancel();
      controller.abort();
      if (timer) clearTimeout(timer);
      document.removeEventListener("visibilitychange", visible);
    };
  }, [main, machine, manager, chosen, conn]);
  if (data?.manager !== manager || data.report.session_id !== main ||
      (machine && data.report.machine_id && data.report.machine_id !== machine)) return undefined;
  return data.report;
}

/** Shared accessible runtime pill used by both main and direction chats. */
export function RuntimeStatusPill({ summary, inline }: { summary: string; inline?: boolean }) {
  const [expanded, setExpanded] = useState(false);
  const [hovered, setHovered] = useState(false);
  const [focused, setFocused] = useState(false);
  const [dismissed, setDismissed] = useState(false);
  const [place, setPlace] = useState<{ left: number; top: number } | null>(null);
  const btnRef = useRef<HTMLButtonElement>(null);
  const tipRef = useRef<HTMLDivElement>(null);
  const pointerDown = useRef(false);
  const tipId = useId();
  const tipOpen = !dismissed && (expanded || hovered || focused);

  useLayoutEffect(() => {
    if (!tipOpen || !btnRef.current || !tipRef.current) return;
    const anchor = btnRef.current;
    const row = anchor.closest<HTMLElement>("[data-chat-title-row]");
    const update = () => {
      if (!btnRef.current || !tipRef.current) return;
      const next = computeTipPlace(btnRef.current, tipRef.current, inline);
      setPlace((prev) => (prev && prev.left === next.left && prev.top === next.top ? prev : next));
    };
    update();
    window.addEventListener("resize", update);
    window.addEventListener("scroll", update, true);
    let ro: ResizeObserver | undefined;
    if (typeof ResizeObserver !== "undefined") {
      ro = new ResizeObserver(update);
      ro.observe(anchor);
      if (row && row !== anchor) ro.observe(row);
    }
    let mo: MutationObserver | undefined;
    if (row && typeof MutationObserver !== "undefined") {
      mo = new MutationObserver(update);
      mo.observe(row, { childList: true, characterData: true, subtree: true });
    }
    return () => {
      window.removeEventListener("resize", update);
      window.removeEventListener("scroll", update, true);
      ro?.disconnect();
      mo?.disconnect();
    };
  }, [tipOpen, inline, summary]);

  useEffect(() => {
    if (!tipOpen) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        setExpanded(false);
        setDismissed(true);
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [tipOpen]);

  useEffect(() => {
    if (!expanded) return;
    const onOutside = (e: PointerEvent) => {
      const target = e.target as Node | null;
      if (!target || btnRef.current?.contains(target) || tipRef.current?.contains(target)) return;
      setExpanded(false);
    };
    window.addEventListener("pointerdown", onOutside, true);
    return () => window.removeEventListener("pointerdown", onOutside, true);
  }, [expanded]);

  const toggleExpanded = () => {
    pointerDown.current = false;
    const next = !expanded;
    setExpanded(next);
    setDismissed(!next);
  };

  const content = (
    <>
      <button
        ref={btnRef}
        type="button"
        data-main-runtime
        className={inline
          ? "touch-hit inline-flex min-w-0 max-w-full items-center rounded-full bg-field px-2 py-0.5 text-label font-medium text-ink-2 transition-colors hover:bg-hover hover:text-ink focus-visible:outline focus-visible:outline-accent @max-[460px]:px-1.5"
          : "min-w-0 max-w-full rounded-control px-2 py-1 text-xs text-ink-2 hover:bg-hover focus-visible:outline focus-visible:outline-accent"}
        aria-label={summary}
        aria-expanded={expanded}
        aria-describedby={tipOpen ? tipId : undefined}
        onPointerDown={() => { pointerDown.current = true; }}
        onPointerEnter={(e) => {
          if (e.pointerType !== "touch") {
            setHovered(true);
            setDismissed(false);
          }
        }}
        onPointerLeave={() => {
          setHovered(false);
        }}
        onFocus={() => {
          if (pointerDown.current) {
            pointerDown.current = false;
            return;
          }
          setFocused(true);
          setDismissed(false);
        }}
        onBlur={() => {
          pointerDown.current = false;
          setExpanded(false);
          setFocused(false);
          setDismissed(false);
        }}
        onClick={toggleExpanded}
        onKeyDown={(e) => {
          if (e.key === "Escape") {
            e.preventDefault();
            setExpanded(false);
            setDismissed(true);
          }
        }}
      >
        <span className="block truncate">{summary}</span>
      </button>
      {tipOpen && createPortal(
        <div
          ref={tipRef}
          id={tipId}
          role="tooltip"
          data-main-runtime-tooltip
          style={{ left: place?.left ?? -9999, top: place?.top ?? -9999, maxWidth: "min(15rem, calc(100vw - 16px))" }}
          className="pointer-events-none fixed z-[75] w-max rounded-control border border-tooltip-border bg-tooltip-bg px-2 py-1 text-start text-xs font-normal text-tooltip-fg shadow-overlay [overflow-wrap:anywhere]"
        >
          {summary}
        </div>,
        document.body,
      )}
    </>
  );
  if (inline) {
    return (
      <span
        role="status"
        aria-live="polite"
        className="ml-1.5 inline-flex min-w-12 max-w-44 shrink-[2] items-center @max-[460px]:max-w-24"
      >
        {content}
      </span>
    );
  }
  return (
    <div role="status" aria-live="polite" className="flex shrink-0 justify-end px-3 pb-1 sm:px-4">
      {content}
    </div>
  );
}

/** Compact runtime badge for the main chat; inline mode merges into the conversation header title row. */
export function MainRuntimeBadge({ sid, starting, inline }: { sid?: string; starting?: boolean; inline?: boolean }) {
  const assistant = useStore((s) => s.assistant);
  const main = assistant?.main;
  const machine = assistant?.main_machine_id;
  const show = !sid || sid === main;
  const report = useMainExecution(show ? main : undefined, machine);
  if (!show || (!assistant && !starting)) return null;
  const summary = mainRuntimeSummary(main, report, starting);
  // nothing known about where the main chat runs: no line at all (not "not reported")
  if (!summary) return null;
  return <RuntimeStatusPill summary={summary} inline={inline} />;
}
