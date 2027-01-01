import { useEffect, useId, useLayoutEffect, useRef, useState, type CSSProperties, type KeyboardEvent, type ReactNode } from "react";
import { GAP, litBox, placeCard, type Box } from "../lib/spotlight";

/** How long a page gets to show the area, and how often to look. */
const GIVE_UP_MS = 3_000;
const LOOK_MS = 120;
/** The light moves for this long; after that it follows a scroll at once. */
const MOVE_MS = 420;

interface Scene {
  light: Box | null;
  /** The page's own link in the rail, lit too: where to find it again. */
  link: Box | null;
  x: number;
  y: number;
}

/** The bars around the page: nothing of the page lies under an area in one of them. */
const SHELL = ".topbar, .rail, .tabbar";

const visible = (element: Element) => {
  const { width, height } = element.getBoundingClientRect();
  return width > 0 && height > 0;
};

function findArea(areas: string[]): Element | null {
  for (const area of areas) {
    const found = [...document.querySelectorAll(`[data-tour="${area}"]`)].find(visible);
    if (found) return found;
  }
  return null;
}

/**
 * One stop of a tour over the whole window: the page is dimmed, one area of it
 * stays lit, and a card beside it says what it is for. A native modal dialog,
 * so the page behind is inert, focus stays in the card and Escape ends it.
 */
export function TourSpotlight({
  stop,
  areas,
  title,
  body,
  progress,
  footer,
  onClose,
  onNext,
  onBack,
}: {
  /** Names the stop; a new one moves the light. */
  stop: string;
  /** data-tour values to light, the first one on screen. */
  areas: string[];
  title: string;
  body: string;
  /** How far along the tour is, 0 to 1. */
  progress: number;
  footer: ReactNode;
  onClose: () => void;
  onNext: () => void;
  onBack?: () => void;
}): ReactNode {
  const dialogRef = useRef<HTMLDialogElement>(null);
  const cardRef = useRef<HTMLDivElement>(null);
  const id = useId();
  const [scene, setScene] = useState<Scene | null>(null);
  const [moving, setMoving] = useState(false);
  const wanted = areas.join(" ");

  useLayoutEffect(() => {
    const dialog = dialogRef.current;
    if (dialog && !dialog.open) dialog.showModal();
    dialog?.querySelector<HTMLElement>(".tour__next")?.focus();
    return () => dialog?.close();
  }, []);

  useLayoutEffect(() => {
    const names = wanted ? wanted.split(" ") : [];
    const started = performance.now();
    let brought: Element | null = null;
    const look = () => {
      const card = cardRef.current;
      if (!card) return;
      const area = findArea(names);
      const view = { width: window.innerWidth, height: window.innerHeight };
      // The phone's tab bar lies over the page's own areas.
      const bar = area?.closest(SHELL) ? null : document.querySelector(".tabbar");
      const floor = bar && visible(bar) ? bar.getBoundingClientRect().top : view.height;
      // The page is still loading: the card waits where it is, unlit.
      const waiting = !area && names.length > 0 && performance.now() - started < GIVE_UP_MS;
      if (area && area !== brought) {
        brought = area;
        const { top, bottom, height } = area.getBoundingClientRect();
        if (!area.closest(SHELL) && (top < 80 || bottom > floor - GAP)) {
          area.scrollIntoView({ block: height > view.height / 2 ? "start" : "center" });
        }
      }
      const inShell = area?.closest(SHELL);
      const link = area && !inShell ? document.querySelector('.rail__link[aria-current="page"]') : null;
      const lit = link && visible(link) ? link.getBoundingClientRect() : null;
      const size = { width: card.offsetWidth, height: card.offsetHeight };
      const placed = placeCard(area ? litBox(area.getBoundingClientRect(), { ...view, height: floor }) : null, size, view, lit?.right ?? 0);
      const next: Scene = { ...placed, link: lit ? litBox({ x: lit.x + 6, y: lit.y + 6, width: lit.width - 12, height: lit.height - 12 }, view) : null };
      setScene((current) => {
        if (waiting && current) next.x = current.x;
        if (waiting && current) next.y = current.y;
        return JSON.stringify(current) === JSON.stringify(next) ? current : next;
      });
    };
    look();
    setMoving(true);
    const settled = window.setTimeout(() => setMoving(false), MOVE_MS);
    const timer = window.setInterval(look, LOOK_MS);
    window.addEventListener("resize", look);
    window.addEventListener("scroll", look, true);
    return () => {
      window.clearTimeout(settled);
      window.clearInterval(timer);
      window.removeEventListener("resize", look);
      window.removeEventListener("scroll", look, true);
    };
  }, [stop, wanted]);

  // A light that appears late, once its page has loaded, opens up as well.
  const lit = Boolean(scene?.light);
  useEffect(() => {
    if (!lit) return;
    setMoving(true);
    const settled = window.setTimeout(() => setMoving(false), MOVE_MS);
    return () => window.clearTimeout(settled);
  }, [lit]);

  const onKeyDown = (event: KeyboardEvent) => {
    if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return;
    if (event.key === "ArrowRight") onNext();
    else if (event.key === "ArrowLeft") onBack?.();
    else return;
    event.preventDefault();
  };

  return (
    <dialog
      ref={dialogRef}
      className="tour"
      aria-labelledby={`${id}-title`}
      aria-describedby={`${id}-body`}
      data-moving={moving ? "true" : undefined}
      onKeyDown={onKeyDown}
      onCancel={(event) => {
        event.preventDefault();
        onClose();
      }}
    >
      <svg className="tour__shade" aria-hidden="true">
        <mask id={`${id}-mask`}>
          <rect width="100%" height="100%" fill="white" />
          <rect className="tour__hole" style={hole(scene?.light, scene)} rx="14" fill="black" />
          <rect className="tour__hole" style={hole(scene?.link, scene)} rx="12" fill="black" />
        </mask>
        <rect className="tour__scrim" width="100%" height="100%" mask={`url(#${id}-mask)`} />
      </svg>
      {scene?.light ? (
        <div
          key={stop}
          className="tour__ring"
          aria-hidden="true"
          style={{ left: scene.light.x, top: scene.light.y, width: scene.light.width, height: scene.light.height }}
        />
      ) : null}
      <div
        ref={cardRef}
        className="tour__card"
        data-ready={scene ? "true" : undefined}
        style={{ transform: `translate(${Math.round(scene?.x ?? 0)}px, ${Math.round(scene?.y ?? 0)}px)` }}
      >
        <div className="tour__route" aria-hidden="true">
          <span style={{ transform: `scaleX(${progress})` }} />
        </div>
        <div className="tour__text" aria-live="polite">
          <h2 className="tour__title" id={`${id}-title`}>
            {title}
          </h2>
          <p className="tour__body" id={`${id}-body`}>
            {body}
          </p>
        </div>
        <div className="tour__foot">{footer}</div>
      </div>
    </dialog>
  );
}

/** A hole in the shade; without an area it closes where the card is. */
function hole(box: Box | null | undefined, scene: Scene | null): CSSProperties {
  const at = box ?? { x: (scene?.x ?? 0) + 40, y: (scene?.y ?? 0) + 40, width: 0, height: 0 };
  // Geometry as CSS, so the light can move; React's types lack x and y.
  return { x: `${at.x}px`, y: `${at.y}px`, width: `${at.width}px`, height: `${at.height}px` } as CSSProperties;
}
