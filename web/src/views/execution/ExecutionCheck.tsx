// The four dimensions under a form that picks a launcher, a model and an effort (New Agent, a preset's candidate):
// the combination is checked on the computer (POST /execution/validate) — nothing shown when it is allowed, the hub's
// words when it runs with a notice (an experimental bridge marked), its reason in red and the form's confirm disabled
// when it is blocked, each alternative a one-tap replacement. "Engine and channel" folds out the route: the engines and
// channels narrow one another, and the pick carries explicit dimensions back to the form.
import { useEffect, useState } from "react";
import { t } from "../../i18n";
import {
  channelLabel, cleanSpec, pickOfSpec, reportBlocked, runtimeLabel, verdictBlocks,
  type ExecutionCatalog, type ExecutionSpec, type SpecPick,
} from "../../lib/execution";
import { Button, cx } from "../../ui/atoms";
import { useExecutionCatalog, useVerdict } from "./hooks";
import { RouteFields } from "./RouteFields";
import { VerdictNote } from "./VerdictNote";

export interface ExecutionCheckProps {
  machine: string;
  launcher: string;
  model?: string;
  effort?: string;
  /** The form's own runtime and channel, when it keeps them (a preset's candidate). */
  runtime?: string;
  channel?: string;
  /** The form whose confirm a blocked combination disables (lib/execution.ts reportBlocked), and this part's key in it. */
  scope?: string;
  part?: string;
  /** The verdict's level changed: blocked or not. */
  onBlocked?: (blocked: boolean) => void;
  /** An alternative or a route was taken: the form applies explicit model, effort, runtime and channel dimensions. */
  onPick: (pick: SpecPick) => void;
  disabled?: boolean;
  /** Controlled catalog (tests, a parent that read it). */
  catalog?: ExecutionCatalog | null;
  /** Quiet resting presentation when folded without a notice or block. */
  compact?: boolean;
}

function launcherFallbackSpec(catalog: ExecutionCatalog | null, launcher: string): ExecutionSpec | null {
  const name = launcher.trim();
  if (!catalog || !name) return null;
  for (const c of catalog.channels) {
    if (c.kind === "native" && (c.name === `native:${name}` || c.runtime === name)) {
      return { runtime: c.runtime || name, channel: c.name };
    }
    if (c.kind === "external_shell" && c.name === `shell:${name}`) {
      return c.runtime ? { runtime: c.runtime, channel: c.name } : { channel: c.name };
    }
  }
  for (const c of catalog.channels) {
    if (c.kind !== "managed") continue;
    const runtimes = c.runtimes ?? [];
    if (c.name === name && runtimes.length === 1) {
      return { runtime: runtimes[0], channel: c.name };
    }
    for (const r of runtimes) {
      if (name === `${c.name}-${r}`) {
        return { runtime: r, channel: c.name };
      }
    }
  }
  return null;
}

export function ExecutionCheck({ machine, launcher, model, effort, runtime, channel, scope, part, onBlocked, onPick, disabled, catalog: controlled, compact = false }: ExecutionCheckProps) {
  const { catalog } = useExecutionCatalog(machine || undefined, true, controlled);
  // Explicit dimensions win; callers that still pass a known launcher keep compatibility validation without catalog aliases.
  const fallback = !runtime && !channel ? launcherFallbackSpec(catalog, launcher) : null;
  const known = Boolean(catalog && (runtime || channel || fallback));
  const spec: ExecutionSpec | null = known
    ? cleanSpec({ runtime: runtime || fallback?.runtime, channel: channel || fallback?.channel, model, effort })
    : null;
  const { verdict } = useVerdict(spec, machine);
  const blocked = verdictBlocks(verdict);
  const [open, setOpen] = useState(false);
  const [route, setRoute] = useState<ExecutionSpec>({});
  const { verdict: routeVerdict } = useVerdict(open && (route.runtime || route.channel) ? cleanSpec({ ...route, model, effort }) : null, machine);

  useEffect(() => {
    onBlocked?.(blocked);
    if (scope && part) reportBlocked(scope, part, blocked);
    // eslint-disable-next-line react-hooks/exhaustive-deps -- report each change of the level
  }, [blocked, scope, part]);
  useEffect(() => () => {
    if (scope && part) reportBlocked(scope, part, false);
  }, [scope, part]);

  const hasVerdict = Boolean(verdict && verdict.level !== "allowed");
  const quiet = compact && !open && !hasVerdict;

  if (!catalog || !known && !open) {
    return catalog && catalog.runtimes.length > 0 ? <RouteToggle open={open} quiet={quiet} onToggle={() => setOpen((o) => !o)} disabled={disabled} /> : null;
  }
  // The hub validates explicit routes without requiring a legacy launcher mapping.
  const take = (alt: ExecutionSpec) => {
    onPick(pickOfSpec(alt));
  };
  const current = spec ?? {};
  const routeText = [runtimeLabel(current.runtime), channelLabel(catalog, current.channel)].filter(Boolean).join(" · ");
  return (
    <div data-execution-check="" className="flex flex-col gap-2">
      <VerdictNote verdict={verdict} catalog={catalog} busy={disabled} onReplace={(alt) => take({ ...alt, model: alt.model ?? model, effort: alt.effort ?? effort })} />
      <div className={cx("flex flex-wrap items-center", quiet ? "gap-x-1.5 gap-y-0.5 px-1" : "gap-2")}>
        <RouteToggle open={open} quiet={quiet} onToggle={() => (setRoute(cleanSpec({ runtime: current.runtime, channel: current.channel })), setOpen((o) => !o))} disabled={disabled} />
        {!open && routeText && (
          <span className="min-w-0 truncate text-submeta text-ink-3">
            {quiet ? `· ${routeText}` : routeText}
          </span>
        )}
      </div>
      {open && (
        <div data-execution-route="" className="flex flex-col gap-2 rounded-control border border-line p-2.5">
          <RouteFields catalog={catalog} machine={machine} spec={route} onChange={setRoute} dimensions={["runtime", "channel"]} disabled={disabled} />
          <VerdictNote verdict={routeVerdict} catalog={catalog} busy={disabled} onReplace={(alt) => setRoute(cleanSpec({ runtime: alt.runtime, channel: alt.channel }))} />
          <Button
            size="sm"
            tone="secondary"
            className="self-start"
            testId="execution-route-use"
            disabled={disabled || !routeVerdict || verdictBlocks(routeVerdict)}
            onClick={() => {
              if (!routeVerdict) return;
              take({ ...routeVerdict.spec, model: model || undefined, effort: effort || routeVerdict.spec.effort });
              setOpen(false);
            }}
          >
            {t("execution.route_use")}
          </Button>
        </div>
      )}
    </div>
  );
}

function RouteToggle({ open, quiet = false, onToggle, disabled }: { open: boolean; quiet?: boolean; onToggle: () => void; disabled?: boolean }) {
  return (
    <button
      type="button"
      data-testid="execution-route-toggle"
      aria-expanded={open}
      disabled={disabled}
      onClick={onToggle}
      className={cx(
        "touch-hit self-start disabled:opacity-60",
        quiet
          ? "text-submeta text-ink-3 transition-colors hover:text-ink-2 hover:underline"
          : "text-label font-medium text-accent-ink hover:underline",
      )}
    >
      {open ? t("execution.route_hide") : t("execution.route_show")}
    </button>
  );
}
