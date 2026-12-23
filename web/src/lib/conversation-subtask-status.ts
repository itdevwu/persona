// Unified per-conversation subtask status for the web sidebar.
// Reconciles the hub's direction tree, loaded to-dos, live session states, pending interactions,
// and plans into one deterministic rollup per conversation (without per-row requests or polling):
//   needs_you > running > starting > idle
// Dispatched tasks entering startup surface immediately as `starting` (hollow orange ring + count),
// while parked, externally waiting, queued, shelved, finished, or untouched manual to-dos stay quiet.
import { t } from "../i18n";
import { decisionLaterKey, directUserInteraction, entryStatus, isInternalPrerequisiteHandoff, taskAwaitsDecision, taskRequestRouting, unmetPrerequisiteIds } from "./assistant-entries";
import type { ConversationTray } from "./conversation-tray-wire";
import type { LeaderCounts } from "./direction-names";
import { agentRef, hasConversationHomes, leaderDirections, secretaryDirection, taskAgents, type Direction, type DirectionAgent, type DirectionTask, type DirectionTree } from "./direction-tree";
import { hasDeferredPlanTasks, startFailure, startInFlight, type TaskPlan } from "./feed";
import { foldedState, requestHome } from "./child-sessions";
import { homeKey } from "./folded-rows";
import { needsAnswer } from "./format";
import { sameManager } from "./manager-choice";
import type { AnsweredCard } from "./store";
import { decisionDismissed, reviewState } from "./supervision";
import { hubNeedsYou, hubNeedsYouSection, openByView, ownerDeliveryApproval, ownerRequestElsewhere, quietOwnerRequestSupervisor, supersededFailedStarts, todoBucket } from "./todo-triage";
import { activeDecisionLater, activeSubtaskStatus, heldForBriefing, isCancelled, isSupersededFailedStart, makeSessionLookup, todoStatus, withInteractionLookup, type SessionLookup, type Todo, type TodoStatus } from "./todos";
import type { AgentState, Interaction, Session } from "./types";

export type ConversationSubtaskPhase = "needs_you" | "running" | "starting" | "idle";
export type ActiveSubtaskPhase = Exclude<ConversationSubtaskPhase, "idle">;

export interface ConversationSubtaskItem {
  key: string;
  title: string;
  phase: ActiveSubtaskPhase;
  detail?: string;
}

export interface ConversationSubtaskStatus {
  /** Highest-priority active phase: needs_you > running > starting > idle. */
  phase: ConversationSubtaskPhase;
  /** Open subtasks/requests awaiting the owner's attention. */
  needsYou: number;
  /** Active subtasks/sessions currently executing. */
  running: number;
  /** Dispatched subtasks currently starting their agent (not yet working). */
  starting: number;
  /** Badge count: needsYou when phase === "needs_you", else running + starting when active, else 0. */
  activeCount: number;
  /** Completed tasks awaiting optional owner verification (`user_check`), kept calm and separate. */
  userCheck: number;
  /** The tree's verification count includes these tasks with a distinct delivery approval. */
  deliveryChecks?: number;
  /** Active subtask breakdown ordered by priority (needs_you -> running -> starting) for hover/focus details. */
  items: readonly ConversationSubtaskItem[];
}

export function treeDeliveryChecks(tasks: readonly DirectionTask[], todos: ReadonlyMap<string, Todo>): number {
  return tasks.filter((task) => {
    if (task.state !== "review") return false;
    const todo = todos.get(task.id);
    return todo && reviewState(todo) === "user_check" && ownerDeliveryApproval(todo);
  }).length;
}

export interface ConversationSubtaskInput {
  directionTree?: DirectionTree | null;
  /** Ordinary-conversation homes enabled for this sidebar view (`conversationDirections(unifiedTree)`). */
  conversationNodes?: readonly Direction[];
  todos?: readonly Todo[];
  sessions?: readonly Session[];
  interactions?: readonly Interaction[];
  plans?: Record<string, TaskPlan>;
  trays?: Record<string, ConversationTray>;
  deferred?: Record<string, unknown>;
  lookup?: SessionLookup;
  settledTreeAgents?: ReadonlySet<DirectionAgent>;
  /** Non-main conversation IDs eligible to own sidebar rows in the current assistant scope. */
  knownConversationIds?: ReadonlySet<string>;
  mainId?: string;
  backgroundSupervisor?: string;
  manager?: string;
  now?: number;
}

const WAITS_ON_YOU: ReadonlySet<TodoStatus> = new Set(["needs_you", "interrupted"]);
const PHASE_RANK: Record<ActiveSubtaskPhase, number> = { needs_you: 0, running: 1, starting: 2 };
const LEADER_REF_RE = /^[^/\s]+\/[^/\s]+$/;

function hasWorkingTreeAgent(agents: readonly DirectionAgent[] | undefined): boolean {
  return Boolean(agents?.some((a) => a.state === "working" || hasWorkingTreeAgent(a.children)));
}

function hasLiveWorkingAgent(todo: Todo | undefined, treeTask: DirectionTask | undefined, lookup: SessionLookup): boolean {
  if (todo) {
    if (todo.child_summary && todo.child_summary.working > 0) return true;
    const active = (todo.agents ?? []).filter((a) => !a.released_at && !a.start_error);
    let anyUnresolved = false;
    for (const a of active) {
      const s = lookup(a.machine_id, a.session_id);
      if (s) {
        if (s.background_working) return true;
        if (!s.starting && foldedState(s) === "working") return true;
      } else {
        anyUnresolved = true;
      }
    }
    if (!anyUnresolved && active.length > 0 && !treeTask) return false;
  }
  if (!treeTask) return false;
  for (const a of taskAgents(treeTask)) {
    const s = lookup(a.machine_id, a.session_id);
    if (s) {
      if (s.background_working) return true;
      if (!s.starting && foldedState(s) === "working") return true;
    } else if (a.state === "working") {
      return true;
    }
  }
  return false;
}

function hasLiveStartingAgent(todo: Todo | undefined, treeTask: DirectionTask | undefined, lookup: SessionLookup): boolean {
  if (todo) {
    for (const a of todo.agents ?? []) {
      if (a.released_at || a.start_error) continue;
      const s = lookup(a.machine_id, a.session_id);
      if (s?.starting) return true;
    }
  }
  if (treeTask) {
    for (const a of taskAgents(treeTask)) {
      const s = lookup(a.machine_id, a.session_id);
      if (s?.starting) return true;
    }
  }
  return false;
}

function isClosedTodo(todo: Todo): boolean {
  return Boolean(todo.done_at) || todo.view?.section === "done" || todo.view?.phase === "done" || isCancelled(todo);
}

/** A named tree row can already represent its Agent's request, independently of the task's Core phase. */
export function treeTaskAgentRequest(
  task: DirectionTask | undefined,
  directAgents: ReadonlySet<string>,
  settledTreeAgents?: ReadonlySet<DirectionAgent>,
  foldedElsewhere?: ReadonlySet<string>,
): "live" | "recorded" | "superseded" | undefined {
  if (task?.state !== "needs_you") return undefined;
  const agents = taskAgents(task);
  if (agents.some((agent) => directAgents.has(agentRef(agent)))) return "live";
  const recorded = agents.filter((agent) => agent.state === "needs_you");
  if (!recorded.length) return undefined;
  return recorded.some((agent) => !settledTreeAgents?.has(agent) && !foldedElsewhere?.has(agentRef(agent))) ? "recorded" : "superseded";
}

function treeCardAgent(ix: Interaction, conversation: string): string {
  // When a worker's card folds directly into this conversation, its task can carry it here.
  return requestHome(ix) === conversation ? agentRef(ix) : homeKey(ix);
}

interface ObservedAgentWait {
  phase: AgentState | undefined;
  seenCards: readonly Interaction[];
  settled: boolean;
}

/** A live session's transition can settle a recorded wait. A tree read clearing it ends that occurrence. */
export function createDirectionAgentWaitObserver() {
  let previous = new Map<string, ObservedAgentWait>();
  let settled: ReadonlySet<DirectionAgent> = new Set();
  return (tree: DirectionTree | null | undefined, lookup: SessionLookup, answered: Readonly<Record<string, AnsweredCard>> = {}) => {
    const current = new Map<string, ObservedAgentWait>();
    const nextSettled = new Set<DirectionAgent>();
    for (const node of [...(tree?.directions ?? []), ...(tree?.conversations ?? [])]) {
      for (const task of node.tasks ?? []) {
        if (task.state !== "needs_you") continue;
        for (const agent of taskAgents(task)) {
          if (agent.state !== "needs_you") continue;
          const ref = agentRef(agent);
          const key = JSON.stringify([node.id, task.id, ref]);
          const prior = previous.get(key);
          const live = lookup(agent.machine_id, agent.session_id);
          const state = live && foldedState(live);
          const phase = state && state !== "unknown" ? state : prior?.phase;
          const cards = lookup.pendingCards?.(agent.machine_id, agent.session_id)
            ?.filter((ix) => directUserInteraction(ix) && !ix.mirror_of && treeCardAgent(ix, node.id) === ref) ?? [];
          const seenCards = prior?.seenCards ?? [];
          const newCards = cards.filter((ix) => !seenCards.some((old) => old.id === ix.id && old.created_at === ix.created_at));
          const answeredCard = seenCards.some((ix) => {
            const answer = answered[ix.id];
            return answer && !answer.handedBack && answer.ix.created_at === ix.created_at && agentRef(answer.ix) === agentRef(ix);
          });
          const started = newCards.length > 0 || (phase === "needs_you" && prior?.phase !== "needs_you");
          const stopped = prior?.phase === "needs_you" && phase !== "needs_you";
          const isSettled = !cards.length && !started && Boolean(answeredCard || stopped || prior?.settled);
          // endInteraction removes the pending card before it sets the answer for that same occurrence.
          current.set(key, { phase, seenCards: isSettled ? [] : [...seenCards, ...newCards], settled: isSettled });
          if (isSettled) nextSettled.add(agent);
        }
      }
    }
    // A failed or unsupported read has no row-level evidence. A successful empty tree does.
    if (tree !== null) previous = current;
    if (settled.size !== nextSettled.size || [...nextSettled].some((agent) => !settled.has(agent))) settled = nextSettled;
    return settled;
  };
}

/** A parent can inherit Needs you from a step (projection.withSteps). Hide only that inherited request,
 *  never a parent's own ask, or a rollup whose open steps have not all arrived. */
export function suppressedStepRollups(todos: Iterable<Todo>, lookup?: SessionLookup) {
  const steps = new Map<string, Todo[]>();
  for (const todo of todos) {
    const parent = todo.part_of;
    if (!parent || parent === todo.id || todo.id.startsWith("todo_od_") || isClosedTodo(todo)) continue;
    const children = steps.get(parent) ?? [];
    children.push(todo);
    steps.set(parent, children);
  }
  const ownRequest = (todo: Todo): boolean => Boolean((todo.view?.line && !todo.view.line.args?.step) ||
    todo.view?.asks?.some((ask) => !ask.id.startsWith("step:")) || (!todo.view && todo.needs) ||
    todo.ask_pending || taskAwaitsDecision(todo) || ownerDeliveryApproval(todo) ||
    reviewState(todo) === "user_check" || WAITS_ON_YOU.has(todoStatus(todo, lookup)));

  // Undefined means an open branch contributes no request; false means an uncovered or uncertain request.
  function coversSteps(todo: Todo, covered: (step: Todo) => boolean, path: Set<string>): boolean | undefined {
    const view = todo.view;
    const children = steps.get(todo.id) ?? [];
    if (path.has(todo.id)) return false;
    // The tree can roll up steps while Core describes the parent itself. Keep requests if known open steps are missing.
    if (view ? children.length !== (view.steps ? view.steps.total - view.steps.done : 0) :
      todo.child_summary && children.length !== todo.child_summary.open) return false;
    const projected = new Set<string>();
    for (const ask of view?.asks ?? []) {
      if (!ask.id.startsWith("step:")) continue;
      const step = children.find((child) => ask.id.startsWith(`step:${child.id}/`));
      if (!step) return false;
      projected.add(step.id);
    }
    path.add(todo.id);
    let hasRequest = false;
    for (const child of children) {
      const descendants = coversSteps(child, covered, path);
      const phase = hubNeedsYouSection(child);
      const waits = phase !== false || projected.has(child.id) || taskAwaitsDecision(child) || ownerDeliveryApproval(child);
      const own = waits && (phase === undefined || ownRequest(child) || descendants !== true);
      if (descendants === false || (own && !covered(child))) return false;
      hasRequest ||= own || descendants === true;
    }
    path.delete(todo.id);
    return hasRequest || undefined;
  }

  return (todo: Todo, covered: (step: Todo) => boolean, treeTask?: DirectionTask): boolean => {
    // An idle Core parent can carry a request only in the direction tree. Anonymous counts have no such evidence.
    const treeOnly = !todo.view && todo.phase === "idle" && todo.idle?.reason === "not_started" &&
      treeTask?.state === "needs_you" && treeTask.id === todo.id;
    return (treeOnly || hubNeedsYouSection(todo) === true) && !ownRequest(todo) && coversSteps(todo, covered, new Set()) === true;
  };
}

function resolveTodoConversationOwner(
  todo: Todo,
  knownIds: ReadonlySet<string>,
  mainId: string | undefined,
  backgroundSupervisor: string | undefined,
): string | undefined {
  const usable = (raw: string | undefined): string | undefined => {
    const id = raw?.trim();
    if (!id || id === mainId || id === backgroundSupervisor) return undefined;
    return knownIds.has(id) ? id : undefined;
  };
  const explicitDir = usable(todo.direction_id);
  if (explicitDir) return explicitDir;
  const effectiveDir = usable(todo.effective_direction_id);
  if (effectiveDir) return effectiveDir;
  const supervisor = todo.supervision?.supervisor?.trim();
  if (supervisor) {
    if (supervisor === mainId) return undefined;
    if (!LEADER_REF_RE.test(supervisor)) {
      const supId = usable(supervisor);
      if (supId) return supId;
    }
  }
  const conv = usable(todo.conversation_id);
  if (conv) return conv;
  const origin = usable(todo.origin);
  if (origin) return origin;
  if (todo.id.startsWith("todo_ask_")) {
    const asked = usable(todo.ask?.ask_conversation);
    if (asked) return asked;
  }
  return undefined;
}

interface CandidateTask {
  id: string;
  title: string;
  todo?: Todo;
  treeTask?: DirectionTask;
}

interface ClassifiedTask {
  id: string;
  title: string;
  phase: ActiveSubtaskPhase;
  detail?: string;
  todo?: Todo;
}

function rootOfActiveTask(id: string, activeIds: ReadonlySet<string>, todosById: ReadonlyMap<string, Todo>): string {
  const path = [id];
  let root = id;
  let parent = todosById.get(id)?.part_of?.trim();
  while (parent) {
    const cycle = path.indexOf(parent);
    if (cycle >= 0) {
      if (cycle === 0) root = id;
      else root = path.slice(cycle).find((k) => activeIds.has(k)) ?? root;
      break;
    }
    path.push(parent);
    if (activeIds.has(parent)) root = parent;
    if (parent.startsWith("todo_od_")) break;
    parent = todosById.get(parent)?.part_of?.trim();
  }
  return root;
}

function classifyTask(
  candidate: CandidateTask,
  nodeRunning: boolean,
  nodeHasAnyWorkingAgent: boolean,
  ctx: {
    conversation: string;
    todos: readonly Todo[];
    todosById: ReadonlyMap<string, Todo>;
    openOf: (id: string) => boolean;
    superseded: ReadonlySet<string>;
    lookup: SessionLookup;
    plans: Record<string, TaskPlan>;
    deferred: Record<string, unknown>;
    suppressedRollup: boolean;
    treeAgentRequest: ReturnType<typeof treeTaskAgentRequest>;
    requestsFor: ReturnType<typeof taskRequestRouting>["requestsFor"];
    now: number;
  },
): { phase: ActiveSubtaskPhase | null; userCheck: boolean; detail?: string } {
  const { todo: sourceTodo, treeTask } = candidate;
  const { todos, todosById, openOf, superseded, lookup, plans, deferred, requestsFor, now } = ctx;

  if (sourceTodo) {
    const { todo, active, own, routed, ownAsks, asks } = requestsFor(sourceTodo);
    let status: TodoStatus = own.length < active.length
      ? entryStatus(todo, lookup, plans) === "needs_you" && todoStatus({ ...todo, agents: own }, lookup) !== "needs_you"
        ? (todoStatus({ ...todo, agents: own }, lookup) === "not_started" ? "working" : todoStatus({ ...todo, agents: own }, lookup))
        : entryStatus(todo, lookup, plans)
      : entryStatus(todo, lookup, plans);
    if (status === "not_started" && !todo.done_at) {
      const rolled = activeSubtaskStatus(todo.id, todos, lookup);
      if (rolled) status = rolled;
    }
    const isSuperseded = superseded.has(todo.id) || isSupersededFailedStart(todo);
    const bucket = todoBucket(todo, lookup, now, 0, isSuperseded);
    const supervised = Boolean(todo.supervision?.supervisor);

    if (isClosedTodo(todo)) {
      // Unsupervised failed starts stay actionable while open in the bucket.
      if (status === "failed" && bucket === "open" && !supervised) {
        return { phase: "needs_you", userCheck: false };
      }
      return { phase: null, userCheck: false };
    }

    const review = reviewState(todo);
    const later = Boolean(activeDecisionLater(todo) || deferred[decisionLaterKey(todo)]);
    const approvalElsewhere = ownerRequestElsewhere(todo, ctx.conversation);
    const briefingHeld = heldForBriefing(todo);
    const ownerRequestHere = !approvalElsewhere && !briefingHeld;
    const userCheck = ownerRequestHere && review === "user_check" && !later && !decisionDismissed(todo);
    const held = routed.length > 0 && ownAsks.length === 0;
    const supervisedInterrupted = status === "interrupted" && supervised;
    const waits = status === "failed"
      ? bucket === "open" && !supervised
      : WAITS_ON_YOU.has(status) && !supervisedInterrupted && !held;
    const decision = taskAwaitsDecision(todo);
    const deliveryApproval = !approvalElsewhere && ownerDeliveryApproval(todo);
    const hiddenDecision = !deliveryApproval && status !== "needs_you" && (decision || userCheck) &&
      (decisionDismissed(todo) || later);
    const hubNeeds = hubNeedsYou(todo, openOf);
    const quietOwnerDecision = decision && quietOwnerRequestSupervisor(todo) === ctx.conversation && hubNeedsYouSection(todo) === true;

    // 1. Needs user attention (highest priority).
    const treeOnlyAgentRequest = (ctx.treeAgentRequest === "live" || (ctx.treeAgentRequest === "recorded" && ownerRequestHere)) && !todo.view &&
      todo.phase === "idle" && todo.idle?.reason === "not_started";
    if (treeOnlyAgentRequest || asks.some((ask) => ownerRequestHere || directUserInteraction(ask))) {
      return { phase: "needs_you", userCheck: false };
    }
    if (deliveryApproval || (ownerRequestHere && !ctx.suppressedRollup && !hiddenDecision &&
      (hubNeeds === true || quietOwnerDecision || (hubNeeds === undefined && (waits || decision))))) {
      return { phase: "needs_you", userCheck: false };
    }
    if (ownerRequestHere && !ctx.suppressedRollup && treeTask?.state === "needs_you" && ctx.treeAgentRequest !== "superseded" &&
      !hiddenDecision && hubNeeds !== false) {
      // Respect hub tree's needs_you unless live agent requests were already answered locally.
      const hadOnlyAnsweredAgent = active.length > 0 && !decision && !deliveryApproval && !waits && status !== "needs_you";
      if (!hadOnlyAnsweredAgent) {
        return { phase: "needs_you", userCheck: false };
      }
    }

    // 2. Live working agent takes precedence over starting.
    if (hasLiveWorkingAgent(todo, treeTask, lookup)) {
      return { phase: "running", userCheck };
    }

    // 3. Live starting agent session.
    if (hasLiveStartingAgent(todo, treeTask, lookup)) {
      return { phase: "starting", userCheck, detail: t("assistant-tasks.starting_agent") };
    }

    // 4. Authoritative hub view says starting.
    if (todo.view?.section === "working" && todo.view.reason === "starting") {
      return { phase: "starting", userCheck, detail: t("assistant-tasks.starting_agent") };
    }
    if (todo.view?.section === "working" && (todo.view.reason === "agent_running" || todo.view.reason === "background")) {
      return { phase: "running", userCheck };
    }

    // 5. Explicit non-active states: parked, waiting externally, queued, review, stuck, unmet prerequisites.
    if (
      treeTask?.state === "waiting" ||
      treeTask?.state === "queued" ||
      treeTask?.state === "review" ||
      treeTask?.state === "stuck"
    ) {
      return { phase: null, userCheck };
    }
    if (
      todo.view?.section === "waiting" ||
      todo.view?.phase === "waiting" ||
      todo.view?.reason === "queued" ||
      todo.view?.reason === "parked" ||
      todo.view?.reason === "pr_open" ||
      todo.view?.reason === "someone_else" ||
      todo.view?.reason === "deferred" ||
      review === "parked" ||
      review === "pending_review" ||
      review === "user_check"
    ) {
      return { phase: null, userCheck };
    }
    if (todo.wait != null && !isInternalPrerequisiteHandoff(todo, todosById)) {
      return { phase: null, userCheck };
    }
    if (unmetPrerequisiteIds(todo, todosById).length > 0) {
      return { phase: null, userCheck };
    }
    if (startFailure(todo, plans)) {
      return { phase: null, userCheck };
    }

    // 6. Active work rolled up from subtasks or background agent waits.
    if (status === "working" || status === "waiting") {
      return { phase: "running", userCheck };
    }

    // 7. Dispatched task whose agent has not attached yet (exact condition used by "Starting the agent" cards).
    if (active.length === 0 && bucket === "open" && (startInFlight(todo, plans) || todo.start_waiting === true)) {
      return { phase: "starting", userCheck, detail: t("assistant-tasks.starting_agent") };
    }

    // 8. Tree task explicitly in working state with no attached agents yet (hub projects starting tasks here).
    if (treeTask?.state === "working" && (treeTask.agents?.length ?? 0) === 0 && todo.view?.reason !== "rest") {
      if (nodeRunning && !nodeHasAnyWorkingAgent) {
        return { phase: "running", userCheck };
      }
      return { phase: "starting", userCheck, detail: t("assistant-tasks.starting_agent") };
    }

    return { phase: null, userCheck };
  }

  // Tree-only task (when store.todos does not carry this todo).
  if (!treeTask) return { phase: null, userCheck: false };
  if (treeTask.state === "needs_you" && ctx.treeAgentRequest !== "superseded") return { phase: "needs_you", userCheck: false };
  if (hasLiveWorkingAgent(undefined, treeTask, lookup)) return { phase: "running", userCheck: false };
  if (hasLiveStartingAgent(undefined, treeTask, lookup)) {
    return { phase: "starting", userCheck: false, detail: t("assistant-tasks.starting_agent") };
  }
  if (treeTask.state === "working") {
    if ((treeTask.agents?.length ?? 0) === 0) {
      if (nodeRunning && !nodeHasAnyWorkingAgent) {
        return { phase: "running", userCheck: false };
      }
      return { phase: "starting", userCheck: false, detail: t("assistant-tasks.starting_agent") };
    }
    // Task has attached agents, none working or starting (e.g. finished/stopped follow-up): do not fake active work.
    return { phase: null, userCheck: false };
  }
  // waiting / queued / planned / review / stuck with no working agent: stay quiet.
  return { phase: null, userCheck: false };
}

/** Pure, deterministic rollup of every non-main conversation's active subtask status. */
export function computeConversationSubtaskStatuses(input: ConversationSubtaskInput): Map<string, ConversationSubtaskStatus> {
  const {
    directionTree,
    conversationNodes = [],
    todos: rawTodos = [],
    sessions = [],
    interactions: rawInteractions = [],
    plans: rawPlans = {},
    trays = {},
    deferred = {},
    knownConversationIds,
    mainId,
    backgroundSupervisor,
    manager,
    now = Date.now(),
  } = input;

  const owns = (owner: string | undefined) => !manager || sameManager(owner, manager);
  const todos = manager ? rawTodos.filter((td) => owns(td.manager)) : rawTodos;
  const interactions = rawInteractions.filter((ix) => needsAnswer(ix) && (!manager || owns(ix.manager)));
  const plans = manager
    ? Object.fromEntries(Object.entries(rawPlans).filter(([, plan]) => owns(plan.manager)))
    : rawPlans;
  const lookup = withInteractionLookup(input.lookup ?? makeSessionLookup([...sessions]), interactions);
  const directAsks = interactions.filter(directUserInteraction);

  const todosById = new Map(todos.map((td) => [td.id, td]));
  const suppressedRollup = suppressedStepRollups(todos, lookup);
  const openOf = openByView(todos);
  const superseded = supersededFailedStarts(todos, now);

  // Map non-secretary tree nodes by conversation/direction id.
  const treeNodes = new Map<string, Direction>();
  for (const d of leaderDirections(directionTree)) {
    if (d.id && d.id !== mainId && d.id !== backgroundSupervisor) treeNodes.set(d.id, d);
  }
  for (const d of conversationNodes) {
    if (d.id && d.id !== mainId && d.id !== backgroundSupervisor && !treeNodes.has(d.id)) treeNodes.set(d.id, d);
  }

  // Tasks explicitly placed in non-secretary tree nodes keep their authoritative owner.
  const treeTaskOwner = new Map<string, string>();
  for (const [dirId, node] of treeNodes) {
    for (const task of node.tasks ?? []) {
      if (task.id) treeTaskOwner.set(task.id, dirId);
    }
  }

  // When conversation_homes=1 answered, tasks explicitly kept under secretary belong to main.
  const secretaryTaskIds = new Set<string>();
  if (hasConversationHomes(directionTree)) {
    for (const task of secretaryDirection(directionTree, mainId)?.tasks ?? []) {
      if (task.id) secretaryTaskIds.add(task.id);
    }
  }

  const eligibleIds = new Set<string>(treeNodes.keys());
  if (knownConversationIds) {
    for (const id of knownConversationIds) {
      if (id && id !== mainId && id !== backgroundSupervisor) eligibleIds.add(id);
    }
  }

  // Gather candidate tasks per conversation without cross-conversation duplication.
  const tasksByConv = new Map<string, CandidateTask[]>();
  const seenByConv = new Map<string, Set<string>>();
  const pushCandidate = (convId: string, cand: CandidateTask) => {
    let seen = seenByConv.get(convId);
    if (!seen) {
      seen = new Set();
      seenByConv.set(convId, seen);
    }
    if (seen.has(cand.id)) return;
    seen.add(cand.id);
    const list = tasksByConv.get(convId) ?? [];
    list.push(cand);
    tasksByConv.set(convId, list);
  };

  for (const [dirId, node] of treeNodes) {
    for (const task of node.tasks ?? []) {
      const todo = todosById.get(task.id);
      pushCandidate(dirId, {
        id: task.id,
        title: todo?.title || task.title || "",
        todo,
        treeTask: task,
      });
    }
  }

  for (const todo of todos) {
    // The direction tree may still place work under the origin after supervision moves.
    const supervisor = quietOwnerRequestSupervisor(todo);
    if (supervisor && eligibleIds.has(supervisor)) {
      pushCandidate(supervisor, { id: todo.id, title: todo.title || "", todo });
    }
    if (treeTaskOwner.has(todo.id) || secretaryTaskIds.has(todo.id)) continue;
    const owner = resolveTodoConversationOwner(todo, eligibleIds, mainId, backgroundSupervisor);
    if (!owner) continue;
    pushCandidate(owner, { id: todo.id, title: todo.title || "", todo });
  }

  // Pending open plans per conversation (exact parity with pendingPlanCounts).
  const plansByConv = new Map<string, TaskPlan[]>();
  for (const plan of Object.values(plans)) {
    if (
      (plan.state !== "open" && !hasDeferredPlanTasks(plan)) ||
      plan.space === "health" ||
      !plan.conversation ||
      plan.conversation === mainId ||
      plan.conversation === backgroundSupervisor
    ) continue;
    if (plan.manager ? plan.manager !== manager : !eligibleIds.has(plan.conversation)) continue;
    const list = plansByConv.get(plan.conversation) ?? [];
    list.push(plan);
    plansByConv.set(plan.conversation, list);
  }

  // Include conversations with active tray running rows not yet synced into todos/tree.
  const allConvIds = new Set<string>([
    ...treeNodes.keys(),
    ...tasksByConv.keys(),
    ...plansByConv.keys(),
    ...Object.keys(trays).filter((id) => eligibleIds.has(id)),
  ]);

  const out = new Map<string, ConversationSubtaskStatus>();

  for (const convId of allConvIds) {
    const node = treeNodes.get(convId);
    const candidates = tasksByConv.get(convId) ?? [];
    const convTodos = candidates.flatMap((c) => (c.todo ? [c.todo] : []));
    const { requestsFor } = taskRequestRouting(convTodos, interactions, lookup, convId);
    const directAgents = new Set<string>();
    const foldedElsewhere = new Set<string>();
    for (const ix of directAsks) {
      const ref = agentRef(ix);
      const home = treeCardAgent(ix, convId);
      directAgents.add(home);
      if (home !== ref) foldedElsewhere.add(ref);
    }

    const nodeHasAnyWorkingAgent = Boolean(
      node?.tasks?.some((tk) => hasWorkingTreeAgent(tk.agents)) ||
      node?.sessions?.some((s) => s.state === "working"),
    );
    const allTreeTasksResolvedInTodos = Boolean(node?.tasks?.length) && node!.tasks!.every((tk) => todosById.has(tk.id));
    const hasLiveNodeSessionWorking = Boolean(node?.sessions?.some((s) => {
      const live = lookup(s.machine_id, s.session_id);
      return live ? (!live.starting && (foldedState(live) === "working" || Boolean(live.background_working))) : s.state === "working";
    }));
    const nodeRunning = Boolean(node?.running && !allTreeTasksResolvedInTodos) || hasLiveNodeSessionWorking;

    const classified: ClassifiedTask[] = [];
    const requestHidden = (todo: Todo) => ownerRequestElsewhere(todo, convId) || (heldForBriefing(todo) && !ownerDeliveryApproval(todo));
    let userCheckCount = 0;
    let suppressedTreeNeeds = 0;

    for (const cand of candidates) {
      const treeAgentRequest = treeTaskAgentRequest(cand.treeTask, directAgents, input.settledTreeAgents, foldedElsewhere);
      const hiddenRollup = !treeAgentRequest && !!cand.todo && suppressedRollup(cand.todo, requestHidden, cand.treeTask);
      const res = classifyTask(cand, nodeRunning, nodeHasAnyWorkingAgent, {
        conversation: convId,
        todos,
        todosById,
        openOf,
        superseded,
        lookup,
        plans,
        deferred,
        suppressedRollup: hiddenRollup,
        treeAgentRequest,
        requestsFor,
        now,
      });
      if (res.userCheck) userCheckCount++;
      if (res.phase !== "needs_you" && cand.treeTask?.state === "needs_you" &&
        (treeAgentRequest === "superseded" || hiddenRollup || (cand.todo && requestHidden(cand.todo)))) suppressedTreeNeeds++;
      if (res.phase) {
        classified.push({
          id: cand.id,
          title: cand.title,
          phase: res.phase,
          detail: res.detail,
          todo: cand.todo,
        });
      }
    }

    // Reconcile freshly dispatched tray running rows whose todo has not arrived in store.todos yet.
    const trayRunningRows = trays[convId]?.entries.running?.rows ?? [];
    const seenTaskIds = seenByConv.get(convId);
    for (const row of trayRunningRows) {
      if (row.uncounted || !row.key.startsWith("task:")) continue;
      const todoId = row.key.slice("task:".length);
      if (!todoId || seenTaskIds?.has(todoId) || todosById.has(todoId) || treeTaskOwner.has(todoId)) continue;
      // Find title from started plans if available.
      let planTitle = "";
      for (const plan of Object.values(plans)) {
        if (plan.conversation !== convId || plan.state === "dismissed") continue;
        const found = plan.tasks.find((pt) => pt.todo_id === todoId && !pt.error);
        if (found) {
          planTitle = found.title;
          break;
        }
      }
      classified.push({
        id: todoId,
        title: planTitle,
        phase: "starting",
        detail: t("assistant-tasks.starting_agent"),
      });
    }

    // Group active tasks by highest active `part_of` ancestor in this conversation (matching bottom tray count).
    const activeTaskIds = new Set(classified.map((c) => c.id));
    const grouped = new Map<string, { root: ClassifiedTask; phase: ActiveSubtaskPhase; detail?: string }>();
    for (const item of classified) {
      const rootId = item.id.startsWith("todo_od_") ? item.id : rootOfActiveTask(item.id, activeTaskIds, todosById);
      const existing = grouped.get(rootId);
      if (!existing) {
        const rootEntry = classified.find((c) => c.id === rootId) ?? item;
        grouped.set(rootId, { root: rootEntry, phase: item.phase, detail: item.detail });
      } else if (PHASE_RANK[item.phase] < PHASE_RANK[existing.phase]) {
        existing.phase = item.phase;
        existing.detail = item.detail;
      }
    }

    const items: ConversationSubtaskItem[] = [];
    let needsYou = 0;
    let running = 0;
    let starting = 0;

    for (const { root, phase, detail } of grouped.values()) {
      if (phase === "needs_you") needsYou++;
      else if (phase === "running") running++;
      else starting++;
      items.push({ key: `task:${root.id}`, title: root.title, phase, ...(detail ? { detail } : {}) });
    }

    // Standalone filed sessions under this direction/conversation (excluding task agents already counted above).
    const taskAgentKeys = new Set<string>();
    for (const cand of candidates) {
      for (const a of cand.todo?.agents ?? []) {
        if (!a.released_at) taskAgentKeys.add(agentRef(a));
      }
      if (cand.treeTask) {
        for (const a of taskAgents(cand.treeTask)) taskAgentKeys.add(agentRef(a));
      }
    }
    for (const session of node?.sessions ?? []) {
      const ref = agentRef(session);
      if (taskAgentKeys.has(ref)) continue;
      const live = lookup(session.machine_id, session.session_id);
      const state = live ? foldedState(live) : session.state;
      if (state === "needs_you") {
        needsYou++;
        items.push({ key: `session:${ref}`, title: live?.title || session.title || "", phase: "needs_you" });
      } else if (live?.starting && state !== "working") {
        starting++;
        items.push({ key: `session:${ref}`, title: live.title || session.title || "", phase: "starting", detail: t("assistant-tasks.starting_agent") });
      } else if (state === "working" || live?.background_working) {
        running++;
        items.push({ key: `session:${ref}`, title: live?.title || session.title || "", phase: "running" });
      }
    }

    // Open plans awaiting Start.
    for (const plan of plansByConv.get(convId) ?? []) {
      needsYou++;
      const firstTitle = plan.tasks[0]?.title || "";
      items.push({ key: `plan:${plan.id}`, title: firstTitle, phase: "needs_you" });
    }

    // Reconcile hub aggregate counts when the tree omits task rows (older hubs / compact payloads).
    // Never invent a starting state from bare counts.working when running is false and no tasks/todos confirm startup,
    // because direction_tree counts non-running follow-up tasks under counts.working until they become stuck.
    const listedNeeds = node?.tasks?.filter((task) => task.state === "needs_you").length ?? 0;
    if (node && (!allTreeTasksResolvedInTodos || node.counts.needs_you > listedNeeds)) {
      const standaloneNeeds = (node.sessions ?? []).filter((s) => !taskAgentKeys.has(agentRef(s)) && s.state === "needs_you").length;
      const hubNeeds = Math.max(0, node.counts.needs_you - suppressedTreeNeeds) + standaloneNeeds;
      if (hubNeeds > needsYou) needsYou = hubNeeds;
      if (!node.tasks?.length && node.running && running === 0 && node.counts.working > 0) {
        running = node.counts.working;
      }
    }

    const deliveryChecks = treeDeliveryChecks(node?.tasks ?? [], todosById);
    const userCheck = Math.max(userCheckCount, (node?.counts.user_check ?? 0) - deliveryChecks);

    // Determine overall phase with strict priority: needs_you > running > starting > idle.
    let phase: ConversationSubtaskPhase = "idle";
    if (needsYou > 0) phase = "needs_you";
    else if (running > 0 || nodeRunning) phase = "running";
    else if (starting > 0) phase = "starting";

    const activeCount = phase === "needs_you"
      ? needsYou
      : phase === "running" || phase === "starting"
        ? running + starting
        : 0;

    if (phase === "idle" && userCheck === 0 && !deliveryChecks && !suppressedTreeNeeds) continue;

    items.sort((a, b) => PHASE_RANK[a.phase] - PHASE_RANK[b.phase] || a.key.localeCompare(b.key));
    out.set(convId, { phase, needsYou, running, starting, activeCount, userCheck, items, ...(deliveryChecks > 0 && { deliveryChecks }) });
  }

  return out;
}

/** Projects unified subtask statuses onto `LeaderCounts` for folded headers and section tallies. */
export function mergeLeaderCountsWithSubtasks(
  base: ReadonlyMap<string, LeaderCounts>,
  subtasks: ReadonlyMap<string, ConversationSubtaskStatus>,
): Map<string, LeaderCounts> {
  const out = new Map(base);
  for (const [id, st] of subtasks) {
    const prev = out.get(id);
    const running = Boolean(prev?.running || st.running > 0 || st.phase === "running");
    const starting = !running && (st.starting > 0 || st.phase === "starting");
    const needs_you = st.needsYou;
    const user_check = Math.max((prev?.user_check ?? 0) - (st.deliveryChecks ?? 0), st.userCheck);
    out.set(id, {
      running,
      ...(starting ? { starting: true } : {}),
      needs_you,
      ...(user_check > 0 ? { user_check } : {}),
    });
  }
  return out;
}

/** Structural equality for memo stabilization so unchanged conversation rows skip re-rendering. */
export function sameSubtaskStatus(a: ConversationSubtaskStatus | undefined, b: ConversationSubtaskStatus | undefined): boolean {
  if (a === b) return true;
  if (!a || !b) return false;
  if (
    a.phase !== b.phase ||
    a.needsYou !== b.needsYou ||
    a.running !== b.running ||
    a.starting !== b.starting ||
    a.activeCount !== b.activeCount ||
    a.userCheck !== b.userCheck ||
    a.deliveryChecks !== b.deliveryChecks ||
    a.items.length !== b.items.length
  ) {
    return false;
  }
  for (let i = 0; i < a.items.length; i++) {
    const x = a.items[i];
    const y = b.items[i];
    if (x.key !== y.key || x.title !== y.title || x.phase !== y.phase || x.detail !== y.detail) return false;
  }
  return true;
}

/** Returns a new map reusing identical entry references from `previous` where unchanged. */
export function stabilizeSubtaskStatuses(
  previous: ReadonlyMap<string, ConversationSubtaskStatus>,
  next: Map<string, ConversationSubtaskStatus>,
): Map<string, ConversationSubtaskStatus> {
  let reusedAll = previous.size === next.size;
  for (const [id, value] of next) {
    const prev = previous.get(id);
    if (sameSubtaskStatus(prev, value)) {
      next.set(id, prev!);
    } else {
      reusedAll = false;
    }
  }
  return reusedAll ? (previous as Map<string, ConversationSubtaskStatus>) : next;
}
