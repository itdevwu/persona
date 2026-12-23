// The two pipeline-state reads the task tray and the tray contents need on the first screen; the rest of
// role-pipeline-status.ts (words, tones, stopped stages, summaries) loads with the pipeline views that draw them.
import type { RolePipelineEffectiveState, RolePipelineState, RolePipelineSummary } from "../../lib/task-core-wire";

export type EffectiveSource = RolePipelineState | Pick<RolePipelineSummary, "state" | "effective_state"> | undefined;

/** The server's effective state for a summary, or the raw state for an older manager that omits it. */
export function rolePipelineEffectiveState(source: EffectiveSource): RolePipelineEffectiveState | undefined {
  if (!source) return undefined;
  return typeof source === "string" ? source : source.effective_state ?? source.state;
}

/** True while the pipeline is an open collaboration run for conversation/dock/tray filters: everything except the
 *  settled states (completed, cancelled, task_waiting, closed). */
export function isOpenPipelineState(state: RolePipelineEffectiveState | RolePipelineState | undefined): boolean {
  return state !== undefined && state !== "completed" && state !== "cancelled" && state !== "task_waiting" && state !== "closed";
}
