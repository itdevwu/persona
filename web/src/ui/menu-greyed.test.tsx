// @vitest-environment jsdom
// A greyed row's explanation keeps its ink while the row's mark and name fade (#39579). The stylesheet's own rule is read
// in, so the rule and the row's markup are checked against each other.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it } from "vitest";
import { Menu } from "./atoms";

let host: HTMLDivElement, root: Root, style: HTMLStyleElement;

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  window.matchMedia = ((media: string) => ({ matches: false, media, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia;
  const rule = /^\.menu-why:disabled[^}]*\}/m.exec(readFileSync(join(process.cwd(), "src/styles.css"), "utf8"))![0];
  style = document.createElement("style");
  style.textContent = `${rule} .disabled\\:opacity-40:disabled { opacity: .4; }`;
  host = document.createElement("div");
  document.body.append(style, host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  style.remove();
});

/** The opacity an element is drawn at, its row's included. */
const drawnAt = (el: Element) => {
  let at = 1;
  for (let e: Element | null = el; e && e.getAttribute("role") !== "menu"; e = e.parentElement) at *= Number(getComputedStyle(e).opacity || 1);
  return at;
};

it("fades the mark and the name of a greyed row, not the words under it", () => {
  act(() => root.render(<Menu anchor={host} onClose={() => {}} items={[
    { key: "close", label: "Close", icon: "x", checked: true, disabled: true, detail: "It is running", onSelect: () => {} },
    { key: "plain", label: "Plain", icon: "x", disabled: true, onSelect: () => {} },
    { key: "open", label: "Open", icon: "x", detail: "In a new tab", onSelect: () => {} },
  ]} />));
  const [close, plain, open] = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')];
  const words = (row: HTMLButtonElement) => document.getElementById(row.getAttribute("aria-describedby")!)!;
  expect(words(close!).textContent).toBe("It is running");
  expect(drawnAt(words(close!))).toBe(1);
  expect(words(close!).className).toBe(words(open!).className); // the ordinary secondary ink, no stronger
  expect(drawnAt(words(close!).previousElementSibling!)).toBe(0.4);
  for (const mark of close!.querySelectorAll("svg")) expect(drawnAt(mark)).toBe(0.4);
  expect(drawnAt(plain!)).toBe(0.4);
  expect(drawnAt(open!)).toBe(1);
});
