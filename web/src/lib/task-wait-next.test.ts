// What a waiting task says will happen next (lib/task-wait-next.ts): each promise only where the manager keeps it.
import { describe, expect, it } from "vitest";
import type { TaskPlan } from "./feed";
import { waitNext } from "./task-wait-next";
import type { Todo } from "./todos";

const AT = "2026-12-22T08:00:00Z";
const wait = { kind: "todo_handoff", waiting_on: "Release verification", handoff_todo_id: "check" };
const row = (more: Record<string, unknown> = {}) => ({ id: "notes", title: "Release notes", created_at: AT, updated_at: AT, phase: "waiting", wait, ...more }) as unknown as Todo;
/** The plan that made the row's task; a queue names the task it waits for, unless it says otherwise. */
const plan = (queue?: { key?: string; reason: string; claimed?: boolean; blockers?: string[] }, state = "started", more: Record<string, unknown> = {}) => ({ p: { id: "p", conversation: "main", state, created_at: AT,
  tasks: [{ title: "Release notes", prompt: "", machine: "m", cwd: "/demo", todo_id: "notes", queue: queue && { blockers: ["check"], ...queue }, ...more }] } }) as unknown as Record<string, TaskPlan>;
const other = (more: Record<string, unknown> = { phase: "working" }, id = "check") => ({ id, title: "Release verification", created_at: AT, updated_at: AT, ...more }) as unknown as Todo;
/** What the page has of the other tasks: the one the row waits for is being worked on, unless a test says otherwise. */
const next = (todo: Todo, plans: Record<string, TaskPlan>, supervision: string | undefined, others: Todo[] = [other()]) =>
  waitNext(todo, plans, supervision, (id) => others.find((t) => t.id === id));

describe("waitNext", () => {
  it("says a planned task starts by itself only while its plan's queue holds it for what it waits for", () => {
    expect(next(row(), plan({ key: "todo_blockers", reason: "Waiting" }), "all")).toBe("auto");
    // with supervision messages off too
    expect(next(row(), plan({ key: "todo_blockers", reason: "Waiting" }), "off")).toBe("auto");
    // the Core list does not say that the task is parked: a date or a reply is no wait its plan's queue ends
    for (const kind of ["date", "person_reply", "external_event", "parked"]) {
      expect(next(row({ wait: { kind, reason: "Later" } }), plan({ key: "todo_blockers", reason: "Waiting" }), "all"), kind).toBeUndefined();
    }
    expect(next(row(), plan({ key: "request_prerequisites", reason: "Waiting" }), "all")).toBe("accepted");
    // another reason to queue, or a start already on its way
    expect(next(row(), plan({ key: "assistant-tasks.admission_load", reason: "Busy" }), "all")).toBeUndefined();
    expect(next(row(), plan({ key: "todo_blockers", reason: "Waiting", claimed: true }), "all")).toBeUndefined();
  });

  it("says Persona is told when its plan is here and does not queue it, unless the owner turned that off or nobody knows", () => {
    expect(next(row(), plan(), "all")).toBe("told");
    expect(next(row(), plan(), "outcomes")).toBe("told");
    expect(next(row(), plan(), "off")).toBeUndefined();
    expect(next(row(), plan(), undefined)).toBeUndefined();
    // a To-dos row lists its own links
    expect(next(row({ phase: undefined, after: ["check"] }), plan(), "all")).toBe("told");
    expect(next(row({ phase: undefined, after: ["other"] }), plan(), "all")).toBeUndefined();
    expect(next(row({ phase: undefined }), plan(), "all")).toBeUndefined();
    // … and may carry the phase its Agent reported, which is not the Core one
    expect(next(row({ view: { section: "waiting", phase: "waiting", reason: "parked" } }), plan(), "all")).toBeUndefined();
    // its own Agent is on it, or it waits on nothing named
    expect(next(row({ agents: [{ machine_id: "m", session_id: "s", linked_at: AT }] }), plan(), "all")).toBeUndefined();
    expect(next(row({ wait: { kind: "todo_handoff" } }), plan(), "all")).toBeUndefined();
  });

  it("says nothing while its plan waits for the owner's Start, or while its request may ask for an acceptance first", () => {
    expect(next(row(), plan(undefined, "open"), "all")).toBeUndefined();
    expect(next(row({ part_of: "request" }), plan(), "all")).toBeUndefined();
    // a queue says which of the two it waits for
    expect(next(row({ part_of: "request" }), plan({ key: "request_prerequisites", reason: "Waiting" }), "all")).toBe("accepted");
    expect(next(row({ part_of: "request" }), plan({ key: "todo_blockers", reason: "Waiting" }), "all")).toBe("auto");
  });

  it("says nothing while the page does not have its plan: that one may start it by itself", () => {
    // the task list sends no plan_id, so such a row looks like one that has no plan
    for (const more of [{}, { plan_id: "elsewhere" }, { part_of: "request" }, { phase: undefined, after: ["check"] }]) {
      expect(next(row(more), {}, "all"), JSON.stringify(more)).toBeUndefined();
    }
  });

  const held = [{ key: "todo_blockers", reason: "Waiting" }, { key: "request_prerequisites", reason: "Waiting" }, undefined];
  const stuck = [{ phase: "cancelled", cancelled_at: AT }, { phase: "idle", idle: { reason: "start_failed" } }, { start_error: "Offline" }, { phase: "done", done_at: AT, failed_start_superseded: true }];

  it("promises nothing behind a task that was cancelled or did not start: that one holds it until somebody acts", () => {
    for (const queue of held) {
      for (const more of stuck) {
        expect(next(row(), plan(queue), "all", [other(more)]), JSON.stringify([queue, more])).toBeUndefined();
      }
      expect(next(row(), plan(queue), "all"), JSON.stringify(queue)).toBeDefined();
    }
  });

  it("asks that of every task it still waits for, not only of the one its row names", () => {
    const both = row({ waits_for: [{ id: "check" }, { id: "badges" }] });
    const list = (done = false) => ({ prerequisites: [{ todo_id: "check", done: false }, { todo_id: "badges", done }] });
    for (const queue of held.map((q) => q && { ...q, blockers: ["check", "badges"] })) {
      expect(next(both, plan(queue, "started", list()), "all", [other(), other(undefined, "badges")]), JSON.stringify(queue)).toBeDefined();
      for (const more of stuck) {
        expect(next(both, plan(queue, "started", list()), "all", [other(), other(more, "badges")]), JSON.stringify([queue, more])).toBeUndefined();
      }
      // one the page does not have: nobody here knows how it stands
      expect(next(both, plan(queue, "started", list()), "all"), JSON.stringify(queue)).toBeUndefined();
    }
    // … unless the manager says that one is done
    expect(next(row(), plan(undefined, "started", list(true)), "all")).toBe("told");
    expect(next(row({ phase: undefined, after: ["check", "badges"] }), plan(undefined, "started", list(true)), "all")).toBe("told");
    // … and not when that one was done, and was then cancelled: the page's own row is the newer word
    for (const more of stuck) {
      expect(next(row(), plan(undefined, "started", list(true)), "all", [other(), other(more, "badges")]), JSON.stringify(more)).toBeUndefined();
      expect(next(row(), plan({ key: "todo_blockers", reason: "Waiting" }, "started", list(true)), "all", [other(), other(more, "badges")]), JSON.stringify(more)).toBeUndefined();
    }
    // a To-dos row's own links count, listed by the plan or not
    expect(next(row({ phase: undefined, after: ["check", "badges"] }), plan(), "all", [other(), other({ start_error: "Offline" }, "badges")])).toBeUndefined();
  });

  it("promises nothing while it waits for what is no task here, or while its queue has yet to name anything", () => {
    for (const blockers of [["https://github.com/acme/site/pull/7"], ["check", "https://github.com/acme/site/pull/7"], [], undefined]) {
      expect(next(row(), plan({ key: "todo_blockers", reason: "Waiting", blockers }), "all"), JSON.stringify(blockers)).toBeUndefined();
    }
  });

  it("reads what was added after the task was queued from its row, as the queue keeps its first list", () => {
    const queued = plan({ key: "todo_blockers", reason: "Waiting" });
    // the Core list leaves a pull request or a manual check unnamed; a To-dos row has it as its wait or among its blockers
    expect(next(row({ wait: { kind: "todo_handoff" } }), queued, "all")).toBeUndefined();
    const full = { phase: undefined, view: { section: "waiting", phase: "waiting", reason: "parked" } };
    expect(next(row({ ...full, wait: { kind: "pr_merge", waiting_on: "PR #7" } }), queued, "all")).toBeUndefined();
    const blocker = (kind: string, target_ref: string) => ({ id: target_ref, kind, target_ref, state: "active" });
    expect(next(row({ ...full, active_blockers: [blocker("todo_done", "check")] }), queued, "all")).toBe("auto");
    expect(next(row({ ...full, active_blockers: [blocker("todo_done", "check"), blocker("external_pr", "acme/site#7")] }), queued, "all")).toBeUndefined();
    // a second task, named by either kind of row
    for (const more of [{ waits_for: [{ id: "check" }, { id: "badges" }] }, { ...full, active_blockers: [blocker("todo_done", "check"), blocker("todo_done", "badges")] }]) {
      expect(next(row(more), queued, "all", [other(), other(undefined, "badges")]), JSON.stringify(more)).toBe("auto");
      expect(next(row(more), queued, "all", [other(), other({ phase: "cancelled", cancelled_at: AT }, "badges")]), JSON.stringify(more)).toBeUndefined();
    }
  });

  it("does not count on a task that was closed while the manager goes on waiting for it", () => {
    const gate = { key: "request_prerequisites", reason: "Waiting" };
    const start = { key: "todo_blockers", reason: "Waiting" };
    const closed = { phase: "done", done_at: AT };
    // the row still waits for it: its request asks for an acceptance too, or the plan here is older than the row
    for (const done of [false, true]) {
      for (const queue of [gate, start, undefined]) {
        const plans = plan(queue, "started", { prerequisites: [{ todo_id: "check", done }] });
        expect(next(row(), plans, "all", [other(closed)]), JSON.stringify([done, queue])).toBeUndefined();
        expect(next(row(), plans, "all", []), JSON.stringify([done, queue])).toBeUndefined();
      }
    }
    // one its row no longer waits for: done is enough, unless the request asks for the acceptance
    const both = ["check", "badges"];
    const others = [other(), other(closed, "badges")];
    expect(next(row(), plan({ ...start, blockers: both }), "all", others)).toBe("auto");
    expect(next(row(), plan({ ...gate, blockers: both }), "all", others)).toBeUndefined();
    expect(next(row(), plan(gate, "started", { prerequisites: [{ todo_id: "badges", done: true }] }), "all", others)).toBe("accepted");
  });

  it("promises nothing behind an approved start whose link was taken away: it is held to what was approved", () => {
    const gate = { key: "request_prerequisites", reason: "Waiting" };
    const others = [other(), other(undefined, "badges")];
    // every task is under way, and the row waits for the one only
    expect(next(row(), plan({ ...gate, blockers: ["badges"] }), "all", others)).toBeUndefined();
    expect(next(row({ waits_for: [{ id: "check" }, { id: "badges" }] }), plan({ ...gate, blockers: ["check", "badges"] }), "all", others)).toBe("accepted");
    // the other queue goes by the links as they are
    expect(next(row(), plan({ key: "todo_blockers", reason: "Waiting", blockers: ["check", "badges"] }), "all", others)).toBe("auto");
  });

  it("says a result asked of another task comes back to Persona's review", () => {
    const parked = { supervisor: "main", state: "parked", parked: { reason: "", waiting_on: "todo_handoff", handoff: { todo_id: "check", title: "Release verification", check: "Sign-in works" } } };
    expect(next(row({ supervision: parked }), {}, "all")).toBe("handoff");
    expect(next(row({ supervision: parked, wait: undefined }), {}, "all")).toBe("handoff");
    // the answer still arrives with supervision messages off, but nobody is asked to look at it
    expect(next(row({ supervision: parked }), {}, "off")).toBeUndefined();
    expect(next(row({ supervision: { ...parked, parked: { reason: "Later", waiting_on: "date" } } }), {}, "all")).toBeUndefined();
  });

  it("promises nothing for a closed task, one that did not start, a subtask's wait or a task that does not wait", () => {
    for (const more of [{ done_at: AT }, { start_error: "Offline" }, { wait: { ...wait, step: "Second step" } }, { wait: undefined }]) {
      expect(next(row(more), plan({ key: "todo_blockers", reason: "Waiting" }), "all")).toBeUndefined();
    }
  });
});
