import { describe, expect, it } from "vitest";
import { taskID, taskManagerID } from "../features/tasks/types";
import { answeredLookup } from "./answered-lookup";
import {
  computeConversationSubtaskStatuses,
  createDirectionAgentWaitObserver,
  mergeLeaderCountsWithSubtasks,
  stabilizeSubtaskStatuses,
} from "./conversation-subtask-status";
import { normalizeTree, type DirectionTree } from "./direction-tree";
import type { TaskPlan } from "./feed";
import { conversationID } from "./ids-wire";
import { taskSessionLookup, type AnsweredCard } from "./store";
import { taskDetailToTodoRow, taskSummaryToTodo } from "./todo-domain-wire";
import { makeSessionLookup, withInteractionLookup, type Todo } from "./todos";
import type { Interaction, Session } from "./types";

const AT = "2026-12-22T10:00:00Z";

const makeTodo = (overrides: Partial<Todo> & { id: string; title: string }): Todo => ({
  created_at: AT,
  updated_at: AT,
  ...overrides,
});

const makeSession = (overrides: Partial<Session> & { machine_id: string; session_id: string }): Session => ({
  title: overrides.session_id,
  cwd: "/work",
  status: "idle",
  state: "idle",
  ...overrides,
});

describe("computeConversationSubtaskStatuses", () => {
  it("reports a dispatched subtask entering startup immediately before any agent is working", () => {
    const todos: Todo[] = [
      makeTodo({
        id: "t-start",
        title: "Open task detail only from chat",
        origin: "dir-a",
        plan_id: "plan-1",
        view: { phase: "working", section: "working", reason: "starting", rank: 0 },
      }),
    ];
    const tree: DirectionTree = {
      directions: [
        {
          id: "dir-a",
          name: "Hide task list",
          counts: { working: 1, needs_you: 0, stuck: 0, review: 0 },
          running: false,
          tasks: [{ id: "t-start", title: "Open task detail only from chat", state: "working", agents: [] }],
        },
        { id: "main", name: "", secretary: true, counts: { working: 0, needs_you: 0, stuck: 0, review: 0 }, running: false, tasks: [] },
      ],
    };
    const res = computeConversationSubtaskStatuses({
      directionTree: tree,
      todos,
      knownConversationIds: new Set(["dir-a", "dir-b"]),
      mainId: "main",
      now: Date.parse("2026-12-22T10:01:00Z"),
    });
    expect(res.get("dir-a")).toMatchObject({
      phase: "starting",
      starting: 1,
      running: 0,
      needsYou: 0,
      activeCount: 1,
    });
    expect(res.get("dir-a")?.items).toHaveLength(1);
    expect(res.get("dir-a")?.items[0]).toMatchObject({
      key: "task:t-start",
      title: "Open task detail only from chat",
      phase: "starting",
    });
    expect(res.get("dir-b")).toBeUndefined();
  });

  it("transitions starting -> running -> needs_you -> idle as subtask and agent states evolve", () => {
    const baseTree = (running: boolean, taskState: "working" | "needs_you", agentState: string): DirectionTree => ({
      directions: [
        {
          id: "dir-a",
          name: "Direction A",
          counts: {
            working: taskState === "working" ? 1 : 0,
            needs_you: taskState === "needs_you" ? 1 : 0,
            stuck: 0,
            review: 0,
          },
          running,
          tasks: [{
            id: "t-1",
            title: "Task 1",
            state: taskState,
            agents: agentState ? [{ machine_id: "mac", session_id: "s-1", title: "Worker", state: agentState }] : [],
          }],
        },
      ],
    });

    // 1. Starting (plan in flight, no working agent yet)
    const startingRes = computeConversationSubtaskStatuses({
      directionTree: baseTree(false, "working", ""),
      todos: [makeTodo({ id: "t-1", title: "Task 1", origin: "dir-a", plan_id: "p1" })],
      knownConversationIds: new Set(["dir-a"]),
      mainId: "main",
      now: Date.parse("2026-12-22T10:01:00Z"),
    });
    expect(startingRes.get("dir-a")?.phase).toBe("starting");
    expect(startingRes.get("dir-a")?.activeCount).toBe(1);

    // 2. Running (agent session enters working)
    const runningRes = computeConversationSubtaskStatuses({
      directionTree: baseTree(true, "working", "working"),
      todos: [makeTodo({
        id: "t-1", title: "Task 1", origin: "dir-a", plan_id: "p1",
        agents: [{ machine_id: "mac", session_id: "s-1", linked_at: AT }],
      })],
      sessions: [makeSession({ machine_id: "mac", session_id: "s-1", state: "working", status: "working" })],
      knownConversationIds: new Set(["dir-a"]),
      mainId: "main",
      now: Date.parse("2026-12-22T10:02:00Z"),
    });
    expect(runningRes.get("dir-a")?.phase).toBe("running");
    expect(runningRes.get("dir-a")?.running).toBe(1);
    expect(runningRes.get("dir-a")?.activeCount).toBe(1);

    // 3. Needs you (priority over concurrent running/starting tasks)
    const ix: Interaction = { id: "ix-1", machine_id: "mac", session_id: "s-1", kind: "question", summary: "Keep back button?" };
    const waitingRes = computeConversationSubtaskStatuses({
      directionTree: {
        directions: [{
          id: "dir-a",
          name: "Direction A",
          counts: { working: 1, needs_you: 1, stuck: 0, review: 0 },
          running: true,
          tasks: [
            { id: "t-1", title: "Task 1", state: "needs_you", agents: [{ machine_id: "mac", session_id: "s-1", title: "W1", state: "needs_you" }] },
            { id: "t-2", title: "Task 2", state: "working", agents: [{ machine_id: "mac", session_id: "s-2", title: "W2", state: "working" }] },
          ],
        }],
      },
      todos: [
        makeTodo({ id: "t-1", title: "Task 1", origin: "dir-a", agents: [{ machine_id: "mac", session_id: "s-1", linked_at: AT }] }),
        makeTodo({ id: "t-2", title: "Task 2", origin: "dir-a", agents: [{ machine_id: "mac", session_id: "s-2", linked_at: AT }] }),
      ],
      sessions: [
        makeSession({ machine_id: "mac", session_id: "s-1", state: "needs_you", status: "blocked" }),
        makeSession({ machine_id: "mac", session_id: "s-2", state: "working", status: "working" }),
      ],
      interactions: [ix],
      knownConversationIds: new Set(["dir-a"]),
      mainId: "main",
      now: Date.parse("2026-12-22T10:03:00Z"),
    });
    expect(waitingRes.get("dir-a")).toMatchObject({
      phase: "needs_you",
      needsYou: 1,
      running: 1,
      activeCount: 1,
    });

    // 4. Done -> cleared immediately even before stale direction tree settles
    const doneRes = computeConversationSubtaskStatuses({
      directionTree: baseTree(true, "working", "working"),
      todos: [makeTodo({
        id: "t-1", title: "Task 1", origin: "dir-a", done_at: "2026-12-22T10:05:00Z",
        agents: [{ machine_id: "mac", session_id: "s-1", linked_at: AT }],
      })],
      sessions: [makeSession({ machine_id: "mac", session_id: "s-1", state: "idle", status: "idle" })],
      knownConversationIds: new Set(["dir-a"]),
      mainId: "main",
      now: Date.parse("2026-12-22T10:06:00Z"),
    });
    expect(doneRes.get("dir-a")).toBeUndefined();
  });

  it("never misclassifies parked, waiting, queued, review, or untouched manual to-dos as active", () => {
    const todos: Todo[] = [
      makeTodo({
        id: "t-parked", title: "Waiting on PR", origin: "dir-a",
        supervision: { supervisor: "dir-a", state: "parked" },
        view: { phase: "waiting", section: "waiting", reason: "pr_open", rank: 0 },
      }),
      makeTodo({
        id: "t-queued", title: "Queued step", origin: "dir-a", plan_id: "p1",
        view: { phase: "working", section: "waiting", reason: "queued", rank: 0 },
      }),
      makeTodo({
        id: "t-manual", title: "Manual reminder", origin: "dir-a",
        view: { phase: "todo", section: "todo", reason: "rest", rank: 0 },
      }),
      makeTodo({
        id: "t-review", title: "Pending review", origin: "dir-a",
        supervision: { supervisor: "dir-a", state: "pending_review" },
      }),
    ];
    const tree: DirectionTree = {
      directions: [{
        id: "dir-a",
        name: "Direction A",
        counts: { working: 0, needs_you: 0, stuck: 0, review: 1, waiting: 1, planned: 2 },
        running: false,
        tasks: [
          { id: "t-parked", title: "Waiting on PR", state: "waiting", wait_kind: "pr_merge", agents: [] },
          { id: "t-queued", title: "Queued step", state: "queued", agents: [] },
          { id: "t-manual", title: "Manual reminder", state: "planned", agents: [] },
          { id: "t-review", title: "Pending review", state: "review", agents: [] },
        ],
      }],
    };
    const res = computeConversationSubtaskStatuses({
      directionTree: tree,
      todos,
      knownConversationIds: new Set(["dir-a"]),
      mainId: "main",
      now: Date.parse("2026-12-22T10:05:00Z"),
    });
    expect(res.get("dir-a")).toBeUndefined();
  });

  it("isolates tasks per conversation and deduplicates part_of subtasks under one root count", () => {
    const todos: Todo[] = [
      makeTodo({ id: "parent", title: "Parent task", origin: "dir-a", plan_id: "p-a", view: { phase: "working", section: "working", reason: "starting", rank: 0 } }),
      makeTodo({ id: "child", title: "Child step", part_of: "parent", origin: "dir-a", plan_id: "p-a", agents: [{ machine_id: "mac", session_id: "s-child", linked_at: AT }] }),
      makeTodo({ id: "other-task", title: "Other dir task", origin: "dir-b", plan_id: "p-b", view: { phase: "working", section: "working", reason: "starting", rank: 0 } }),
      makeTodo({ id: "handed-to-main", title: "Main supervised", origin: "dir-a", supervision: { supervisor: "main" }, plan_id: "p-m" }),
    ];
    const sessions: Session[] = [
      makeSession({ machine_id: "mac", session_id: "s-child", state: "working", status: "working" }),
    ];
    const res = computeConversationSubtaskStatuses({
      todos,
      sessions,
      knownConversationIds: new Set(["dir-a", "dir-b"]),
      mainId: "main",
      now: Date.parse("2026-12-22T10:05:00Z"),
    });
    // Parent + child under dir-a collapse to 1 active group (upgraded to running because child is working),
    // handed-to-main does not leak into dir-a, and other-task stays strictly on dir-b.
    expect(res.get("dir-a")).toMatchObject({ phase: "running", running: 1, starting: 0, activeCount: 1 });
    expect(res.get("dir-b")).toMatchObject({ phase: "starting", running: 0, starting: 1, activeCount: 1 });
  });

  const parent = makeTodo({
    id: "parent", title: "Prepare release", origin: "original",
    view: { phase: "needs_you", section: "needs_you", reason: "verify", rank: 0, steps: { done: 0, total: 1 } },
  });
  const worker = { machine_id: "box", session_id: "worker" };
  const held = makeTodo({
    id: "step", title: "Choose date", origin: "original", part_of: parent.id, phase: "needs_you",
    quiet: true, agents: [{ ...worker, linked_at: AT }], supervision: { supervisor: "original", state: "needs_user" },
    ask: { outcome: "decide", verdict: "Friday?", asked_at: AT, for_briefing: true },
  });
  const homes = new Set(["original", "current"]);
  const parentTree = {
    id: "original", name: "Original", counts: { working: 0, needs_you: 1, stuck: 0, review: 0 }, running: false,
    tasks: [{ id: parent.id, title: parent.title, state: "needs_you" as const, agents: [] }],
  };

  it("drops a sparse parent carrying only a held decision but keeps direct questions and progress (#39124)", () => {
    const input = { todos: [parent, held], conversationNodes: [parentTree], knownConversationIds: homes };
    const counts = (kind?: Interaction["kind"]) => computeConversationSubtaskStatuses({
      ...input, interactions: kind ? [{ ...worker, kind, id: "ask" }] : [],
    }).get("original");
    expect([counts(), counts("permission"), counts("question")].map((st) => st?.needsYou)).toEqual([0, 0, 1]);
    const sessions = [makeSession({ ...worker, state: "working", status: "working" })];
    expect(computeConversationSubtaskStatuses({ ...input, sessions }).get("original")).toMatchObject({
      needsYou: 0, running: 1, items: [{ key: "task:parent", phase: "running" }],
    });
    const middle = { ...parent, id: "middle", part_of: parent.id };
    expect(computeConversationSubtaskStatuses({
      ...input, todos: [parent, middle, { ...held, part_of: middle.id }],
    }).get("original")).toMatchObject({ needsYou: 0 });
  });

  it("removes only a handed-off step's rollup from a partial tree and leaves independent requests (#34324)", () => {
    const rolled = { ...parent, view: { ...parent.view!, line: { key: "decision", args: { step: held.title } },
      asks: [{ id: "step:step/ask", kind: "decision", home: "todo" }] } };
    const moved: Todo = {
      ...held, phase: "pending_review", ask: undefined, supervision: { supervisor: "current", state: "user_check" },
      delivery: { state: "pr", unblock: "user" },
    };
    const input = { todos: [rolled, moved], knownConversationIds: homes };
    const status = computeConversationSubtaskStatuses(input);
    expect(status.get("original")).toBeUndefined();
    expect(status.get("current")).toMatchObject({ needsYou: 1, items: [{ key: "task:step" }] });
    const core = { ...parent, view: undefined, phase: "needs_you" as const };
    const statuses = computeConversationSubtaskStatuses({ ...input, todos: [core, moved], conversationNodes: [parentTree] });
    expect(statuses.get("original")).toMatchObject({ needsYou: 0 });
    expect(statuses.get("current")).toMatchObject({ needsYou: 1, items: [{ key: "task:step" }] });
    const partial = { ...parentTree, counts: { ...parentTree.counts, needs_you: 2 },
      tasks: [...parentTree.tasks, { ...parentTree.tasks[0], id: "unloaded" }] };
    expect(computeConversationSubtaskStatuses({ ...input, conversationNodes: [partial] }).get("original")).toMatchObject({
      needsYou: 1, items: [{ key: "task:unloaded" }],
    });
    expect(computeConversationSubtaskStatuses({ ...input, conversationNodes: [{ ...parentTree, tasks: [] }] })
      .get("original")).toMatchObject({ needsYou: 1, items: [] });
    const independent = { ...held, id: "todo_od_choice", quiet: false, ask: { ...held.ask!, for_briefing: false } };
    expect(computeConversationSubtaskStatuses({ ...input, todos: [...input.todos, independent] }).get("original"))
      .toMatchObject({ needsYou: 1, items: [{ key: "task:todo_od_choice" }] });
  });

  it("keeps the anonymous part of a compact direction count when all returned rows are suppressed", () => {
    const compact = { ...parentTree, counts: { ...parentTree.counts, needs_you: 2 } };
    const statuses = computeConversationSubtaskStatuses({ todos: [parent, held], conversationNodes: [compact] });
    expect(statuses.get("original")).toMatchObject({ needsYou: 1, items: [] });
  });

  it.each([1, 2])("discounts a named tree request on an idle Core parent after handoff (tree count %i)", (count) => {
    const idle: Todo = { ...parent, view: undefined, phase: "idle", idle: { reason: "not_started" } };
    const moved: Todo = {
      ...held, ask: undefined, phase: "pending_review", delivery: { state: "pr", unblock: "user" },
      supervision: { supervisor: "current", state: "user_check" },
    };
    const node = { ...parentTree, counts: { ...parentTree.counts, needs_you: count } };
    const input = { todos: [idle, moved], knownConversationIds: homes };
    const statuses = computeConversationSubtaskStatuses({ ...input, directionTree: { directions: [node] } });
    expect(statuses.get("original")).toMatchObject({ needsYou: count - 1, items: [] });
    const base = new Map([["original", { needs_you: count, running: false }]]);
    expect(mergeLeaderCountsWithSubtasks(base, statuses).get("original")?.needs_you).toBe(count - 1);
    expect(statuses.get("current")).toMatchObject({ needsYou: 1, items: [{ key: "task:step" }] });
    const sessions = [makeSession({ ...worker, state: "working", status: "working" })];
    const live = computeConversationSubtaskStatuses({ ...input, sessions, directionTree: { directions: [node] } });
    expect(live.get("original")).toMatchObject({ needsYou: count - 1, running: 1, items: [{ key: "task:parent", phase: "running" }] });
    expect(computeConversationSubtaskStatuses({ ...input, directionTree: { directions: [{ ...node, tasks: [] }] } })
      .get("original")?.needsYou).toBe(count);
    const incomplete = { ...idle, child_summary: { total: 2, open: 2, done: 0, working: 0, needs_you: 2 } };
    const partial = computeConversationSubtaskStatuses({ ...input, todos: [incomplete, moved], directionTree: { directions: [node] } });
    expect(mergeLeaderCountsWithSubtasks(base, partial).get("original")?.needs_you).toBe(count);
    const unknown = computeConversationSubtaskStatuses({ ...input, todos: [{ ...idle, idle: undefined }, moved], directionTree: { directions: [node] } });
    expect(mergeLeaderCountsWithSubtasks(base, unknown).get("original")?.needs_you).toBe(count);
    const refreshed = { ...node, counts: { ...node.counts, needs_you: 0 }, tasks: [] };
    expect(computeConversationSubtaskStatuses({ ...input, directionTree: { directions: [refreshed] } }).has("original")).toBe(false);
  });

  function recordedAgent(count: number) {
    const root = { id: taskID(parent.id), title: parent.title, manager: taskManagerID("assistant"),
      effective_direction_id: conversationID("original"), updated_at: AT };
    const idle = taskSummaryToTodo({ ...root, phase: "idle", idle: { reason: "not_started" } });
    const step = { ...root, id: taskID("child"), part_of: root.id, title: "Pick a date", quiet: true,
      notes: "", created_at: AT, done_at: null, agents: [], origin: "original" };
    const briefing = taskDetailToTodoRow({ ...step, phase: "needs_you", supervision: { supervisor: "original", state: "needs_user" },
      ask: { outcome: "decide", verdict: "Friday?", asked_at: AT, for_briefing: true } })!;
    const moved = taskDetailToTodoRow({ ...step, phase: "pending_review", supervision: { supervisor: "current", state: "user_check" },
      delivery: { state: "pr", unblock: "user" } })!;
    const owner = { machine_id: "box", session_id: "parent-worker" };
    const tree = (state: string, named = idle) => normalizeTree({ directions: [{ ...parentTree, counts: { ...parentTree.counts, needs_you: count },
      tasks: [{ ...parentTree.tasks[0], id: named.id, title: named.title, agents: [{ ...owner, title: "Check date", agent: "codex", state }] }] }] });
    return { idle, briefing, moved, owner, tree };
  }

  it.each([0, 1])("keeps a direction parent's recorded question with only hidden steps (%i anonymous)", (anonymous) => {
    const count = 1 + anonymous;
    const { idle, briefing, moved, owner, tree } = recordedAgent(count);
    const question: Interaction = { ...owner, id: "ask", kind: "question", folded_under: "original", folded_under_machine_id: "hub" };
    const badge = (child: Todo, state: string, interactions: Interaction[], named = idle) => {
      const directionTree = tree(state, named);
      const statuses = computeConversationSubtaskStatuses({ todos: [idle, child], knownConversationIds: homes, directionTree, interactions });
      const base = new Map([["original", { needs_you: count, running: false }]]);
      return mergeLeaderCountsWithSubtasks(base, statuses).get("original")?.needs_you;
    };
    for (const child of [briefing, moved]) {
      expect([badge(child, "needs_you", []), badge(child, "needs_you", [question])]).toEqual([count, count]);
      expect([badge(child, "working", []), badge(child, "working", [question])]).toEqual([anonymous, count]);
      expect(badge(child, "needs_you", [{ ...question, kind: "permission" }], child)).toBe(anonymous);
    }
  });

  it.each([0, 1])("uses the live Agent after answering while the direction tree is unchanged (%i anonymous)", (anonymous) => {
    const count = 1 + anonymous;
    const { idle, briefing, moved, owner, tree } = recordedAgent(count);
    const directionTree = tree("needs_you");
    const base = new Map([["original", { needs_you: count, running: false }]]);
    const session = makeSession({ ...owner, manager: "assistant", state: "needs_you", status: "blocked" });
    const question: Interaction = { ...owner, manager: session.manager, id: "ask", kind: "question" };
    const answer = { [question.id]: { ix: question, resolution: { answers: { "Friday?": "Yes" } }, at: Date.parse(AT) } };
    const working: Session = { ...session, state: "working", status: "active" };
    for (const todos of [[idle], [idle, briefing], [idle, moved]]) {
      const observe = createDirectionAgentWaitObserver();
      const status = (live?: Session, interactions: Interaction[] = [], answered: Record<string, AnsweredCard> = {}) => {
        const raw = withInteractionLookup(taskSessionLookup({ sessions: {}, sessionSummaries: live ? [live] : [], taskRows: {} }), interactions);
        const lookup = answeredLookup(raw, interactions, answered);
        const settledTreeAgents = observe(directionTree, raw, answered);
        const statuses = computeConversationSubtaskStatuses({ todos, knownConversationIds: homes, directionTree, interactions, lookup, settledTreeAgents, manager: "assistant" });
        return mergeLeaderCountsWithSubtasks(base, statuses).get("original");
      };
      expect(status({ ...working, machine_id: "other" })?.needs_you).toBe(count);
      const results = [status(), status(session, [question]), status(session, [], answer), status(working),
        status({ ...session, state: "idle", status: "idle" }), status(working, [{ ...question, id: "next" }], answer)];
      expect(results.map((row) => row?.needs_you)).toEqual([count, count, anonymous, anonymous, anonymous, count]);
      expect([results[2]?.running, results[3]?.running]).toEqual([true, true]);
    }
  });

  it.each([0, 1])("keeps a new question folded under the current supervisor out of the former home (%i anonymous)", (anonymous) => {
    const count = 1 + anonymous;
    const { idle, moved, owner, tree } = recordedAgent(count);
    const directionTree = tree("needs_you");
    const session = makeSession({ ...owner, manager: "assistant", state: "working", status: "active" });
    const transfer = { ...moved, agents: [{ ...owner, linked_at: AT }] };
    const status = (folded_under: string, observedWaiting: boolean) => {
      const observe = createDirectionAgentWaitObserver();
      if (observedWaiting) observe(directionTree, makeSessionLookup([{ ...session, state: "needs_you" }], []));
      const interactions: Interaction[] = [{ ...owner, manager: session.manager, id: "next", kind: "question", folded_under, folded_under_machine_id: "hub" }];
      const lookup = makeSessionLookup([session], interactions);
      const settledTreeAgents = observe(directionTree, lookup);
      return computeConversationSubtaskStatuses({
        todos: [idle, transfer], knownConversationIds: homes, directionTree, interactions, lookup, settledTreeAgents, manager: "assistant",
      });
    };
    for (const observedWaiting of [true, false]) {
      const current = status("current", observedWaiting);
      expect(current.get("current")).toMatchObject({ needsYou: 1, items: [{ key: "task:child" }] });
      expect(current.get("original")).toMatchObject({ needsYou: anonymous, running: 1, items: [{ key: "task:parent", phase: "running" }] });
      expect(status("original", observedWaiting).get("original")?.needsYou).toBe(count);
    }
  });

  it("matches an answer after the pending card is removed and before its session loads", () => {
    const { owner, tree } = recordedAgent(1);
    const directionTree = tree("needs_you");
    const question: Interaction = { ...owner, id: "ask", kind: "question", created_at: AT };
    const answered = { ask: { ix: question, resolution: { answers: { "Friday?": "Yes" } } } };
    const observe = createDirectionAgentWaitObserver();
    const lookup = makeSessionLookup([], []);
    expect(observe(directionTree, makeSessionLookup([], [question])).size).toBe(0);
    expect(observe(directionTree, lookup).size).toBe(0);
    expect(observe(directionTree, lookup, answered).size).toBe(1);
    expect(observe(null, lookup).size).toBe(0);
    expect(observe(tree("needs_you"), lookup).size).toBe(1);
    expect(observe(tree("working"), lookup).size).toBe(0);
    expect(observe(tree("needs_you"), lookup, answered).size).toBe(0);
  });

  it.each(["working", "removed"])("keeps a new tree request on the same Agent after its prior row was %s", (clear) => {
    const { idle, owner, tree } = recordedAgent(1);
    const session = makeSession({ ...owner, manager: "assistant", state: "working", status: "active" });
    const observe = createDirectionAgentWaitObserver();
    const cleared = tree("working");
    const home = cleared.directions[0];
    home.counts.needs_you = 0;
    if (clear === "removed") home.tasks = [];
    else home.tasks![0].state = "working";
    const status = (directionTree: DirectionTree, live = session) => {
      const lookup = makeSessionLookup([live], []);
      const settledTreeAgents = observe(directionTree, lookup);
      const statuses = computeConversationSubtaskStatuses({
        todos: [idle], knownConversationIds: homes, directionTree, lookup, settledTreeAgents, manager: "assistant",
      });
      return statuses.get("original")?.needsYou ?? 0;
    };
    expect(status(tree("needs_you"))).toBe(1);
    expect(status(tree("needs_you"), { ...session, state: "needs_you", status: "blocked" })).toBe(1);
    expect(status(tree("needs_you"), { ...session, state: "unknown" })).toBe(1);
    expect([status(tree("needs_you")), status(tree("needs_you"))]).toEqual([0, 0]);
    expect([status(cleared), status(tree("needs_you")), status(tree("needs_you"))]).toEqual([0, 1, 1]);
  });

  const ownKinds = ["question", "tool", "decision", "future" as NonNullable<Todo["needs"]>["kind"]] as const;
  it.each(ownKinds)("keeps a Core parent's own %s before its bound run and cards arrive", (kind) => {
    const own: Todo = { ...parent, view: undefined, phase: "needs_you", needs: { kind },
      agents: [{ machine_id: "box", session_id: "parent-worker", linked_at: AT }] };
    const statuses = computeConversationSubtaskStatuses({
      todos: [own, held], directionTree: { directions: [parentTree] }, sessions: [], interactions: [],
    });
    expect(statuses.get("original")).toMatchObject({ needsYou: 1, items: [{ key: "task:parent" }] });
  });

  it("preserves parent requests, other actionable steps and incomplete projections alongside a held step", () => {
    const other = { ...held, id: "other", quiet: false, ask: { ...held.ask!, for_briefing: false } };
    const two = { ...parent, view: { ...parent.view!, steps: { done: 0, total: 2 } } };
    const check = (root: Todo, ...others: Todo[]) => expect(computeConversationSubtaskStatuses({
      todos: [root, held, ...others], knownConversationIds: homes,
    }).get("original")).toMatchObject({ needsYou: 1, items: [{ key: "task:parent" }] });
    check({ ...parent, ask: other.ask });
    check({ ...parent, delivery: { state: "pr", unblock: "user" } });
    check({ ...parent, view: { ...parent.view!, asks: [{ id: "run:worker", kind: "question", home: "run" }] } });
    check({ ...parent, view: { ...parent.view!, asks: [{ id: "step:missing/ask", kind: "decision", home: "todo" }] } });
    check({ ...parent, view: { ...parent.view!, line: { key: "decision" } } });
    check({ ...parent, view: undefined, phase: "needs_you", ask_pending: true });
    check({ ...parent, view: undefined, phase: "needs_you", needs: { kind: "question" } });
    const unreadable = makeTodo({ id: "other", title: "Other request", origin: "original", part_of: parent.id, phase: "future" as Todo["phase"] });
    check({ ...two, view: { ...two.view, asks: [{ id: "step:other/ask", kind: "decision", home: "todo" }] } }, unreadable);
    check({ ...parent, view: undefined, phase: "needs_you" }, unreadable);
    check(two, other);
    check(two);
  });

  it("counts running + starting together when both exist and preserves pending open plans as needs_you", () => {
    const plans: Record<string, TaskPlan> = {
      "plan-open": {
        id: "plan-open",
        conversation: "dir-b",
        state: "open",
        tasks: [{ title: "Confirm rollout", prompt: "Roll out change", machine: "mac", cwd: "/repo" }],
      },
    };
    const todos: Todo[] = [
      makeTodo({ id: "t-run-1", title: "Run 1", origin: "dir-a", agents: [{ machine_id: "mac", session_id: "s1", linked_at: AT }] }),
      makeTodo({ id: "t-run-2", title: "Run 2", origin: "dir-a", agents: [{ machine_id: "mac", session_id: "s2", linked_at: AT }] }),
      makeTodo({ id: "t-start-3", title: "Start 3", origin: "dir-a", plan_id: "p-a", view: { phase: "working", section: "working", reason: "starting", rank: 0 } }),
    ];
    const sessions: Session[] = [
      makeSession({ machine_id: "mac", session_id: "s1", state: "working", status: "working" }),
      makeSession({ machine_id: "mac", session_id: "s2", state: "working", status: "working" }),
    ];
    const res = computeConversationSubtaskStatuses({
      todos,
      sessions,
      plans,
      knownConversationIds: new Set(["dir-a", "dir-b"]),
      mainId: "main",
      now: Date.parse("2026-12-22T10:05:00Z"),
    });
    expect(res.get("dir-a")).toMatchObject({ phase: "running", running: 2, starting: 1, activeCount: 3 });
    expect(res.get("dir-b")).toMatchObject({ phase: "needs_you", needsYou: 1, activeCount: 1 });

    const merged = mergeLeaderCountsWithSubtasks(new Map(), res);
    expect(merged.get("dir-a")).toEqual({ running: true, needs_you: 0 });
    expect(merged.get("dir-b")).toEqual({ running: false, needs_you: 1 });
  });

  it("stabilizes unchanged status objects so memoized rows do not re-render unnecessarily", () => {
    const first = computeConversationSubtaskStatuses({
      todos: [makeTodo({ id: "t-1", title: "Boot", origin: "dir-a", plan_id: "p1" })],
      knownConversationIds: new Set(["dir-a"]),
      mainId: "main",
      now: Date.parse("2026-12-22T10:01:00Z"),
    });
    const second = computeConversationSubtaskStatuses({
      todos: [makeTodo({ id: "t-1", title: "Boot", origin: "dir-a", plan_id: "p1" })],
      knownConversationIds: new Set(["dir-a"]),
      mainId: "main",
      now: Date.parse("2026-12-22T10:02:00Z"),
    });
    const stabilized = stabilizeSubtaskStatuses(first, second);
    expect(stabilized).toBe(first);
    expect(stabilized.get("dir-a")).toBe(first.get("dir-a"));
  });
});
