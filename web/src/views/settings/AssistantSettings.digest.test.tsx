// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => { window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {} })) as typeof window.matchMedia; });
vi.mock("../../ui/Markdown", () => ({ Markdown: () => null }));
vi.mock("../../lib/managers", () => ({
  useRoster: () => ({ default: "assistant", managers: [{ id: "assistant", name: "Personal" }] }),
  managerOrder: (r: { managers: unknown[] }) => r.managers,
  managerOf: () => null,
}));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }), PersonaAvatar: () => null }));
vi.mock("./Skills", () => ({ SkillsGroup: () => null }));
vi.mock("../../lib/store", () => ({ useStore: () => [], getState: () => ({ assistant: null }), refreshAssistant: vi.fn(), onHubEvent: () => () => {} }));
import { initI18n, t } from "../../i18n";
import { resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { AssistantSettings } from "./AssistantSettings";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let root: Root;
let host: HTMLDivElement;
let stored: Record<string, unknown>;
let delayedSetting: Promise<Response> | undefined;
let writes: Record<string, unknown>[];
const json = (value: unknown) => new Response(JSON.stringify(value));
const flush = async () => { for (let i = 0; i < 10; i++) await act(async () => { await Promise.resolve(); }); };
const click = async (node: HTMLElement) => { await act(async () => { node.click(); }); await flush(); };

beforeEach(async () => {
  await initI18n("en");
  history.replaceState(null, "", "/settings?tab=persona");
  resetManagerChoice(); setRosterDefault("assistant");
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
  stored = {
    manager: "assistant", notes: "", main_supervises_own_tasks: false, auto_supervision_mode: "all",
    supervision_triage: false, delivery_gate: "merged", orchestration_policy: "guided", claude_interactive: false,
    supervision_digest_enabled: false, supervision_batch_minutes: 10,
    supervision_todo_interval_minutes: 10, supervision_dedup_window_minutes: 30,
  };
  delayedSetting = undefined;
  writes = [];
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = String(input).split("?")[0];
    if (path.endsWith("/assistant")) {
      if (init?.method === "PUT") {
        const body = JSON.parse(String(init.body)); writes.push(body);
        if (delayedSetting && !body.timezone) return delayedSetting;
        stored = { ...stored, ...body };
      }
      return json(stored);
    }
    if (path.endsWith("/tasks")) return json({ tasks: [] });
    if (path.endsWith("/memory")) return json({ files: [] });
    throw new Error(`Unexpected path: ${path}`);
  }));
});
afterEach(() => { act(() => root.unmount()); host.remove(); vi.unstubAllGlobals(); });

async function renderAdvanced() {
  await act(async () => root.render(<AssistantSettings />));
  await flush();
  const button = host.querySelector<HTMLButtonElement>('[data-settings-group="advanced-automation"] button[aria-expanded="false"]');
  if (button) await click(button);
}

describe("supervision digest settings", () => {
  it.each(["supervision-digest", "stale-todo-enabled"])("rolls back only %s after a time zone save", async (anchor) => {
    Object.assign(stored, {
      timezone: "Asia/Shanghai", timezone_picked: true,
      stale_todo_enabled: false, stale_todo_after_minutes: 10,
      stale_todo_brief_after_minutes: 20, stale_todo_owner_after_minutes: 30,
    });
    let fail!: (response: Response) => void;
    delayedSetting = new Promise(resolve => { fail = resolve; });
    await renderAdvanced();
    const toggle = host.querySelector<HTMLButtonElement>(`[data-settings-row="${anchor}"] [role="switch"]`)!;
    await click(toggle);
    expect(toggle.getAttribute("aria-checked")).toBe("true");
    const trigger = host.querySelector<HTMLButtonElement>('[data-settings-row="assistant-timezone"] button')!;
    await click(trigger);
    const tokyo = [...document.querySelectorAll<HTMLElement>('[role="option"]')].find(option => option.textContent?.includes("Asia/Tokyo"));
    await click(tokyo!);
    expect(stored.timezone).toBe("Asia/Tokyo");
    expect(trigger.textContent).toContain("Asia/Tokyo");
    await act(async () => fail(new Response("offline", { status: 500 })));
    expect(toggle.getAttribute("aria-checked")).toBe("false");
    expect(trigger.textContent).toContain("Asia/Tokyo");
  });

  it("hides on a hub without the fields", async () => {
    delete stored.supervision_digest_enabled;
    await renderAdvanced();
    expect(host.querySelector('[data-settings-row="supervision-digest"]')).toBeNull();
  });

  it("writes the switch and all three minute values with hub-confirmed readback", async () => {
    await renderAdvanced();
    const toggle = host.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${t("settings-assistantsettings.supervision_digest")}"]`)!;
    expect(toggle.getAttribute("aria-checked")).toBe("false");
    expect(host.querySelector('[data-settings-row="supervision-batch-minutes"]')).toBeNull();
    await click(toggle);
    expect(writes).toEqual([{ supervision_digest_enabled: true }]);
    expect(toggle.getAttribute("aria-checked")).toBe("true");
    for (const [anchor, label, value] of [
      ["supervision-batch-minutes", "supervision_digest_batch", "15"],
      ["supervision-todo-interval-minutes", "supervision_digest_todo_interval", "7"],
      ["supervision-dedup-window-minutes", "supervision_digest_dedup_window", "9"],
    ] as const) {
      const input = host.querySelector<HTMLInputElement>(`[data-settings-row="${anchor}"] input[aria-label="${t(`settings-assistantsettings.${label}`)}"]`)!;
      expect(input.min).toBe("0"); expect(input.max).toBe("1440");
      await act(async () => {
        input.focus();
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, value);
        input.dispatchEvent(new Event("input", { bubbles: true }));
      });
      await act(async () => { input.blur(); });
      await flush();
    }
    expect(writes.slice(1)).toEqual([
      { supervision_batch_minutes: 15 },
      { supervision_todo_interval_minutes: 7 },
      { supervision_dedup_window_minutes: 9 },
    ]);
    expect(stored).toMatchObject({ supervision_digest_enabled: true, supervision_batch_minutes: 15,
      supervision_todo_interval_minutes: 7, supervision_dedup_window_minutes: 9 });
  });
});
