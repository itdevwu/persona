// @vitest-environment jsdom
// Direction OKR & Effect Attribution board tests (#39544):
// Covers all 4 scenarios (A: refactoring/slimming, B: P95 & noise band, C: ratio scope &
// definition migration + collaboration, D: independent business/freshness/collection status),
// 3-state attribution, 4-way proposal decisions, rollover, 4-way independent controls,
// lightweight empty state, silent 503 degradation, and DOM priority below conflicts/decisions.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../../i18n";
import enTaskWorkspace from "../locales/en/task-workspace.json";
import zhTaskWorkspace from "../locales/zh-Hans/task-workspace.json";
import jaTaskWorkspace from "../locales/ja/task-workspace.json";
import { TaskWorkspaceCanvas } from "../TaskWorkspaceCanvas";
import type { OkrBoard, OkrGuidanceStatus, OkrHistoryPage } from "../api";
import { DirectionOkrSection } from "./DirectionOkrSection";
import { DirectionOkrSlot } from "./DirectionOkrSlot";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function json(body: unknown, status = 200) {
  return Promise.resolve(
    new Response(JSON.stringify(body), {
      status,
      headers: { "Content-Type": "application/json" },
    }),
  );
}

const flush = async () => {
  for (let i = 0; i < 8; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function setInputValue(el: HTMLInputElement, value: string) {
  const desc = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!;
  desc.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
  el.dispatchEvent(new Event("change", { bubbles: true }));
}

const NOW_ISO = new Date().toISOString();
const STALE_ISO = new Date(Date.now() - 8 * 60 * 60 * 1000).toISOString();

const SCENARIO_A_BOARD: OkrBoard = {
  direction_id: "dir_refactor",
  tenure_id: "tenure_1",
  controls: {
    ui_visible: true,
    target_accepted: true,
    collection_authorized: true,
    alerts_subscribed: true,
  },
  controls_revision: 3,
  cycle: {
    cycle: {
      id: "cycle_f6",
      direction_id: "dir_refactor",
      tenure_id: "tenure_1",
      title: "Wave F6 · Core Slimming",
      objective: "Extract business logic from root packages into domain slices",
      phase: "tracking",
      period_start: "2026-11-01T00:00:00Z",
      period_end: "2026-12-31T00:00:00Z",
      status: "active",
      revision: 2,
    },
    metrics: [
      {
        id: "m_loc",
        direction_id: "dir_refactor",
        title: "Production LOC",
        unit: "LOC",
        direction: "lower_is_better",
        baseline: 48200,
        target: 26500,
        definition_version: "v1",
      },
    ],
    revision: 2,
    updated_at: NOW_ISO,
  },
  metrics: [
    {
      metric: {
        id: "m_loc",
        direction_id: "dir_refactor",
        title: "Production LOC",
        unit: "LOC",
        direction: "lower_is_better",
        baseline: 48200,
        target: 26500,
        definition_version: "v1",
      },
      primary_series_id: "s_main",
      series: [
        {
          series: {
            id: "s_main",
            metric_id: "m_loc",
            env_fingerprint: "ci-linux-amd64",
            role: "primary",
            baseline_observation_id: "obs_0",
          },
          baseline: 48200,
          current: 29400,
          net_change: -18800,
          verified_self: -21100,
          verified_external: 2300,
          unverified: 0,
          progress_ratio: 0.8663,
          change_rate: -0.39,
          measurement_trust: "trusted",
          target_status: "not_achieved",
          budget_status: "not_configured",
          change_significance: "no_change",
          attribution_status: "mixed",
          baseline_observation_id: "obs_0",
          current_observation_id: "obs_3",
          noise: { state: "no_change", exceeds_band: false, consecutive_windows: 0, required_windows: 0 },
          recent_entries: [
            {
              id: "e1",
              from_obs_id: "obs_0",
              to_obs_id: "obs_1",
              delta: -12000,
              state: "verified_self",
              source_refs: ["PR #39010"],
            },
            {
              id: "e2",
              from_obs_id: "obs_1",
              to_obs_id: "obs_2",
              delta: 2300,
              state: "verified_external",
              source_refs: ["PR #39112"],
            },
            {
              id: "e3",
              from_obs_id: "obs_2",
              to_obs_id: "obs_3",
              delta: -9100,
              state: "verified_self",
              source_refs: ["PR #39405"],
            },
          ],
          updated_at: NOW_ISO,
        },
      ],
    },
  ],
};

const SCENARIO_A_HISTORY: OkrHistoryPage = {
  direction_id: "dir_refactor",
  tenure_id: "tenure_1",
  cycles: [],
  entries: SCENARIO_A_BOARD.metrics[0]!.series[0]!.recent_entries,
  evidence: [
    {
      id: "ms_1",
      kind: "milestone",
      occurred_at: NOW_ISO,
      title: "Root handler extraction complete",
      detail: "All 14 legacy routes moved into domain adapters",
    },
  ],
};

function makeGuidance(board: OkrBoard, overrides: Partial<OkrGuidanceStatus> = {}): OkrGuidanceStatus {
  return {
    direction_id: board.direction_id,
    tenure_id: board.tenure_id,
    state: "tracking",
    revision: 1,
    muted: false,
    can_propose: true,
    can_decide: false,
    readiness: {
      ready: true,
      delivery_evidence: true,
      baseline_evidence: true,
      missing: [],
      checked_at: NOW_ISO,
    },
    review: {
      cycle_id: board.cycle?.cycle.id,
      ready: false,
      achieved: false,
      metrics: [],
      checked_at: NOW_ISO,
    },
    summary: { ...board, generated_at: NOW_ISO },
    ...overrides,
  };
}

describe("DirectionOkrSection", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeAll(async () => {
    await initI18n("en", {
      en: async () => ({
        default: Object.fromEntries(
          Object.entries(enTaskWorkspace).map(([k, v]) => [`task-workspace.${k}`, v]),
        ),
        fallbacks: {},
      }),
    });
  });

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    await act(async () => {
      root.unmount();
    });
    host.remove();
    vi.restoreAllMocks();
  });

  it("renders Scenario A with four distinct numeric dimensions, 3-state attribution, and history disclosure", async () => {
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = String(input);
      if (url.includes("/okr/directions/dir_refactor/guidance")) return json(makeGuidance(SCENARIO_A_BOARD));
      if (url.includes("/okr/directions/dir_refactor/history")) return json(SCENARIO_A_HISTORY);
      if (url.includes("/okr/directions/dir_refactor")) return json(SCENARIO_A_BOARD);
      return json({}, 404);
    });

    await act(async () => {
      root.render(
        <DirectionOkrSection
          directionId="dir_refactor"
          manager="assistant"
          owner="owner-1"
          canWrite
          refreshTick={0}
        />,
      );
    });
    await flush();

    expect(host.querySelector('[data-testid="tw-okr-cycle-title"]')?.textContent).toBe("Wave F6 · Core Slimming");
    // Dimension 1: Target completion (87%) strictly distinct from Actual change rate (−39.0%)
    expect(host.querySelector('[data-testid="tw-okr-target-progress"]')?.textContent).toContain("87%");
    expect(host.querySelector('[data-testid="tw-okr-actual-rate"]')?.textContent).toContain("−39.0%");

    // Three-state attribution breakdown
    expect(host.querySelector('[data-testid="tw-okr-attr-self"]')?.textContent).toContain("−21,100 LOC");
    expect(host.querySelector('[data-testid="tw-okr-attr-external"]')?.textContent).toContain("+2,300 LOC");
    expect(host.querySelector('[data-testid="tw-okr-attr-unverified"]')?.textContent).toContain("0 LOC");
    expect(host.querySelector('[data-testid="tw-okr-attr-net"]')?.textContent).toContain("−18,800 LOC");

    // Dimension 2: Window switcher changes window delta independently of cycle net change
    const win24h = host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-window-24h"]')!;
    await act(async () => {
      win24h.click();
    });
    await flush();
    expect(host.querySelector('[data-testid="tw-okr-window-delta"]')?.textContent).toContain("−6,800 LOC");

    // Dimension 3 & 4: SVG trend chart & selected point bucket value + single-event delta
    expect(host.querySelector('[data-testid="tw-okr-trend-chart"] svg')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-point-detail"]')?.textContent).toContain("29,400 LOC");
    expect(host.querySelector('[data-testid="tw-okr-point-detail"]')?.textContent).toContain("−9,100 LOC");

    // Expand milestones disclosure -> fetches /history lazily
    const msBtn = host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-toggle-milestones"]')!;
    await act(async () => {
      msBtn.click();
    });
    await flush();
    expect(fetchSpy.mock.calls.some(([u]) => String(u).includes("/history"))).toBe(true);
    expect(host.querySelector('[data-testid="tw-okr-milestones-list"]')?.textContent).toContain(
      "Root handler extraction complete",
    );
  });

  it("renders Scenario B (P95 budget line, noise band, pending retest, unverified change preserved)", async () => {
    const boardB: OkrBoard = {
      direction_id: "dir_perf",
      tenure_id: "tenure_1",
      controls: { ui_visible: true, target_accepted: true, collection_authorized: true, alerts_subscribed: true },
      controls_revision: 1,
      cycle: {
        cycle: {
          id: "c_perf",
          direction_id: "dir_perf",
          tenure_id: "tenure_1",
          title: "Web Cold Start P95",
          phase: "tracking",
          period_start: "2026-12-01T00:00:00Z",
          period_end: "2026-12-31T00:00:00Z",
          status: "active",
          revision: 1,
        },
        metrics: [],
        revision: 1,
        updated_at: NOW_ISO,
      },
      metrics: [
        {
          metric: {
            id: "m_p95",
            direction_id: "dir_perf",
            title: "Cold start P95",
            unit: "ms",
            statistic: "P95",
            direction: "lower_is_better",
            baseline: 1400,
            target: 700,
            budget_limit: 1000,
            definition_version: "v1",
            noise_policy: { absolute_threshold: 45, confirmation_windows: 3 },
          },
          primary_series_id: "s_p95",
          series: [
            {
              series: { id: "s_p95", metric_id: "m_p95", env_fingerprint: "chrome-desktop", role: "primary" },
              baseline: 1400,
              current: 870,
              net_change: -530,
              verified_self: -690,
              verified_external: 0,
              unverified: 160,
              progress_ratio: 0.757,
              change_rate: -0.3786,
              measurement_trust: "trusted",
              target_status: "not_achieved",
              budget_status: "within",
              change_significance: "pending_retest",
              attribution_status: "unverified",
              noise: { state: "pending_retest", exceeds_band: true, consecutive_windows: 1, required_windows: 3 },
              recent_entries: [
                { id: "p1", from_obs_id: "o0", to_obs_id: "o1", delta: -690, state: "verified_self" },
                { id: "p2", from_obs_id: "o1", to_obs_id: "o2", delta: 160, state: "unverified" },
              ],
              updated_at: NOW_ISO,
            },
          ],
        },
      ],
    };

    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = String(input);
      if (url.includes("/guidance")) return json(makeGuidance(boardB));
      return json(boardB);
    });

    await act(async () => {
      root.render(
        <DirectionOkrSection directionId="dir_perf" owner="o1" canWrite refreshTick={0} />,
      );
    });
    await flush();

    expect(host.querySelector('[data-testid="tw-okr-noise-band"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-budget-line"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-noise-status"]')?.textContent).toContain("1/3");
    // Unverified +160 ms is preserved explicitly as pending verification, not attributed externally
    expect(host.querySelector('[data-testid="tw-okr-attr-unverified"]')?.textContent).toContain("+160 ms");
    expect(host.querySelector('[data-testid="tw-okr-unverified-hint"]')).not.toBeNull();
  });

  it("renders Scenario C (ratio scope, definition migration notice, and cross-direction collaboration)", async () => {
    const boardC: OkrBoard = {
      direction_id: "dir_core",
      tenure_id: "tenure_1",
      controls: { ui_visible: true, target_accepted: true, collection_authorized: true, alerts_subscribed: false },
      controls_revision: 1,
      cycle: {
        cycle: {
          id: "c_core",
          direction_id: "dir_core",
          tenure_id: "tenure_1",
          title: "Minimal Core Evolution",
          phase: "tracking",
          period_start: "2026-10-01T00:00:00Z",
          period_end: "2026-12-31T00:00:00Z",
          status: "active",
          revision: 1,
        },
        metrics: [],
        revision: 1,
        updated_at: NOW_ISO,
      },
      metrics: [
        {
          metric: {
            id: "m_plug",
            direction_id: "dir_core",
            title: "Plugin migration rate",
            unit: "%",
            direction: "higher_is_better",
            baseline: 25,
            target: 85,
            definition_version: "v2",
            ratio_scope: {
              numerator_id: "migrated_domains",
              denominator_id: "non_core_domains_v2",
              population_id: "server_modules",
            },
          },
          primary_series_id: "s_plug",
          series: [
            {
              series: { id: "s_plug", metric_id: "m_plug", env_fingerprint: "repo-head", role: "primary" },
              baseline: 25,
              current: 75,
              net_change: 50,
              verified_self: 40,
              verified_external: 10,
              unverified: 0,
              progress_ratio: 0.833,
              change_rate: 2.0,
              measurement_trust: "definition_changed",
              target_status: "incomparable",
              budget_status: "not_configured",
              change_significance: "incomparable",
              attribution_status: "mixed",
              noise: { state: "incomparable", exceeds_band: false, consecutive_windows: 0, required_windows: 0 },
              migration: {
                from_obs_id: "o1",
                to_obs_id: "o2",
                from_definition_version: "v1",
                to_definition_version: "v2",
                from_denominator_id: "non_core_domains_v1",
                to_denominator_id: "non_core_domains_v2",
              },
              recent_entries: [
                { id: "c1", from_obs_id: "o0", to_obs_id: "o1", delta: 40, state: "verified_self" },
                { id: "c2", from_obs_id: "o1", to_obs_id: "o2", delta: 10, state: "verified_external" },
              ],
              updated_at: NOW_ISO,
            },
          ],
        },
      ],
    };

    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      if (String(input).includes("/guidance")) return json(makeGuidance(boardC));
      return json(boardC);
    });

    await act(async () => {
      root.render(<DirectionOkrSection directionId="dir_core" owner="o1" canWrite refreshTick={0} />);
    });
    await flush();

    expect(host.querySelector('[data-testid="tw-okr-ratio-scope"]')?.textContent).toContain("migrated_domains");
    expect(host.querySelector('[data-testid="tw-okr-migration-banner"]')?.textContent).toContain("non_core_domains_v1");
    expect(host.querySelector('[data-testid="tw-okr-migration-line"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-attr-external"]')?.textContent).toContain(
      t("task-workspace.okr_attr_external_collab"),
    );
  });

  it("renders Scenario D with three strictly independent status axes (over budget + stale + offline)", async () => {
    const boardD: OkrBoard = {
      direction_id: "dir_node",
      tenure_id: "tenure_1",
      controls: { ui_visible: true, target_accepted: true, collection_authorized: true, alerts_subscribed: true },
      controls_revision: 1,
      cycle: {
        cycle: {
          id: "c_node",
          direction_id: "dir_node",
          tenure_id: "tenure_1",
          title: "Node Memory Hygiene",
          phase: "tracking",
          period_start: "2026-12-01T00:00:00Z",
          period_end: "2026-12-31T00:00:00Z",
          status: "active",
          revision: 1,
        },
        metrics: [],
        revision: 1,
        updated_at: STALE_ISO,
      },
      metrics: [
        {
          metric: {
            id: "m_rss",
            direction_id: "dir_node",
            title: "Peak RSS",
            unit: "MB",
            direction: "lower_is_better",
            baseline: 220,
            target: 160,
            budget_limit: 180,
            definition_version: "v1",
          },
          primary_series_id: "s_rss",
          series: [
            {
              series: {
                id: "s_rss",
                metric_id: "m_rss",
                env_fingerprint: "node-mac-arm64",
                role: "primary",
                expected_cadence: 60 * 60 * 1_000_000_000, // 1h in ns -> 8h old is stale & offline
              },
              baseline: 220,
              current: 188,
              net_change: -32,
              verified_self: -32,
              verified_external: 0,
              unverified: 0,
              progress_ratio: 0.533,
              change_rate: -0.145,
              measurement_trust: "trusted",
              target_status: "not_achieved",
              budget_status: "exceeded",
              change_significance: "no_change",
              attribution_status: "verified_self",
              noise: { state: "no_change", exceeds_band: false, consecutive_windows: 0, required_windows: 0 },
              updated_at: STALE_ISO,
            },
          ],
        },
      ],
    };

    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      if (String(input).includes("/guidance")) return json(makeGuidance(boardD));
      return json(boardD);
    });

    await act(async () => {
      root.render(<DirectionOkrSection directionId="dir_node" owner="o1" canWrite refreshTick={0} />);
    });
    await flush();

    expect(host.querySelector('[data-testid="tw-okr-axis-business"]')?.textContent).toContain("8 MB");
    expect(host.querySelector('[data-testid="tw-okr-axis-freshness"]')?.textContent).toContain(
      t("task-workspace.okr_data_stale"),
    );
    expect(host.querySelector('[data-testid="tw-okr-axis-collection"]')?.textContent).toContain(
      t("task-workspace.okr_collection_offline"),
    );
    expect(host.querySelector('[data-testid="tw-okr-stale-timestamp"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-current-value"]')?.getAttribute("data-stale")).toBe("true");
  });

  it("handles proactive proposal 4-way decision choices and 4-way independent permission switches", async () => {
    const emptyBoard: OkrBoard = {
      direction_id: "dir_prop",
      tenure_id: "tenure_1",
      controls: {
        ui_visible: true,
        target_accepted: false,
        collection_authorized: true,
        alerts_subscribed: false,
      },
      controls_revision: 4,
      metrics: [],
    };
    const guidanceWithProposal = makeGuidance(emptyBoard, {
      state: "proposed",
      can_decide: true,
      proposal: {
        id: "prop_1",
        kind: "initial_draft",
        status: "proposed",
        revision: 2,
        evidence_fingerprint: "fp_abc",
        evidence_refs: ["report/loc-2026-12"],
        evidence_summary: "Found 48,200 production LOC with clear extraction boundaries.",
        expires_at: new Date(Date.now() + 7 * 86400 * 1000).toISOString(),
        created_at: NOW_ISO,
        updated_at: NOW_ISO,
        draft: {
          id: "c_draft",
          direction_id: "dir_prop",
          tenure_id: "tenure_1",
          title: "Wave F6 Draft",
          phase: "planning",
          period_start: NOW_ISO,
          period_end: NOW_ISO,
          status: "draft",
          metrics: [
            {
              id: "m1",
              direction_id: "dir_prop",
              title: "Production LOC",
              unit: "LOC",
              direction: "lower_is_better",
              baseline: 48200,
              target: 26500,
              definition_version: "v1",
            },
          ],
        },
      },
    });

    const calls: Array<{ url: string; method: string; body: Record<string, unknown> | null }> = [];
    vi.spyOn(globalThis, "fetch").mockImplementation((input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      const body = init?.body ? (JSON.parse(String(init.body)) as Record<string, unknown>) : null;
      calls.push({ url, method, body });
      if (url.includes("/controls") && method === "PUT") {
        return json({
          direction_id: "dir_prop",
          tenure_id: "tenure_1",
          ui_visible: true,
          target_accepted: false,
          collection_authorized: false,
          alerts_subscribed: false,
          revision: 5,
        });
      }
      if (url.includes("/proposals/prop_1/decide")) {
        return json({
          direction_id: "dir_prop",
          tenure_id: "tenure_1",
          proposal_id: "prop_1",
          proposal_revision: 2,
          decision: body?.decision ?? "accept",
          state: "tracking",
          guidance_revision: 3,
        });
      }
      if (url.includes("/guidance")) return json(guidanceWithProposal);
      return json(emptyBoard);
    });

    await act(async () => {
      root.render(<DirectionOkrSection directionId="dir_prop" owner="o1" canWrite refreshTick={0} />);
    });
    await flush();

    // Verify all 4 proposal actions are present
    expect(host.querySelector('[data-testid="tw-okr-decide-accept"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-decide-adjust"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-decide-snooze"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-decide-mute"]')).not.toBeNull();

    // Test Adjust flow with feedback
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-decide-adjust"]')!.click();
    });
    const adjustInput = host.querySelector<HTMLInputElement>('[data-testid="tw-okr-adjust-input"]')!;
    await act(async () => {
      setInputValue(adjustInput, "Target 28,000 LOC instead");
    });
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-adjust-submit"]')!.click();
    });
    await flush();

    const adjustCall = calls.find((c) => c.url.includes("/proposals/prop_1/decide"));
    expect(adjustCall?.body).toMatchObject({
      decision: "adjust",
      expected_version: 2,
      feedback: "Target 28,000 LOC instead",
    });

    // Test 4-way independent controls: toggling collection_authorized patches ONLY that field
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-controls-trigger"]')!.click();
    });
    const collectionSwitch = host.querySelector<HTMLButtonElement>(
      '[data-testid="tw-okr-control-collection_authorized"] button[role="switch"]',
    )!;
    await act(async () => {
      collectionSwitch.click();
    });
    await flush();

    const controlCall = calls.find((c) => c.url.includes("/controls") && c.method === "PUT");
    expect(controlCall?.body).toEqual({
      direction_id: "dir_prop",
      tenure_id: "tenure_1",
      expected_revision: 4,
      collection_authorized: false,
    });
    expect(controlCall?.body).not.toHaveProperty("ui_visible");
    expect(controlCall?.body).not.toHaveProperty("target_accepted");
    expect(controlCall?.body).not.toHaveProperty("alerts_subscribed");
  });

  it("renders a restrained one-line empty state when no cycle/proposal exists and degrades silently on 503", async () => {
    const emptyBoard: OkrBoard = {
      direction_id: "dir_empty",
      tenure_id: "tenure_1",
      controls: { ui_visible: true, target_accepted: false, collection_authorized: false, alerts_subscribed: false },
      controls_revision: 0,
      metrics: [],
    };
    const mutedGuidance = makeGuidance(emptyBoard, { state: "muted", muted: true });

    let mode: "muted" | "unavailable" = "muted";
    const calls: string[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = String(input);
      calls.push(url);
      if (mode === "unavailable") {
        return json({ code: "storage_unavailable", message: "Records disabled" }, 503);
      }
      if (url.includes("/guidance/unmute")) {
        return json({ decision: "unmute", state: "silent_observing", guidance_revision: 2 });
      }
      if (url.includes("/guidance")) return json(mutedGuidance);
      return json(emptyBoard);
    });

    await act(async () => {
      root.render(<DirectionOkrSection directionId="dir_empty" owner="o1" canWrite refreshTick={0} />);
    });
    await flush();

    expect(host.querySelector('[data-testid="tw-okr-empty-bar"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-section"]')).toBeNull();

    // Unmute button invokes /guidance/unmute
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-unmute-btn"]')!.click();
    });
    await flush();
    expect(calls.some((u) => u.includes("/guidance/unmute"))).toBe(true);

    // 503 storage_unavailable degrades completely silently (null render)
    mode = "unavailable";
    await act(async () => {
      root.render(<DirectionOkrSection directionId="dir_empty" owner="o1" canWrite refreshTick={1} />);
    });
    await flush();
    expect(host.innerHTML).toBe("");
  });

  it("places OKR section strictly below urgent write conflicts & pending decisions and above active tasks", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = String(input);
      if (url.includes("/okr/directions/dir_refactor/guidance")) return json(makeGuidance(SCENARIO_A_BOARD));
      if (url.includes("/okr/directions/dir_refactor")) return json(SCENARIO_A_BOARD);
      return json({}, 404);
    });

    await act(async () => {
      root.render(
        <TaskWorkspaceCanvas
          manager="assistant"
          owner="o1"
          canWrite
          loading={false}
          board={{
            status_groups: [
              {
                key: "in_progress",
                total_count: 1,
                visible_count: 1,
                entries: [{ todo_id: "t1" as never }],
              },
            ],
            direction_groups: [
              {
                direction_id: "dir_refactor" as never,
                label: "Core Slimming",
                counts: { needs_you: 1, in_progress: 1, pending_review: 0, waiting: 0, done: 2, total: 4 },
                todo_ids: ["t1" as never],
              },
            ],
            project_groups: [],
            pending_decisions: [
              {
                todo_id: "t1" as never,
                ask_id: "ask_1" as never,
                asked_at: NOW_ISO,
                ask: { verdict: "Confirm schema cutover", asked_at: NOW_ISO },
              },
            ],
            counts: {
              needs_you: 1,
              can_wait: 0,
              in_progress: 1,
              pending_review: 0,
              waiting: 0,
              todo: 0,
              someday: 0,
              done: 2,
              cancelled: 0,
              open_total: 1,
            },
            sidebar_tree: {
              directions: [],
              done_total: 2,
              cancelled_total: 0,
            } as never,
          }}
          directionHistory={null}
          onShowDirectionHistory={() => {}}
          activeTab="overview"
          onSelectTab={() => {}}
          directionFilter="dir_refactor"
          directionLabel="Core Slimming"
          onSelectDirection={() => {}}
          scopedTaskIds={new Set(["t1"])}
          scopedConflicts={[
            {
              task_a: "t1",
              task_b: "t2",
              repo_key: "org/repo",
              layer: "static",
              action: "serialize",
            },
          ]}
          conflictsLoading={false}
          conflictsError={null}
          pendingDecisionCount={1}
          mergeTrainCount={0}
          refreshTick={0}
          taskById={new Map()}
          hydratedTitles={{}}
          directionByTask={new Map()}
          directionOptions={[]}
          workspaceTaskOptions={[]}
          resolveTitle={(id) => `Task ${id}`}
          onSelectTask={() => {}}
          onRefresh={() => {}}
          onRefreshConflicts={() => {}}
          onDecisionCountChange={() => {}}
          onMergeTrainCountChange={() => {}}
        />,
      );
    });
    await flush();

    const conflictBanner = host.querySelector('[data-testid="tw-board-conflict-banner"]')!;
    const decisionsSection = host.querySelector('[data-testid="tw-overview-decisions"]')!;
    const okrSection = host.querySelector('[data-testid="tw-okr-section"]')!;
    const tasksSection = host.querySelector('[data-testid="tw-overview-tasks"]')!;

    expect(conflictBanner).not.toBeNull();
    expect(decisionsSection).not.toBeNull();
    expect(okrSection).not.toBeNull();
    expect(tasksSection).not.toBeNull();

    // Verify exact vertical hierarchy: conflicts -> decisions -> OKR -> active tasks
    expect(conflictBanner.compareDocumentPosition(decisionsSection) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(decisionsSection.compareDocumentPosition(okrSection) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(okrSection.compareDocumentPosition(tasksSection) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(okrSection.getAttribute("data-ui-placement")).toBe("module/task-workspace/direction-okr");
  });

  it("mounts DirectionOkrSlot with placement attribute by default", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      if (String(input).includes("/guidance")) return json(makeGuidance(SCENARIO_A_BOARD));
      return json(SCENARIO_A_BOARD);
    });

    await act(async () => {
      root.render(
        <DirectionOkrSlot directionId="dir_refactor" owner="o1" canWrite refreshTick={0} />,
      );
    });
    await flush();

    const section = host.querySelector('[data-testid="tw-okr-section"]');
    expect(section?.getAttribute("data-ui-placement")).toBe("module/task-workspace/direction-okr");
  });

  it("supports end-of-cycle rollover actions when review is achieved and compact restore when ui_visible is false", async () => {
    const achievedBoard: OkrBoard = {
      ...SCENARIO_A_BOARD,
      controls: { ...SCENARIO_A_BOARD.controls, ui_visible: true },
    };
    const achievedGuidance = makeGuidance(achievedBoard, {
      review: {
        cycle_id: "cycle_f6",
        ready: true,
        achieved: true,
        metrics: [
          { metric_id: "m_loc", achieved: true, target_status: "achieved", measurement_trust: "trusted" },
        ],
        checked_at: NOW_ISO,
      },
    });
    const calls: Array<{ url: string; body: Record<string, unknown> | null }> = [];
    vi.spyOn(globalThis, "fetch").mockImplementation((input, init) => {
      const url = String(input);
      const body = init?.body ? (JSON.parse(String(init.body)) as Record<string, unknown>) : null;
      calls.push({ url, body });
      if (url.includes("/cycles/cycle_f6/rollover")) {
        return json({
          direction_id: "dir_refactor",
          tenure_id: "tenure_1",
          action: body?.action,
          review: achievedGuidance.review,
        });
      }
      if (url.includes("/guidance")) return json(achievedGuidance);
      return json(achievedBoard);
    });

    await act(async () => {
      root.render(<DirectionOkrSection directionId="dir_refactor" owner="o1" canWrite refreshTick={0} />);
    });
    await flush();

    expect(host.querySelector('[data-testid="tw-okr-rollover-card"]')).not.toBeNull();
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-rollover-archive-only"]')!.click();
    });
    await flush();

    const rolloverCall = calls.find((c) => c.url.includes("/cycles/cycle_f6/rollover"));
    expect(rolloverCall?.body).toMatchObject({
      action: "archive_only",
      expected_revision: 2,
      review_confirmed: true,
    });

    // When ui_visible is false, only a minimal one-line restore bar renders
    const hiddenBoard: OkrBoard = {
      ...SCENARIO_A_BOARD,
      controls: { ...SCENARIO_A_BOARD.controls, ui_visible: false },
    };
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      if (String(input).includes("/guidance")) return json(makeGuidance(hiddenBoard));
      return json(hiddenBoard);
    });
    await act(async () => {
      root.render(<DirectionOkrSection directionId="dir_refactor" owner="o1" canWrite refreshTick={1} />);
    });
    await flush();
    expect(host.querySelector('[data-testid="tw-okr-hidden-bar"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-section"]')).toBeNull();
  });

  it("keeps en, zh-Hans, and ja task-workspace OKR locale keys in exact parity", () => {
    const enKeys = Object.keys(enTaskWorkspace).filter((k) => k.startsWith("okr_")).sort();
    const zhKeys = Object.keys(zhTaskWorkspace).filter((k) => k.startsWith("okr_")).sort();
    const jaKeys = Object.keys(jaTaskWorkspace).filter((k) => k.startsWith("okr_")).sort();
    expect(enKeys.length).toBeGreaterThan(80);
    expect(zhKeys).toEqual(enKeys);
    expect(jaKeys).toEqual(enKeys);
  });
});
