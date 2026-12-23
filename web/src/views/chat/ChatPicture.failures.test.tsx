// @vitest-environment jsdom
// A chat picture whose load fails never stays the browser's broken-image icon (#39379): every renderer the chat uses for
// hub pictures signs a failed URL again, falls back to the original, tries a passing failure again later, and only then
// draws its own placeholder, which still opens the viewer. A given-up picture leaves one warning without paths.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { fileDownloadURL, fileThumbURL, imageURL, setToken } from "../../lib/api";
import { loadPages } from "../../lib/lazy-page";
import { applyCompleteSessions, reset } from "../../lib/store";
import type { Item, Machine, Session } from "../../lib/types";
import { resetSignedURLCache } from "../../lib/url-sign";
import { mockUrlSignResponse } from "../../test/url-sign-fixture";
import { AttachedPhotos } from "./AttachedPhotos";
import { MessagePictures, Thumb } from "./Steps";
import { TurnImages } from "./TurnImages";

const hooks = vi.hoisted(() => ({ reportError: vi.fn(), requestCrumb: vi.fn() }));
vi.mock("../../lib/error-hook", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/error-hook")>()),
  reportError: hooks.reportError,
  requestCrumb: hooks.requestCrumb,
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const machine: Machine = { id: "main", name: "Main", online: true, session_image_preview: true } as Machine;
const item: Item = { id: "one#1", seq: 1, role: "user", kind: "image", image: { mime: "image/jpeg", lazy: true, version: "v1" } };
const PATH = "/photos/one.png";
const CWD = "/work";
const signed = (u: string) => `${u}${u.includes("?") ? "&" : "?"}sig=v1.test`;
const preview = () => imageURL("main", "chat", item.id, { preview: 800, version: "v1" });
const original = () => imageURL("main", "chat", item.id);

const renderers = {
  MessagePictures: { kind: "message", draw: () => <MessagePictures items={[item]} mid="main" sid="chat" />, first: preview, second: original },
  Thumb: { kind: "step", draw: () => <Thumb item={item} mid="main" sid="chat" />, first: preview, second: original },
  TurnImages: {
    kind: "turn",
    draw: () => <TurnImages images={[{ key: item.id, item, label: "Screenshot", source: "screenshot" }]} mid="main" sid="chat" />,
    first: preview,
    second: original,
  },
  AttachedPhotos: {
    kind: "attached",
    draw: () => <AttachedPhotos paths={[PATH]} mid="main" sid="chat" cwd={CWD} />,
    first: () => fileThumbURL("main", PATH, CWD, 512),
    second: () => fileDownloadURL("main", PATH, CWD, { inline: true }),
  },
};

let host: HTMLDivElement;
let root: Root;
/** What a probe of a picture (a GET with the page's credential) answers. */
let fileStatus = 404;
/** How many of the next sign requests fail, and with what. */
let signFailures = 0;
let signStatus = 503;
let signs = 0;
let probes = 0;

function inventory(machines: Machine[], conn: "online" | "offline" = "online") {
  const chat = { machine_id: "main", session_id: "chat", title: "Chat", status: "idle", state: "idle", cwd: CWD } as Session;
  act(() => applyCompleteSessions([chat], [], { machines, loaded: true, conn }));
}

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};
const advance = async (ms: number) => {
  await act(async () => { vi.advanceTimersByTime(ms); });
  await flush();
};
/** The pictures' `<img>` elements that have a source (one waiting for its sign or its next round has none). */
const loading = () => [...host.querySelectorAll<HTMLImageElement>("img")].filter((img) => img.getAttribute("src"));
const placeholder = () => host.querySelector("[data-picture-failed]");

/** Fails whatever the picture is loading, until it stops asking (or `most` loads). Returns how many failed. */
async function failLoads(most = 12): Promise<number> {
  let n = 0;
  for (; n < most; n++) {
    await flush();
    const img = loading()[0];
    if (!img) break;
    act(() => { img.dispatchEvent(new Event("error")); });
    await flush();
    if (loading()[0] === img) return n + 1; // the same element after its error: nothing reacted to it
  }
  return n;
}

beforeEach(async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  vi.stubGlobal("ResizeObserver", class { observe() {} disconnect() {} });
  hooks.reportError.mockClear();
  hooks.requestCrumb.mockClear();
  fileStatus = 404;
  signFailures = 0;
  signStatus = 503;
  signs = 0;
  probes = 0;
  resetSignedURLCache();
  setToken("tok-test");
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
    if (url.endsWith("/api/v1/auth/url-sign")) {
      signs++;
      if (signFailures > 0) {
        signFailures--;
        return new Response(JSON.stringify({ error: "unavailable" }), { status: signStatus, headers: { "Content-Type": "application/json" } });
      }
      return new Response(JSON.stringify(mockUrlSignResponse(init)), { status: 200, headers: { "Content-Type": "application/json" } });
    }
    probes++;
    return new Response("", { status: fileStatus });
  });
  reset();
  await loadPages();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  const { resetPictureReports } = await import("./ChatPicture").catch(() => ({ resetPictureReports: () => {} }));
  resetPictureReports();
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  resetSignedURLCache();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe.each(Object.entries(renderers))("%s", (_name, r) => {
  const mount = async () => {
    inventory([machine]);
    act(() => root.render(r.draw()));
    await flush();
    expect(loading().map((img) => img.getAttribute("src"))).toEqual([signed(r.first())]);
  };

  it("signs a failed picture again before it moves on (a signature that ran out off screen)", async () => {
    await mount();
    const before = signs;
    const first = loading()[0];
    act(() => { first.dispatchEvent(new Event("error")); });
    await flush();
    expect(signs).toBeGreaterThan(before);
    const again = loading()[0];
    expect(again).toBeDefined();
    expect(again).not.toBe(first);
    expect(again.getAttribute("src")).toBe(signed(r.first()));
  });

  it("falls back to the original, and draws its own placeholder once the picture is gone; the placeholder opens the viewer", async () => {
    fileStatus = 404;
    await mount();
    const seen: string[] = [];
    const record = () => { const src = loading()[0]?.getAttribute("src"); if (src) seen.push(src); };
    for (let i = 0; i < 4; i++) {
      record();
      const img = loading()[0];
      if (!img) break;
      act(() => { img.dispatchEvent(new Event("error")); });
      await flush();
    }
    expect(seen).toContain(signed(r.second()));
    expect(loading()).toEqual([]);
    expect(placeholder()).not.toBeNull();
    expect(probes).toBe(1);

    act(() => host.querySelector("button")!.click());
    await flush();
    expect(document.querySelector('[role="dialog"]')).not.toBeNull();
  });

  it("tries a passing failure again after a while and shows the picture when it comes", async () => {
    fileStatus = 502;
    await mount();
    const failed = await failLoads();
    expect(failed).toBe(4); // each source, and each signed afresh
    expect(loading()).toEqual([]); // waiting for the next round: no request, no broken icon
    expect(placeholder()).toBeNull();

    await advance(2_000);
    const next = loading()[0];
    expect(next?.getAttribute("src")).toBe(signed(r.first()));
    Object.defineProperties(next, { naturalWidth: { value: 640 }, naturalHeight: { value: 480 } });
    act(() => { next.dispatchEvent(new Event("load")); });
    await advance(120_000);
    expect(loading()).toEqual([next]);
    expect(placeholder()).toBeNull();
    expect(hooks.reportError).not.toHaveBeenCalled();
  });

  it("stops after its last round, with one warning that names no path, and starts again when its computer is back", async () => {
    fileStatus = 503;
    await mount();
    await failLoads();
    for (const wait of [2_000, 10_000, 30_000, 60_000]) {
      await advance(wait);
      expect(await failLoads()).toBe(2);
    }
    expect(placeholder()).not.toBeNull();
    expect(hooks.reportError).toHaveBeenCalledTimes(1);
    const [error, mechanism, level] = hooks.reportError.mock.calls[0];
    expect((error as Error).name).toBe("PictureLoadError");
    expect((error as Error).message).toBe(`${r.kind} picture: ${r.kind === "attached" ? "thumb" : "preview"}.load original.load 503`);
    expect((error as Error).message).not.toMatch(/photos|one|main|chat/);
    expect([mechanism, level]).toEqual(["picture", "warning"]);
    expect(hooks.requestCrumb).toHaveBeenCalledTimes(2); // its first failed round and its last
    for (const [, path] of hooks.requestCrumb.mock.calls) expect(path).toMatch(/^\/api\/v1\//);

    inventory([{ ...machine, online: false }]);
    inventory([machine]);
    await flush();
    expect(loading()[0]?.getAttribute("src")).toBe(signed(r.first()));
  });

  it("counts a sign that failed as a failed load instead of leaving an empty box", async () => {
    inventory([machine]);
    signFailures = 1_000;
    act(() => root.render(r.draw()));
    await flush();
    expect(loading()).toEqual([]);
    for (const wait of [0, 2_000, 10_000, 30_000, 60_000]) await advance(wait);
    expect(placeholder()).not.toBeNull();
    expect(probes).toBe(0);
    expect((hooks.reportError.mock.calls[0]?.[0] as Error | undefined)?.message).toBe(
      `${r.kind} picture: ${r.kind === "attached" ? "thumb" : "preview"}.sign original.sign 503`,
    );
  });

  it("stops at once when the sign says the picture is not this page's", async () => {
    inventory([machine]);
    signFailures = 1_000;
    signStatus = 403;
    act(() => root.render(r.draw()));
    await flush();
    expect(placeholder()).not.toBeNull();
    expect(probes).toBe(0);
  });
});

it("leaves a picture of the page's own (data:) to its placeholder at once, without a probe", async () => {
  const inline: Item = { ...item, image: { mime: "image/png", data: "cGljdHVyZQ==" } };
  inventory([machine]);
  act(() => root.render(<MessagePictures items={[inline]} mid="main" sid="chat" />));
  await flush();
  expect(loading()[0]?.getAttribute("src")).toMatch(/^data:image\/png;base64,/);
  await failLoads();
  expect(placeholder()).not.toBeNull();
  expect(probes).toBe(0);
});

it("treats a probe that never answers as no answer and goes on to the next round", async () => {
  inventory([machine]);
  act(() => root.render(renderers.MessagePictures.draw()));
  await flush();
  vi.stubGlobal("fetch", (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
    if (url.endsWith("/api/v1/auth/url-sign")) {
      return Promise.resolve(new Response(JSON.stringify(mockUrlSignResponse(init)), { status: 200, headers: { "Content-Type": "application/json" } }));
    }
    return new Promise<Response>((_, reject) => init?.signal?.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError"))));
  });
  await failLoads();
  expect(loading()).toEqual([]);
  await advance(30_000); // the probe gives up
  await advance(2_000);
  expect(loading()[0]?.getAttribute("src")).toBe(signed(preview()));
});

it("waits for the browser to be online before the next round, and goes at once when it is", async () => {
  fileStatus = 502;
  inventory([machine]);
  act(() => root.render(renderers.MessagePictures.draw()));
  await flush();
  await failLoads();
  const onLine = vi.spyOn(navigator, "onLine", "get").mockReturnValue(false);
  try {
    await advance(10_000);
    expect(loading()).toEqual([]);
    onLine.mockReturnValue(true);
    act(() => { window.dispatchEvent(new Event("online")); });
    await flush();
    expect(loading()[0]?.getAttribute("src")).toBe(signed(preview()));
  } finally {
    onLine.mockRestore();
  }
});
