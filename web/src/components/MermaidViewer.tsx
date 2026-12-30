import { Button } from "@astryxdesign/core/Button";
import { useLayoutEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { t } from "../i18n";
import { formatPercent } from "../lib/format";
import { Dialog } from "./Dialog";
import { Icon } from "./Icon";

const ZOOM_STEP = 1.25;
const MIN_ZOOM = 0.25;
const MAX_ZOOM = 4;
/* A small diagram opens enlarged, but not to poster lettering. */
const MAX_START_ZOOM = 1.5;
/* The canvas's padding on each side (.mermaid-viewer__canvas). */
const INSET = 24;

interface Size {
  width: number;
  height: number;
}

/* The size at which the labels have their own type size: Mermaid's viewBox is
   in CSS pixels. */
function naturalSize(svg: string): Size | null {
  const match = /<svg[^>]*\sviewBox="\s*[-\d.e]+[\s,]+[-\d.e]+[\s,]+([\d.e]+)[\s,]+([\d.e]+)\s*"/i.exec(svg);
  const width = Number(match?.[1]);
  const height = Number(match?.[2]);
  return width > 0 && height > 0 ? { width, height } : null;
}

function clamp(value: number, low: number, high: number): number {
  return Math.min(high, Math.max(low, value));
}

/**
 * A drawn diagram in a dialog that fills most of the window. It opens at a
 * readable size, never shrunk to fit, and scrolls where it is larger than the
 * dialog; the bar zooms or fits the whole drawing.
 */
export function MermaidViewer({ svg, onClose }: { svg: string; onClose: () => void }): ReactNode {
  // Rendered on <body>: inside a reply, its Markdown styles would reach the
  // dialog's own heading and buttons.
  return createPortal(
    <Dialog
      open
      onClose={onClose}
      title={t("mermaidViewer.title")}
      width={2400}
      purpose="info"
      className="mermaid-viewer"
      bleed
    >
      <ZoomedDiagram svg={svg} />
    </Dialog>,
    document.body,
  );
}

function ZoomedDiagram({ svg }: { svg: string }): ReactNode {
  const canvasRef = useRef<HTMLDivElement>(null);
  const drawingRef = useRef<HTMLDivElement>(null);
  const [room, setRoom] = useState<Size | null>(null);
  // Null until the person zooms; "fit" follows the dialog's size.
  const [chosen, setChosen] = useState<number | "fit" | null>(null);
  // The point of the drawing (as fractions) to keep in the middle of the view.
  const centre = useRef<{ x: number; y: number } | null>(null);

  const natural = useMemo(() => naturalSize(svg), [svg]);
  const html = useMemo(() => ({ __html: svg }), [svg]);

  // The dialog has no size until it is shown, so the room is observed.
  useLayoutEffect(() => {
    const canvas = canvasRef.current;
    if (!canvas) return;
    const observer = new ResizeObserver(() => {
      const width = canvas.offsetWidth - 2 * INSET;
      const height = canvas.offsetHeight - 2 * INSET;
      if (width > 0 && height > 0) setRoom({ width, height });
    });
    observer.observe(canvas);
    return () => observer.disconnect();
  }, []);

  const fit =
    natural && room
      ? Math.min(MAX_ZOOM, room.width / natural.width, room.height / natural.height)
      : 1;
  const zoom = chosen === "fit" ? fit : (chosen ?? clamp(fit, 1, MAX_START_ZOOM));
  const lowest = Math.min(MIN_ZOOM, fit);

  useLayoutEffect(() => {
    const canvas = canvasRef.current;
    const drawing = drawingRef.current;
    const point = centre.current;
    centre.current = null;
    if (!canvas || !drawing || !point) return;
    const view = canvas.getBoundingClientRect();
    const box = drawing.getBoundingClientRect();
    canvas.scrollLeft += box.left + point.x * box.width - (view.left + view.width / 2);
    canvas.scrollTop += box.top + point.y * box.height - (view.top + view.height / 2);
  }, [zoom]);

  const zoomTo = (next: number | "fit") => {
    const view = canvasRef.current?.getBoundingClientRect();
    const box = drawingRef.current?.getBoundingClientRect();
    if (view && box && box.width > 0 && box.height > 0) {
      centre.current = {
        x: clamp((view.left + view.width / 2 - box.left) / box.width, 0, 1),
        y: clamp((view.top + view.height / 2 - box.top) / box.height, 0, 1),
      };
    }
    setChosen(next === "fit" ? next : clamp(next, lowest, MAX_ZOOM));
  };

  return (
    <>
      <div className="mermaid-viewer__bar">
        <Button
          label={t("mermaidViewer.zoomOut")}
          tooltip={t("mermaidViewer.zoomOut")}
          variant="ghost"
          size="sm"
          isIconOnly
          icon={<Icon name="minus" size={16} />}
          isDisabled={zoom <= lowest}
          onClick={() => zoomTo(zoom / ZOOM_STEP)}
        />
        <span className="mermaid-viewer__zoom mono" role="status">
          {formatPercent(zoom * 100)}
        </span>
        <Button
          label={t("mermaidViewer.zoomIn")}
          tooltip={t("mermaidViewer.zoomIn")}
          variant="ghost"
          size="sm"
          isIconOnly
          icon={<Icon name="plus" size={16} />}
          isDisabled={zoom >= MAX_ZOOM}
          onClick={() => zoomTo(zoom * ZOOM_STEP)}
        />
        <Button
          label={t("mermaidViewer.actualSize")}
          variant="ghost"
          size="sm"
          onClick={() => zoomTo(1)}
        />
        <Button
          label={t("mermaidViewer.fit")}
          tooltip={t("mermaidViewer.fit.tooltip")}
          variant="ghost"
          size="sm"
          onClick={() => zoomTo("fit")}
        />
      </div>
      <div
        ref={canvasRef}
        className="mermaid-viewer__canvas"
        tabIndex={0}
        role="region"
        aria-label={t("mermaidViewer.region")}
        data-autofocus
      >
        <div
          ref={drawingRef}
          className="mermaid-viewer__drawing"
          role="img"
          aria-label={t("mermaidDiagram.label")}
          style={
            natural
              ? { width: natural.width * zoom, height: natural.height * zoom }
              : undefined
          }
          // Mermaid's strict mode sanitises the SVG with DOMPurify.
          dangerouslySetInnerHTML={html}
        />
      </div>
    </>
  );
}
