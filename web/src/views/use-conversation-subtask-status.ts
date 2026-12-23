// React hook wiring the sidebar to the unified per-conversation subtask status rollup.
// Reads only existing in-memory stores (directionTree, store.todos/sessions/interactions/answered, feed.plans/trays)
// with zero per-row requests or polling, and stabilizes entry references to preserve SessionRow memoization.
import { useMemo, useRef } from "react";
import {
  computeConversationSubtaskStatuses,
  stabilizeSubtaskStatuses,
  type ConversationSubtaskStatus,
} from "../lib/conversation-subtask-status";
import type { Direction, DirectionTree } from "../lib/direction-tree";
import { useFeed } from "../lib/feed";
import { taskSessionLookup, useStore } from "../lib/store";
import { answeredLookup } from "./assistant/answered-lookup";

const EMPTY_RECORD = {};
const EMPTY_LIST: never[] = [];

export function useConversationSubtaskStatuses(opts: {
  directionTree: DirectionTree | null | undefined;
  conversationNodes: readonly Direction[];
  knownConversationIds: ReadonlySet<string>;
  mainId?: string;
  backgroundSupervisor?: string;
  manager?: string;
}): ReadonlyMap<string, ConversationSubtaskStatus> {
  const { directionTree, conversationNodes, knownConversationIds, mainId, backgroundSupervisor, manager } = opts;
  const todos = useStore((s) => s.todos);
  const plans = useFeed((s) => s.plans);
  const trays = useFeed((s) => s.trays);
  const deferred = useFeed((s) => s.later);

  const hasWorkSources = todos.length > 0 ||
    Boolean(directionTree?.directions.length) ||
    conversationNodes.length > 0;

  // Avoid subscribing to unrelated agent session pushes when no todos or direction tree exist.
  const sessions = useStore((s) => (hasWorkSources ? s.sessions : EMPTY_RECORD));
  const sessionSummaries = useStore((s) => (hasWorkSources ? s.sessionSummaries : EMPTY_LIST));
  const taskRows = useStore((s) => (hasWorkSources ? s.taskRows : EMPTY_RECORD));
  const interactions = useStore((s) => (hasWorkSources ? s.interactions : EMPTY_LIST));
  const answered = useStore((s) => (hasWorkSources ? s.answered : EMPTY_RECORD));

  const lookup = useMemo(
    () => (hasWorkSources
      ? answeredLookup(taskSessionLookup({ sessions, sessionSummaries, taskRows }), interactions, answered)
      : undefined),
    [hasWorkSources, sessions, sessionSummaries, taskRows, interactions, answered],
  );

  const prevRef = useRef<Map<string, ConversationSubtaskStatus>>(new Map());

  return useMemo(() => {
    const computed = computeConversationSubtaskStatuses({
      directionTree,
      conversationNodes,
      todos,
      interactions,
      plans,
      trays,
      deferred,
      lookup,
      knownConversationIds,
      mainId,
      backgroundSupervisor,
      manager,
    });
    const stable = stabilizeSubtaskStatuses(prevRef.current, computed);
    prevRef.current = stable;
    return stable;
  }, [
    directionTree,
    conversationNodes,
    todos,
    interactions,
    plans,
    trays,
    deferred,
    lookup,
    knownConversationIds,
    mainId,
    backgroundSupervisor,
    manager,
  ]);
}
