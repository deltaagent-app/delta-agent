/**
 * Mock handlers for portable packs: GET /api/packs/starters,
 * POST /api/packs/preview, POST /api/packs/import.
 */
import type { PackImportResult, PackPreviewResponse, PackStarterSummary } from "./api";

const MOCK_STARTERS: PackStarterSummary[] = [
  {
    id: "go-review-gate",
    name: "Go review gate",
    description: "A review checklist skill, a change rubric and a review template for Go repositories.",
    skills: 1,
    rubrics: 1,
    templates: 1,
    memories: 0,
  },
  {
    id: "bug-investigator",
    name: "Bug investigator",
    description: "A skill and a rubric for reproducing bugs, isolating root causes and writing regression tests.",
    skills: 1,
    rubrics: 1,
    templates: 0,
    memories: 0,
  },
  {
    id: "docs-maintainer",
    name: "Docs maintainer",
    description: "A skill and a rubric that keep guides, READMEs and API references accurate against the code.",
    skills: 1,
    rubrics: 1,
    templates: 0,
    memories: 0,
  },
];

/** A pack from elsewhere can still hold a named agent; an import leaves it out. */
const AGENT_SKIPPED =
  'agent "Go reviewer" was left out: named agents were archived, and agents are made in Agent mode';

export function routePacksMock(
  method: string,
  pathname: string,
  body: unknown,
): { status: number; body: unknown } | null {
  if (pathname !== "/api/packs" && !pathname.startsWith("/api/packs/")) {
    return null;
  }
  if (method === "GET" && pathname === "/api/packs/starters") {
    return { status: 200, body: { starters: MOCK_STARTERS } };
  }
  if (method === "POST" && pathname === "/api/packs/preview") {
    const req = (body ?? {}) as { url?: string; starter?: string; content?: string };
    const name =
      req.starter ?? (req.url ? "remote-pack" : "pasted-pack");
    const response: PackPreviewResponse = {
      source: req.url ? { url: req.url, ref: "main" } : undefined,
      commit_sha: req.url ? "a1b2c3d4e5f678901234567890abcdef12345678" : undefined,
      preview: {
        name,
        description: "Mock pack preview",
        version: 1,
        counts: { add: 2, unchanged: 0, conflict: 0, skip: req.starter ? 0 : 1, total: req.starter ? 2 : 3 },
        warnings: req.starter ? undefined : [AGENT_SKIPPED],
        items: [
          ...(req.starter
            ? []
            : [{ kind: "profile" as const, name: "Go reviewer", action: "skip" as const, summary: "Code reviewer" }]),
          {
            kind: "skill",
            name: "Go review checklist",
            action: "add",
            summary: "Check formatting, vet, race safety and idiomatic error handling.",
          },
          {
            kind: "rubric",
            name: "Go change review",
            action: "add",
            summary: "4 criteria",
          },
        ],
      },
    };
    return { status: 200, body: response };
  }
  if (method === "POST" && pathname === "/api/packs/import") {
    const req = (body ?? {}) as { starter?: string; url?: string };
    const result: PackImportResult = {
      name: req.starter ?? "imported-pack",
      source: req.url ? { url: req.url, ref: "main" } : undefined,
      commit_sha: req.url ? "a1b2c3d4e5f678901234567890abcdef12345678" : undefined,
      skills: [],
      memories: [],
      rubrics: [],
      templates: [],
      created: 2,
      updated: 0,
      skipped: req.starter ? 0 : 1,
      warnings: req.starter ? undefined : [AGENT_SKIPPED],
    };
    return { status: 201, body: result };
  }
  return null;
}
