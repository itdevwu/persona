import { describe, expect, it } from "vitest";
import {
  computeConversationSubtaskStatuses,
  mergeLeaderCountsWithSubtasks,
  stabilizeSubtaskStatuses,
} from "./conversation-subtask-status";
import type { DirectionTree } from "./direction-tree";
import type { TaskPlan } from "./feed";
import type { Todo } from "./todos";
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
