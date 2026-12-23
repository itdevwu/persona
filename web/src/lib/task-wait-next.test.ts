// What a waiting task says will happen next (lib/task-wait-next.ts): each promise only where the manager keeps it.
import { describe, expect, it } from "vitest";
import type { TaskPlan } from "./feed";
import { waitNext } from "./task-wait-next";
import type { Todo } from "./todos";

const AT = "2026-12-22T08:00:00Z";
const wait = { kind: "todo_handoff", waiting_on: "Release verification", handoff_todo_id: "check" };
const row = (more: Record<string, unknown> = {}) => ({ id: "notes", title: "Release notes", created_at: AT, updated_at: AT, phase: "waiting", wait, ...more }) as unknown as Todo;
const plan = (queue?: { key?: string; reason: string; claimed?: boolean }, state = "started") => ({ p: { id: "p", conversation: "main", state, created_at: AT,
  tasks: [{ title: "Release notes", prompt: "", machine: "m", cwd: "/demo", todo_id: "notes", queue }] } }) as unknown as Record<string, TaskPlan>;

describe("waitNext", () => {
  it("says a planned task starts by itself only while its plan's queue holds it for what it waits for", () => {
    expect(waitNext(row(), plan({ key: "todo_blockers", reason: "Waiting" }), "all")).toBe("auto");
    expect(waitNext(row({ phase: undefined, view: { section: "waiting", phase: "waiting", reason: "parked" }, wait: { kind: "pr_merge", waiting_on: "PR #7" } }), plan({ key: "todo_blockers", reason: "Waiting" }), "off")).toBe("auto");
    // the Core list folds a pull request or a manual check that holds the start into a wait on other work, unnamed
    expect(waitNext(row({ wait: { kind: "todo_handoff" } }), plan({ key: "todo_blockers", reason: "Waiting" }), "off")).toBe("auto");
    // … and does not say that the task is parked: a date or a reply is no wait its plan's queue ends
    for (const kind of ["date", "person_reply", "external_event", "parked"]) {
      expect(waitNext(row({ wait: { kind, reason: "Later" } }), plan({ key: "todo_blockers", reason: "Waiting" }), "all"), kind).toBeUndefined();
    }
    expect(waitNext(row(), plan({ key: "request_prerequisites", reason: "Waiting" }), "all")).toBe("accepted");
    // another reason to queue, or a start already on its way
    expect(waitNext(row(), plan({ key: "assistant-tasks.admission_load", reason: "Busy" }), "all")).toBeUndefined();
    expect(waitNext(row(), plan({ key: "todo_blockers", reason: "Waiting", claimed: true }), "all")).toBeUndefined();
  });

  it("says Persona is told when its plan is here and does not queue it, unless the owner turned that off or nobody knows", () => {
    expect(waitNext(row(), plan(), "all")).toBe("told");
    expect(waitNext(row(), plan(), "outcomes")).toBe("told");
    expect(waitNext(row(), plan(), "off")).toBeUndefined();
    expect(waitNext(row(), plan(), undefined)).toBeUndefined();
    // a To-dos row lists its own links
    expect(waitNext(row({ phase: undefined, after: ["check"] }), plan(), "all")).toBe("told");
    expect(waitNext(row({ phase: undefined, after: ["other"] }), plan(), "all")).toBeUndefined();
    expect(waitNext(row({ phase: undefined }), plan(), "all")).toBeUndefined();
    // … and may carry the phase its Agent reported, which is not the Core one
    expect(waitNext(row({ view: { section: "waiting", phase: "waiting", reason: "parked" } }), plan(), "all")).toBeUndefined();
    // its own Agent is on it, or it waits on nothing named
    expect(waitNext(row({ agents: [{ machine_id: "m", session_id: "s", linked_at: AT }] }), plan(), "all")).toBeUndefined();
    expect(waitNext(row({ wait: { kind: "todo_handoff" } }), plan(), "all")).toBeUndefined();
  });

  it("says nothing while its plan waits for the owner's Start, or while its request may ask for an acceptance first", () => {
    expect(waitNext(row(), plan(undefined, "open"), "all")).toBeUndefined();
    expect(waitNext(row({ part_of: "request" }), plan(), "all")).toBeUndefined();
    // a queue says which of the two it waits for
    expect(waitNext(row({ part_of: "request" }), plan({ key: "request_prerequisites", reason: "Waiting" }), "all")).toBe("accepted");
    expect(waitNext(row({ part_of: "request" }), plan({ key: "todo_blockers", reason: "Waiting" }), "all")).toBe("auto");
  });

  it("says nothing while the page does not have its plan: that one may start it by itself", () => {
    // the task list sends no plan_id, so such a row looks like one that has no plan
    for (const more of [{}, { plan_id: "elsewhere" }, { part_of: "request" }, { phase: undefined, after: ["check"] }]) {
      expect(waitNext(row(more), {}, "all"), JSON.stringify(more)).toBeUndefined();
    }
  });

  it("promises nothing behind a task that was cancelled or did not start: that one holds it until somebody acts", () => {
    const other = (more: Record<string, unknown>) => ({ id: "check", title: "Release verification", created_at: AT, updated_at: AT, ...more }) as unknown as Todo;
    for (const queue of [{ key: "todo_blockers", reason: "Waiting" }, { key: "request_prerequisites", reason: "Waiting" }, undefined]) {
      for (const more of [{ phase: "cancelled", cancelled_at: AT }, { phase: "idle", idle: { reason: "start_failed" } }, { start_error: "Offline" }, { phase: "done", done_at: AT, failed_start_superseded: true }]) {
        expect(waitNext(row(), plan(queue), "all", other(more)), JSON.stringify([queue, more])).toBeUndefined();
      }
      expect(waitNext(row(), plan(queue), "all", other({ phase: "working" })), JSON.stringify(queue)).toBeDefined();
    }
  });

  it("says a result asked of another task comes back to Persona's review", () => {
    const parked = { supervisor: "main", state: "parked", parked: { reason: "", waiting_on: "todo_handoff", handoff: { todo_id: "check", title: "Release verification", check: "Sign-in works" } } };
    expect(waitNext(row({ supervision: parked }), {}, "all")).toBe("handoff");
    expect(waitNext(row({ supervision: parked, wait: undefined }), {}, "all")).toBe("handoff");
    // the answer still arrives with supervision messages off, but nobody is asked to look at it
    expect(waitNext(row({ supervision: parked }), {}, "off")).toBeUndefined();
    expect(waitNext(row({ supervision: { ...parked, parked: { reason: "Later", waiting_on: "date" } } }), {}, "all")).toBeUndefined();
  });

  it("promises nothing for a closed task, one that did not start, a subtask's wait or a task that does not wait", () => {
    for (const more of [{ done_at: AT }, { start_error: "Offline" }, { wait: { ...wait, step: "Second step" } }, { wait: undefined }]) {
      expect(waitNext(row(more), plan({ key: "todo_blockers", reason: "Waiting" }), "all")).toBeUndefined();
    }
  });
});
