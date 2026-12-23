// @vitest-environment jsdom
// A task that waits before its Agent is started, in the In progress tray: it says what it waits on and its mark is still.
import { act, Suspense } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it } from "vitest";
import { initI18n, t } from "../../i18n";
import { loadPages } from "../../lib/lazy-page";
import { getState, reset } from "../../lib/store";
import type { Todo } from "../../lib/todos";
import { ProgressTaskRow } from "./TaskRows";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const now = "2026-12-22T08:00:00Z";
let host: HTMLDivElement;
let root: Root;

async function renderRow(more: Record<string, unknown>) {
  const todo = { id: "todo_notes", title: "Publish the release notes", plan_id: "plan_1", created_at: now, updated_at: now, ...more } as unknown as Todo;
  Object.assign(getState(), {
    assistant: { manager: "assistant", main: "conv-main", collaboration_roles: false, conversations: [] },
    todos: [todo], sessions: {}, interactions: [], answered: [], sessionSummaries: [],
  });
  await act(async () => {
    root.render(
      <Suspense fallback={null}>
        <ProgressTaskRow card={{ id: "card_1", todo_id: todo.id, at: now, updated_at: now, state: "working" }} conversation="conv-main" countsOpen />
      </Suspense>,
    );
  });
  return host.querySelector<HTMLElement>("[data-task-slot='card_1']")!;
}
const status = () => host.querySelector<HTMLElement>("[data-task-status]")!;

beforeAll(() => loadPages(), 60_000);

beforeEach(async () => {
  await initI18n("en");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
});

describe("a task that waits before it starts", () => {
  it.each([
    ["another task", { kind: "todo_handoff", waiting_on: "Release verification", handoff_todo_id: "todo_check" }, "task-wait.kind_todo_handoff"],
    ["something unnamed, as the Core list sends a pull request or a manual check", { kind: "todo_handoff" }, "task-wait.kind_todo_handoff"],
    ["a date", { kind: "date", waiting_on: "2026-12-24" }, "task-wait.kind_date"],
    ["something outside", { kind: "external_event", waiting_on: "The deploy" }, "task-wait.kind_external_event"],
  ] as const)("says it waits on %s, not Starting, with a still mark", async (_what, wait, label) => {
    const row = await renderRow({ phase: "waiting", wait });
    expect(status().textContent).toBe(t(label));
    expect(row.querySelector("[data-shape='arc']")).toBeNull();
    expect(host.querySelector("[data-wait-target]")).not.toBeNull();
  });

  it("still says Starting, turning, when nothing holds the start", async () => {
    const row = await renderRow({});
    expect(status().textContent).toBe(t("assistant-tasks.status_starting"));
    expect(row.querySelector("[data-shape='arc']")).not.toBeNull();
  });

  it("lines the wait up with the title, past the mark's column", async () => {
    const row = await renderRow({ wait: { kind: "todo_handoff", waiting_on: "Release verification" } });
    // the row: 12px, a 16px mark, a 12px gap; the wait under it starts at the same 40px
    expect(row.className).toMatch(/(^| )px-3( |$)/);
    expect(row.className).toMatch(/(^| )gap-3( |$)/);
    expect(row.querySelector("[data-task-mark]")!.className).toMatch(/(^| )w-4( |$)/);
    expect(host.querySelector("[data-task-wait-info]")!.parentElement!.className).toMatch(/(^| )pl-10( |$)/);
  });
});
