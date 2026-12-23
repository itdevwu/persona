import { useLayoutEffect, useMemo, useReducer } from "react";
import type { NavRailTick } from "../../lib/nav-rail";
import type { UserInputIndex, UserInputPosition } from "../../lib/user-input-index";
import { readInputPreviews } from "./input-navigation";

const NEIGHBORS = 4;

/** A rail owns one cache per history. Only missing positions near an explicitly previewed tick, or the few rows a merged
 *  stretch's card shows, are requested. */
export function useInputPreviews(mid: string, sid: string, scope: string, index: UserInputIndex | null,
  ticks: NavRailTick[], historyChanged: () => void, highlights = false) {
  const history = index?.history;
  const cache = useMemo(() => ({
    resolved: new Map<string, UserInputPosition | undefined>(),
    pending: new Set<string>(),
    failed: new Set<string>(),
    requests: new Set<AbortController>(),
    unavailable: false,
  }), [scope, history]);
  const [, changed] = useReducer((n: number) => n + 1, 0);
  useLayoutEffect(() => () => {
    for (const request of cache.requests) request.abort();
    cache.requests.clear();
    cache.pending.clear();
  }, [cache]);

  const read = async (positions: UserInputPosition[]) => {
    if (!index || !positions.length) return;
    const request = new AbortController();
    cache.requests.add(request);
    for (const { id } of positions) {
      cache.pending.add(id);
      cache.failed.delete(id);
    }
    changed();
    try {
      const results = await readInputPreviews(mid, sid, positions, index.history, request.signal, highlights);
      if (request.signal.aborted || cache.unavailable) return;
      if (results === "unsupported" || results === "stale") {
        cache.unavailable = true;
        if (results === "stale") historyChanged();
      } else {
        // Omitted positions also settle, so moving over them again costs no read.
        for (const { id } of positions) cache.resolved.set(id, undefined);
        for (const input of results) cache.resolved.set(input.id, input);
      }
    } catch {
      if (!request.signal.aborted) for (const { id } of positions) cache.failed.add(id);
    } finally {
      if (!request.signal.aborted) {
        cache.requests.delete(request);
        for (const { id } of positions) cache.pending.delete(id);
        changed();
      }
    }
  };
  const wanted = (at: number) => {
    const input = index?.inputs[at];
    return input && ticks[at]?.loadPreview && !cache.resolved.has(input.id) && !cache.pending.has(input.id) ? input : undefined;
  };

  const loadPreview = async (at: number) => {
    const target = index?.inputs[at];
    if (!index || !target || !ticks[at]?.loadPreview || cache.unavailable || cache.resolved.has(target.id) || cache.pending.has(target.id)) return;
    const start = Math.max(0, at - NEIGHBORS);
    const positions = index.inputs.slice(start, at + NEIGHBORS + 1).filter(({ id }, i) =>
      ticks[start + i].loadPreview && !cache.resolved.has(id) && !cache.pending.has(id));
    await read(positions);
  };
  /** Exactly these positions in one read, no neighbours: a merged stretch's few rows. A failed one is asked again. */
  const loadPreviews = async (ats: readonly number[]) => {
    if (cache.unavailable) return;
    await read(ats.flatMap((at) => wanted(at) ?? []));
  };
  return {
    loadPreview,
    loadPreviews,
    previewAt: (at: number) => {
      const id = index?.inputs[at]?.id;
      if (!id || !ticks[at].loadPreview) return;
      return {
        excerpt: cache.resolved.get(id),
        loading: !cache.unavailable && !cache.resolved.has(id) && !cache.failed.has(id),
        failed: cache.failed.has(id),
        settled: cache.resolved.has(id),
      };
    },
  };
}
