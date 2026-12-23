// @vitest-environment jsdom
// Covers NewSegmentDialog loading feedback (dialog stays open while preparing), idle zero-turn active
// segment carry-mode switching (backed by ReplaceIdleOperation), and non-replaceable/busy states.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Session } from "../../lib/types";

const mocks = vi.hoisted(() => ({
  read: vi.fn(),
  waitForSwitch: vi.fn(),
  api: vi.fn(),
  toast: vi.fn(),
}));
vi.mock("../../lib/api", async (orig) => {
  const real = await orig<typeof import("../../lib/api")>();
  return { ...real, api: mocks.api };
});
vi.mock("../../lib/conversation-switch", async (orig) => {
  const real = await orig<typeof import("../../lib/conversation-switch")>();
  return { ...real, conversationSwitchState: mocks.read, waitForConversationSwitch: mocks.waitForSwitch };
});
vi.mock("../../ui/atoms", async (orig) => {
  const real = await orig<typeof import("../../ui/atoms")>();
  return { ...real, toast: mocks.toast };
});
vi.mock("../../lib/store", () => ({
  useStore: (selector: (s: unknown) => unknown) => selector({ assistant: { leaders: [] } }),
}));

import { NewSegmentDialog } from "./NewSegmentDialog";
import { t } from "../../i18n";

const SESSION = { machine_id: "hub", session_id: "c1", title: "Demo", assistant: true } as Session;

let root: Root;
let host: HTMLDivElement;
beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  mocks.read.mockReset();
  mocks.waitForSwitch.mockReset();
  mocks.api.mockReset();
  mocks.toast.mockReset();
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
});

const flush = () => act(async () => { await new Promise((r) => setTimeout(r, 0)); });
const dialog = () => document.querySelector<HTMLElement>('[role="dialog"]');
const buttonByText = (text: string) =>
  Array.from(document.querySelectorAll<HTMLButtonElement>("button")).find((b) => b.textContent?.includes(text));
const optionButtons = () => Array.from(document.querySelectorAll<HTMLButtonElement>("button")).filter(
  (b) => b.textContent?.includes(t("assistant-assistantchat.segment_summary"))
    || b.textContent?.includes(t("assistant-assistantchat.segment_none"))
    || b.textContent?.includes(t("assistant-assistantchat.segment_starting"))
    || b.textContent?.includes(t("personaassistant.retry")),
);

describe("NewSegmentDialog", () => {
  it("keeps the dialog open with inline loading state while preparing, then closes cleanly on completion", async () => {
    mocks.read.mockResolvedValue({ enabled: true, epoch: 11, reference_carry: true, switch: null });
    let finishWait!: () => void;
    mocks.api.mockResolvedValue({});
    mocks.waitForSwitch.mockImplementation(() => new Promise<void>((resolve) => { finishWait = resolve; }));
    const onClose = vi.fn();

    act(() => root.render(<NewSegmentDialog open session={SESSION} blocked={false} onClose={onClose} />));
    await flush();

    const continueBtn = buttonByText(t("assistant-assistantchat.segment_summary"))!;
    act(() => continueBtn.click());
    await flush();

    // Dialog remains mounted with inline loading state on the chosen action and dismissal blocked.
    expect(dialog()).not.toBeNull();
    const busyBtn = buttonByText(t("assistant-assistantchat.segment_starting"));
    expect(busyBtn).toBeDefined();
    expect(busyBtn?.getAttribute("aria-busy")).toBe("true");
    expect(busyBtn?.disabled).toBe(true);
    expect(buttonByText(t("assistant-assistantchat.segment_none"))?.disabled).toBe(true);
    expect(buttonByText(t("common.cancel"))?.disabled).toBe(true);

    // Clicking the dialog's close button while busy must not dismiss.
    const closeX = document.querySelector<HTMLButtonElement>(`button[aria-label="${t("ui-atoms.close")}"]`);
    act(() => closeX?.click());
    expect(onClose).not.toHaveBeenCalled();

    // Resolves cleanly once waitForConversationSwitch settles.
    await act(async () => { finishWait(); await Promise.resolve(); });
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(mocks.toast).toHaveBeenCalledWith(t("assistant-assistantchat.segment_done"), "ok");
  });

  it("shows errors inline without closing and allows retry on the chosen mode", async () => {
    mocks.read.mockResolvedValue({ enabled: true, epoch: 11, reference_carry: true, switch: null });
    let rejectPost!: (err: Error) => void;
    mocks.api.mockImplementationOnce(() => new Promise<never>((_, reject) => { rejectPost = reject; }));
    const onClose = vi.fn();

    act(() => root.render(<NewSegmentDialog open session={SESSION} blocked={false} onClose={onClose} />));
    await flush();

    const freshBtn = buttonByText(t("assistant-assistantchat.segment_none"))!;
    act(() => freshBtn.click());
    await flush();
    expect(dialog()).not.toBeNull();

    await act(async () => { rejectPost(new Error("preparation timed out")); await Promise.resolve(); });
    expect(dialog()).not.toBeNull();
    expect(onClose).not.toHaveBeenCalled();
    expect(dialog()?.querySelector('[role="alert"]')?.textContent).toContain("preparation timed out");
    const retryBtn = buttonByText(t("personaassistant.retry"));
    expect(retryBtn).toBeDefined();
    expect(retryBtn?.disabled).toBe(false);
    expect(retryBtn?.getAttribute("aria-busy")).toBeNull();
    expect(buttonByText(t("assistant-assistantchat.segment_summary"))?.disabled).toBe(true);
  });

  it("allows switching carry mode on an idle replaceable active segment (none -> continue)", async () => {
    mocks.read.mockResolvedValue({
      enabled: true, epoch: 11, reference_carry: true,
      switch: { operation_id: "op1", phase: "active", replaceable: true, carry: "none" },
    });
    mocks.api.mockResolvedValue({});
    mocks.waitForSwitch.mockResolvedValue(undefined);
    const onClose = vi.fn();

    act(() => root.render(<NewSegmentDialog open session={SESSION} blocked={false} onClose={onClose} />));
    await flush();

    const status = dialog()?.querySelector('[role="status"]')?.textContent ?? "";
    expect(status).toContain(t("assistant-assistantchat.segment_active_replaceable_mode", { mode: t("assistant-assistantchat.segment_none") }));
    expect(document.body.textContent).not.toContain(t("assistant-assistantchat.segment_busy"));

    const continueBtn = buttonByText(t("assistant-assistantchat.segment_summary"))!;
    const freshBtn = buttonByText(t("assistant-assistantchat.segment_none"))!;
    expect(continueBtn.disabled).toBe(false);
    expect(freshBtn.disabled).toBe(true);

    await act(async () => { continueBtn.click(); await Promise.resolve(); });
    await flush();
    expect(mocks.api).toHaveBeenCalledWith(
      "/assistant/conversations/c1/new-segment",
      expect.objectContaining({
        method: "POST",
        json: expect.objectContaining({ machine_id: "hub", expected_epoch: 11, carry: "reference" }),
      }),
    );
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("allows switching carry mode in the reverse direction on an idle active segment (reference -> none)", async () => {
    mocks.read.mockResolvedValue({
      enabled: true, epoch: 12, reference_carry: true,
      switch: { operation_id: "op2", phase: "active", replaceable: true, carry: "reference" },
    });
    mocks.api.mockResolvedValue({});
    mocks.waitForSwitch.mockResolvedValue(undefined);
    const onClose = vi.fn();

    act(() => root.render(<NewSegmentDialog open session={SESSION} blocked={false} onClose={onClose} />));
    await flush();

    const continueBtn = buttonByText(t("assistant-assistantchat.segment_summary"))!;
    const freshBtn = buttonByText(t("assistant-assistantchat.segment_none"))!;
    expect(continueBtn.disabled).toBe(true);
    expect(freshBtn.disabled).toBe(false);

    await act(async () => { freshBtn.click(); await Promise.resolve(); });
    await flush();
    expect(mocks.api).toHaveBeenCalledWith(
      "/assistant/conversations/c1/new-segment",
      expect.objectContaining({
        method: "POST",
        json: expect.objectContaining({ machine_id: "hub", expected_epoch: 12, carry: "none" }),
      }),
    );
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("enables both choices on an idle active segment when the hub does not report a carry mode", async () => {
    mocks.read.mockResolvedValue({
      enabled: true, epoch: 11, reference_carry: true,
      switch: { operation_id: "op1", phase: "active" },
    });
    act(() => root.render(<NewSegmentDialog open session={SESSION} blocked={false} onClose={() => {}} />));
    await flush();

    expect(dialog()?.querySelector('[role="status"]')?.textContent).toContain(t("assistant-assistantchat.segment_active_replaceable"));
    expect(document.body.textContent).not.toContain(t("assistant-assistantchat.segment_busy"));
    const buttons = optionButtons();
    expect(buttons).toHaveLength(2);
    expect(buttons.every((b) => !b.disabled)).toBe(true);
  });

  it("keeps choices disabled with neutral status when an active switch is explicitly non-replaceable", async () => {
    mocks.read.mockResolvedValue({
      enabled: true, epoch: 11, reference_carry: true,
      switch: { operation_id: "op-batch", phase: "active", replaceable: false },
    });
    act(() => root.render(<NewSegmentDialog open session={SESSION} blocked={false} onClose={() => {}} />));
    await flush();

    expect(dialog()?.querySelector('[role="status"]')?.textContent).toContain(t("assistant-assistantchat.segment_active_ready"));
    expect(document.body.textContent).not.toContain(t("assistant-assistantchat.segment_busy"));
    const buttons = optionButtons();
    expect(buttons).toHaveLength(2);
    expect(buttons.every((b) => b.disabled)).toBe(true);
  });

  it("keeps the busy warning for a switch still preparing", async () => {
    mocks.read.mockResolvedValue({ enabled: true, epoch: 10, switch: { operation_id: "op2", phase: "preparing" } });
    act(() => root.render(<NewSegmentDialog open session={SESSION} blocked={false} onClose={() => {}} />));
    await flush();
    expect(document.body.textContent).toContain(t("assistant-assistantchat.segment_busy"));
    expect(document.body.textContent).not.toContain(t("assistant-assistantchat.segment_active_ready"));
    expect(optionButtons().every((b) => b.disabled)).toBe(true);
  });

  it("enables both choices when no switch is open", async () => {
    mocks.read.mockResolvedValue({ enabled: true, epoch: 11, switch: null });
    act(() => root.render(<NewSegmentDialog open session={SESSION} blocked={false} onClose={() => {}} />));
    await flush();
    expect(document.body.textContent).not.toContain(t("assistant-assistantchat.segment_busy"));
    expect(optionButtons().every((b) => !b.disabled)).toBe(true);
  });
});
