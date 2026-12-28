import { useCallback, useMemo } from "react";
import { useLocation, useNavigate } from "./router";

/*
 * Links to one setting, as the server gives them for what an agent does not
 * change (personSettings in internal/orchestrator/thread_settings_actions.go):
 * ?setting=<name>, with ?project=<id> where it is a project's. The page that
 * holds the setting opens it and then drops both from the address.
 */

export interface SettingLink {
  setting: string;
  /** "" when the link names none. */
  project: string;
}

export function useSettingLink(): { link: SettingLink | null; done: () => void } {
  const { pathname, search, hash } = useLocation();
  const navigate = useNavigate();
  const link = useMemo(() => {
    const query = new URLSearchParams(search);
    const setting = query.get("setting");
    return setting ? { setting, project: query.get("project") ?? "" } : null;
  }, [search]);
  const done = useCallback(() => {
    const query = new URLSearchParams(search);
    query.delete("setting");
    query.delete("project");
    const rest = query.toString();
    navigate(`${pathname}${rest ? `?${rest}` : ""}${hash}`, { replace: true });
  }, [pathname, search, hash, navigate]);
  return { link, done };
}

/** Scrolls to the field of a setting and puts the focus in it. */
export function showSetting(setting: string): void {
  const field = document.querySelector<HTMLElement>(`[data-setting~="${CSS.escape(setting)}"]`);
  if (!field) return;
  // The anchor has no box of its own (.setting-anchor), so its field scrolls.
  field.firstElementChild?.scrollIntoView({ block: "center" });
  field.querySelector<HTMLElement>("input, textarea, select, button, [tabindex]")?.focus({ preventScroll: true });
}
