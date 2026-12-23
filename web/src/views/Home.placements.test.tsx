// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Todo } from "../lib/todos";
import type { PublicPlacements } from "../lib/ui-placements-client";
import {
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementBucket,
  type UIPlacementVisibility,
} from "../lib/ui-placements-wire";

const state = vi.hoisted(() => ({
  placements: undefined as PublicPlacements | undefined,
  narrow: false,
  todos: [] as Todo[],
}));

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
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

vi.mock("../lib/ui-placements-client", async (original) => ({
  ...(await original<typeof import("../lib/ui-placements-client")>()),
  usePublicUIPlacements: () => state.placements,
}));

vi.mock("../lib/viewport", async (original) => ({
  ...(await original<typeof import("../lib/viewport")>()),
  useMedia: () => state.narrow,
}));

vi.mock("../lib/store", async (original) => {
  const real = await original<typeof import("../lib/store")>();
  return {
    ...real,
    useStore: <T,>(select: (s: ReturnType<typeof real.getState>) => T) =>
      select({ ...real.getState(), loaded: true, machines: [], interactions: [], todos: state.todos }),
  };
});

vi.mock("../lib/sessions", async (original) => {
  const real = await original<typeof import("../lib/sessions")>();
  return { ...real, useAgentSessions: () => [] };
});

vi.mock("./extensions/ExtensionPlaces", () => ({
  OverviewCards: () => null,
  OverviewArrangeButton: ({ active, onClick }: { active: boolean; onClick: () => void }) => (
    <button type="button" data-testid="overview-arrange-btn" data-ui-protected="true" aria-pressed={active} onClick={onClick}>
      Arrange
    </button>
  ),
  OverviewArranging: () => null,
}));

import { initI18n, t } from "../i18n";
import { DIRECTION_OUTLINE_LAB_KEY } from "../lib/labs";
import { Home } from "./Home";
import { OVERVIEW_FOLLOW_ALL, OVERVIEW_HEADER_REGION, projectOverviewHeader } from "./overview-header-placements";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const owner = {
  kind: "hub_public" as const,
  hub_scope: "hub-1",
  manager_id: uIPlacementManagerID("default"),
};

const webEntry = (id: string, visibility: UIPlacementVisibility) => ({
  id: uIPlacementID(id),
  visibility,
  binding: { hosts: ["web"] },
});

const defaultBucket: UIPlacementBucket = {
  scope: uIPlacementScope("global"),
  region_id: uIPlacementRegionID(OVERVIEW_HEADER_REGION),
  entries: [webEntry(OVERVIEW_FOLLOW_ALL, "pinned")],
};

function makeSnapshot(overrides: UIPlacementBucket[] = []): PublicPlacements {
  return {
    layout: {
      owner,
      revision: uIPlacementRevision("rev-1"),
      baseline: [defaultBucket],
      overrides,
    },
    recommendation: {
      digest: "digest-1",
      baseline: [defaultBucket],
    },
  };
}

describe("projectOverviewHeader", () => {
  it("defaults to showing follow-all on legacy hubs and honors web:regular / web:compact overrides", () => {
    expect(projectOverviewHeader(undefined, "regular").showFollowAll).toBe(true);
    expect(projectOverviewHeader(undefined, "compact").showFollowAll).toBe(true);

    const snap = makeSnapshot([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(OVERVIEW_HEADER_REGION),
        entries: [{ id: uIPlacementID(OVERVIEW_FOLLOW_ALL), visibility: "hidden" }],
      },
    ]);
    expect(projectOverviewHeader(snap, "regular").showFollowAll).toBe(false);
    expect(projectOverviewHeader(snap, "compact").showFollowAll).toBe(true);
  });
});

describe("Home core/overview.header runtime placement wiring", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(async () => {
    await initI18n("en");
    state.placements = undefined;
    state.narrow = false;
    // Follow-all lives on "Needs your action now" while the direction outline (#38708) replaces the follow-up list; the
    // tests below run with its Labs switch on unless they say otherwise.
    localStorage.setItem(DIRECTION_OUTLINE_LAB_KEY, "1");
    state.todos = Array.from({ length: 6 }, (_, i) => ({
      id: `todo_${i}`,
      title: `Follow up task ${i}`,
      origin: "main",
      created_at: new Date().toISOString(),
      updated_at: new Date().toISOString(),
      supervision: { supervisor: "main", state: "needs_user", reviews: [{ at: new Date().toISOString(), verdict: "needs_user", reason: "Pick one" }] },
      ask: { outcome: "decide", asked_at: new Date().toISOString(), verdict: "Pick one" },
      view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: i },
    }));
    vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(Response.json({ tasks: [] }))));
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    act(() => root.unmount());
    host.remove();
    document.body.innerHTML = "";
    state.placements = undefined;
    state.narrow = false;
    state.todos = [];
    localStorage.removeItem(DIRECTION_OUTLINE_LAB_KEY);
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    await initI18n("zh-Hans");
  });

  const requested = () => (fetch as unknown as { mock: { calls: [RequestInfo | URL][] } }).mock.calls
    .map(([input]) => typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url);
  const ruleTitles = () => [...host.querySelectorAll("section h2, section h3")].map((h) => h.textContent ?? "");

  it("with the outline Labs switch off, draws Overview as before: Needs you, follow-ups and the digest, no outline", async () => {
    localStorage.removeItem(DIRECTION_OUTLINE_LAB_KEY);
    await (await import("../lib/lazy-page")).loadPages();
    await act(async () => {
      root.render(<Home onToggleSidebar={() => {}} />);
    });
    expect(host.querySelector("[data-overview-outline]")).toBeNull();
    expect(host.querySelector("[data-overview-digest]")).not.toBeNull();
    expect(ruleTitles().some((title) => title.includes(t("overview-morning.follow")))).toBe(true);
    const needsYou = host.querySelector("[data-overview-needs-you]");
    expect(needsYou?.textContent).toContain(t("lib-state-labels.needs_you"));
    expect(needsYou?.textContent).not.toContain(t("overview-morning.act_now"));
    expect(requested().some((url) => url.includes("overview-outline"))).toBe(false);
  });

  it("with the switch off and no decision waiting, Follow all stays on the follow-up list and Needs you is not drawn", async () => {
    localStorage.removeItem(DIRECTION_OUTLINE_LAB_KEY);
    await (await import("../lib/lazy-page")).loadPages();
    state.todos = [];
    await act(async () => {
      root.render(<Home onToggleSidebar={() => {}} />);
    });
    expect(host.querySelector("[data-overview-needs-you]")).toBeNull();
    expect(host.querySelectorAll(`[data-ui-placement="${OVERVIEW_FOLLOW_ALL}"]`)).toHaveLength(1);
  });

  it("with the outline Labs switch on, the outline replaces the follow-up list and the digest", async () => {
    await (await import("../lib/lazy-page")).loadPages();
    await act(async () => {
      root.render(<Home onToggleSidebar={() => {}} />);
    });
    expect(host.querySelector("[data-overview-outline]")).not.toBeNull();
    expect(host.querySelector("[data-overview-digest]")).toBeNull();
    expect(ruleTitles().some((title) => title.includes(t("overview-morning.follow")))).toBe(false);
    expect(host.querySelector("[data-overview-needs-you]")?.textContent).toContain(t("overview-morning.act_now"));
  });

  it("hides core/overview.follow-all when overridden while preserving host-protected Arrange", async () => {
    // "Needs your action now", which carries follow-all, is a lazy page.
    await (await import("../lib/lazy-page")).loadPages();
    await act(async () => {
      root.render(<Home onToggleSidebar={() => {}} />);
    });
    expect(host.querySelector(`[data-ui-placement="${OVERVIEW_FOLLOW_ALL}"]`)).not.toBeNull();
    expect(host.querySelector('[data-testid="overview-arrange-btn"]')).not.toBeNull();

    state.placements = makeSnapshot([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(OVERVIEW_HEADER_REGION),
        entries: [{ id: uIPlacementID(OVERVIEW_FOLLOW_ALL), visibility: "hidden" }],
      },
    ]);
    await act(async () => {
      root.render(<Home onToggleSidebar={() => {}} />);
    });
    expect(host.querySelector(`[data-ui-placement="${OVERVIEW_FOLLOW_ALL}"]`)).toBeNull();
    expect(host.querySelector('[data-testid="overview-arrange-btn"]')).not.toBeNull();
  });

  it("keeps Follow all on Overview with no decision waiting, unless core/overview.follow-all is hidden", async () => {
    await (await import("../lib/lazy-page")).loadPages();
    state.todos = [];
    await act(async () => {
      root.render(<Home onToggleSidebar={() => {}} />);
    });
    const link = host.querySelector<HTMLAnchorElement>(`[data-ui-placement="${OVERVIEW_FOLLOW_ALL}"]`);
    expect(link).not.toBeNull();
    expect(link?.getAttribute("href")).toMatch(/todos/);
    expect(host.querySelector("[data-overview-decision]")).toBeNull();

    state.placements = makeSnapshot([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(OVERVIEW_HEADER_REGION),
        entries: [{ id: uIPlacementID(OVERVIEW_FOLLOW_ALL), visibility: "hidden" }],
      },
    ]);
    await act(async () => {
      root.render(<Home onToggleSidebar={() => {}} />);
    });
    expect(host.querySelector(`[data-ui-placement="${OVERVIEW_FOLLOW_ALL}"]`)).toBeNull();
  });
});
