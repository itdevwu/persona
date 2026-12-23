import { describe, expect, it } from "vitest";
import { decisionFreshness, partitionDecisionTodos, homeNeedsYouDecisions } from "./home-needs-you";
import type { Todo } from "./todos";

const t1 = "2026-12-01T08:00:00Z";
const t2 = "2026-12-01T09:00:00Z";
const t3 = "2026-12-01T10:00:00Z";
const NOW = Date.parse("2026-12-11T12:00:00Z");
const DAY = 24 * 60 * 60 * 1000;

function makeTodo(id: string, extra: Partial<Todo> = {}): Todo {
  return {
    id,
    title: `Task ${id}`,
    created_at: t1,
    updated_at: t1,
    agents: [],
    ...extra,
  };
}

describe("homeNeedsYouDecisions", () => {
  it("selects open cross-direction needs_user decisions (including card-less review-only and quiet) oldest first", () => {
    const newerAsk = makeTodo("newer", {
      origin: "dir-b",
      effective_direction_id: "dir-b",
      effective_direction_name: "Direction B",
      supervision: { supervisor: "dir-b", state: "needs_user", reviews: [{ at: t3, verdict: "needs_user", reason: "Confirm rollout" }] },
      ask: { outcome: "decide", verdict: "Confirm rollout", asked_at: t3 },
      view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 1 },
    });
    const olderReviewOnly = makeTodo("older-review", {
      origin: "dir-a",
      quiet: true,
      effective_direction_id: "dir-a",
      effective_direction_name: "Direction A",
      supervision: { supervisor: "dir-a", state: "needs_user", reviews: [{ at: t2, verdict: "needs_user", reason: "Card-less review escalation" }] },
      view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
    });
    const noViewNeedsUser = makeTodo("legacy", {
      origin: "dir-c",
      supervision: { supervisor: "dir-c", state: "needs_user", reviews: [{ at: t1, verdict: "needs_user", note: "Needs call without view" }] },
    });

    expect(homeNeedsYouDecisions([newerAsk, olderReviewOnly, noViewNeedsUser]).map((td) => td.id)).toEqual([
      "legacy",
      "older-review",
      "newer",
    ]);
  });

  it("excludes closed, cancelled, dismissed, user_check, working, and plain agent_asks to-dos", () => {
    const todos: Todo[] = [
      makeTodo("closed", {
        done_at: t2,
        supervision: { supervisor: "dir-a", state: "needs_user" },
        view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
      }),
      makeTodo("cancelled", {
        cancelled_at: t2,
        supervision: { supervisor: "dir-a", state: "needs_user" },
      }),
      makeTodo("dismissed", {
        supervision: { supervisor: "dir-a", state: "needs_user", reviews: [{ at: t2, verdict: "needs_user" }] },
        decision_review: { review_at: t2, dismissal_id: "d1" },
        view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
      }),
      makeTodo("can-wait", {
        supervision: { supervisor: "dir-a", state: "needs_user", reviews: [{ at: t2, verdict: "needs_user" }] },
        ask: { outcome: "decide", verdict: "Deferred", asked_at: t2, for_briefing: true },
        view: { phase: "needs_you", section: "can_wait", reason: "can_wait", rank: 0 },
      }),
      makeTodo("user-check", {
        supervision: { supervisor: "dir-a", state: "user_check", reviews: [{ at: t2, verdict: "accepted" }] },
        ask: { outcome: "done", verdict: "Please verify", asked_at: t2 },
        view: { phase: "ready", section: "just_finished", reason: "finished_unseen", rank: 0 },
      }),
      makeTodo("agent-asks-only", {
        view: { phase: "needs_you", section: "needs_you", reason: "agent_asks", rank: 0 },
      }),
      makeTodo("can-wait-with-agent-asks", {
        supervision: { supervisor: "dir-a", state: "needs_user", reviews: [{ at: t2, verdict: "needs_user" }] },
        ask: { outcome: "decide", verdict: "Deferred", asked_at: t2, for_briefing: true },
        view: { phase: "needs_you", section: "needs_you", reason: "agent_asks", rank: 0 },
      }),
      makeTodo("needs-user-with-agent-asks", {
        supervision: { supervisor: "dir-a", state: "needs_user", reviews: [{ at: t2, verdict: "needs_user" }] },
        ask: { outcome: "decide", verdict: "Choose option", asked_at: t2 },
        view: { phase: "needs_you", section: "needs_you", reason: "agent_asks", rank: 0 },
      }),
      makeTodo("legacy-for-briefing", {
        supervision: { supervisor: "dir-a", state: "needs_user", reviews: [{ at: t2, verdict: "needs_user" }] },
        ask: { outcome: "decide", verdict: "Deferred without view", asked_at: t2, for_briefing: true },
      }),
      makeTodo("working", {
        view: { phase: "working", section: "working", reason: "agent_running", rank: 0 },
      }),
    ];

    expect(homeNeedsYouDecisions(todos).map(t => t.id)).toEqual(["legacy-for-briefing"]);
  });
});

 it("shows and counts a deferred decision from the server without creating another question", () => {
  const todo=makeTodo("deferred",{supervision:{supervisor:"direction",state:"needs_user"},ask:{outcome:"decide",verdict:"Choose a date",asked_at:t2,for_briefing:true},view:{phase:"needs_you",section:"needs_you",reason:"can_wait",can_wait:true,rank:0}});
  expect(homeNeedsYouDecisions([todo])).toEqual([todo]);
  expect(homeNeedsYouDecisions([{...todo,done_at:t3}])).toEqual([]);
 });

describe("decisionFreshness grouping", () => {
  it("keeps a recent decision current without any lifecycle fields", () => {
    const todo = makeTodo("fresh", { ask: { outcome: "decide", verdict: "ok", asked_at: new Date(NOW - 2 * 3600_000).toISOString() } });
    expect(decisionFreshness(todo, NOW).group).toBe("current");
  });

  it.each(["expired", "recipient_invalid"] as const)("moves an explicit server %s state to recheck even when recent", (state) => {
    const todo = makeTodo("state-" + state, {
      lifecycle_state: state,
      ask: { outcome: "decide", verdict: "ok", asked_at: new Date(NOW - 3600_000).toISOString() },
    });
    const verdict = decisionFreshness(todo, NOW);
    expect(verdict.group).toBe("recheck");
    expect(verdict.reasons).toContain("lifecycle_state");
  });

  it("keeps an unanswered 26h needs_recheck ask current: the sweep's routine state is not a demotion", () => {
    const todo = makeTodo("needs-recheck-26h", {
      lifecycle_state: "needs_recheck",
      expires_at: new Date(NOW + 5 * DAY).toISOString(),
      last_reviewed_at: new Date(NOW - 3600_000).toISOString(),
      ask: { outcome: "decide", verdict: "ok", asked_at: new Date(NOW - 26 * 3600_000).toISOString() },
    });
    expect(decisionFreshness(todo, NOW)).toEqual({ group: "current", reasons: [] });
  });

  it("flags a past lifecycle expires_at as source_expired", () => {
    const todo = makeTodo("expired-source", {
      expires_at: new Date(NOW - DAY).toISOString(),
      ask: { outcome: "decide", verdict: "ok", asked_at: new Date(NOW - 3600_000).toISOString() },
    });
    expect(decisionFreshness(todo, NOW).reasons).toContain("source_expired");
  });

  it("does not flag a future expires_at", () => {
    const todo = makeTodo("future-expiry", {
      expires_at: new Date(NOW + DAY).toISOString(),
      ask: { outcome: "decide", verdict: "ok", asked_at: new Date(NOW - 3600_000).toISOString() },
    });
    expect(decisionFreshness(todo, NOW).group).toBe("current");
  });

  it("moves an old unanswered decision with no lifecycle review to recheck by age", () => {
    const todo = makeTodo("old-legacy", {
      ask: { outcome: "decide", verdict: "pick", asked_at: new Date(NOW - 21 * DAY).toISOString() },
    });
    const verdict = decisionFreshness(todo, NOW);
    expect(verdict.group).toBe("recheck");
    expect(verdict.reasons).toEqual(["aged"]);
  });

  it("uses the fourteen-day boundary inclusively and keeps just-under fourteen days current", () => {
    const atBoundary = makeTodo("boundary", { created_at: new Date(NOW - 14 * DAY).toISOString(), updated_at: new Date(NOW - 14 * DAY).toISOString() });
    const justUnder = makeTodo("under", { created_at: new Date(NOW - (14 * DAY - 3600_000)).toISOString(), updated_at: new Date(NOW - (14 * DAY - 3600_000)).toISOString() });
    expect(decisionFreshness(atBoundary, NOW).group).toBe("recheck");
    expect(decisionFreshness(justUnder, NOW).group).toBe("current");
  });

  it.each(["active", "needs_recheck", ""] as const)(
    "moves a 21-day-old decision to recheck by age even when the sweep just stamped it (state %s)",
    (state) => {
      const todo = makeTodo("old-swept-" + (state || "unset"), {
        lifecycle_state: state,
        review_at: new Date(NOW + DAY).toISOString(),
        last_reviewed_at: new Date(NOW - 6 * 3600_000).toISOString(),
        ask: { outcome: "decide", verdict: "pick", asked_at: new Date(NOW - 21 * DAY).toISOString() },
      });
      expect(decisionFreshness(todo, NOW)).toEqual({ group: "recheck", reasons: ["aged"] });
    },
  );

  it("never promotes a young decision on lifecycle bookkeeping alone", () => {
    const todo = makeTodo("young-old-review", {
      lifecycle_state: "active",
      last_reviewed_at: new Date(NOW - 30 * DAY).toISOString(),
      ask: { outcome: "decide", verdict: "pick", asked_at: new Date(NOW - DAY).toISOString() },
    });
    expect(decisionFreshness(todo, NOW).group).toBe("current");
  });

  it("does not treat an unknown lifecycle state as an explicit verdict", () => {
    const todo = makeTodo("unknown-state", { lifecycle_state: "something_new" });
    expect(decisionFreshness(todo, NOW).group).toBe("current");
  });
});

describe("partitionDecisionTodos", () => {
  it("splits an ordered list into current and recheck groups preserving order and reasons", () => {
    const fresh = makeTodo("fresh", { ask: { outcome: "decide", verdict: "a", asked_at: new Date(NOW - DAY).toISOString() } });
    const recheckAsk = makeTodo("recheck-ask", { lifecycle_state: "needs_recheck", ask: { outcome: "decide", verdict: "r", asked_at: new Date(NOW - DAY).toISOString() } });
    const staleState = makeTodo("stale-state", { lifecycle_state: "expired", ask: { outcome: "decide", verdict: "b", asked_at: new Date(NOW - DAY).toISOString() } });
    const staleAge = makeTodo("stale-age", { ask: { outcome: "decide", verdict: "c", asked_at: new Date(NOW - 30 * DAY).toISOString() } });
    const partition = partitionDecisionTodos([fresh, recheckAsk, staleState, staleAge], NOW);
    expect(partition.current.map((t) => t.id)).toEqual(["fresh", "recheck-ask"]);
    expect(partition.recheck.map((t) => t.id)).toEqual(["stale-state", "stale-age"]);
    expect(partition.recheckReasons["stale-state"]).toContain("lifecycle_state");
    expect(partition.recheckReasons["stale-age"]).toEqual(["aged"]);
  });

  it("returns empty groups for an empty selection", () => {
    expect(partitionDecisionTodos([], NOW)).toEqual({ current: [], recheck: [], recheckReasons: {} });
  });
});

describe("homeNeedsYouDecisions Core rows without a view", () => {
  it("includes quiet delivery acceptance and ask decisions, excludes Later and dismissed decisions", () => {
    const delivery = makeTodo("core-delivery", {
      quiet: true,
      phase: "needs_you",
      ask: { verdict: "Approve the release", asked_at: t2 },
      delivery: { state: "pr", unblock: "user", gate: "Merge the release" },
      supervision: { supervisor: "dir-a", state: "user_check", reviews: [{ at: t2, verdict: "accepted" }] },
    });
    const decide = makeTodo("core-decide", {
      quiet: true,
      phase: "needs_you",
      ask: { outcome: "decide", verdict: "Choose", asked_at: t2 },
    });
    const later = makeTodo("core-later", {
      quiet: true,
      phase: "needs_you",
      ask: { outcome: "decide", verdict: "Later", asked_at: t2 },
      decision_later: { round_at: t2, later_until: "2099-01-01T00:00:00Z", receipt: "dl" } as Todo["decision_later"],
    });
    const dismissed = makeTodo("core-dismissed", {
      quiet: true,
      phase: "needs_you",
      ask: { outcome: "decide", verdict: "Dismissed", asked_at: t2 },
      decision_review: { review_at: t2, dismissal_id: "d1" },
      supervision: { supervisor: "dir-a", state: "needs_user", reviews: [{ at: t2, verdict: "needs_user" }] },
    });
    expect(homeNeedsYouDecisions([delivery, decide, later, dismissed]).map((t) => t.id)).toEqual([
      "core-decide",
      "core-delivery",
    ]);
  });
});

describe("homeNeedsYouDecisions delivery acceptance and Core phase boundaries", () => {
  it("keeps explicit delivery acceptance after a dismissed or Later review", () => {
    const base: Partial<Todo> = {
      quiet: true,
      phase: "pending_review",
      ask: { outcome: "decide", verdict: "Approve the release", asked_at: t2, recommend: "Merge" },
      delivery: { state: "pr", unblock: "user", gate: "Merge the release" },
      supervision: { supervisor: "dir-a", state: "user_check", reviews: [{ at: t2, verdict: "accepted" }] },
    };
    const dismissed = makeTodo("delivery-dismissed", {
      ...base,
      decision_review: { review_at: t2, dismissal_id: "d1" },
    });
    const later = makeTodo("delivery-later", {
      ...base,
      decision_later: { round_at: t2, later_until: "2099-01-01T00:00:00Z", receipt: "dl" } as Todo["decision_later"],
    });
    const legacyDismissed = makeTodo("delivery-legacy-dismissed", {
      ...base,
      view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
      decision_review: { review_at: t2, dismissal_id: "d2" },
    });
    const current = makeTodo("delivery-current", base);
    expect(homeNeedsYouDecisions([dismissed, later, legacyDismissed, current]).map((t) => [t.id, t.ask?.recommend])).toEqual([
      ["delivery-current", "Merge"],
      ["delivery-dismissed", undefined],
      ["delivery-later", undefined],
      ["delivery-legacy-dismissed", undefined],
    ]);
  });

  it.each<Partial<Todo>>([
    { phase: "future_phase" as Todo["phase"] },
    { view: { phase: "needs_you", section: "future_section" as NonNullable<Todo["view"]>["section"], reason: "owner_decides", rank: 0 } },
    { view: { phase: "needs_you", section: "needs_you", reason: "future_reason" as NonNullable<Todo["view"]>["reason"], rank: 0 } },
  ])("falls back to explicit requests when the manager projection is unreadable (%j)", (projection) => {
    const ask = makeTodo("ask", { ...projection, ask: { outcome: "decide", verdict: "Choose", asked_at: t1 } });
    const review = makeTodo("review", { ...projection, supervision: { supervisor: "lead", state: "needs_user" } });
    const approval = makeTodo("approval", { ...projection, delivery: { state: "pr", unblock: "user" } });
    const ordinary = makeTodo("ordinary", projection);
    expect(homeNeedsYouDecisions([ordinary, review, approval, ask])).toEqual([approval, ask, review]);
  });

  it("leaves approvals handled by someone else and settled deliveries out", () => {
    const base = makeTodo("delivery", {
      phase: "pending_review",
      supervision: { supervisor: "lead", state: "user_check" },
      delivery: { state: "pr", unblock: "user" },
    });
    expect(homeNeedsYouDecisions([
      { ...base, id: "closed", done_at: t2 },
      { ...base, id: "cancelled", cancelled_at: t2 },
      { ...base, id: "live", delivery: { state: "live", unblock: "user" } },
      { ...base, id: "supervised", delivery: { state: "pr", unblock: "supervisor" } },
      { ...base, id: "working", phase: "working" },
      { ...base, id: "supervisor-review", supervision: { supervisor: "lead", state: "pending_review" } },
    ])).toEqual([]);
  });

  it("excludes Core rows whose phase is not needs_you even with residual needs_user review", () => {
    const residual: Partial<Todo> = {
      supervision: { supervisor: "dir-a", state: "needs_user", reviews: [{ at: t2, verdict: "needs_user" }] },
      ask: { outcome: "decide", verdict: "Stale decision", asked_at: t2 },
    };
    const working = makeTodo("core-working", { ...residual, phase: "working" });
    const waiting = makeTodo("core-waiting", { ...residual, phase: "waiting" });
    const pendingReview = makeTodo("core-pending-review", { ...residual, phase: "pending_review" });
    const needsYou = makeTodo("core-needs-you", { ...residual, phase: "needs_you" });
    expect(homeNeedsYouDecisions([working, waiting, pendingReview, needsYou]).map((t) => t.id)).toEqual(["core-needs-you"]);
  });
});
