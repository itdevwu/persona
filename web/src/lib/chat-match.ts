// ⌘K's match for a chat by what its row shows (views/shell/overlays/Palette.tsx), shared with the Split Stage's session
// picker (views/shell/overlays/split-picker-search.ts) so the two rank a typed word the same way.
import { t } from "../i18n";
import { conversationTitle } from "./conversations";
import { matchPaletteWords } from "./palette";
import { spaceLabel } from "./space-name";
import type { Session } from "./types";

/** A chat's match by its title (starting with what was typed 100, containing it 80), then every word in its folder,
 *  computer or last line (40). `query` is lowercased already. */
export function chatMatch(s: Session, query: string, title: string, machine: string): number {
  return matchPaletteWords(title, query, [s.title, s.cwd, spaceLabel(s), s.slot_name, machine, s.last_text].join(" "));
}

/** A Persona chat's match: by its readable title as the sidebar shows it, and the main chat by its name too. */
export function personaChatMatch(s: Session, query: string, main: boolean): number {
  return Math.max(chatMatch(s, query, conversationTitle(s), "persona"), main ? matchPaletteWords(t("sidebar.main_chat"), query, "") : 0);
}
