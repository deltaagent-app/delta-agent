import type { ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { t } from "../i18n";
import { useModules } from "../lib/modules";
import { useLocation, useNavigate } from "../lib/router";
import { useSetup } from "../lib/setup";
import { useViewer } from "../lib/viewer";
import { workTourIndex, workTourStops, type WorkTourStop } from "../lib/workTour";
import { Icon } from "./Icon";
import { TourStrip } from "./TourStrip";

/**
 * The tour of Work after the first setup (lib/workTour.ts). It opens by itself
 * once, asks before it goes anywhere, and can be ended at every stop. A reload
 * keeps its place; leaving a stop's page to look around does too.
 */
export function WorkTour(): ReactNode {
  const { tour, guideTaskId, updateSetup } = useSetup();
  const { on } = useModules();
  const { accounts } = useViewer();
  const { pathname } = useLocation();
  const navigate = useNavigate();
  if (!tour) return null;

  const stops = workTourStops(on, accounts, guideTaskId);
  const index = workTourIndex(stops, tour);
  const stop = stops[index];
  const first = index === 0;
  const last = index === stops.length - 1;
  const show = ({ path }: WorkTourStop) => {
    if (path && path !== pathname) navigate(path);
  };
  const go = (to: number) => {
    updateSetup({ tour: stops[to].key });
    show(stops[to]);
  };
  const end = () => {
    updateSetup({ tour: undefined });
    // The strip goes with the button that held the focus.
    document.getElementById("main")?.focus({ preventScroll: true });
  };

  return (
    <TourStrip
      id="work-tour-title"
      count={t("workTour.count", { step: index + 1, total: stops.length })}
      title={t(stop.title)}
      body={t(stop.body)}
      onClose={end}
      actions={
        // One button leads on through every stop, so it keeps the focus.
        <>
          {stop.path && stop.path !== pathname ? (
            <Button label={t("workTour.show")} size="sm" variant="ghost" onClick={() => show(stop)} />
          ) : null}
          {last ? null : (
            <Button label={first ? t("workTour.skip") : t("workTour.end")} size="sm" variant="ghost" onClick={end} />
          )}
          {first ? null : (
            <Button
              label={t("common.back")}
              size="sm"
              variant="ghost"
              icon={<Icon name="arrow-left" size={13} />}
              onClick={() => go(index - 1)}
            />
          )}
          <Button
            label={first ? t("workTour.start") : last ? t("workTour.finish") : t("workTour.next")}
            size="sm"
            variant="primary"
            onClick={() => (last ? end() : go(index + 1))}
          />
        </>
      }
    >
      {stop.points.length ? (
        <ul className="demo-bar__points" aria-label={t("workTour.points")}>
          {stop.points.map((point) => (
            <li key={point}>{t(point)}</li>
          ))}
        </ul>
      ) : null}
    </TourStrip>
  );
}
