import { createContext, isValidElement, memo, useContext, useMemo, type ReactNode } from "react";
import ReactMarkdown, { type Components, type Options } from "react-markdown";
import rehypeHighlight from "rehype-highlight";
import remarkGfm from "remark-gfm";
import { codeReference } from "../lib/codeReferences";
import { imageLink, type MarkdownImages } from "../lib/markdownImages";
import { remarkAlerts, type AlertKind } from "../lib/remarkAlerts";
import { CopyButton } from "./CopyButton";
import { Icon, type IconName } from "./Icon";
import { MermaidDiagram } from "./MermaidDiagram";
import {
  Table,
  TableBody,
  TableCell,
  TableHeader,
  TableHeaderCell,
  TableRow,
} from "@astryxdesign/core/Table";
import { t } from "../i18n";

/* Whether the reply is still streaming in; a Mermaid block holds its parse
   errors until it settles. */
const StreamingContext = createContext(false);

/* Whether images load ("show", the default) or become links ("link"). Agent
   chat and issues filed from it set "link": that text can repeat what someone
   else wrote, and a fetched image would send its address, and anything put in
   it, unasked. */
export const MarkdownImagesContext = createContext<MarkdownImages>("show");

/* Whether a link to a file of the code shows as text. An agent's words set it:
   nothing here opens such a file. A rendered file does follow its own links
   (FileViewer), so that is not the default. */
export const MarkdownCodeTextContext = createContext(false);

function StreamingMermaid({ source }: { source: string }): ReactNode {
  return (
    <MermaidDiagram
      source={source}
      streaming={useContext(StreamingContext)}
      images={useContext(MarkdownImagesContext)}
    />
  );
}

/* Alert tone follows the Lamp Rule: only a warning (caution yellow) and a
   caution or danger (red) take a lamp colour, on the icon and seam, never as a
   wash. A note borrows lunar, the review aspect: something for the human to
   read before deciding. Everything else is a plain plate told apart by its
   icon and title. */
const ALERTS: Record<AlertKind, { icon: IconName; tone: string }> = {
  note: { icon: "info", tone: "note" },
  tip: { icon: "lightbulb", tone: "plain" },
  important: { icon: "bell", tone: "plain" },
  success: { icon: "check", tone: "plain" },
  question: { icon: "help", tone: "plain" },
  warning: { icon: "warning", tone: "warning" },
  caution: { icon: "octagon", tone: "danger" },
  example: { icon: "checklist", tone: "plain" },
  quote: { icon: "quote", tone: "plain" },
};

function Alert({
  kind,
  title,
  fold,
  children,
}: {
  kind: AlertKind;
  title: string;
  fold: string;
  children: ReactNode;
}): ReactNode {
  const { icon, tone } = ALERTS[kind];
  const className = `md-alert md-alert--${tone}`;
  const head = (
    <>
      <Icon name={icon} size={15} />
      <span>{title}</span>
    </>
  );
  if (fold === "open" || fold === "closed") {
    return (
      <details className={className} data-alert={kind} open={fold === "open"}>
        <summary className="md-alert__title">
          {head}
          <Icon name="chevron-down" size={14} className="md-alert__chevron" />
        </summary>
        <div className="md-alert__body">{children}</div>
      </details>
    );
  }
  return (
    <div className={className} data-alert={kind} role="note">
      <p className="md-alert__title">{head}</p>
      <div className="md-alert__body">{children}</div>
    </div>
  );
}

function nodeText(node: ReactNode): string {
  if (node === null || node === undefined || typeof node === "boolean") {
    return "";
  }
  if (typeof node === "string" || typeof node === "number") {
    return String(node);
  }
  if (Array.isArray(node)) {
    return node.map(nodeText).join("");
  }
  if (isValidElement<{ children?: ReactNode }>(node)) {
    return nodeText(node.props.children);
  }
  return "";
}

type LinkProps = Parameters<Extract<NonNullable<Components["a"]>, (props: never) => unknown>>[0];
type ImageProps = Parameters<Extract<NonNullable<Components["img"]>, (props: never) => unknown>>[0];

function MarkdownImage({ node: _node, src, alt, title, ...rest }: ImageProps): ReactNode {
  if (useContext(MarkdownImagesContext) === "show") {
    return <img src={src} alt={alt} title={title} {...rest} />;
  }
  const link = imageLink(src, alt);
  if (!link.href) {
    return <span className="md-image-link">{t("markdown.imageText", { label: link.label || t("markdown.image") })}</span>;
  }
  return (
    <a
      className="md-image-link"
      href={link.href}
      title={link.href}
      target="_blank"
      rel="noreferrer noopener"
      referrerPolicy="no-referrer"
    >
      {link.label
        ? t("markdown.imageLink", { label: link.label, host: link.host ?? "" })
        : t("markdown.imageHost", { host: link.host ?? "" })}
    </a>
  );
}

function MarkdownLink({ node: _node, href, children, ...rest }: LinkProps): ReactNode {
  const place = useContext(MarkdownCodeTextContext) ? codeReference(href) : undefined;
  if (place) {
    return (
      <>
        {children}
        {nodeText(children).includes(place) ? null : <> (<code>{place}</code>)</>}
      </>
    );
  }
  const external = typeof href === "string" && /^https?:\/\//i.test(href);
  return (
    <a
      href={href}
      {...rest}
      target={external ? "_blank" : undefined}
      rel={external ? "noreferrer noopener" : undefined}
    >
      {children}
    </a>
  );
}

const components: Components = {
  // react-markdown renders fenced blocks as <pre><code>. Own the outer chrome
  // here so the highlighted <code> element (and its hljs spans) survives.
  pre({ children }) {
    if (!isValidElement<{ className?: string; children?: ReactNode }>(children)) {
      return <pre>{children}</pre>;
    }
    const className = children.props.className ?? "";
    const language = /(?:^|\s)language-([^\s]+)/.exec(className)?.[1] ?? "";
    const value = nodeText(children.props.children).replace(/\n$/, "");
    if (language.toLowerCase() === "mermaid") {
      return <StreamingMermaid source={value} />;
    }
    return (
      <div className="code-block">
        <div className="code-block__head">
          <span className="code-block__lang">{language || t("markdown.code")}</span>
          <CopyButton value={value} label={t("markdown.copyCode")} />
        </div>
        <pre>
          <code className={className}>{children.props.children}</code>
        </pre>
      </div>
    );
  },
  code({ node: _node, className, children, ...rest }) {
    return (
      <code className={className} {...rest}>
        {children}
      </code>
    );
  },
  a: MarkdownLink,
  img: MarkdownImage,
  // Keep the existing heading rhythm: assistant markdown rarely needs h1 or
  // h6, and the stylesheet sizes h2–h4.
  h1({ node: _node, children }) {
    return <h2>{children}</h2>;
  },
  h5({ node: _node, children }) {
    return <h4>{children}</h4>;
  },
  h6({ node: _node, children }) {
    return <h4>{children}</h4>;
  },
  blockquote({ node: _node, children, ...rest }) {
    // remarkAlerts tags alert blockquotes with data-alert attributes.
    const attrs = rest as Record<string, unknown>;
    const kind = attrs["data-alert"];
    if (typeof kind === "string" && kind in ALERTS) {
      return (
        <Alert
          kind={kind as AlertKind}
          title={String(attrs["data-alert-title"] ?? "")}
          fold={String(attrs["data-alert-fold"] ?? "")}
        >
          {children}
        </Alert>
      );
    }
    return <blockquote>{children}</blockquote>;
  },
  // A GFM table is an Astryx Table (it scrolls sideways when the columns
  // outgrow the reply); a column's alignment arrives as the cell's style.
  table({ node: _node, children }) {
    return (
      <div className="md-table">
        <Table density="compact" verticalAlign="top">
          {children}
        </Table>
      </div>
    );
  },
  thead({ node: _node, children }) {
    return <TableHeader>{children}</TableHeader>;
  },
  tbody({ node: _node, children }) {
    return <TableBody>{children}</TableBody>;
  },
  tr({ node: _node, children }) {
    return <TableRow>{children}</TableRow>;
  },
  th({ node: _node, children, style }) {
    return (
      <TableHeaderCell scope="col" style={style}>
        {children}
      </TableHeaderCell>
    );
  },
  td({ node: _node, children, style }) {
    return <TableCell style={style}>{children}</TableCell>;
  },
};

/* Module-level, so the parser's options keep their identity between renders. */
const REMARK_PLUGINS: Options["remarkPlugins"] = [remarkGfm, remarkAlerts];
const REHYPE_PLUGINS: Options["rehypePlugins"] = [
  [rehypeHighlight, { detect: false, plainText: ["mermaid"] }],
];

/**
 * Rendered Markdown. react-markdown parses on every render, so this renders
 * again only when its props change: a conversation re-rendering for one new
 * message leaves the others' parsed trees alone. Pass a stable renderLink.
 */
export const Markdown = memo(function Markdown({
  content,
  className,
  streaming = false,
  renderLink,
}: {
  content: string;
  className?: string;
  /** Adds the streaming caret after the last block. */
  streaming?: boolean;
  /** Draws a link itself; undefined falls back to the usual anchor. */
  renderLink?: (href: string | undefined, children: ReactNode) => ReactNode | undefined;
}): ReactNode {
  const linkComponents = useMemo<Components>(() => {
    if (!renderLink) return components;
    return {
      ...components,
      a(props) {
        return renderLink(props.href, props.children) ?? <MarkdownLink {...props} />;
      },
    };
  }, [renderLink]);
  return (
    <div
      className={`md ${className ?? ""} ${streaming ? "md--streaming" : ""}`.trim()}
    >
      <StreamingContext.Provider value={streaming}>
        <ReactMarkdown
          remarkPlugins={REMARK_PLUGINS}
          rehypePlugins={REHYPE_PLUGINS}
          skipHtml
          components={linkComponents}
        >
          {content}
        </ReactMarkdown>
      </StreamingContext.Provider>
    </div>
  );
});
