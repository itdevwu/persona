// @vitest-environment jsdom
// A pack's install preview names its members (#4122): the ones installed with it by their manifests, the ones already
// installed by the installed list, and one that is neither by its id.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((media: string) => ({ matches: false, media, addEventListener() {}, removeEventListener() {} })) as typeof window.matchMedia;
});
const mockInstalled = vi.hoisted(() => ({
  extensions: [{ id: "base", name: "基础扩展", enabled: true, status: "running" }] as Array<{
    id: string;
    name: string;
    enabled?: boolean;
    status?: string;
  }>,
}));
vi.mock("../../lib/extensions", async (original) => ({
  ...(await original<typeof import("../../lib/extensions")>()),
  listExtensionsInfo: () => Promise.resolve({ extensions: mockInstalled.extensions }),
}));
import type { MarketPreview } from "../../lib/extension-market";
import { bindScopedAssistant, ownedAssistant } from "../../lib/scoped-assistant-api";
import { PreviewDialog } from "./ExtensionMarket";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement, root: Root;
const flush = async () => { for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); }); };
const client = bindScopedAssistant(ownedAssistant("assistant"), { kind: "extension-market", id: "starter" });
const later = new Date(Date.now() + 600_000).toISOString();
const member = (id: string, name: string): MarketPreview => ({ preview_id: id, manifest: { id, name, version: "1.0.0" }, permissions: [], permissions_digest: "d-" + id, expires_at: later });

beforeEach(() => {
  mockInstalled.extensions = [{ id: "base", name: "基础扩展", enabled: true, status: "running" }];
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  document.body.innerHTML = "";
});

describe("a pack's install preview", () => {
  it("names its members, keeping the id of one it can't name", async () => {
    const pv: MarketPreview = {
      preview_id: "starter", permissions: [], permissions_digest: "digest", expires_at: later,
      manifest: { id: "starter", name: "入门合集", version: "1.0.0", extension_pack: [{ id: "notes", market: "m1" }, { id: "base" }, { id: "other" }] },
      bundle: [member("notes", "笔记扩展")],
    };
    await act(async () => root.render(<PreviewDialog pv={pv} client={client} onClose={() => {}} onAgree={async () => {}} />));
    await flush();
    const text = document.body.textContent ?? "";
    expect(text).toContain("笔记扩展notes · m1");
    expect(text).toContain("基础扩展base");
    expect(text).toContain("other");
    expect(text).not.toContain("otherother");
  });

  it("shows 4-state pills and neutral preservation notice when installed or disabled members exist", async () => {
    mockInstalled.extensions = [
      { id: "weather", name: "天气", enabled: true, status: "running" },
      { id: "spaces", name: "空间", enabled: true, status: "running" },
      { id: "currency", name: "汇率换算", enabled: false, status: "disabled" },
    ];
    const pv: MarketPreview = {
      preview_id: "essentials-pack",
      permissions: [],
      permissions_digest: "digest",
      expires_at: later,
      manifest: {
        id: "essentials-pack",
        name: "常用合集",
        version: "0.1.0",
        extension_pack: [
          { id: "wikipedia" },
          { id: "weather" },
          { id: "spaces" },
          { id: "currency" },
        ],
      },
      bundle: [
        member("wikipedia", "Wikipedia"),
        { ...member("weather", "天气"), upgrade: true, from: "0.9.0" },
      ],
    };

    await act(async () => root.render(<PreviewDialog pv={pv} client={client} onClose={() => {}} onAgree={async () => {}} />));
    await flush();

    const notice = document.querySelector('[data-pack-preserved-notice]');
    expect(notice).not.toBeNull();
    expect(notice!.textContent).toContain("已安装或已停用的成员将保持当前状态与配置");

    const statusOf = (status: string) =>
      document.querySelector(`[data-pack-member-status="${status}"]`)?.textContent ?? "";
    expect(statusOf("install")).toBe("将安装");
    expect(statusOf("upgrade")).toBe("将升级 · 保留配置");
    expect(statusOf("installed")).toBe("已安装 · 保持现状");
    expect(statusOf("disabled")).toBe("已禁用 · 保持关闭");
  });

  it("omits the preservation notice when all members are fresh installs", async () => {
    mockInstalled.extensions = [];
    const pv: MarketPreview = {
      preview_id: "essentials-pack",
      permissions: [],
      permissions_digest: "digest",
      expires_at: later,
      manifest: {
        id: "essentials-pack",
        name: "常用合集",
        version: "0.1.0",
        extension_pack: [{ id: "weather" }, { id: "wikipedia" }],
      },
      bundle: [member("weather", "天气"), member("wikipedia", "Wikipedia")],
    };

    await act(async () => root.render(<PreviewDialog pv={pv} client={client} onClose={() => {}} onAgree={async () => {}} />));
    await flush();

    expect(document.querySelector('[data-pack-preserved-notice]')).toBeNull();
    expect(document.querySelectorAll('[data-pack-member-status="install"]')).toHaveLength(2);
  });
});
