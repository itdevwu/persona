// @vitest-environment jsdom
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { invalidateInFlightGets } from "./api";
import { parseDocument } from "./configuration/contract";
import { sidebarDerivedNavLabsSource, SIDEBAR_DERIVED_NAV_KEY } from "./labs-sidebar-derived-nav";
import { resetManagerChoice, setRosterDefault } from "./manager-choice";
import { getState, refreshAssistant, reset } from "./store";

const manager = "example";
const profile = (enabled: boolean, tag = "current") => Response.json({
  manager, conversations: [], sidebar_derived_nav: enabled,
}, { headers: { ETag: tag } });

beforeEach(() => setRosterDefault(manager));
afterEach(() => {
  reset();
  resetManagerChoice();
  vi.restoreAllMocks();
  localStorage.clear();
});

it("keeps the accepted server source after an older read without the setting arrives", async () => {
  let finish!: (answer: Response) => void;
  const fetcher = vi.spyOn(globalThis, "fetch")
    .mockImplementationOnce(() => new Promise((resolve) => { finish = resolve; }))
    .mockResolvedValueOnce(profile(false))
    .mockResolvedValueOnce(profile(true));
  const source = sidebarDerivedNavLabsSource(manager);
  const older = source.read();
  invalidateInFlightGets("/assistant");
  const { doc } = parseDocument(await source.read());
  finish(Response.json({ manager }));
  await older;
  await source.update({ ...doc, changes: { derived_nav: true } });
  expect(fetcher.mock.calls.at(-1)?.[1]?.method).toBe("PUT");
  expect(localStorage.getItem(SIDEBAR_DERIVED_NAV_KEY)).toBeNull();
});

it("rejects an old browser revision when a server with the same effective value takes over", async () => {
  const fetcher = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(Response.json({ manager }))
    .mockResolvedValueOnce(profile(false)).mockResolvedValueOnce(profile(true));
  const source = sidebarDerivedNavLabsSource(manager);
  const { doc } = parseDocument(await source.read());
  await source.read();
  await expect(source.update({ ...doc, changes: { derived_nav: true } })).rejects.toMatchObject({ code: "configuration_conflict" });
  expect(fetcher).toHaveBeenCalledTimes(2);
});

it("reconciles a late PUT against a fresh profile and retains that value on the next 304", async () => {
  let finish!: (answer: Response) => void;
  const validators: (string | null)[] = [];
  vi.spyOn(globalThis, "fetch").mockImplementation(async (_, init) => {
    if (init?.method === "PUT") return new Promise((resolve) => { finish = resolve; });
    const validator = new Headers(init?.headers).get("If-None-Match");
    validators.push(validator);
    if (validator === "current") return new Response(null, { status: 304 });
    return profile(false, validators.length === 1 ? "initial" : "current");
  });
  await refreshAssistant();
  const source = sidebarDerivedNavLabsSource(manager);
  const { doc } = parseDocument(await source.read());
  const write = source.update({ ...doc, changes: { derived_nav: true } });
  await refreshAssistant();
  finish(profile(true, "older"));
  await expect(write).rejects.toMatchObject({ code: "configuration_conflict" });
  expect(getState().assistant?.sidebar_derived_nav).toBe(false);
  expect(await refreshAssistant()).toBe(true);
  expect(validators).toEqual([null, null, "initial", null, "current"]);
  expect(getState().assistant?.sidebar_derived_nav).toBe(false);
});
