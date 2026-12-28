import type { ReactNode } from "react";
import type { IssueSource } from "../lib/api";
import { issueImages } from "../lib/markdownImages";
import { Markdown, MarkdownImagesContext } from "./Markdown";

/**
 * An issue's description. One filed from an Agent thread shows its images as
 * links, as the chat does: opening the issue must not load them.
 */
export function IssueDescription({ source, description }: { source: IssueSource; description: string }): ReactNode {
  return (
    <MarkdownImagesContext.Provider value={issueImages(source)}>
      <Markdown content={description} className="issue-description" />
    </MarkdownImagesContext.Provider>
  );
}
