// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../i18n";
import { setPairedToken } from "../../../lib/api";
import { loadPages } from "../../../lib/lazy-page";
import { adoptOverview, getOverviewPrefs } from "../../../lib/overview-cards";
import * as overviewMore from "../../../lib/overview-card-more";
import { adoptSidebarPrefs, getSidebarPrefs, resetSidebarPrefs } from "../../../lib/sidebar-pages";
import * as sidebarMore from "../../../lib/sidebar-page-more";
import * as client from "../../../lib/ui-placements-client";
import { projectUIPlacements } from "../../../lib/ui-placements-projection";
import {
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementBucket,
} from "../../../lib/ui-placements-wire";
import { layoutHistoryStore } from "../interface-layout-history";
import {
  LAYOUT_TRANSFER_MAX_BYTES,
  LAYOUT_TRANSFER_SCHEMA,
  LAYOUT_TRANSFER_VERSION,
} from "../interface-layout-transfer";
import { LayoutTransferDialog, type LayoutTransferMode } from "./LayoutTransferDialog";
import { useWorkbenchController, type WorkbenchController } from "./useWorkbenchController";
import { WorkbenchToolbar } from "./WorkbenchToolbar";

vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

const HEADER_REGION = uIPlacementRegionID("core/conversation.header");
const TASKS_ID = uIPlacementID("core/conversation.tasks");
const FILES_ID = uIPlacementID("core/conversation.files");
const WEB_REGULAR = uIPlacementScope("web:regular");
const IOS_COMPACT = uIPlacementScope("ios:compact");
const GLOBAL_SCOPE = uIPlacementScope("global");

function makeSnapshot(opts?: {
  revision?: string;
  overrides?: UIPlacementBucket[];
}): client.PublicPlacements {
  const baseline: UIPlacementBucket[] = [
    {
      scope: GLOBAL_SCOPE,
      region_id: HEADER_REGION,
      entries: [
        { id: TASKS_ID, visibility: "pinned", binding: { hosts: ["web", "ios"] } },
        { id: FILES_ID, visibility: "more", binding: { hosts: ["web", "ios"] } },
      ],
    },
  ];
  const layout: client.PublicPlacements["layout"] = {
    owner: {
      kind: "hub_public",
      hub_scope: "https://internal-secret-hub.local",
      manager_id: uIPlacementManagerID("mgr-private-99"),
    },
    revision: uIPlacementRevision(opts?.revision ?? "rev-1"),
    baseline,
    overrides: opts?.overrides ?? [
      {
        scope: WEB_REGULAR,
        region_id: HEADER_REGION,
        entries: [{ id: TASKS_ID, visibility: "hidden" }],
      },
      {
        scope: IOS_COMPACT,
        region_id: HEADER_REGION,
        entries: [{ id: FILES_ID, visibility: "pinned" }],
      },
    ],
    timeline: {
      adopted: true,
      baseline: [],
      overrides: [
        {
          scope: WEB_REGULAR,
          entries: [{ class_id: "patrol_followup", position: "outside" }],
          style: "card",
        },
      ],
    },
  };
  const recommendation: client.PublicPlacements["recommendation"] = {
    digest: "digest-test",
    baseline,
    timeline: {
      catalog: [{ class_id: "patrol_followup", hosts: ["web", "ios"], default_position: "inside" }],
      baseline: [],
      disclosures: ["collapsed", "expanded"],
      groupings: ["adjacent", "same_class", "single"],
      styles: ["compact", "card"],
    },
  };
  return {
    layout,
    recommendation,
    effective: [
      ...projectUIPlacements(layout, recommendation, WEB_REGULAR),
      ...projectUIPlacements(layout, recommendation, IOS_COMPACT),
    ],
  };
}

let container: HTMLDivElement;
let root: Root;
let latestController: WorkbenchController | null = null;

function ToolbarHarness() {
  const controller = useWorkbenchController();
  latestController = controller;
  return <WorkbenchToolbar controller={controller} />;
}

function DialogHarness({ mode, onClose }: { mode: LayoutTransferMode; onClose: () => void }) {
  const controller = useWorkbenchController();
  latestController = controller;
  return <LayoutTransferDialog mode={mode} controller={controller} onClose={onClose} />;
}

function setTextareaValue(el: HTMLTextAreaElement, value: string) {
  const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set;
  setter?.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

beforeAll(async () => {
  await initI18n("en");
  await loadPages();
});

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  setPairedToken("tok-layout-transfer-test");
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  latestController = null;
  resetSidebarPrefs();
  adoptOverview([]);
  layoutHistoryStore.clearScope(WEB_REGULAR);
  layoutHistoryStore.clearScope(IOS_COMPACT);

  const snap = makeSnapshot();
  vi.spyOn(client, "usePublicUIPlacements").mockReturnValue(snap);
  vi.spyOn(client, "usePublicUIPlacementsReadOnly").mockReturnValue(undefined);
  vi.spyOn(client, "usePrivateUIPlacements").mockReturnValue(undefined);
  vi.spyOn(client, "usePrivateUIPlacementsReadOnly").mockReturnValue("not_ready");
  vi.spyOn(client, "publicPlacementsSnapshot").mockReturnValue(snap);
});

afterEach(() => {
  act(() => root.unmount());
  container.remove();
  layoutHistoryStore.clearScope(WEB_REGULAR);
  layoutHistoryStore.clearScope(IOS_COMPACT);
  resetSidebarPrefs();
  adoptOverview([]);
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("WorkbenchToolbar Layout Tools menu & LayoutTransferDialog", () => {
  it("places Export layout… and Import layout… in the Layout Tools (…) menu below Layout History and above the separator", async () => {
    act(() => root.render(<ToolbarHarness />));

    // Must not add persistent topbar buttons for export/import
    expect(document.querySelector('[data-testid="uil-export-layout-trigger"]')).toBeNull();
    expect(document.querySelector('[data-testid="uil-import-layout-trigger"]')).toBeNull();

    const toolsTrigger = document.querySelector<HTMLButtonElement>('[data-testid="uil-tools-trigger"]');
    expect(toolsTrigger).not.toBeNull();
    act(() => toolsTrigger!.click());

    const menu = document.querySelector('[data-testid="uil-tools-menu"]');
    expect(menu).not.toBeNull();
    const children = [...menu!.children];
    const historyIdx = children.findIndex((el) => el.getAttribute("data-testid") === "uil-history-trigger");
    const exportIdx = children.findIndex((el) => el.getAttribute("data-testid") === "uil-export-layout-trigger");
    const importIdx = children.findIndex((el) => el.getAttribute("data-testid") === "uil-import-layout-trigger");
    const sepIdx = children.findIndex((el) => el.getAttribute("role") === "separator");
    expect(historyIdx).toBeGreaterThan(-1);
    expect(exportIdx).toBe(historyIdx + 1);
    expect(importIdx).toBe(exportIdx + 1);
    expect(sepIdx).toBe(importIdx + 1);

    // Clicking Export opens the lazy export dialog
    await act(async () => {
      (children[exportIdx] as HTMLButtonElement).click();
      await loadPages();
    });
    expect(document.querySelector('[data-testid="uil-export-dialog"]')).not.toBeNull();

    // Escape closes the dialog
    act(() => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    expect(document.querySelector('[data-testid="uil-export-dialog"]')).toBeNull();

    // Clicking Import opens the lazy import dialog
    act(() => toolsTrigger!.click());
    await act(async () => {
      document.querySelector<HTMLButtonElement>('[data-testid="uil-import-layout-trigger"]')!.click();
      await loadPages();
    });
    expect(document.querySelector('[data-testid="uil-import-dialog"]')).not.toBeNull();
  });

  it("exports sanitized JSON via Copy JSON and Download JSON, supporting current vs all customized scopes", async () => {
    adoptSidebarPrefs({ order: ["todos", "home"], shown: ["todos"], hidden: [] });
    adoptOverview([{ section: "tokens" }]);

    let copied = "";
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: {
        writeText: vi.fn(async (text: string) => {
          copied = text;
        }),
      },
    });
    const createObjectURL = vi.fn(() => "blob:mock-export");
    const revokeObjectURL = vi.fn();
    vi.stubGlobal("URL", { ...URL, createObjectURL, revokeObjectURL });
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});

    const onClose = vi.fn();
    act(() => root.render(<DialogHarness mode="export" onClose={onClose} />));

    expect(document.querySelector('[data-testid="uil-export-privacy-note"]')).not.toBeNull();
    expect(document.querySelector('[data-testid="uil-export-summary"]')?.textContent).toContain("1 scope");

    // Switch to all customized scopes (web:regular + ios:compact)
    act(() => {
      document.querySelector<HTMLInputElement>('[data-testid="uil-export-range-all"]')!.click();
    });
    expect(document.querySelector('[data-testid="uil-export-summary"]')?.textContent).toContain("2 scopes");

    // Uncheck overview prefs
    act(() => {
      document.querySelector<HTMLInputElement>('[data-testid="uil-export-opt-overview"]')!.click();
    });

    await act(async () => {
      document.querySelector<HTMLButtonElement>('[data-testid="uil-export-copy-btn"]')!.click();
    });

    const parsed = JSON.parse(copied);
    expect(parsed.schema).toBe(LAYOUT_TRANSFER_SCHEMA);
    expect(parsed.version).toBe(LAYOUT_TRANSFER_VERSION);
    expect(Object.keys(parsed.scopes).sort()).toEqual([IOS_COMPACT, WEB_REGULAR]);
    expect(parsed.sidebar_prefs).toBeDefined();
    expect(parsed.overview_prefs).toBeUndefined();
    expect(copied).not.toContain("mgr-private-99");
    expect(copied).not.toContain("internal-secret-hub");
    expect(copied).not.toContain("privateSavedPrompts");

    act(() => {
      document.querySelector<HTMLButtonElement>('[data-testid="uil-export-download-btn"]')!.click();
    });
    expect(createObjectURL).toHaveBeenCalledTimes(1);
    expect(clickSpy).toHaveBeenCalledTimes(1);
  });

  it("shows fail-closed errors for invalid JSON and oversized files", async () => {
    act(() => root.render(<DialogHarness mode="import" onClose={vi.fn()} />));

    const textarea = document.querySelector<HTMLTextAreaElement>('[data-testid="uil-import-textarea"]')!;
    act(() => {
      setTextareaValue(textarea, "{ invalid json");
    });
    expect(document.querySelector('[data-testid="uil-import-error"]')?.textContent).toContain("Invalid JSON");

    // Oversized file via input
    const input = document.querySelector<HTMLInputElement>('[data-testid="uil-import-file-input"]')!;
    const bigFile = new File(["x".repeat(LAYOUT_TRANSFER_MAX_BYTES + 10)], "huge.json", {
      type: "application/json",
    });
    await act(async () => {
      Object.defineProperty(input, "files", { configurable: true, value: [bigFile] });
      input.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(document.querySelector('[data-testid="uil-import-error"]')?.textContent).toContain("256 KiB");
  });

  it("previews diff, shows skipped items via DisclosureButton, records before_restore history, and applies import", async () => {
    const patchSpy = vi.spyOn(client, "patchPublicUIPlacements").mockResolvedValue({
      status: "saved",
      revision: uIPlacementRevision("rev-2"),
    });
    const restoreSidebarSpy = vi.spyOn(sidebarMore, "restoreSidebarPrefs").mockImplementation(() => {});
    const saveOverviewSpy = vi.spyOn(overviewMore, "saveOverview").mockImplementation(() => {});
    const onClose = vi.fn();

    act(() => root.render(<DialogHarness mode="import" onClose={onClose} />));

    const importJson = JSON.stringify({
      schema: LAYOUT_TRANSFER_SCHEMA,
      version: LAYOUT_TRANSFER_VERSION,
      exported_at: "2026-12-23T09:00:00.000Z",
      source_scope: IOS_COMPACT,
      scopes: {
        [IOS_COMPACT]: {
          regions: [
            {
              region_id: HEADER_REGION,
              entries: [{ id: TASKS_ID, visibility: "pinned" }],
            },
            {
              region_id: "module/retired/panel",
              entries: [{ id: "module/retired/btn", visibility: "pinned" }],
            },
          ],
          timeline: {
            classes: [{ class_id: "patrol_followup", position: "inside" }],
          },
        },
      },
      sidebar_prefs: { order: ["inbox", "home"], shown: ["inbox"], hidden: [] },
      overview_prefs: [{ section: "knowledge" }],
    });

    const textarea = document.querySelector<HTMLTextAreaElement>('[data-testid="uil-import-textarea"]')!;
    act(() => {
      setTextareaValue(textarea, importJson);
    });

    // Single-scope file defaults to current editing scope (web:regular)
    const mapCurrent = document.querySelector<HTMLInputElement>('[data-testid="uil-import-map-current"]')!;
    expect(mapCurrent.checked).toBe(true);
    expect(document.querySelector('[data-testid="uil-import-map-original"]')).not.toBeNull();

    // Skipped section rendered with DisclosureButton (never <details>)
    expect(document.querySelector("details")).toBeNull();
    expect(document.querySelector('[data-testid="uil-import-skipped-section"]')).not.toBeNull();
    act(() => {
      document.querySelector<HTMLButtonElement>('[data-testid="uil-import-skipped-toggle"]')!.click();
    });
    expect(document.querySelector('[data-testid="uil-import-skipped-details"]')).not.toBeNull();

    // Confirm import
    await act(async () => {
      document.querySelector<HTMLButtonElement>('[data-testid="uil-import-confirm-btn"]')!.click();
    });

    expect(patchSpy).toHaveBeenCalledTimes(1);
    expect(patchSpy.mock.calls[0]![0].scope).toBe(WEB_REGULAR);
    expect(restoreSidebarSpy).toHaveBeenCalledTimes(1);
    expect(saveOverviewSpy).toHaveBeenCalledTimes(1);
    expect(layoutHistoryStore.getEntries(WEB_REGULAR)[0]?.reason).toBe("before_restore");
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(latestController).not.toBeNull();
  });

  it("disables confirm and shows read-only warning when public placements cannot be written", () => {
    vi.spyOn(client, "usePublicUIPlacementsReadOnly").mockReturnValue("owner_unavailable");
    act(() => root.render(<DialogHarness mode="import" onClose={vi.fn()} />));

    const importJson = JSON.stringify({
      schema: LAYOUT_TRANSFER_SCHEMA,
      version: LAYOUT_TRANSFER_VERSION,
      exported_at: "2026-12-23T09:00:00.000Z",
      source_scope: WEB_REGULAR,
      scopes: {
        [WEB_REGULAR]: {
          regions: [{ region_id: HEADER_REGION, entries: [{ id: TASKS_ID, visibility: "pinned" }] }],
        },
      },
    });
    const textarea = document.querySelector<HTMLTextAreaElement>('[data-testid="uil-import-textarea"]')!;
    act(() => {
      setTextareaValue(textarea, importJson);
    });

    expect(document.querySelector('[data-testid="uil-import-readonly"]')).not.toBeNull();
    expect(document.querySelector<HTMLButtonElement>('[data-testid="uil-import-confirm-btn"]')!.disabled).toBe(true);
    expect(getSidebarPrefs()).toBeDefined();
    expect(getOverviewPrefs()).toBeDefined();
  });
});
