import type { ReactNode } from "react";

const BULLET = /^\s*(?:[-*•]|\d+[.)])\s+/;

type Block = { kind: "paragraph"; text: string } | { kind: "list"; ordered: boolean; items: string[] };

/**
 * Standing instructions as prose: blank lines split paragraphs, and single
 * line breaks inside a paragraph are reflowed, so text wrapped at 80 columns
 * does not leave one-word lines. Bulleted or numbered lines stay a list.
 */
function instructionBlocks(text: string): Block[] {
  const blocks: Block[] = [];
  for (const chunk of text.trim().split(/\n\s*\n/)) {
    let prose: string[] = [];
    let list: { ordered: boolean; items: string[] } | null = null;
    const flushProse = () => {
      if (prose.length) blocks.push({ kind: "paragraph", text: prose.join(" ") });
      prose = [];
    };
    const flushList = () => {
      if (list) blocks.push({ kind: "list", ...list });
      list = null;
    };
    for (const raw of chunk.split("\n")) {
      const line = raw.trim();
      if (!line) continue;
      if (BULLET.test(line)) {
        flushProse();
        const ordered = /^\d/.test(line);
        if (!list || list.ordered !== ordered) {
          flushList();
          list = { ordered, items: [] };
        }
        list.items.push(line.replace(BULLET, ""));
      } else if (list) {
        // A wrapped continuation of the last item.
        list.items[list.items.length - 1] += ` ${line}`;
      } else {
        prose.push(line);
      }
    }
    flushProse();
    flushList();
  }
  return blocks;
}

export function Instructions({ text }: { text: string }): ReactNode {
  return (
    <div className="agent-instructions">
      {instructionBlocks(text).map((block, index) =>
        block.kind === "paragraph" ? (
          <p key={index}>{block.text}</p>
        ) : block.ordered ? (
          <ol key={index}>
            {block.items.map((item, itemIndex) => (
              <li key={itemIndex}>{item}</li>
            ))}
          </ol>
        ) : (
          <ul key={index}>
            {block.items.map((item, itemIndex) => (
              <li key={itemIndex}>{item}</li>
            ))}
          </ul>
        ),
      )}
    </div>
  );
}
