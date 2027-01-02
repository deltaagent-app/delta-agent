import { useState, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import type { Message, Task } from "../../lib/api";
import { t } from "../../i18n";
import { PlainButton } from "../../lib/astryx";
import { Link } from "../../lib/router";
import { BackgroundJobsButton, BackgroundJobsDialog } from "../../components/BackgroundJobs";
import { Icon, type IconName } from "../../components/Icon";
import { PanelTabs, Tab } from "../../components/PanelTabs";
import { useTaskAppMenu } from "../../components/Rail";
import { SaveAsMenu, type MenuAction } from "../../components/SaveAsMenu";
import { StatusPill } from "../../components/StatusPill";
import { useTaskWatch } from "../../components/TaskWatch";
import type { DetailTab } from "./actions";

/*
 * The task page on a phone: the title above the conversation and one bar under
 * the message box, which takes the place of the app's tab bar. Everything that
 * can be done with the task is in that bar or in its More menu.
 */

/** The title and the task's lamp. One line, and the whole title after a tap. */
export function TaskPhoneTitle({ task }: { task: Task }): ReactNode {
  const [whole, setWhole] = useState(false);
  return (
    <header className="task-phone-title">
      <h1 className="task-phone-title__heading">
        <PlainButton
          className="task-phone-title__text"
          data-whole={whole ? "true" : undefined}
          aria-expanded={whole}
          onClick={() => setWhole((current) => !current)}
        >
          {task.title}
        </PlainButton>
      </h1>
      <StatusPill status={task.status} className="task-bar__status" />
    </header>
  );
}

/**
 * The task's bar: back, the page's three panels, the background jobs while
 * there are any, the one action its state asks for, and More.
 */
export function TaskPhoneBar({
  task,
  messages,
  tab,
  onTabChange,
  changesTracked,
  terminal,
  menuActions,
  primary,
}: {
  task: Task;
  messages: Message[];
  tab: DetailTab;
  onTabChange: (tab: DetailTab) => void;
  changesTracked: boolean;
  terminal: MenuAction;
  menuActions: MenuAction[];
  primary: ReactNode;
}): ReactNode {
  const [jobsOpen, setJobsOpen] = useState(false);
  const watch = useTaskWatch(task.id);
  const app = useTaskAppMenu();
  const jobs = task.background ?? [];
  const tabs: { key: DetailTab; label: string; icon: IconName }[] = [
    { key: "conversation", label: t("taskDetail.phoneBar.chat"), icon: "comment" },
    { key: "changes", label: t("taskDetail.tabs.changes"), icon: "branch" },
    { key: "details", label: t("taskDetail.tabs.details"), icon: "info" },
  ];
  const actions: MenuAction[] = [
    terminal,
    ...(watch
      ? [
          {
            key: "watch",
            label: watch.label,
            hint: watch.hint,
            icon: "bell" as const,
            disabled: watch.disabled,
            onSelect: watch.toggle,
          },
        ]
      : []),
    ...menuActions,
  ];

  return (
    <>
      <SaveAsMenu
        task={task}
        messages={messages}
        actions={actions}
        sheet={{
          more: app.length
            ? [
                {
                  id: "app",
                  label: t("taskDetail.phoneBar.app"),
                  description: t("taskDetail.phoneBar.appHint"),
                  icon: <Icon name="dashboard" size={14} />,
                  items: app,
                },
              ]
            : [],
          trigger: (props) => (
            <Button
              {...props}
              label={t("saveAsMenu.button.label")}
              variant="ghost"
              className="plain-button tabbar__item task-tabbar__more"
            >
              <span className="tabbar__icon">
                <Icon name="kebab" size={20} />
              </span>
              <span className="tabbar__label">{t("saveAsMenu.button.label")}</span>
            </Button>
          ),
          bar: (menu) => (
            <nav className="tabbar task-tabbar theme-dark" aria-label={t("taskDetail.phoneBar.label")}>
              <div className="tabbar__list">
                <Link to="/tasks" className="tabbar__item" aria-label={t("taskDetail.backToTasks")}>
                  <span className="tabbar__icon">
                    <Icon name="arrow-left" size={20} />
                  </span>
                  <span className="tabbar__label">{t("nav.tasks")}</span>
                </Link>
                <PanelTabs
                  label={t("taskDetail.tabs.label")}
                  className="task-tabbar__tabs"
                  data-tour="task-tabs"
                  value={tab}
                  onChange={(value) => onTabChange(value as DetailTab)}
                >
                  {tabs.map((entry) => (
                    <Tab
                      key={entry.key}
                      value={entry.key}
                      id={`tab-${entry.key}`}
                      panelId={`panel-${entry.key}`}
                      label={entry.label}
                      icon={<Icon name={entry.icon} size={20} />}
                      endContent={
                        entry.key === "changes" && changesTracked ? (
                          <span
                            className="detail-tab__dot"
                            role="img"
                            aria-label={t("taskDetail.tabs.changesTracked")}
                          />
                        ) : undefined
                      }
                    />
                  ))}
                </PanelTabs>
                {jobs.length ? (
                  <BackgroundJobsButton
                    count={jobs.length}
                    status={task.status}
                    onOpen={() => setJobsOpen(true)}
                  />
                ) : null}
                {primary}
                {menu}
              </div>
            </nav>
          ),
        }}
      />
      {jobsOpen && jobs.length ? (
        <BackgroundJobsDialog jobs={jobs} status={task.status} onClose={() => setJobsOpen(false)} />
      ) : null}
    </>
  );
}
