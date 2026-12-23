// @vitest-environment jsdom
// A press that comes before the drag's code (#39595): it waits for it and goes on from where the pointer is, and it is an
// ordinary click when it is let go first, or when the code never comes.
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { Session } from "../../lib/types";

const drag = { asked: false, arrive: () => {}, fail: () => {}, armHold: vi.fn() };
const lateDrag = async () => {
  drag.asked = true;
  await new Promise<void>((done, fail) => { drag.arrive = done; drag.fail = () => fail(new Error("offline")); });
  return { armHold: drag.armHold };
};

const ROWS: Session[] = [];
let list: HTMLElement, row: HTMLElement;
let holdArrangeDown: typeof import("./hold-arrange-trigger").holdArrangeDown;
const at = (type: string, x: number, y: number) => new PointerEvent(type, { pointerId: 1, pointerType: "mouse", clientX: x, clientY: y, bubbles: true, cancelable: true });
const press = (group?: () => void) => {
  const native = at("pointerdown", 10, 10);
  holdArrangeDown({ button: 0, pointerType: "mouse", target: row, currentTarget: list, nativeEvent: native } as unknown as React.PointerEvent<HTMLElement>, () => ROWS, group && (() => group));
  return native;
};
const send = (e: Event) => { row.dispatchEvent(e); return e; };
const settle = async (how: () => void) => { how(); for (let i = 0; i < 10; i++) await new Promise((done) => setTimeout(done, 0)); };
const waiting = () => vi.waitFor(() => expect(drag.asked).toBe(true));
const blocked = (type: "click" | "dragstart") => send(new MouseEvent(type, { bubbles: true, cancelable: true })).defaultPrevented;

beforeEach(async () => {
  vi.resetModules();
  drag.armHold.mockClear();
  drag.asked = false;
  vi.doMock("./hold-arrange", lateDrag);
  ({ holdArrangeDown } = await import("./hold-arrange-trigger"));
  document.body.innerHTML = '<div><a href="#a" data-arrange-row="a">A</a></div>';
  list = document.body.firstElementChild as HTMLElement;
  row = list.firstElementChild as HTMLElement;
});
afterEach(() => { window.dispatchEvent(at("pointerup", 0, 0)); });

it("goes on from where the pointer is when the code comes in under the press", async () => {
  const group = vi.fn();
  const down = press(group);
  await waiting();
  send(at("pointermove", 10, 40));
  const last = send(at("pointermove", 12, 90));
  expect(blocked("dragstart")).toBe(true); // the link's own drag would end the press
  await settle(drag.arrive);
  expect(drag.armHold.mock.calls).toEqual([[list, row, down, expect.any(Function), group, last]]);
  expect(blocked("dragstart")).toBe(false); // from here on it is the drag's own to stop
  press(group);
  expect(drag.armHold).toHaveBeenCalledTimes(2); // in by now: armed at once
});

it("stays a click when it is let go before the code comes in", async () => {
  press(vi.fn());
  await waiting();
  send(at("pointerup", 10, 10));
  expect(blocked("click")).toBe(false);
  expect(blocked("dragstart")).toBe(false);
  await settle(drag.arrive);
  expect(drag.armHold).not.toHaveBeenCalled();
});

it("holds nothing back when the code cannot be fetched, or never answers", async () => {
  press(vi.fn());
  await waiting();
  await settle(drag.fail);
  expect(blocked("dragstart")).toBe(false);
  send(at("pointerup", 10, 10));
  expect(blocked("click")).toBe(false);
  expect(drag.armHold).not.toHaveBeenCalled();
});

it("leaves the link's own drag alone where there are no groups", async () => {
  press();
  await waiting();
  expect(blocked("dragstart")).toBe(false);
});
