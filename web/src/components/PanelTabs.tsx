import { useRef, type FocusEvent, type KeyboardEvent, type ReactNode } from "react";
import { TabList, type TabListProps } from "@astryxdesign/core/TabList";

export { Tab } from "@astryxdesign/core/TabList";

/** The keys TabList moves focus with in a tablist strip. */
const MOVE_KEYS = new Set(["ArrowLeft", "ArrowRight", "Home", "End"]);

type PanelTabsProps = {
  value: string;
  onChange: (value: string) => void;
  /** The strip's accessible name. */
  label: string;
  size?: TabListProps["size"];
  hasDivider?: boolean;
  className?: string;
  /** The area a tour lights (lib/workTour.ts). */
  "data-tour"?: string;
  children: ReactNode;
};

/**
 * Astryx's TabList speaking the WAI-ARIA tabs pattern (`role="tablist"`,
 * `aria-selected`), with Platform's keyboard behaviour on top: an arrow key,
 * Home or End moves to a tab and selects it at once. Astryx alone only moves
 * focus there and waits for Enter or Space. The strip keeps the key, so a
 * page's own arrow-key handling never sees it.
 *
 * Every Tab inside names its panel with `panelId`; the panel carries
 * `role="tabpanel"` and that id.
 */
export function PanelTabs({
  value,
  onChange,
  label,
  size,
  hasDivider,
  className,
  "data-tour": tour,
  children,
}: PanelTabsProps): ReactNode {
  // Set by a moving key, read by the focus that key causes. TabList moves
  // focus inside its own keydown handler, so the focus arrives before the
  // microtask that clears the flag.
  const moving = useRef(false);

  const onKeyDown = (event: KeyboardEvent<HTMLElement>) => {
    if (!MOVE_KEYS.has(event.key) || event.altKey || event.ctrlKey || event.metaKey) return;
    event.stopPropagation();
    moving.current = true;
    queueMicrotask(() => {
      moving.current = false;
    });
  };

  const onFocus = (event: FocusEvent<HTMLElement>) => {
    if (!moving.current) return;
    moving.current = false;
    const next = (event.target as HTMLElement)
      .closest<HTMLElement>("[data-tab-value]")
      ?.getAttribute("data-tab-value");
    if (next != null && next !== value) onChange(next);
  };

  return (
    <TabList
      role="tablist"
      aria-label={label}
      value={value}
      onChange={onChange}
      size={size}
      hasDivider={hasDivider}
      className={className}
      data-tour={tour}
      onKeyDown={onKeyDown}
      onFocus={onFocus}
    >
      {children}
    </TabList>
  );
}
