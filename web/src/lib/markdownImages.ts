/**
 * How rendered Markdown treats an image.
 *
 * "show" loads it, as nearly everywhere in Work. "link" never fetches it:
 * Agent chat replies can repeat text someone else wrote (Work sources, attached
 * files), and an image the browser loads on its own would carry whatever the
 * reply put in its address to that server, without a click. There an image
 * becomes a link the person can choose to follow, or plain text, and a diagram
 * that could load one waits for a click (diagramMayFetch).
 */
export type MarkdownImages = "show" | "link";

/**
 * How an issue's description treats images. A brief filed from an Agent thread
 * is Agent text, often filed without a preview, so it keeps the chat's rule.
 */
export function issueImages(source: string): MarkdownImages {
  return source === "agent_thread" ? "link" : "show";
}

export interface ImageLink {
  /** The http(s) address to link to; absent for anything else. */
  href?: string;
  /** The address's host, shown so the person sees where a click goes. */
  host?: string;
  /** The image's alt text, trimmed and on one line; "" when it has none. */
  label: string;
}

/** What a never-fetched image shows: a link for a web address, else text. */
export function imageLink(src: unknown, alt: unknown): ImageLink {
  const label = typeof alt === "string" ? alt.replace(/\s+/g, " ").trim() : "";
  let url: URL | undefined;
  if (typeof src === "string") {
    try {
      url = new URL(src);
    } catch {
      url = undefined;
    }
  }
  if (!url || (url.protocol !== "https:" && url.protocol !== "http:")) return { label };
  return { href: url.href, host: url.host, label };
}

/* Character references as Mermaid (#60;) and HTML (&#60;, &#x3c;) write them,
   with the few named ones that spell markup or a CSS function. */
const NAMED: Record<string, string> = { lt: "<", lpar: "(", equals: "=", colon: ":", commat: "@", bsol: "\\" };

function decodeReferences(source: string): string {
  return source.replace(/[&#]+(x[0-9a-f]{1,6}|\d{1,7}|[a-z]+);/gi, (whole, ref: string) => {
    if (/^[a-z]+$/i.test(ref) && ref.toLowerCase() in NAMED) return NAMED[ref.toLowerCase()];
    const code = /^x/i.test(ref) ? parseInt(ref.slice(1), 16) : Number(ref);
    return code > 0 && code <= 0x10ffff ? String.fromCodePoint(code) : whole;
  });
}

const FETCHES = [
  // A tag with attributes; <br> and <b> are fine.
  /<[a-z][\w:-]*(?![\w:-]|\s*\/?>)/i,
  /\b(?:src|srcset|poster|background)\s*=/i,
  // An image node (A@{ img: "…" }), or any other mention of one.
  /\bimg\b/i,
  // CSS in themeCSS, a style or a classDef.
  /url\s*\(|\b(?:image|image-set|src)\s*\(|@import/i,
  // Escapes in quoted YAML or JSON and in CSS can spell any of these. A plain
  // \n in a label is fine.
  /\\(?:[0-9a-fxu]|\r?\n)/i,
  // Mermaid cuts a directive out, joining the text on either side.
  /\S[ \t]*%%\{/,
];

/**
 * Whether drawing this Mermaid source could load something from an address in
 * it. Mermaid's strict mode keeps images in labels, image nodes and themeCSS,
 * and loads them while drawing, so the source is judged before. It errs
 * towards true: the diagram then waits for a click.
 */
export function diagramMayFetch(source: string): boolean {
  const decoded = decodeReferences(source);
  return FETCHES.some((pattern) => pattern.test(source) || pattern.test(decoded));
}
