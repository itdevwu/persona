// @vitest-environment jsdom
import { act, useCallback, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { api, setToken } from "../../lib/api";
import { MANAGER_HEADER, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { getState, refreshAssistant, reset } from "../../lib/store";
import type { AssistantInfo } from "../../lib/types";
import {
  AssistantMachineControl,
  useAssistantMachine,
  useAssistantMachines,
  type AssistantMachineProfile,
} from "./AssistantMachine";

const machineScope = vi.hoisted(() => ({
  machines: [] as { id: string; name: string; online: boolean }[],
}));
vi.mock("../../lib/store", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../lib/store")>();
  return {
    ...actual,
    useStore: (select: (state: ReturnType<typeof actual.getState>) => unknown) => select({
      ...actual.getState(),
      machines: machineScope.machines,
    }),
  };
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

type Profile = AssistantMachineProfile & Pick<AssistantInfo, "conversations">;
let host: HTMLDivElement;
let root: Root;
let profile: Profile;
let reads: number;
let writes: number;
let saved: number;
let omitManager: boolean;

const flush = async () => {
  for (let i = 0; i < 10; i++) await act(async () => { await Promise.resolve(); });
};

function Harness({ initial }: { initial: Profile }) {
  const [info, setInfo] = useState<Profile | null>(initial);
  const [error, setError] = useState("");
  const machines = useAssistantMachines("assistant");
  const scopedApi: typeof api = useCallback((path, init) => api(path, {
    ...init,
    headers: { ...Object.fromEntries(new Headers(init?.headers)), [MANAGER_HEADER]: "assistant" },
  }), []);
  const machine = useAssistantMachine({
    manager: "assistant",
    info,
    setInfo,
    scopedApi,
    setError,
    onSaved: () => { saved++; },
  });
  return <>
    <AssistantMachineControl
      manager="assistant"
      info={info}
      machines={machines}
      saving={machine.saving}
      onChange={(id) => void machine.save(id)}
    />
    {error && <p role="alert">{error}</p>}
  </>;
}

async function render(initial: Profile) {
  await act(async () => { root.render(<Harness initial={initial} />); });
  await flush();
}

async function choose(machineId: string) {
  const control = host.querySelector("select")!;
  const setter = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!;
  await act(async () => {
    setter.call(control, machineId);
    control.dispatchEvent(new Event("change", { bubbles: true }));
    await Promise.resolve();
  });
  await flush();
}

beforeEach(async () => {
  localStorage.clear();
  resetManagerChoice();
  setRosterDefault("assistant");
  reset();
  setToken("test-token");
  await initI18n("en");
  profile = { manager: "assistant", machine_id: "office", conversations: [] };
  reads = 0;
  writes = 0;
  saved = 0;
  omitManager = false;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  machineScope.machines = [
    { id: "office", name: "Office", online: true },
    { id: "laptop", name: "Laptop", online: false },
  ];
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), "http://localhost");
    if (url.pathname !== "/api/v1/assistant") return Response.json({ error: "not found" }, { status: 404 });
    const body = omitManager ? { ...profile, manager: undefined } : profile;
    if ((init?.method ?? "GET").toUpperCase() === "PUT") {
      writes++;
      const patch = JSON.parse(String(init?.body)) as { machine_id: string };
      profile = { ...profile, machine_id: patch.machine_id };
      return Response.json(omitManager ? { ...profile, manager: undefined } : profile);
    }
    reads++;
    return Response.json(body);
  }));
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  reset();
  resetManagerChoice();
  setToken("");
  localStorage.clear();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe("assistant default computer reconciliation", () => {
  it("refreshes the global assistant after a save", async () => {
    await act(async () => { await refreshAssistant(); });
    expect(getState().assistant?.machine_id).toBe("office");
    await render(getState().assistant!);

    await choose("laptop");

    expect(writes).toBe(1);
    expect(reads).toBe(2);
    expect(getState().assistant?.machine_id).toBe("laptop");
    expect(saved).toBe(1);
  });

  it("accepts a legacy profile and save response without a manager stamp", async () => {
    omitManager = true;
    await render({ machine_id: "office", conversations: [] });
    expect(host.querySelector("select")!.disabled).toBe(false);

    await choose("laptop");

    expect(writes).toBe(1);
    expect(saved).toBe(1);
    expect(host.querySelector("select")!.value).toBe("laptop");
    expect(host.querySelector("select")!.disabled).toBe(false);
    expect(host.querySelector('[role="alert"]')).toBeNull();
  });
});
