// Lazy-loaded by ChatView once an effective timeline exists. This chunk deliberately imports no runtime binding from
// an eager first-screen module: a new cross-chunk export name can move every minified import in the first screen.
import type { UIPlacementFormFactor } from "./ui-placements-projection";
import type {
  UIPlacementOwnerRef,
  UIPlacementTimelineBucket,
  UIPlacementTimelineClassID,
} from "./ui-placements-wire";
import { projectTimeline } from "./timeline-projection";

const KNOWN_CLASSES = new Set<UIPlacementTimelineClassID>(`supervision conversation_relay patrol_followup scheduled_task settled_dispatch settled_approval inbox_auto_forward extension_info task_done_notice auto_rollover today_briefing active_task_card answered_receipt draft_suggestion dynamic_view_report compaction_recap mode_change device_handoff`.split(" ") as UIPlacementTimelineClassID[]);

function exactScope(effective: readonly UIPlacementTimelineBucket[] | undefined, scope: string) {
  return Array.isArray(effective) ? effective.find((bucket) => bucket?.scope === scope) : undefined;
}

/** Exact already-resolved scope selection: Web never repeats the core inheritance merge. */
export function effectiveTimelineForFormFactor(
  effective: readonly UIPlacementTimelineBucket[] | undefined,
  formFactor: UIPlacementFormFactor,
): UIPlacementTimelineBucket | undefined {
  for (const scope of [`web:${formFactor}`, formFactor, "global"]) {
    const bucket = exactScope(effective, scope);
    if (bucket) return bucket;
  }
  return undefined;
}

/** Stable server query order: only known class ids with position=inside. */
export function timelineFoldClasses(bucket: UIPlacementTimelineBucket | undefined): string {
  if (!bucket || !Array.isArray(bucket.entries)) return "";
  const classes = new Set<string>();
  for (const entry of bucket.entries) {
    if (entry?.position === "inside" && KNOWN_CLASSES.has(entry.class_id)) classes.add(entry.class_id);
  }
  return [...classes].sort().join(",");
}

/** Query and presentation identity used to fence cached transcript pages and grouped projections. */
export function timelinePolicyFingerprint(
  bucket: UIPlacementTimelineBucket,
  owner?: Pick<UIPlacementOwnerRef, "hub_scope" | "manager_id">,
  entryView = false,
): string {
  const positions = (Array.isArray(bucket.entries) ? bucket.entries : [])
    .map((entry) => [entry.class_id, entry.position ?? ""])
    .sort();
  return JSON.stringify([
    owner?.hub_scope ?? "", owner?.manager_id ?? "", entryView ? "entry" : "layout", bucket.scope,
    bucket.initial_disclosure ?? "", bucket.grouping ?? "", bucket.style ?? "", positions,
  ]);
}

export interface TimelineReadPolicy {
  bucket: UIPlacementTimelineBucket;
  foldClasses: string;
  key: string;
  /** Fail-visible ids allowed to leave the main feed lane under this policy. */
  inside(items: readonly { id: string }[], meta: (id: string) => unknown): Set<string>;
}

export function timelineReadPolicy(
  effective: readonly UIPlacementTimelineBucket[] | undefined,
  formFactor: UIPlacementFormFactor,
  owner?: Pick<UIPlacementOwnerRef, "hub_scope" | "manager_id">,
  entryView = false,
): TimelineReadPolicy | undefined {
  const bucket = effectiveTimelineForFormFactor(effective, formFactor);
  return bucket ? {
    bucket,
    foldClasses: timelineFoldClasses(bucket),
    key: timelinePolicyFingerprint(bucket, owner, entryView),
    inside(items, meta) {
      const projection = projectTimeline(
        items.map((item) => ({ key: item.id, meta: meta(item.id) })), bucket,
      );
      return new Set(projection.entries.filter((entry) => entry.disposition === "inside").map((entry) => entry.key));
    },
  } : undefined;
}
