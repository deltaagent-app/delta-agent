/*
 * Mock of skills loaded from GitHub: GET/POST /api/skill-sources,
 * POST /api/skill-sources/scan, POST /api/skill-sources/{id}/pull and a
 * skill's supporting files, GET /api/skills/{id}/files and
 * GET /api/skills/{id}/file?path=.
 *
 * There is no network here. A scan of any owner/repo returns a small,
 * deterministic catalogue; a repository named "missing" (or "private") is a
 * 404 like a repository the local git credentials cannot read. Imported skills
 * are pushed into the shared skills array, so the library lists them.
 */
import type {
  Skill,
  SkillFile,
  SkillFileView,
  SkillRepoEntry,
  SkillRepoScan,
  SkillSource,
  SkillSourcePull,
} from "./api";
import type { MockResponse } from "./mock";

export interface SkillSourcesMockDeps {
  projectId: string;
  /** The library's skill fixtures; imports are appended to it. */
  skills: Skill[];
  minutesAgo(minutes: number): string;
  nowIso(): string;
  makeId(prefix: string): string;
}

export interface SkillSourcesMock {
  route(
    method: string,
    pathname: string,
    body: unknown,
    scope: string,
    search?: URLSearchParams,
  ): MockResponse | null;
}

/** A supporting file beside a fixture's SKILL.md: text, or a binary stand-in. */
type FixtureFile =
  | { path: string; executable?: boolean; content: string }
  | { path: string; media_type: string; size: number };

interface RepoFile {
  path: string;
  name: string;
  description: string;
  when_to_use: string;
  instructions: string;
  files: FixtureFile[];
}

interface ParsedRepo {
  owner: string;
  repo: string;
  ref: string;
  path: string;
}

function fail(status: number, code: string, message: string): MockResponse {
  return { status, body: { error: { code, message } } };
}

function bodyObject(body: unknown): Record<string, unknown> {
  return body && typeof body === "object" ? (body as Record<string, unknown>) : {};
}

function clone<T>(value: T): T {
  return JSON.parse(JSON.stringify(value)) as T;
}

/** A loose copy of the server's address parser: enough for the mock. */
function parseRepo(raw: string): ParsedRepo | null {
  let s = raw.trim().replace(/[?#].*$/, "");
  s = s.replace(/^git@github\.com:/, "").replace(/^https?:\/\//i, "").replace(/^www\./i, "");
  s = s.replace(/^github\.com\//i, "");
  const parts = s.replace(/^\/+|\/+$/g, "").split("/");
  if (parts.length < 2) return null;
  const [owner, rawRepo, kind, ref, ...rest] = parts;
  const repo = rawRepo.replace(/\.git$/, "");
  if (!/^[A-Za-z0-9][A-Za-z0-9-]{0,38}$/.test(owner) || !/^[A-Za-z0-9._-]{1,100}$/.test(repo)) {
    return null;
  }
  if (kind === undefined) return { owner, repo, ref: "", path: "" };
  if ((kind !== "tree" && kind !== "blob") || !ref) return null;
  let path = rest.join("/");
  if (kind === "blob") path = rest.slice(0, -1).join("/");
  return { owner, repo, ref, path };
}

function sourceUrl(r: ParsedRepo): string {
  const base = `https://github.com/${r.owner}/${r.repo}`;
  if (!r.ref && !r.path) return base;
  return `${base}/tree/${r.ref || "HEAD"}${r.path ? `/${r.path}` : ""}`;
}

function fakeSha(seed: string): string {
  let h = 2166136261;
  for (const ch of seed) h = Math.imul(h ^ ch.charCodeAt(0), 16777619) >>> 0;
  return Array.from({ length: 5 }, (_, i) => ((h * (i + 7)) >>> 0).toString(16).padStart(8, "0"))
    .join("")
    .slice(0, 40);
}

function fixtureSize(file: FixtureFile): number {
  return "content" in file ? new TextEncoder().encode(file.content).length : file.size;
}

function fixtureInfo(file: FixtureFile): SkillFile {
  return {
    path: file.path,
    executable: "content" in file ? Boolean(file.executable) : false,
    size: fixtureSize(file),
    sha256: (fakeSha(`${file.path}:a`) + fakeSha(`${file.path}:b`)).slice(0, 64),
  };
}

function fixtureView(file: FixtureFile): SkillFileView {
  const name = file.path.slice(file.path.lastIndexOf("/") + 1);
  if ("content" in file) {
    const mediaType = /\.(md|markdown)$/i.test(name)
      ? "text/markdown"
      : /\.py$/i.test(name)
        ? "text/x-python"
        : "text/plain";
    return { ...fixtureInfo(file), name, media_type: mediaType, text: true, content: file.content };
  }
  return { ...fixtureInfo(file), name, media_type: file.media_type, text: false, content: "" };
}

const CHANGELOG_FILES: FixtureFile[] = [
  {
    path: "template.md",
    content: "## [Unreleased]\n\n### Added\n\n- \n\n### Changed\n\n- \n\n### Fixed\n\n- \n",
  },
];

const PDF_FILES: FixtureFile[] = [
  {
    path: "reference.md",
    content: [
      "# pypdf reference",
      "",
      "Fill a form with [scripts/fill.py](scripts/fill.py) and merge files with",
      "[scripts/merge.py](scripts/merge.py). A blank form to try them on is in",
      "[assets/sample-form.pdf](assets/sample-form.pdf).",
      "",
      "| Task | Call |",
      "| --- | --- |",
      "| Read text | `PdfReader(path).pages[i].extract_text()` |",
      "| Fill fields | `writer.update_page_form_field_values(page, values)` |",
      "| Merge | `PdfWriter().append(path)` |",
      "",
    ].join("\n"),
  },
  {
    path: "scripts/fill.py",
    executable: true,
    content: [
      "#!/usr/bin/env python3",
      '"""Fill the fields of a PDF form from a JSON file."""',
      "import json",
      "import sys",
      "",
      "from pypdf import PdfReader, PdfWriter",
      "",
      "",
      "def main(form: str, values: str, out: str) -> None:",
      "    reader = PdfReader(form)",
      "    writer = PdfWriter()",
      "    writer.append(reader)",
      '    with open(values, encoding="utf-8") as handle:',
      "        fields = json.load(handle)",
      "    for page in writer.pages:",
      "        writer.update_page_form_field_values(page, fields)",
      '    with open(out, "wb") as handle:',
      "        writer.write(handle)",
      "",
      "",
      'if __name__ == "__main__":',
      "    main(*sys.argv[1:4])",
      "",
    ].join("\n"),
  },
  {
    path: "scripts/merge.py",
    executable: true,
    content: [
      "#!/usr/bin/env python3",
      '"""Merge PDF files in the order given."""',
      "import sys",
      "",
      "from pypdf import PdfWriter",
      "",
      "writer = PdfWriter()",
      "for path in sys.argv[2:]:",
      "    writer.append(path)",
      "writer.write(sys.argv[1])",
      "",
    ].join("\n"),
  },
  { path: "assets/sample-form.pdf", media_type: "application/pdf", size: 18_432 },
];

function catalogue(repo: string, revision: number): RepoFile[] {
  return [
    {
      path: "skills/changelog",
      name: "changelog",
      description: "Write a changelog entry from the commits since the last tag.",
      when_to_use: "A release is being cut or a PR asks for release notes.",
      instructions: `# Changelog\n\nGroup commits by type, link each PR, and keep entries in the imperative mood.${
        revision > 0 ? "\n\nMention breaking changes first." : ""
      }`,
      files: CHANGELOG_FILES,
    },
    {
      path: "skills/code-review",
      name: "code-review",
      description: "Review a diff for correctness, tests and readability.",
      when_to_use: "Before handing work back for review.",
      instructions: "# Code review\n\nRead the whole diff, run the tests, and list findings by severity.",
      files: [],
    },
    {
      path: "skills/pdf",
      name: "pdf",
      description: "Read, fill and merge PDF files with pypdf.",
      when_to_use: "The task mentions a .pdf file.",
      instructions: "# PDF\n\nUse pypdf for reading and merging; use reportlab to generate new pages.",
      files: PDF_FILES,
    },
    {
      path: `skills/${repo.toLowerCase()}-conventions`,
      name: `${repo} conventions`,
      description: `House rules for the ${repo} repository.`,
      when_to_use: "",
      instructions: "# Conventions\n\nFollow the existing code style and keep commits small.",
      files: [],
    },
  ];
}

function entry(file: RepoFile, skillId?: string): SkillRepoEntry {
  return {
    path: file.path,
    name: file.name,
    description: file.description,
    when_to_use: file.when_to_use,
    preview: file.instructions.slice(0, 400),
    instructions_chars: file.instructions.length,
    files: file.files.length,
    file_bytes: file.files.reduce((total, f) => total + fixtureSize(f), 0),
    ...(skillId ? { skill_id: skillId } : {}),
  };
}

export function createSkillSourcesMock(deps: SkillSourcesMockDeps): SkillSourcesMock {
  const { projectId, skills, minutesAgo, nowIso, makeId } = deps;
  /** Upstream revision per source id: a pull moves it on once. */
  const revisions = new Map<string, number>();
  /** Supporting files per skill id, as the last import or pull stored them. */
  const skillFiles = new Map<string, FixtureFile[]>();

  const seeded: SkillSource = {
    id: "sks_mock_acme",
    project_id: projectId,
    owner: "acme",
    repo: "agent-skills",
    ref: "",
    path: "",
    url: "https://github.com/acme/agent-skills",
    commit_sha: fakeSha("acme/agent-skills@0"),
    created_at: minutesAgo(60 * 24 * 6),
    updated_at: minutesAgo(60 * 24 * 2),
    pulled_at: minutesAgo(60 * 24 * 2),
    skill_count: 0,
  };
  const sources: SkillSource[] = [seeded];
  // changelog and pdf carry supporting files for the skill dialog's file list.
  const seededPaths = new Set(["skills/changelog", "skills/code-review", "skills/pdf"]);
  for (const file of catalogue("agent-skills", 0).filter((f) => seededPaths.has(f.path))) {
    const id = makeId("skl");
    skillFiles.set(id, file.files);
    skills.push({
      id,
      project_id: projectId,
      name: file.name,
      description: file.description,
      when_to_use: file.when_to_use,
      instructions: file.instructions,
      tags: [],
      group: "acme/agent-skills",
      source_id: seeded.id,
      source_path: file.path,
      file_count: file.files.length,
      archived: false,
      created_at: seeded.created_at,
      updated_at: seeded.created_at,
    });
  }

  const loaded = (source: SkillSource) => skills.filter((skill) => skill.source_id === source.id);
  const withCount = (source: SkillSource): SkillSource => ({
    ...clone(source),
    skill_count: loaded(source).length,
  });
  const find = (r: ParsedRepo, scope: string) =>
    sources.find(
      (source) =>
        source.project_id === scope &&
        source.owner.toLowerCase() === r.owner.toLowerCase() &&
        source.repo.toLowerCase() === r.repo.toLowerCase() &&
        source.ref === r.ref &&
        source.path === r.path,
    );
  const filesFor = (r: ParsedRepo, revision: number) =>
    catalogue(r.repo, revision).filter(
      (file) => !r.path || file.path === r.path || file.path.startsWith(`${r.path}/`),
    );
  const resolve = (raw: unknown): ParsedRepo | MockResponse => {
    const parsed = parseRepo(typeof raw === "string" ? raw : "");
    if (!parsed) {
      return fail(400, "invalid_input", "invalid input: expected github.com/<owner>/<repo>");
    }
    if (/^(missing|private)$/i.test(parsed.repo)) {
      return fail(404, "not_found", "not found: the repository does not exist or is private");
    }
    return parsed;
  };

  /** GET /api/skills/{id}/files and /file?path=: a skill's stored supporting files. */
  const routeFiles = (pathname: string, search?: URLSearchParams): MockResponse | null => {
    const match = pathname.match(/^\/api\/skills\/([^/]+)\/(files|file)$/);
    if (!match) return null;
    const id = decodeURIComponent(match[1]);
    if (!skills.some((skill) => skill.id === id)) {
      return fail(404, "not_found", `not found: skill ${id}`);
    }
    const files = skillFiles.get(id) ?? [];
    if (match[2] === "files") {
      const list = [...files].sort((a, b) => (a.path < b.path ? -1 : 1)).map(fixtureInfo);
      return { status: 200, body: { files: list } };
    }
    const path = search?.get("path")?.trim() ?? "";
    if (!path) return fail(400, "invalid_input", "invalid input: path is required");
    const file = files.find((f) => f.path === path);
    if (!file) return fail(404, "not_found", `not found: skill ${id} has no file ${path}`);
    return { status: 200, body: fixtureView(file) };
  };

  return {
    route(method, pathname, body, scope, search) {
      if (method === "GET") {
        const files = routeFiles(pathname, search);
        if (files) return files;
      }
      if (pathname !== "/api/skill-sources" && !pathname.startsWith("/api/skill-sources/")) {
        return null;
      }
      if (method === "GET" && pathname === "/api/skill-sources") {
        const list = sources.filter((source) => source.project_id === scope).map(withCount);
        return { status: 200, body: { sources: list } };
      }
      if (!scope) {
        return fail(400, "invalid_input", "invalid input: select a project before loading skills from GitHub");
      }

      if (method === "POST" && pathname === "/api/skill-sources/scan") {
        const parsed = resolve(bodyObject(body).url);
        if ("status" in parsed) return parsed;
        const source = find(parsed, scope);
        const revision = source ? (revisions.get(source.id) ?? 0) : 0;
        const byPath = new Map(source ? loaded(source).map((s) => [s.source_path, s.id]) : []);
        const files = filesFor(parsed, revision);
        if (parsed.path && files.length === 0) {
          return fail(404, "not_found", `not found: folder "${parsed.path}" is not in the repository`);
        }
        const scan: SkillRepoScan = {
          repo: parsed,
          url: sourceUrl(parsed),
          commit_sha: fakeSha(`${parsed.owner}/${parsed.repo}@${revision}`),
          ...(source ? { source: withCount(source) } : {}),
          skills: files.map((file) => entry(file, byPath.get(file.path))),
          truncated: false,
          skipped: 0,
        };
        return { status: 200, body: scan };
      }

      if (method === "POST" && pathname === "/api/skill-sources") {
        const input = bodyObject(body);
        const parsed = resolve(input.url);
        if ("status" in parsed) return parsed;
        const paths = Array.isArray(input.paths)
          ? [...new Set(input.paths.filter((p): p is string => typeof p === "string"))]
          : [];
        if (paths.length === 0) {
          return fail(400, "invalid_input", "invalid input: choose at least one skill to import");
        }
        let source = find(parsed, scope);
        const revision = source ? (revisions.get(source.id) ?? 0) : 0;
        const files = new Map(filesFor(parsed, revision).map((file) => [file.path, file]));
        const missing = paths.filter((p) => !files.has(p));
        if (missing.length) {
          return fail(400, "invalid_input", `invalid input: no SKILL.md in ${missing.join(", ")} at the latest commit`);
        }
        const at = nowIso();
        if (!source) {
          source = {
            id: makeId("sks"),
            project_id: scope,
            owner: parsed.owner,
            repo: parsed.repo,
            ref: parsed.ref,
            path: parsed.path,
            url: sourceUrl(parsed),
            commit_sha: "",
            created_at: at,
            updated_at: at,
            pulled_at: at,
            skill_count: 0,
          };
          sources.push(source);
        }
        source.commit_sha = fakeSha(`${parsed.owner}/${parsed.repo}@${revision}`);
        source.pulled_at = at;
        source.updated_at = at;
        let created = 0;
        let updated = 0;
        const result: Skill[] = [];
        for (const p of paths) {
          const file = files.get(p)!;
          const existing = skills.find((s) => s.source_id === source!.id && s.source_path === p);
          if (existing) {
            if (existing.instructions !== file.instructions || existing.name !== file.name) {
              Object.assign(existing, {
                name: file.name,
                description: file.description,
                when_to_use: file.when_to_use,
                instructions: file.instructions,
                file_count: file.files.length,
                updated_at: at,
              });
              updated++;
            }
            skillFiles.set(existing.id, file.files);
            result.push(clone(existing));
            continue;
          }
          const skill: Skill = {
            id: makeId("skl"),
            project_id: scope,
            name: file.name,
            description: file.description,
            when_to_use: file.when_to_use,
            instructions: file.instructions,
            tags: [],
            group: `${parsed.owner}/${parsed.repo}`.slice(0, 64),
            source_id: source.id,
            source_path: p,
            file_count: file.files.length,
            archived: false,
            created_at: at,
            updated_at: at,
          };
          skills.push(skill);
          skillFiles.set(skill.id, file.files);
          created++;
          result.push(clone(skill));
        }
        return {
          status: 201,
          body: { source: withCount(source), skills: result, created, updated, omitted_files: 0 },
        };
      }

      const pull = pathname.match(/^\/api\/skill-sources\/([^/]+)\/pull$/);
      if (method === "POST" && pull) {
        const id = decodeURIComponent(pull[1]);
        const source = sources.find((s) => s.id === id && s.project_id === scope);
        if (!source) return fail(404, "not_found", `not found: skill source ${id}`);
        const revision = (revisions.get(source.id) ?? 0) + 1;
        revisions.set(source.id, revision);
        const files = new Map(filesFor(source, revision).map((file) => [file.path, file]));
        const at = nowIso();
        const result: SkillSourcePull = {
          source: source,
          updated: [],
          unchanged: 0,
          missing: [],
          available: [],
          omitted_files: 0,
        };
        const have = new Set<string>();
        for (const skill of loaded(source)) {
          have.add(skill.source_path ?? "");
          const file = files.get(skill.source_path ?? "");
          if (!file) {
            result.missing.push(skill.name);
            continue;
          }
          if (skill.instructions !== file.instructions || skill.name !== file.name) {
            Object.assign(skill, {
              name: file.name,
              description: file.description,
              when_to_use: file.when_to_use,
              instructions: file.instructions,
              file_count: file.files.length,
              updated_at: at,
            });
            result.updated.push(skill.name);
          } else {
            result.unchanged++;
          }
          skillFiles.set(skill.id, file.files);
        }
        result.available = [...files.values()].filter((f) => !have.has(f.path)).map((f) => entry(f));
        source.commit_sha = fakeSha(`${source.owner}/${source.repo}@${revision}`);
        source.pulled_at = at;
        source.updated_at = at;
        result.source = withCount(source);
        return { status: 200, body: result };
      }

      return fail(404, "not_found", `No mock route for ${method} ${pathname}`);
    },
  };
}
