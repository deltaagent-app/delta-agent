import type { AgentAction, Memory, Template } from "./api";

/*
 * The library changes of the demo agent (npm run dev:mock): it keeps a
 * decision as a memory, or changes the first template. Both wait for the
 * person, as every library change does on the server.
 */

/** One thing a demo reply does with the library. */
export interface MockLibraryAction {
  name: "save_memory" | "save_template";
  input: Record<string, unknown>;
}

export function createAgentLibraryMock(library: { memories: Memory[]; templates: Template[] }) {
  return {
    /** The input the card gets and, for an edit, what it replaces now. */
    asked({ name, input }: MockLibraryAction): { title: string; input: Record<string, unknown>; now?: Record<string, unknown> } {
      const template = name === "save_template" ? library.templates[0] : undefined;
      if (!template) return { title: String(input.content ?? input.name ?? "").split("\n")[0]!.slice(0, 80), input: { ...input } };
      return {
        title: template.name,
        input: { id: template.id, prompt: `${template.prompt}\n${String(input.line)}` },
        now: { name: template.name, prompt: template.prompt, permission_mode: template.permission_mode ?? "" },
      };
    },
    /** Writes an accepted change. */
    save(action: AgentAction, projectId: string, at: string) {
      const { input } = action;
      if (action.name === "save_template") {
        const template = library.templates.find((t) => t.id === input.id);
        if (template) Object.assign(template, { prompt: String(input.prompt), updated_at: at });
        return;
      }
      library.memories.unshift({
        id: `mem_${action.id}`, project_id: projectId, content: String(input.content), category: "decision", importance: 3, pinned: false,
        tags: [], when_to_use: "", scope: "global", source: "user", archived: false, created_at: at, updated_at: at,
      });
    },
  };
}
