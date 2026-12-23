# Quick Pick (`extensions/quickpick`)

Proactive quick-decision deck extension for Persona. Persona proactively packages high-confidence, low-friction action proposals into a minimal three-way decision deck (**Approve** with a 5-second undo window, **Skip**, or **Defer & Chat**), while continuously calibrating per-category taste weights and cooldowns.

## Features

- **Minimal three-way decision flow**: Approve (record the choice), Skip (`rejected`), or Defer (`deferred` with optional follow-up note), plus Undo and Requeue.
- **Safety boundaries**: Rejects `high` risk proposals from entering Quick Pick, enforces `expires_at` auto-expiry, guarantees idempotent `decision_id` handling, and records append-only audit logs in `data_dir/audit.jsonl`.
- **Adaptive taste calibration**: Tracks per-category approval/skip ratios and triggers a configurable cooldown after consecutive skips.
- **Assistant & event hooks**: Exposes `quickpick_propose` and `quickpick_taste_summary` connector tools, listens to `inbox.changed` and `agent.changed`, and serves `/api/v1/quickpick/*` alongside declarative `nav_page` and `overview_card` UI views.

## What approval records

The packaged extension records your choice and does not run the proposed tool. You can undo approval for five seconds by default. In history, an approval without an executor has `decision: approve` and `status: failed` with an explanatory `error_message`. Only a confirmed execution contributes to time saved. The previous demonstration's exact dispatch messages are treated as unexecuted choices.

Restarting retains the original undo deadline. Pending approvals are never executed on restart. An interrupted action without a confirmed result requires checking the original service before retrying.

## Decision IDs

Each open card carries a `next_decision_id` issued and saved by the extension. Its buttons use that ID, so repeating the same choice returns the saved result, and a different choice from another device does not replace the first. Deferring, undoing or returning a card issues a new ID. A choice from an older view of the card then changes nothing, and the page shows the current deck. On the page, a choice on another card within 0.7 seconds of the last one is ignored as the second click of a double click.

`POST /api/v1/quickpick/proposals/{id}/decide` accepts `next_decision_id` as its `decision_id` and returns `409` when it is outdated, or `410` when the card has expired. Callers can still send their own key, but only an issued ID detects an outdated view. The `qpd_` prefix is reserved for issued IDs.

## Development & Tests

```bash
go -C extensions/quickpick test -race ./...
go -C extensions/quickpick build ./...
```

See [SPEC.md](SPEC.md) for the original design draft.
