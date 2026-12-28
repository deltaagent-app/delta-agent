import { useState, type FormEvent, type ReactNode, useId } from "react";
import { Button } from "@astryxdesign/core/Button";
import { Selector } from "@astryxdesign/core/Selector";
import { Dialog } from "../../components/Dialog";
import { t } from "../../i18n";

/** Which project to set up agents for, before AgentSetupDialog opens for it. */
export function ChooseSetupProject({ projects, onClose, onChosen }: {
  projects: readonly { id: string; name: string }[];
  onClose: () => void;
  onChosen: (projectId: string) => void;
}): ReactNode {
  const formId = useId();
  const [project, setProject] = useState("");
  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (project) onChosen(project);
  };
  return (
    <Dialog
      open
      onClose={onClose}
      title={t("threadAgents.setUp")}
      width={440}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" onClick={onClose} />
          <Button label={t("threadAgents.setUp.continue")} variant="primary" type="submit" form={formId} isDisabled={!project} />
        </>
      }
    >
      <form id={formId} onSubmit={submit} noValidate>
        <Selector
          label={t("threadAgents.setUp.project")}
          description={t("threadAgents.setUp.hint")}
          placeholder={t("threadAgents.setUp.choose")}
          value={project || undefined}
          onChange={(next) => setProject(next ?? "")}
          options={projects.map(({ id, name }) => ({ value: id, label: name }))}
          hasSearch
          searchPlaceholder={t("threadAgents.projects.search")}
          emptySearchText={t("threadAgents.projects.noMatch")}
          width="100%"
        />
      </form>
    </Dialog>
  );
}
