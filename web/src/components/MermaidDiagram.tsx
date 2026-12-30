import { PlainButton } from "../lib/astryx";
import { useEffect, useRef, useState, type CSSProperties, type ReactNode } from "react";
import type { MermaidConfig } from "mermaid";
import { diagramMayFetch, type MarkdownImages } from "../lib/markdownImages";
import { useAppliedTheme } from "../lib/theme";
import { CopyButton } from "./CopyButton";
import { Icon } from "./Icon";
import { MermaidViewer } from "./MermaidViewer";
import { t } from "../i18n";

/*
 * Mermaid is large (and splits its diagram types into further chunks), so it
 * loads on the first diagram and never on a conversation without one. It is
 * bundled, not fetched from a CDN, because the UI ships inside the binary.
 */
type Mermaid = (typeof import("mermaid"))["default"];

let loader: Promise<Mermaid> | null = null;

function loadMermaid(): Promise<Mermaid> {
  if (!loader) {
    loader = import("mermaid").then((module) => module.default);
    loader.catch(() => {
      loader = null;
    });
  }
  return loader;
}

/* mermaid.initialize is global, so renders run one at a time and each one
   applies its own theme first. */
let queue: Promise<unknown> = Promise.resolve();
let sequence = 0;

function renderDiagram(source: string, config: MermaidConfig): Promise<string> {
  const job = queue.then(async () => {
    const mermaid = await loadMermaid();
    mermaid.initialize(config);
    const id = `mermaid-diagram-${++sequence}`;
    try {
      const { svg } = await mermaid.render(id, source);
      return svg;
    } finally {
      // Mermaid measures in a scratch node on <body>; make sure a failed
      // render does not leave it behind.
      document.getElementById(id)?.remove();
      document.getElementById(`d${id}`)?.remove();
    }
  });
  queue = job.catch(() => undefined);
  return job;
}

/* Mermaid's THEME_COLOR_LIMIT: how many cScale colours it cycles through. */
const SCALE_SLOTS = 12;

/* Hand Mermaid the panel's own tokens, read where the diagram sits so a
   .theme-dark scope is honoured. Only hex tokens: Mermaid derives shades
   from these and cannot parse var() or color-mix(). */
function configFor(host: HTMLElement, dark: boolean, source: string): MermaidConfig {
  const style = getComputedStyle(host);
  const token = (name: string, fallback: string) =>
    style.getPropertyValue(name).trim() || fallback;

  const sunken = token("--panel-sunken", "#0a1328");
  const panel = token("--panel", "#162546");
  const raised = token("--panel-raised", "#1c2d52");
  const hover = token("--panel-hover", "#23365e");
  const border = token("--border", "#2e4470");
  const strong = token("--border-strong", "#485f90");
  const text = token("--text", "#f2efe7");
  const secondary = token("--text-secondary", "#d3d9e5");
  const muted = token("--muted", "#adb8cc");
  const font = token("--font-sans", "system-ui, sans-serif");
  // Data series wear the identity colours: data, never state.
  const series = [
    "--id-blue",
    "--id-amber",
    "--id-green",
    "--id-violet",
    "--id-red",
    "--id-slate",
    "--id-claude",
    "--id-codex",
  ].map((name) => token(name, muted));
  const seriesInk = dark ? token("--lamp-bezel", "#050b1a") : raised;

  const pie: Record<string, string> = {};
  series.forEach((colour, index) => {
    pie[`pie${index + 1}`] = colour;
  });

  // Mindmap branches; timelines, kanban boards, treemaps and radars share them.
  // Left unset, Mermaid darkens its own guesses to black on the dark theme.
  const scale: Record<string, string> = {};
  for (let index = 0; index < SCALE_SLOTS; index++) {
    const colour = series[index % series.length];
    scale[`cScale${index}`] = colour;
    scale[`cScalePeer${index}`] = colour;
    scale[`cScaleInv${index}`] = colour;
    scale[`cScaleLabel${index}`] = seriesInk;
  }
  // A mindmap's root wears the first Git branch's colours.
  const git: Record<string, string> = {};
  series.forEach((colour, index) => {
    git[`git${index}`] = colour;
    git[`gitBranchLabel${index}`] = seriesInk;
  });

  // Values sit inside the bars unless the diagram moves them onto the ground.
  const labelsOutside = /showDataLabelOutsideBar["']?\s*:\s*true/.test(source);

  const edge = ["1.5px 0", "-1.5px 0", "0 1.5px", "0 -1.5px"]
    .map((offset) => `drop-shadow(${offset} 0 ${sunken})`)
    .join(" ");
  // What no theme variable reaches: a timeline's axis takes the label ink, which
  // is the ground's own shade; a kanban heading does not take it; and a chart's
  // line needs an edge where it crosses a bar.
  const themeCSS = `
    .lineWrapper line { stroke: ${muted}; }
    .cluster[class*="section-"] .cluster-label, .cluster[class*="section-"] .cluster-label span {
      color: ${seriesInk};
      fill: ${seriesInk};
    }
    [class^="line-plot-"] > path {
      stroke-width: 3px;
      filter: ${edge};
    }
  `;

  return {
    startOnLoad: false,
    // Diagram source is agent output: keep labels sanitised and clicks off.
    securityLevel: "strict",
    suppressErrorRendering: true,
    theme: "base",
    // Mermaid 12 defaults to the ELK layout, the "neo" look and wide nodes that
    // wrap early, which shrinks the text of a diagram on a phone.
    layout: "dagre",
    look: "classic",
    flowchart: { minNodeWidth: 0, wrappingWidth: 200 },
    state: { minNodeWidth: 0, wrappingWidth: 200 },
    fontFamily: font,
    themeCSS,
    themeVariables: {
      darkMode: dark,
      fontFamily: font,
      fontSize: "15px",
      background: sunken,
      primaryColor: raised,
      primaryTextColor: text,
      primaryBorderColor: strong,
      secondaryColor: hover,
      secondaryTextColor: text,
      secondaryBorderColor: border,
      tertiaryColor: panel,
      tertiaryTextColor: text,
      tertiaryBorderColor: border,
      mainBkg: raised,
      nodeBorder: strong,
      nodeTextColor: text,
      lineColor: muted,
      textColor: secondary,
      titleColor: text,
      clusterBkg: panel,
      clusterBorder: border,
      edgeLabelBackground: sunken,
      noteBkgColor: hover,
      noteTextColor: text,
      noteBorderColor: strong,
      actorBkg: raised,
      actorBorder: strong,
      actorTextColor: text,
      actorLineColor: muted,
      signalColor: secondary,
      signalTextColor: text,
      labelBoxBkgColor: raised,
      labelBoxBorderColor: border,
      labelTextColor: text,
      loopTextColor: text,
      activationBkgColor: hover,
      activationBorderColor: strong,
      sequenceNumberColor: sunken,
      ...pie,
      pieTitleTextColor: text,
      pieSectionTextColor: seriesInk,
      pieLegendTextColor: secondary,
      pieStrokeColor: sunken,
      pieOuterStrokeColor: border,
      ...scale,
      ...git,
      xyChart: {
        plotColorPalette: series.join(","),
        dataLabelColor: labelsOutside ? text : seriesInk,
      },
    },
  };
}

/* Mermaid draws at width 100% capped by its natural width (an inline
   max-width). Knowing that width lets a narrow screen scroll a large diagram
   instead of shrinking its labels to nothing. */
function naturalWidth(svg: string): number | null {
  const match = /max-width:\s*([\d.]+)px/.exec(svg);
  return match ? Number(match[1]) : null;
}

function messageOf(error: unknown): string {
  return (error instanceof Error ? error.message : String(error)).trim() || t("mermaidDiagram.unknownError");
}

function firstLine(message: string): string {
  const line = message.split("\n").find((text) => text.trim() !== "") ?? message;
  return line.trim().replace(/:$/, "");
}

/**
 * A ```mermaid fenced block, drawn as a diagram. Until it draws (still
 * loading, still streaming, or invalid) the source shows instead, so the
 * reply never loses content. While the reply streams, renders are debounced
 * and parse errors stay quiet: the block is usually just unfinished. Where
 * images must not load on their own (images="link"), a diagram that could load
 * one shows its source until the person draws it.
 */
export function MermaidDiagram({
  source,
  streaming,
  images = "show",
}: {
  source: string;
  streaming: boolean;
  images?: MarkdownImages;
}): ReactNode {
  const theme = useAppliedTheme();
  const hostRef = useRef<HTMLDivElement>(null);
  const [svg, setSvg] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [showSource, setShowSource] = useState(false);
  const [enlarged, setEnlarged] = useState(false);
  // The source the person chose to draw; changed text asks again.
  const [allowed, setAllowed] = useState<string | null>(null);
  const held = images === "link" && allowed !== source && diagramMayFetch(source);

  useEffect(() => {
    const host = hostRef.current;
    if (held) {
      setSvg(null);
      setError(null);
      return;
    }
    if (!host || source.trim() === "") return;
    let cancelled = false;
    const timer = window.setTimeout(
      () => {
        renderDiagram(source, configFor(host, theme === "dark", source)).then(
          (next) => {
            if (cancelled) return;
            setSvg(next);
            setError(null);
          },
          (failure: unknown) => {
            if (cancelled) return;
            setError(messageOf(failure));
            // Mid-stream, keep the last good drawing rather than flicker.
            if (!streaming) setSvg(null);
          },
        );
      },
      streaming ? 450 : 0,
    );
    return () => {
      cancelled = true;
      window.clearTimeout(timer);
    };
  }, [source, theme, streaming, held]);

  const drawn = svg !== null && !showSource && !held;
  const width = svg !== null ? naturalWidth(svg) : null;
  const failed = error !== null && svg === null && !streaming;

  return (
    <div className="code-block mermaid-block" ref={hostRef}>
      <div className="code-block__head">
        <span className="code-block__lang">mermaid</span>
        <span className="mermaid-block__actions">
          {held && !streaming ? (
            <PlainButton
              className="mermaid-block__toggle"
              onClick={() => setAllowed(source)}
              tooltip={t("mermaidDiagram.draw.tooltip")}
            >
              <Icon name="diagram" size={13} />
              {t("mermaidDiagram.draw")}
            </PlainButton>
          ) : null}
          {svg !== null && !held ? (
            <PlainButton
              className="mermaid-block__toggle"
              onClick={() => setEnlarged(true)}
              aria-haspopup="dialog"
              tooltip={t("mermaidDiagram.enlarge.tooltip")}
            >
              <Icon name="expand" size={13} />
              {t("mermaidDiagram.enlarge")}
            </PlainButton>
          ) : null}
          {svg !== null && !held ? (
            <PlainButton
              className="mermaid-block__toggle"
              onClick={() => setShowSource((value) => !value)}
              aria-pressed={showSource}
              tooltip={showSource ? t("mermaidDiagram.showDiagram") : t("mermaidDiagram.showSource")}
            >
              <Icon name={showSource ? "diagram" : "terminal"} size={13} />
              {showSource ? t("mermaidDiagram.diagram") : t("mermaidDiagram.source")}
            </PlainButton>
          ) : null}
          <CopyButton value={source} label={t("mermaidDiagram.copySource")} />
        </span>
      </div>
      {drawn ? (
        <div
          className="mermaid-block__canvas"
          role="img"
          aria-label={t("mermaidDiagram.label")}
          style={width ? ({ "--diagram-width": `${width}px` } as CSSProperties) : undefined}
          // Mermaid's strict mode sanitises the SVG with DOMPurify.
          dangerouslySetInnerHTML={{ __html: svg }}
        />
      ) : (
        <pre>
          <code className="language-mermaid">{source}</code>
        </pre>
      )}
      {held && !streaming ? (
        <p className="mermaid-block__error mermaid-block__error--held" role="note">
          <Icon name="info" size={13} />
          <span>{t("mermaidDiagram.held")}</span>
        </p>
      ) : null}
      {failed ? (
        <p className="mermaid-block__error" role="status" title={error}>
          <Icon name="warning" size={13} />
          <span>{t("mermaidDiagram.notDrawn", { error: firstLine(error) })}</span>
        </p>
      ) : null}
      {enlarged && svg !== null && !held ? (
        <MermaidViewer svg={svg} onClose={() => setEnlarged(false)} />
      ) : null}
    </div>
  );
}
