// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, expect, it, vi } from "vitest";
import { t } from "../i18n";
import { type ConfigurationDocument } from "./configuration/contract";
import { DIRECTION_OUTLINE_LAB_KEY, directionOutlineLab, useDirectionOutlineLab } from "./labs";
import { directionOutlineLabsSource } from "./labs-direction-outline";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

afterEach(() => {
  vi.restoreAllMocks();
  localStorage.removeItem(DIRECTION_OUTLINE_LAB_KEY);
});

it("keeps the direction outline off until enabled in this browser, and turns it off again on reset", async () => {
  const source = directionOutlineLabsSource();
  const changed = vi.fn();
  const unsubscribe = source.subscribe!(changed);
  try {
    const doc = await source.read() as ConfigurationDocument;
    expect(doc.title).toBe(t("settings-labs.area_direction_outline"));
    expect(doc.groups[0].fields[0]).toMatchObject({
      id: "direction_outline", kind: "toggle", default: false,
      details: [{ description: t("settings-labs.scope_browser") }, { title: t("settings-labs.activation") }, { title: t("settings-labs.rollback") }],
    });
    expect(doc.values.direction_outline).toBe(false);
    const { id, schema_version, revision } = doc;
    const on = await source.update({ id, schema_version, revision, changes: { direction_outline: true } }) as ConfigurationDocument;
    expect(on.values.direction_outline).toBe(true);
    expect(directionOutlineLab()).toBe(true);
    expect(localStorage.getItem("persona.labs.direction_outline")).toBe("1");
    expect(changed).toHaveBeenCalledOnce();
    const off = await source.update({ id, schema_version, revision: on.revision, reset: ["direction_outline"] }) as ConfigurationDocument;
    expect(off.values.direction_outline).toBe(false);
    expect(directionOutlineLab()).toBe(false);
    expect(localStorage.getItem(DIRECTION_OUTLINE_LAB_KEY)).toBeNull();
    window.dispatchEvent(new StorageEvent("storage", { key: DIRECTION_OUTLINE_LAB_KEY }));
    expect(changed).toHaveBeenCalledTimes(3);
  } finally {
    unsubscribe();
  }
});

it("reads anything but \"1\" as off, and fails closed when browser storage cannot be read", () => {
  localStorage.setItem(DIRECTION_OUTLINE_LAB_KEY, "true");
  expect(directionOutlineLab()).toBe(false);
  localStorage.setItem(DIRECTION_OUTLINE_LAB_KEY, "0");
  expect(directionOutlineLab()).toBe(false);
  vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => { throw new Error("Storage blocked"); });
  expect(directionOutlineLab()).toBe(false);
});

it("redraws a subscriber when the switch changes in this or another tab", async () => {
  const host = document.createElement("div");
  const root = createRoot(host);
  function Probe() {
    return <span>{useDirectionOutlineLab() ? "on" : "off"}</span>;
  }
  act(() => root.render(<Probe />));
  expect(host.textContent).toBe("off");
  const source = directionOutlineLabsSource();
  const doc = await source.read() as ConfigurationDocument;
  await act(async () => { await source.update({ id: doc.id, schema_version: doc.schema_version, revision: doc.revision, changes: { direction_outline: true } }); });
  expect(host.textContent).toBe("on");
  await act(async () => {
    localStorage.removeItem(DIRECTION_OUTLINE_LAB_KEY);
    window.dispatchEvent(new StorageEvent("storage", { key: DIRECTION_OUTLINE_LAB_KEY }));
  });
  expect(host.textContent).toBe("off");
  act(() => root.unmount());
});
