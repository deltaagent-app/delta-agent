import { useEffect, useRef, type KeyboardEvent, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { t } from "../i18n";
import {
  canLeaveDemo,
  closeTour,
  goToStop,
  leaveDemo,
  openTour,
  TOUR_STOPS,
  useDemoTour,
} from "../lib/demo";
import { useLocation, useNavigate } from "../lib/router";
import { Icon } from "./Icon";

/**
 * The demo's notice under the top bar, on every page of the demo.
 * Closed, it says what this panel is and offers the tour and the way back to
 * a real panel. Open, it is the guided tour: one stop per main flow, each
 * taking the panel to the page that shows it. It sits in the page's flow, so
 * it never covers a reply box or a header action; Escape puts the tour away.
 */
export function DemoBar(): ReactNode {
  const tour = useDemoTour();
  const navigate = useNavigate();
  const location = useLocation();
  const stop = TOUR_STOPS[tour.step] ?? TOUR_STOPS[0];
  const last = tour.step >= TOUR_STOPS.length - 1;
  const stopPath = stop.path.split("#")[0];

  // A stop reached with Next or Back takes the panel to its page; arriving
  // on the tour, or reloading at a stop, leaves the page as it is.
  const moved = useRef(false);
  useEffect(() => {
    if (!tour.open || !moved.current) return;
    moved.current = false;
    if (location.pathname + location.hash !== stop.path) navigate(stop.path);
    // Only a new stop moves the panel.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [tour.open, tour.step]);

  if (!tour.open) {
    return (
      <div className="demo-bar" role="note" aria-label={t("demoBar.label")}>
        <Icon name="info" size={15} />
        <p className="demo-bar__text">
          <strong>{t("demoBar.title")}</strong> {t("demoBar.body")}
        </p>
        <span className="demo-bar__actions">
          <Button label={t("demoBar.tour")} size="sm" variant="ghost" onClick={() => openTour()} />
          {canLeaveDemo() ? <Button label={t("demoBar.leave")} size="sm" onClick={leaveDemo} /> : null}
        </span>
      </div>
    );
  }

  const go = (step: number) => {
    moved.current = true;
    goToStop(step);
  };
  const onKeyDown = (event: KeyboardEvent<HTMLElement>) => {
    if (event.key !== "Escape") return;
    event.stopPropagation();
    closeTour();
  };

  return (
    <section
      className="demo-bar demo-bar--tour"
      aria-labelledby="demo-tour-title"
      onKeyDown={onKeyDown}
    >
      <Icon name="info" size={15} />
      <div className="demo-bar__text" aria-live="polite">
        <p className="demo-bar__count">
          {t("demoTour.count", { step: tour.step + 1, total: TOUR_STOPS.length })}
        </p>
        <h2 className="demo-bar__title" id="demo-tour-title">
          {t(stop.title)}
        </h2>
        <p className="demo-bar__body">{t(stop.body)}</p>
      </div>
      <span className="demo-bar__actions">
        {location.pathname !== stopPath ? (
          <Button label={t("demoTour.show")} size="sm" variant="ghost" onClick={() => navigate(stop.path)} />
        ) : null}
        {tour.step > 0 ? (
          <Button
            label={t("common.back")}
            variant="ghost"
            size="sm"
            icon={<Icon name="arrow-left" size={13} />}
            onClick={() => go(tour.step - 1)}
          />
        ) : null}
        {last ? (
          <>
            {canLeaveDemo() ? (
              <Button label={t("demoBar.leave")} size="sm" variant="ghost" onClick={leaveDemo} />
            ) : null}
            <Button label={t("demoTour.finish")} size="sm" onClick={closeTour} />
          </>
        ) : (
          <Button label={t("demoTour.next")} size="sm" onClick={() => go(tour.step + 1)} />
        )}
        <Button
          label={t("demoTour.close")}
          variant="ghost"
          size="sm"
          isIconOnly
          icon={<Icon name="close" size={14} />}
          onClick={closeTour}
        />
      </span>
    </section>
  );
}
