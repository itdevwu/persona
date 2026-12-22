import { describe, expect, it } from "vitest";
import type { Todo } from "../../lib/todos";
import { conversationTasks } from "./ConversationTasksPanel";
import { assistantEntries } from "../../lib/assistant-entries";

function task(id: string, fields: Partial<Todo>): Todo {
  return { id, title: id, created_at: "", updated_at: "", ...fields };
}

describe("conversation tasks", () => {
  it("includes tasks dispatched by the main chat and tasks supervised by it, once each", () => {
    const supervised: NonNullable<Todo["supervision"]> = { supervisor: "main", done_when: [], round: 0, reviews: [] };
    const todos = [
      task("dispatched", { origin: "main", supervision: { ...supervised, supervisor: "background" } }),
      task("supervised", { origin: "other", supervision: supervised }),
      task("both", { origin: "main", supervision: supervised }),
      task("unrelated", { origin: "other" }),
      task("other-manager", { origin: "main", manager: "another" }),
    ];
    expect(conversationTasks(todos, "main", "home", "home").map((todo) => todo.id))
      .toEqual(["dispatched", "supervised", "both"]);
  });

  it("keeps a quiet task the main chat originated in its Needs you while another conversation supervises it (#38861)", () => {
    const at = "2026-12-01T01:00:00Z";
    const handedOff = task("handed-off", {
      title: "Choose the launch date", origin: "main", quiet: true, created_at: at, updated_at: at,
      supervision: { supervisor: "other", state: "needs_user", reviews: [{ at, verdict: "needs_user" }] },
      ask: { outcome: "decide", verdict: "Needs your decision", asked_at: at },
      view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
    });
    const forPanel = assistantEntries({ conversation: "main", main: "main", todos: [handedOff], sessions: [], interactions: [], plans: {}, feed: [], now: Date.parse(at), cards: [{ id: "task:handed-off", todo_id: "handed-off", at, updated_at: at, state: "not_started" }] });
    expect(forPanel.needsYou.map((item) => item.key)).toEqual(["task:handed-off"]);
    // the origin conversation still does not own it
    const origin = assistantEntries({ conversation: "c1", main: "main", todos: [handedOff], sessions: [], interactions: [], plans: {}, feed: [], now: Date.parse(at) });
    expect(origin.needsYou).toEqual([]);
  });

  it("homes an expired todo_ask_ question in its asking conversation only (#1617)", () => {
    const asked = task("todo_ask_ix1", { ask: { verdict: "Q", asked_at: "", ask_conversation: "c-asker" } });
    const todos = [asked, task("todo_ask_ix2", { ask: { verdict: "Q2", asked_at: "", ask_conversation: "c-other" } })];
    expect(conversationTasks(todos, "c-asker", "home", "home").map((todo) => todo.id)).toEqual(["todo_ask_ix1"]);
    expect(conversationTasks(todos, "c-other", "home", "home").map((todo) => todo.id)).toEqual(["todo_ask_ix2"]);
  });
});
