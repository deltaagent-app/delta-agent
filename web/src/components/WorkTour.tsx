import { useEffect, useRef, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { t } from "../i18n";
import { useModules } from "../lib/modules";
import { useLocation, useNavigate } from "../lib/router";
import { useSetup } from "../lib/setup";
import { useViewer } from "../lib/viewer";
import { taskPath, workTourIndex, workTourStops } from "../lib/workTour";
import { TourSpotlight } from "./TourSpotlight";

/**
 * The tour of Work after the first setup (lib/workTour.ts). It opens by itself
 * once, asks before it goes anywhere, and can be ended at every stop. A reload
 * keeps its place; the browser's Back ends it.
 */
export function WorkTour(): ReactNode {
  const { tour } = useSetup();
  return tour ? <OpenTour tour={tour} /> : null;
}

function OpenTour({ tour }: { tour: string }): ReactNode {
  const { guideTaskId, updateSetup } = useSetup();
  const { on } = useModules();
  const { accounts } = useViewer();
  const { pathname } = useLocation();
  const navigate = useNavigate();

  const stops = workTourStops(on, accounts, guideTaskId);
  const index = workTourIndex(stops, tour);
  const { key, path, areas, title, body } = stops[index];
  const first = index === 0;
  const last = index === stops.length - 1;

  const go = (to: number) => updateSetup({ tour: stops[to].key });
  const end = () => {
    updateSetup({ tour: undefined });
    // The card goes with the button that held the focus.
    window.setTimeout(() => document.getElementById("main")?.focus({ preventScroll: true }), 0);
  };
  const next = () => {
    if (!last) return go(index + 1);
    end();
    // The task setup started is where the work goes on.
    if (guideTaskId) navigate(taskPath(guideTaskId));
  };
  const back = first ? undefined : () => go(index - 1);

  // The tour replaces its own pages in the history, so leaving one it had
  // opened is the person's doing.
  const reached = useRef("");
  useEffect(() => {
    if (!path) return;
    if (pathname === path) reached.current = key;
    else if (reached.current === key) end();
    else navigate(path, { replace: true });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key, path, pathname]);

  return (
    <TourSpotlight
      stop={key}
      areas={areas}
      title={t(title)}
      body={t(body, { count: stops.length - 1 })}
      progress={index / (stops.length - 1)}
      onClose={end}
      onNext={next}
      onBack={back}
      footer={
        <>
          {first ? null : (
            <span className="tour__count">{t("workTour.count", { step: index, total: stops.length - 1 })}</span>
          )}
          <span className="tour__buttons">
            {last ? null : (
              <Button label={first ? t("workTour.skip") : t("workTour.end")} size="sm" variant="ghost" onClick={end} />
            )}
            {back ? <Button label={t("common.back")} size="sm" variant="ghost" onClick={back} /> : null}
            {/* One button leads on through every stop, so it keeps the focus. */}
            <Button
              className="tour__next"
              label={first ? t("workTour.start") : last ? t("workTour.finish") : t("workTour.next")}
              size="sm"
              variant="primary"
              onClick={next}
            />
          </span>
        </>
      }
    />
  );
}
