import { useCallback, useEffect, useId, useMemo, useRef, useState, type Dispatch, type SetStateAction } from "react";
import { t } from "../../i18n";
import { credentialOwner, type api } from "../../lib/api";
import { shownManager } from "../../lib/manager-choice";
import { getState, patchAssistant } from "../../lib/store";
import type { AssistantInfo } from "../../lib/types";
import { browserTimeZone } from "../../lib/user-timezone";
import { SearchableSelect } from "../../ui/SearchableSelect";
import { Row, RowFailed } from "./SettingsParts";
import zones from "./iana-zones.json";

type Profile = Pick<AssistantInfo, "manager" | "timezone" | "timezone_picked">;
type Choice = Required<Omit<Profile, "manager">>;

function zoneLabel(timeZone: string, now: Date) {
  try {
    const offset = new Intl.DateTimeFormat("en", { timeZone, timeZoneName: "longOffset" })
      .formatToParts(now).find(part => part.type === "timeZoneName")?.value;
    if (offset) return `${timeZone} (UTC${offset.slice(3) || "+00:00"})`;
  } catch {
    // A newer hub may recognize a zone before this browser can format its offset.
  }
  return timeZone;
}

type SaveState = { pending?: Choice; failed?: Choice };
type Listener = (state: SaveState, saved?: Choice) => void;

// Both settings pages use the same write order, even while neither page is mounted.
const writes = new Map<string, { tail: Promise<void>; pending: Choice }>();
const listeners = new Map<string, Set<Listener>>();

export function useAssistantTimezone<T extends Profile>(
  manager: string, scopedApi: typeof api, setInfo: Dispatch<SetStateAction<T | null>>,
) {
  const owner = credentialOwner();
  const key = JSON.stringify([owner, manager]);
  const [state, setState] = useState<SaveState>({});
  // A write can finish while the newly mounted page is still reading its profile.
  const lastSaved = useRef<Choice | undefined>(undefined);
  const startProfileRead = useCallback(() => {
    const before = lastSaved.current;
    return (profile: T) => {
      const saved = lastSaved.current;
      setInfo(before === saved ? profile : { ...profile, ...saved });
    };
  }, [setInfo]);

  useEffect(() => {
    const subscribers = listeners.get(key) ?? new Set<Listener>();
    const receive: Listener = (next, saved) => {
      setState(next);
      if (saved) {
        lastSaved.current = saved;
        setInfo(current => current && { ...current, ...saved });
      }
    };
    subscribers.add(receive);
    listeners.set(key, subscribers);
    setState({ pending: writes.get(key)?.pending });
    return () => {
      subscribers.delete(receive);
      if (!subscribers.size) listeners.delete(key);
    };
  }, [key, setInfo]);

  function save(choice: Choice) {
    if (owner !== credentialOwner()) return;
    const previous = writes.get(key)?.tail ?? Promise.resolve();
    const tail = previous.then(async () => {
      let confirmed: Choice | undefined;
      try {
        if (owner !== credentialOwner()) return;
        const saved = await scopedApi<Profile>("/assistant", { method: "PUT", json: choice });
        if (owner !== credentialOwner()) return;
        if (saved.manager === manager && saved.timezone === choice.timezone && saved.timezone_picked === choice.timezone_picked) {
          confirmed = choice;
          const active = getState().assistant;
          if (active && (active.manager || shownManager()) === manager) patchAssistant(choice);
        }
      } catch {
        // Only surface a failure if there is no newer selection.
      } finally {
        const latest = writes.get(key);
        if (latest?.tail === tail) writes.delete(key);
        if (owner === credentialOwner()) {
          const pending = writes.get(key)?.pending;
          const failed = pending || confirmed ? undefined : choice;
          listeners.get(key)?.forEach(receive => receive({ pending, failed }, confirmed));
        }
      }
    });
    writes.set(key, { tail, pending: choice });
    listeners.get(key)?.forEach(receive => receive({ pending: choice }));
  }

  return { ...state, save, startProfileRead };
}

export function AssistantTimezone({ profile, timezone }: {
  profile: Profile;
  timezone: ReturnType<typeof useAssistantTimezone>;
}) {
  const id = useId();
  const { pending, failed, save } = timezone;
  const current = pending ?? profile;
  const zone = current.timezone || browserTimeZone();
  const extraZone = zones.includes(zone) ? undefined : zone;
  const options = useMemo(() => {
    // Go's lib/time/zoneinfo.zip includes links and Etc zones omitted by supportedValuesOf.
    const names = new Set([...zones, ...(Intl.supportedValuesOf?.("timeZone") ?? [])]);
    if (extraZone) names.add(extraZone);
    const now = new Date();
    return [...names].sort().map(value => ({ value, label: zoneLabel(value, now) }));
  }, [extraZone]);

  const device = current.timezone_picked ? undefined : zoneLabel(browserTimeZone(), new Date());
  return <>
    <Row anchor="assistant-timezone" label={<label htmlFor={id}>{t("settings-assistantsettings.timezone")}</label>}
      hint={<>{device && <div>{device}</div>}{t("settings-assistantsettings.timezone_hint")}</>} wrapHint stackOnNarrow>
      <div className="w-full sm:w-64" aria-busy={!!pending}>
        <SearchableSelect id={id} title={t("settings-assistantsettings.timezone")} options={options}
          className="pointer-coarse:min-h-11"
          value={current.timezone_picked ? zone : undefined}
          placeholder={t("settings-assistantsettings.timezone_follow")}
          onChange={value => save({ timezone: value ?? browserTimeZone(), timezone_picked: value !== undefined })} />
      </div>
    </Row>
    {failed && <RowFailed text={t("settings-assistantsettings.timezone_failed")}
      retry={t("settings-assistantsettings.retry")} onRetry={() => save(failed)} />}
  </>;
}
