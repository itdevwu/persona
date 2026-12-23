import { useEffect, useMemo } from "react";
import { formerMainMenuItems, useFormerMainChats } from "../../lib/former-main";
import type { MenuItem } from "../../ui/menu-model";

export interface FormerMainMenuState {
  scope: string;
  items: MenuItem[];
  loading: boolean;
}

/** Mounted only while the main chat context menu is open, beside the other lazy menu-item providers. */
export function FormerMainMenuLoader({ manager, currentMainId, scope, onChange }: {
  manager?: string;
  currentMainId?: string;
  scope: string;
  onChange: (state: FormerMainMenuState) => void;
}) {
  const { items, loading } = useFormerMainChats(true, manager, currentMainId);
  const menuItems = useMemo(() => formerMainMenuItems(items, manager), [items, manager]);
  useEffect(() => {
    onChange({ scope, items: menuItems, loading });
  }, [scope, menuItems, loading, onChange]);
  return null;
}
