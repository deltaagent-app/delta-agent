import type { ReactNode } from "react";
import type { TaskStatus } from "../lib/api";
import { Link } from "../lib/router";

export type ReadoutItem = {
  key: string;
  value: ReactNode;
  label?: string;
  /** Words before the figure, for readouts like "Next run in 2h". */
  lead?: string;
  /** Lamp colour; omit for a plain figure such as spend. */
  status?: TaskStatus | "off";
  lit?: boolean;
  hollow?: boolean;
  flash?: boolean;
  to?: string;
  title?: string;
};

/**
 * A single line of panel readouts: lamp, figure, label. It replaces the
 * big-number stat tiles; the figures stay legible but never shout.
 */
export function Readout({
  items,
  label,
  className,
}: {
  items: ReadoutItem[];
  label: string;
  className?: string;
}): ReactNode {
  return (
    <ul className={`readout ${className ?? ""}`} aria-label={label}>
      {items.map((item) => {
        const content = (
          <>
            {item.status ? (
              <span
                className="lamp readout__lamp"
                data-status={item.status}
                data-lit={item.lit ? "true" : undefined}
                data-hollow={item.hollow ? "true" : undefined}
                data-flash={item.flash ? "true" : undefined}
                aria-hidden="true"
              />
            ) : null}
            {item.lead ? <span className="readout__lead">{item.lead}</span> : null}
            <span className="readout__value tabular">{item.value}</span>
            {item.label ? <span className="readout__label">{item.label}</span> : null}
          </>
        );
        return (
          <li className="readout__item" key={item.key} title={item.title}>
            {item.to ? (
              <Link to={item.to} className="readout__link">
                {content}
              </Link>
            ) : (
              content
            )}
          </li>
        );
      })}
    </ul>
  );
}
