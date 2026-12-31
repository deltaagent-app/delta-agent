import type { KeyboardEvent, ReactNode } from "react";
import { Icon } from "./Icon";

/**
 * One stop of the demo's guided tour (DemoBar), in the strip under the top
 * bar. It sits in the page's flow, so it never covers a reply box or a header
 * action; Escape puts it away.
 */
export function TourStrip({
  id,
  count,
  title,
  body,
  actions,
  onClose,
}: {
  /** The title's element id; it names the strip. */
  id: string;
  count: string;
  title: string;
  body: string;
  actions: ReactNode;
  onClose: () => void;
}): ReactNode {
  const onKeyDown = (event: KeyboardEvent<HTMLElement>) => {
    if (event.key !== "Escape") return;
    event.stopPropagation();
    onClose();
  };
  return (
    <section className="demo-bar demo-bar--tour" aria-labelledby={id} onKeyDown={onKeyDown}>
      <Icon name="info" size={15} />
      <div className="demo-bar__text" aria-live="polite">
        <p className="demo-bar__count">{count}</p>
        <h2 className="demo-bar__title" id={id}>
          {title}
        </h2>
        <p className="demo-bar__body">{body}</p>
      </div>
      <span className="demo-bar__actions">{actions}</span>
    </section>
  );
}
