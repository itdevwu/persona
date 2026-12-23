// @vitest-environment jsdom
// The permission picker asks for the mode writes' code (session-mode-writes.ts) once the first screen is in and the page
// is idle, never during the first screen: where there is no idle callback (Safari) idle is a short timer.
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { Session } from "../../lib/types";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});
const preload = vi.hoisted(() => vi.fn());
const gate = vi.hoisted(() => ({ run: undefined as (() => void) | undefined, cancelled: 0 }));
vi.mock("./SessionDialogs", async (original) => ({ ...await original<typeof import("./SessionDialogs")>(), preloadModeWrites: preload }));
vi.mock("../../lib/first-screen-gate", async (original) => ({
  ...await original<typeof import("../../lib/first-screen-gate")>(),
  whenFirstMessages: (run: () => void) => {
    gate.run = run;
    return () => { gate.cancelled++; };
  },
}));

const { PermissionPicker } = await import("./PermissionPicker");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const session = { machine_id: "server", session_id: "s1", assistant: true, agent: "claude", permission_mode: "acceptEdits" } as unknown as Session;

beforeEach(() => {
  vi.useFakeTimers();
  preload.mockClear();
  gate.run = undefined;
  gate.cancelled = 0;
});
afterEach(() => vi.useRealTimers());

it("loads the mode writes after the first screen and an idle moment, not while the first screen loads", () => {
  const root = createRoot(document.createElement("div"));
  act(() => root.render(<PermissionPicker session={session} assistant />));
  act(() => vi.advanceTimersByTime(10_000));
  expect(preload).not.toHaveBeenCalled();
  act(() => gate.run!());
  expect(preload).not.toHaveBeenCalled();
  act(() => vi.advanceTimersByTime(100));
  expect(preload).toHaveBeenCalledTimes(1);
  act(() => root.unmount());
});

it("asks for nothing once the picker is gone", () => {
  const root = createRoot(document.createElement("div"));
  act(() => root.render(<PermissionPicker session={session} assistant />));
  act(() => root.unmount());
  expect(gate.cancelled).toBe(1);
  act(() => vi.advanceTimersByTime(10_000));
  expect(preload).not.toHaveBeenCalled();
});
