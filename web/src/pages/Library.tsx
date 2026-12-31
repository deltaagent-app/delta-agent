import { useViewer, canOperate, isAdmin } from "../lib/viewer";
import { IconButton } from "@astryxdesign/core/IconButton";
import { PlainButton } from "../lib/astryx";
import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import {
  deleteMemory,
  deleteRubric,
  deleteSkill,
  downloadAttachment,
  errorMessage,
  listLearnings,
  listMemories,
  listProfiles,
  listRubrics,
  listSkillSources,
  listSkills,
  projectPackDownloadUrl,
  pullSkillSource,
  updateMemory,
  updateRubric,
  updateSkill,
  type LearningStatus,
  type Memory,
  type Rubric,
  type Skill,
  type SkillSource,
} from "../lib/api";
import { useApi } from "../hooks/useApi";
import { useServerEvents } from "../lib/serverEvents";
import { toast } from "../hooks/useToasts";
import { t, tRich } from "../i18n";
import { formatDate, formatRelative, segmentLabel, shortPath } from "../lib/format";
import {
  MEMORY_CATEGORIES,
  MEMORY_SCOPES,
  memoryCategoryLabel,
  memoryScopeLabel,
} from "../lib/knowledge";
import { useLocation, useNavigate } from "../lib/router";
import { useSettingLink } from "../lib/settingLinks";
import { useProject } from "../lib/project";
import {
  groupSkills,
  isFlat,
  skillGroupNames,
  skillGroupsStorageKey,
} from "../lib/skillGroups";
import { useCollapsedGroups } from "../hooks/useCollapsedGroups";
import { ConfirmDialog } from "../components/ConfirmDialog";
import { EmptyState } from "../components/EmptyState";
import { GitHubSkillsDialog } from "../components/GitHubSkillsDialog";
import { Icon } from "../components/Icon";
import { ImportDialog } from "../components/ImportDialog";
import { PackImportDialog } from "../components/PackImportDialog";
import { LearningInbox } from "../components/LearningInbox";
import { MemoryDialog } from "../components/MemoryDialog";
import { PanelTabs, Tab } from "../components/PanelTabs";
import { ProfileChip } from "../components/ProfileChip";
import { RubricDialog } from "../components/RubricDialog";
import { LibraryChecks } from "../components/LibraryChecks";
import { SkillDialog } from "../components/SkillDialog";
import { SkillGroups } from "../components/SkillGroups";
import { SkeletonRows } from "../components/Skeleton";
import { Button } from "@astryxdesign/core/Button";
import { SegmentedControl, SegmentedControlItem } from "@astryxdesign/core/SegmentedControl";
import { Selector } from "@astryxdesign/core/Selector";
import { TextInput } from "../lib/astryx";
import { ErrorText } from "../components/ErrorText";
import { PageTitle } from "../components/PageHelp";

type LibraryTab = "skills" | "memories" | "rubrics" | "learnings";

type DialogState =
  | { kind: "skill"; skill: Skill | null }
  | { kind: "memory"; memory: Memory | null }
  | { kind: "rubric"; rubric: Rubric | null };

type DeleteState =
  | { kind: "skill"; skill: Skill }
  | { kind: "memory"; memory: Memory }
  | { kind: "rubric"; rubric: Rubric };

const TAB_ORDER: LibraryTab[] = ["skills", "memories", "rubrics", "learnings"];

function tabsFrom(value: string | null): LibraryTab {
  return value === "memories" || value === "rubrics" || value === "learnings"
    ? value
    : "skills";
}

function selector(value: string | null): string {
  return value && value.trim() ? value : "all";
}

export function Library(): ReactNode {
  const operates = canOperate(useViewer().role);
  const admin = isAdmin(useViewer().role);
  const location = useLocation();
  const navigate = useNavigate();
  const { project, activeProjects, ready, select } = useProject();
  const params = useMemo(() => new URLSearchParams(location.search), [location.search]);

  const tab = tabsFrom(params.get("tab"));
  const query = params.get("q") ?? "";
  const archived = params.get("archived") === "1";
  const scope = selector(params.get("scope"));
  const category = selector(params.get("category"));
  const tag = selector(params.get("tag"));
  const pinned = params.get("pinned") === "1";
  const learningStatus = (params.get("status") ?? "proposed") as LearningStatus;

  // Agents propose learnings as their turns settle, and a learning can be
  // accepted or rejected from its task's page. Accepting one writes a memory or
  // a skill, so those lists follow the same signal. A burst of events (a turn
  // proposing several) coalesces into one refetch.
  const [learningKey, setLearningKey] = useState(0);
  const learningTimer = useRef(0);
  useEffect(() => () => window.clearTimeout(learningTimer.current), []);
  useServerEvents((event) => {
    if (
      event.type !== "learning.proposed" &&
      event.type !== "learning.updated" &&
      event.type !== "resync"
    ) {
      return;
    }
    window.clearTimeout(learningTimer.current);
    learningTimer.current = window.setTimeout(() => setLearningKey((value) => value + 1), 120);
  });

  const profilesApi = useApi((signal) => listProfiles(true, undefined, signal), []);
  const skillsApi = useApi((signal) => listSkills(true, undefined, signal), [learningKey]);
  const sourcesApi = useApi((signal) => listSkillSources(signal), [learningKey]);
  const memoriesApi = useApi(
    (signal) => listMemories({ include_archived: true }, signal),
    [learningKey],
  );
  const rubricsApi = useApi((signal) => listRubrics(true, undefined, signal), []);
  const learningsApi = useApi(
    (signal) => listLearnings({ limit: 200 }, signal),
    [learningKey],
  );

  const [dialog, setDialog] = useState<DialogState | null>(null);
  const [deleteTarget, setDeleteTarget] = useState<DeleteState | null>(null);
  const [deleteBusy, setDeleteBusy] = useState(false);
  const [deleteError, setDeleteError] = useState<string | null>(null);
  const [actionBusy, setActionBusy] = useState<string | null>(null);
  const [importOpen, setImportOpen] = useState(false);
  // A link to importing (lib/settingLinks.ts) opens it for the project it names.
  const { link, done } = useSettingLink();
  useEffect(() => {
    if (link?.setting !== "import" || !ready) return;
    if (activeProjects.some((item) => item.id === link.project)) {
      select(link.project);
      if (admin) setImportOpen(true);
    }
    done();
  }, [link, ready, activeProjects, admin, select, done]);
  const [packImportOpen, setPackImportOpen] = useState(false);
  // The GitHub dialog: closed, open empty ("") or prefilled with a source.
  const [githubUrl, setGithubUrl] = useState<string | null>(null);
  const [pullTarget, setPullTarget] = useState<SkillSource | null>(null);
  const [pullBusy, setPullBusy] = useState(false);
  const [pullError, setPullError] = useState<string | null>(null);

  // Archived agents, to name the one a memory belonged to.
  const allProfiles = profilesApi.data?.profiles ?? [];
  const allSkills = skillsApi.data?.skills ?? [];
  const allMemories = memoriesApi.data?.memories ?? [];
  const allRubrics = rubricsApi.data?.rubrics ?? [];
  const allLearnings = learningsApi.data?.learnings ?? [];

  const navigateWith = useCallback(
    (patch: Record<string, string | undefined>) => {
      const next = new URLSearchParams(window.location.search);
      for (const [key, value] of Object.entries(patch)) {
        if (value === undefined || value === "") next.delete(key);
        else next.set(key, value);
      }
      const nextSearch = next.toString();
      navigate(`/library${nextSearch ? `?${nextSearch}` : ""}`, { replace: true });
    },
    [navigate],
  );

  const switchTab = (nextTab: LibraryTab) => {
    navigateWith({
      tab: nextTab,
      scope: undefined,
      category: undefined,
      pinned: undefined,
      tag: undefined,
      archived: undefined,
      status: undefined,
    });
  };

  const needle = query.trim().toLowerCase();

  // ?open=<id> (from the search palette) opens that skill or memory once the
  // lists have loaded, then drops the parameter so a reload does not reopen it.
  const openId = params.get("open");
  useEffect(() => {
    if (!openId) return;
    if (tab === "skills") {
      if (!skillsApi.data) return;
      const skill = skillsApi.data.skills.find((item) => item.id === openId);
      if (skill) setDialog({ kind: "skill", skill });
    } else if (tab === "memories") {
      if (!memoriesApi.data) return;
      const memory = memoriesApi.data.memories.find((item) => item.id === openId);
      if (memory) setDialog({ kind: "memory", memory });
    }
    navigateWith({ open: undefined });
  }, [openId, tab, skillsApi.data, memoriesApi.data, navigateWith]);

  const skills = useMemo(
    () =>
      allSkills
        .filter((skill) => skill.archived === archived)
        .filter((skill) => {
          if (tag !== "all" && !skill.tags.includes(tag)) return false;
          if (!needle) return true;
          return `${skill.name}\n${skill.description}\n${skill.when_to_use}\n${skill.tags.join(" ")}\n${skill.group}`
            .toLowerCase()
            .includes(needle);
        })
        .sort((a, b) => a.name.localeCompare(b.name)),
    [allSkills, archived, needle, tag],
  );
  const skillGroups = useMemo(() => groupSkills(skills), [skills]);
  const flatSkills = isFlat(skillGroups);
  const groupNames = useMemo(() => skillGroupNames(allSkills), [allSkills]);
  const skillGroupState = useCollapsedGroups(skillGroupsStorageKey("library", project?.id));
  // A search or tag filter opens every group with a match.
  const skillFilterActive = Boolean(needle) || tag !== "all";
  const allGroupsCollapsed =
    skillGroups.length > 0 &&
    skillGroups.every((group) => skillGroupState.collapsed.has(group.key));

  const memories = useMemo(
    () =>
      allMemories
        .filter((memory) => memory.archived === archived)
        .filter((memory) => scope === "all" || memory.scope === scope)
        .filter((memory) => category === "all" || memory.category === category)
        .filter((memory) => !pinned || memory.pinned)
        .filter((memory) => tag === "all" || memory.tags.includes(tag))
        .filter((memory) => {
          if (!needle) return true;
          return `${memory.content}\n${memory.when_to_use}\n${memory.tags.join(" ")}`
            .toLowerCase()
            .includes(needle);
        })
        .sort(
          (a, b) =>
            Number(b.pinned) - Number(a.pinned) ||
            b.importance - a.importance ||
            Date.parse(b.updated_at) - Date.parse(a.updated_at),
        ),
    [allMemories, archived, category, needle, pinned, scope, tag],
  );

  const skillTags = useMemo(
    () => [...new Set(allSkills.flatMap((skill) => skill.tags))].sort(),
    [allSkills],
  );
  const memoryTags = useMemo(
    () => [...new Set(allMemories.flatMap((memory) => memory.tags))].sort(),
    [allMemories],
  );
  const tags = tab === "skills" ? skillTags : memoryTags;

  const rubrics = useMemo(
    () =>
      allRubrics
        .filter((rubric) => rubric.archived === archived)
        .filter((rubric) => {
          if (!needle) return true;
          return `${rubric.name}\n${rubric.description}\n${rubric.criteria.join(" ")}`
            .toLowerCase()
            .includes(needle);
        })
        .sort((a, b) => a.name.localeCompare(b.name)),
    [allRubrics, archived, needle],
  );

  const learnings = useMemo(
    () =>
      allLearnings
        .filter((learning) => learning.status === learningStatus)
        .filter((learning) => {
          if (!needle) return true;
          return `${learning.title}\n${learning.content}\n${learning.summary ?? ""}\n${learning.tags.join(" ")}`
            .toLowerCase()
            .includes(needle);
        })
        .sort((a, b) => Date.parse(b.created_at) - Date.parse(a.created_at)),
    [allLearnings, learningStatus, needle],
  );

  const activeSkillCount = allSkills.filter((skill) => !skill.archived).length;
  const activeMemoryCount = allMemories.filter((memory) => !memory.archived).length;
  const activeRubricCount = allRubrics.filter((rubric) => !rubric.archived).length;
  const proposedLearningCount = allLearnings.filter(
    (learning) => learning.status === "proposed",
  ).length;
  const archivedSkillCount = allSkills.length - activeSkillCount;
  const archivedMemoryCount = allMemories.length - activeMemoryCount;
  const archivedRubricCount = allRubrics.length - activeRubricCount;

  const activeCount =
    tab === "skills"
      ? activeSkillCount
      : tab === "memories"
        ? activeMemoryCount
        : tab === "rubrics"
          ? activeRubricCount
          : proposedLearningCount;
  const archivedCount =
    tab === "skills"
      ? archivedSkillCount
      : tab === "memories"
        ? archivedMemoryCount
        : archivedRubricCount;
  const knowledgeTab = tab !== "learnings";

  const refreshAll = () => {
    profilesApi.refresh();
    skillsApi.refresh();
    sourcesApi.refresh();
    memoriesApi.refresh();
    rubricsApi.refresh();
    learningsApi.refresh();
  };

  const sourceById = useMemo(
    () => new Map((sourcesApi.data?.sources ?? []).map((source) => [source.id, source])),
    [sourcesApi.data],
  );

  // A group gets its source's actions when every skill in it came from that
  // one source: the default, since an import groups skills under owner/repo.
  const groupSource = (items: readonly Skill[]): SkillSource | undefined => {
    const id = items[0]?.source_id;
    if (!id || !items.every((skill) => skill.source_id === id)) return undefined;
    return sourceById.get(id);
  };

  const runPull = async () => {
    if (!pullTarget || pullBusy) return;
    setPullBusy(true);
    setPullError(null);
    try {
      const result = await pullSkillSource(pullTarget.id);
      const name = `${result.source.owner}/${result.source.repo}`;
      toast.success(
        t("library.toast.pulled", {
          name,
          commit: result.source.commit_sha.slice(0, 7),
          updated: result.updated.length,
          missing: result.missing.length,
          available: result.available.length,
          omitted: result.omitted_files ?? 0,
        }),
      );
      setPullTarget(null);
      refreshAll();
    } catch (err) {
      setPullError(errorMessage(err));
    } finally {
      setPullBusy(false);
    }
  };

  const toggleArchive = async (
    kind: "skill" | "memory" | "rubric",
    item: Skill | Memory | Rubric,
  ) => {
    const id = item.id;
    if (actionBusy) return;
    setActionBusy(id);
    try {
      const nextArchived = !item.archived;
      if (kind === "skill") {
        await updateSkill(item.id, { archived: nextArchived });
      } else if (kind === "rubric") {
        await updateRubric(item.id, { archived: nextArchived });
      } else {
        await updateMemory(item.id, { archived: nextArchived });
      }
      const name =
        kind === "skill" ? (item as Skill).name : kind === "rubric" ? (item as Rubric).name : "";
      toast.success(
        kind === "memory"
          ? nextArchived
            ? t("library.toast.archivedMemory")
            : t("library.toast.restoredMemory")
          : nextArchived
            ? t("library.toast.archived", { name })
            : t("library.toast.restored", { name }),
      );
      if (!nextArchived) navigateWith({ archived: undefined });
      refreshAll();
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      setActionBusy(null);
    }
  };

  const confirmDelete = async () => {
    if (!deleteTarget || deleteBusy) return;
    setDeleteBusy(true);
    setDeleteError(null);
    try {
      if (deleteTarget.kind === "skill") {
        await deleteSkill(deleteTarget.skill.id);
        toast.success(t("library.toast.skillDeleted", { name: deleteTarget.skill.name }));
      } else if (deleteTarget.kind === "rubric") {
        await deleteRubric(deleteTarget.rubric.id);
        toast.success(t("library.toast.rubricDeleted", { name: deleteTarget.rubric.name }));
      } else {
        await deleteMemory(deleteTarget.memory.id);
        toast.success(t("library.toast.memoryDeleted"));
      }
      setDeleteTarget(null);
      refreshAll();
    } catch (error) {
      setDeleteError(errorMessage(error));
    } finally {
      setDeleteBusy(false);
    }
  };

  const setTag = (next: string) => {
    navigateWith({ tag: next === "all" ? undefined : next });
  };

  const description =
    tab === "skills"
      ? t("library.description.skills")
      : tab === "memories"
        ? t("library.description.memories")
        : tab === "rubrics"
          ? t("library.description.rubrics")
          : t("library.description.learnings");

  // A grouped row sits under its group's h2, so its own title steps down.
  const renderSkill = (skill: Skill, Title: "h2" | "h3") => {
    return (
      <li className="library-row" key={skill.id} data-archived={skill.archived}>
        <div className="library-row__main">
          <div className="library-row__head">
            <Title className="library-row__title">{skill.name}</Title>
            {skill.builtin_key ? (
              <span
                className="builtin-badge"
                title={t("library.builtin.title")}
              >
                {t("library.builtin.badge")}
              </span>
            ) : null}
            {skill.source_id ? (
              <SkillSourceBadge skill={skill} source={sourceById.get(skill.source_id)} />
            ) : null}
            {skill.archived ? <span className="archived-badge">{t("library.archivedBadge")}</span> : null}
            {skill.tags.map((item) => (
              <PlainButton
                className="tag-chip tag-chip--button"
                key={item}
                onClick={() => setTag(item)}
                tooltip={t("library.tag.filter", { tag: item })}
              >
                {item}
              </PlainButton>
            ))}
          </div>
          {skill.description ? (
            <p className="library-row__body">{skill.description}</p>
          ) : null}
          {skill.when_to_use ? (
            <p className="library-row__when">
              <span className="library-row__label">{t("library.row.when")}</span>
              {skill.when_to_use}
            </p>
          ) : null}

          {skill.instructions ? (
            <details className="library-details">
              <summary>{t("library.row.instructions")}</summary>
              <pre>{skill.instructions}</pre>
            </details>
          ) : null}
        </div>

        <div className="library-row__actions">
          {operates ? (
            <IconButton
              label={t("library.skill.edit.label", { name: skill.name })}
              icon={<Icon name="edit" size={13} />}
              variant="ghost"
              size="sm"
              className="plain-button task-row__action"
              onClick={() => setDialog({ kind: "skill", skill })}
              tooltip={t("library.skill.edit.tooltip")}
            />
          ) : null}
          {operates ? (
            <IconButton
              label={
                skill.archived
                  ? t("library.skill.restore.label", { name: skill.name })
                  : t("library.skill.archive.label", { name: skill.name })
              }
              icon={<Icon name={skill.archived ? "retry" : "archive"} size={13} />}
              variant="ghost"
              size="sm"
              className="plain-button task-row__action"
              onClick={() => void toggleArchive("skill", skill)}
              isDisabled={actionBusy === skill.id}
              tooltip={skill.archived ? t("library.skill.restore.tooltip") : t("library.skill.archive.tooltip")}
            />
          ) : null}
          {skill.builtin_key ? null : (
            (operates ? (
              <IconButton
                label={t("library.skill.delete.label", { name: skill.name })}
                icon={<Icon name="trash" size={13} />}
                variant="destructive"
                size="sm"
                className="plain-button task-row__action task-row__action--danger"
                onClick={() => {
                  setDeleteError(null);
                  setDeleteTarget({ kind: "skill", skill });
                }}
                tooltip={t("library.skill.delete.tooltip")}
              />
            ) : null)
          )}
        </div>
      </li>
    );
  };

  return (
    <section className="page page--library">
      <header className="page__header">
        <div>
          <PageTitle topic="library">{t("library.title")}</PageTitle>
          <p className="page__subtitle">
            {t("library.subtitle")}
          </p>
        </div>
        <div className="page__actions">
          {project && tab !== "learnings" ? (
            <Button
              label={t("library.exportPack")}
              size="sm"
              icon={<Icon name="arrow-down" size={14} />}
              tooltip={t("library.exportPack.tooltip")}
              onClick={() => downloadAttachment(projectPackDownloadUrl(project.id, "yaml"))}
            />
          ) : null}
          {tab !== "learnings" && admin ? (
            <Button
              label={t("library.importPack")}
              size="sm"
              icon={<Icon name="import" size={14} />}
              tooltip={t("library.importPack.tooltip")}
              isDisabled={!project}
              onClick={() => setPackImportOpen(true)}
            />
          ) : null}
          {tab === "skills" && admin ? (
            <Button
              label={t("library.import")}
              size="sm"
              icon={<Icon name="import" size={14} />}
              tooltip={t("library.import.tooltip")}
              onClick={() => setImportOpen(true)}
            />
          ) : null}
          {tab === "skills" && admin ? (
            <Button
              label={t("library.github")}
              size="sm"
              icon={<Icon name="external" size={14} />}
              tooltip={
                project
                  ? t("library.github.tooltip")
                  : t("library.github.tooltipNoProject")
              }
              isDisabled={!project}
              onClick={() => setGithubUrl("")}
            />
          ) : null}
          {tab !== "learnings" && operates ? (
            <Button
              label={
                tab === "skills"
                  ? t("library.new.skill")
                  : tab === "rubrics"
                    ? t("library.new.rubric")
                    : t("library.new.memory")
              }
              variant="primary"
              size="sm"
              icon={<Icon name="plus" size={13} />}
              onClick={() =>
                setDialog(
                  tab === "skills"
                    ? { kind: "skill", skill: null }
                    : tab === "rubrics"
                      ? { kind: "rubric", rubric: null }
                      : { kind: "memory", memory: null },
                )
              }
            />
          ) : null}
        </div>
      </header>

      <PanelTabs
        label={t("library.tabs.label")}
        className="library-tabs"
        data-tour="library"
        size="lg"
        hasDivider
        value={tab}
        onChange={(value) => switchTab(value as LibraryTab)}
      >
        <Tab
          value="skills"
          id="tab-library-skills"
          panelId="panel-library-skills"
          label={t("library.tab.skills")}
          icon={<Icon name="library" size={13} />}
          endContent={<span className="library-tab__count tabular">{activeSkillCount}</span>}
        />
        <Tab
          value="memories"
          id="tab-library-memories"
          panelId="panel-library-memories"
          label={t("library.tab.memories")}
          icon={<Icon name="pin" size={13} />}
          endContent={<span className="library-tab__count tabular">{activeMemoryCount}</span>}
        />
        <Tab
          value="rubrics"
          id="tab-library-rubrics"
          panelId="panel-library-rubrics"
          label={t("library.tab.rubrics")}
          icon={<Icon name="checklist" size={13} />}
          endContent={<span className="library-tab__count tabular">{activeRubricCount}</span>}
        />
        <Tab
          value="learnings"
          id="tab-library-learnings"
          panelId="panel-library-learnings"
          label={t("library.tab.learnings")}
          icon={<Icon name="sparkles" size={13} />}
          endContent={
            <span
              className="library-tab__count tabular"
              data-tone={proposedLearningCount > 0 ? "attention" : undefined}
            >
              {proposedLearningCount}
            </span>
          }
        />
      </PanelTabs>

      <div className="library-head">
        <p className="library-head__line">{description}</p>
        {knowledgeTab ? (
          <SegmentedControl
            label={t("library.filter.archive")}
            size="sm"
            value={archived ? "archived" : "active"}
            onChange={(value) => navigateWith({ archived: value === "archived" ? "1" : undefined })}
          >
            <SegmentedControlItem value="active" label={segmentLabel(t("library.filter.active"), activeCount)} />
            <SegmentedControlItem
              value="archived"
              label={segmentLabel(t("library.filter.archived"), archivedCount)}
              data-empty={archivedCount === 0 ? "true" : undefined}
            />
          </SegmentedControl>
        ) : null}
      </div>

      <div className="filterbar filterbar--row library-filterbar">
        <TextInput
          label={t("library.search.label")}
          isLabelHidden
          containerClassName="filter-search"
          startIcon={<Icon name="search" size={14} />}
          hasClear
          value={query}
          onChange={(value) => navigateWith({ q: value || undefined })}
          placeholder={
            tab === "skills"
              ? t("library.search.skills")
              : tab === "memories"
                ? t("library.search.memories")
                : tab === "rubrics"
                  ? t("library.search.rubrics")
                  : t("library.search.learnings")
          }
          hasSpellCheck={false}
        />

        {tab === "memories" ? (
          <>
            <Selector
              label={t("library.filter.scope")}
              isLabelHidden
              containerClassName="filter-select"
              value={scope}
              onChange={(value) => navigateWith({ scope: value === "all" ? undefined : value })}
              options={[
                { value: "all", label: t("library.filter.scopeAll") },
                ...MEMORY_SCOPES.map((item) => ({ value: item.value, label: item.label })),
              ]}
            />

            <Selector
              label={t("library.filter.category")}
              isLabelHidden
              containerClassName="filter-select"
              value={category}
              onChange={(value) => navigateWith({ category: value === "all" ? undefined : value })}
              options={[
                { value: "all", label: t("library.filter.categoryAll") },
                ...MEMORY_CATEGORIES.map((item) => ({ value: item.value, label: item.label })),
              ]}
            />

            <PlainButton
              className="toggle-button"
              data-active={pinned}
              aria-pressed={pinned}
              onClick={() => navigateWith({ pinned: pinned ? undefined : "1" })}
            >
              <Icon name="pin" size={12} />
              {t("library.filter.pinned")}
            </PlainButton>
          </>
        ) : null}

        {tab === "learnings" ? (
          <Selector
            label={t("library.filter.status")}
            isLabelHidden
            containerClassName="filter-select"
            value={learningStatus}
            onChange={(value) => navigateWith({ status: value === "proposed" ? undefined : value })}
            options={[
              { value: "proposed", label: t("library.filter.proposed") },
              { value: "accepted", label: t("library.filter.accepted") },
              { value: "dismissed", label: t("library.filter.dismissed") },
            ]}
          />
        ) : null}

        {tab === "skills" || tab === "memories" ? (
          <Selector
            label={t("library.filter.tag")}
            isLabelHidden
            containerClassName="filter-select"
            value={tag}
            onChange={(value) => setTag(value)}
            options={[
              { value: "all", label: t("library.filter.tagAll") },
              ...tags.map((item) => ({ value: item, label: item })),
            ]}
          />
        ) : null}
      </div>

      {tab === "skills" ? (
        <div
          id="panel-library-skills"
          role="tabpanel"
          aria-labelledby="tab-library-skills"
          className="library-panel"
        >
          {skillsApi.error && skillsApi.data ? (
            <div className="inline-banner inline-banner--error" role="status">
              <Icon name="warning" size={14} />
              <span className="error-sentence">
                {tRich("library.refreshFailed", { error: <ErrorText error={skillsApi.error} /> })}
              </span>
              <PlainButton label={t("common.retry")} className="link-button" onClick={skillsApi.refresh} />
            </div>
          ) : null}

          {skillsApi.loading && !skillsApi.data ? (
            <div className="panel">
              <SkeletonRows rows={4} height={64} />
            </div>
          ) : skillsApi.error && !skillsApi.data ? (
            <EmptyState
              title={t("library.skills.unavailable")}
              body={errorMessage(skillsApi.error)}
              action={
                <Button label={t("common.tryAgain")} size="sm" onClick={skillsApi.refresh} />
              }
            />
          ) : skills.length ? (
            flatSkills ? (
              <ul className="library-list">{skills.map((skill) => renderSkill(skill, "h2"))}</ul>
            ) : (
              <>
                <div className="skill-groups__bar">
                  <span className="skill-groups__summary tabular">
                    {t("library.groups.count", { count: skillGroups.length })}
                  </span>
                  {skillFilterActive ? null : (
                    <PlainButton
                      className="link-button"
                      onClick={() =>
                        skillGroupState.setAll(
                          skillGroups.map((group) => group.key),
                          !allGroupsCollapsed,
                        )
                      }
                    >
                      {allGroupsCollapsed ? t("library.groups.expandAll") : t("library.groups.collapseAll")}
                    </PlainButton>
                  )}
                </div>
                <SkillGroups
                  groups={skillGroups}
                  collapsed={skillGroupState.collapsed}
                  onToggle={skillGroupState.toggle}
                  searching={skillFilterActive}
                  heading="h2"
                  variant="library"
                  headingActions={(group) => {
                    const source = groupSource(group.items);
                    if (!source) return null;
                    const name = `${source.owner}/${source.repo}`;
                    return (
                      <>
                        <span
                          className="skill-source__meta"
                          title={t("library.source.meta.title", {
                            commit: source.commit_sha,
                            date: formatDate(source.pulled_at, { dateStyle: "short", timeStyle: "medium" }),
                          })}
                        >
                          {source.commit_sha.slice(0, 7)} · {formatRelative(source.pulled_at)}
                        </span>
                        <a
                          className="link-button skill-source__link"
                          href={source.url}
                          target="_blank"
                          rel="noreferrer noopener"
                          aria-label={t("library.source.open", { name })}
                        >
                          {t("library.source.github")}
                          <Icon name="external" size={12} />
                        </a>
                        {admin ? (
                          <Button
                            label={t("library.source.add.label", { name })}
                            size="sm"
                            icon={<Icon name="plus" size={12} />}
                            tooltip={t("library.source.add.tooltip")}
                            onClick={() => setGithubUrl(source.url)}
                          >
                            {t("library.source.add")}
                          </Button>
                        ) : null}
                        {admin ? (
                          <Button
                            label={t("library.source.update.label", { name })}
                            size="sm"
                            icon={<Icon name="retry" size={12} />}
                            tooltip={t("library.source.update.tooltip")}
                            onClick={() => {
                              setPullError(null);
                              setPullTarget(source);
                            }}
                          >
                            {t("library.source.update")}
                          </Button>
                        ) : null}
                      </>
                    );
                  }}
                >
                  {(group) => (
                    <ul className="library-list">
                      {group.items.map((skill) => renderSkill(skill, "h3"))}
                    </ul>
                  )}
                </SkillGroups>
              </>
            )
          ) : (
            <EmptyState
              title={
                query || tag !== "all"
                  ? t("library.skills.empty.filtered")
                  : archived
                    ? t("library.skills.empty.archived")
                    : t("library.skills.empty.none")
              }
              body={
                query || tag !== "all"
                  ? t("library.skills.empty.filteredBody")
                  : t("library.skills.empty.body")
              }
              action={
                query || tag !== "all" ? (
                  <Button
                    label={t("common.clearFilters")}
                    size="sm"
                    onClick={() => navigateWith({ q: undefined, tag: undefined })}
                  />
                ) : (
                  (operates ? (
                    <Button
                      label={t("library.new.skill")}
                      size="sm"
                      onClick={() => setDialog({ kind: "skill", skill: null })}
                    />
                  ) : null)
                )
              }
            />
          )}
        </div>
      ) : tab === "memories" ? (
        <div
          id="panel-library-memories"
          role="tabpanel"
          aria-labelledby="tab-library-memories"
          className="library-panel"
        >
          {memoriesApi.error && memoriesApi.data ? (
            <div className="inline-banner inline-banner--error" role="status">
              <Icon name="warning" size={14} />
              <span className="error-sentence">
                {tRich("library.refreshFailed", { error: <ErrorText error={memoriesApi.error} /> })}
              </span>
              <PlainButton label={t("common.retry")} className="link-button" onClick={memoriesApi.refresh} />
            </div>
          ) : null}

          {memoriesApi.loading && !memoriesApi.data ? (
            <div className="panel">
              <SkeletonRows rows={4} height={64} />
            </div>
          ) : memoriesApi.error && !memoriesApi.data ? (
            <EmptyState
              title={t("library.memories.unavailable")}
              body={errorMessage(memoriesApi.error)}
              action={
                <Button label={t("common.tryAgain")} size="sm" onClick={memoriesApi.refresh} />
              }
            />
          ) : memories.length ? (
            <ul className="library-list">
              {memories.map((memory) => {
                const scopedProfile = memory.profile_id
                  ? allProfiles.find((profile) => profile.id === memory.profile_id)
                  : undefined;
                return (
                  <li className="library-row" key={memory.id} data-archived={memory.archived}>
                    <div className="library-row__main">
                      <div className="library-row__head">
                        {memory.pinned ? (
                          <span className="library-pin" title={t("library.memory.pinned.title")}>
                            <Icon name="pin" size={12} /> {t("library.memory.pinned")}
                          </span>
                        ) : null}
                        <span className="library-category">
                          {memoryCategoryLabel(memory.category)}
                        </span>
                        <span
                          className="importance-meter"
                          role="img"
                          aria-label={t("library.memory.importance", { importance: memory.importance })}
                          title={t("library.memory.importance", { importance: memory.importance })}
                        >
                          {[1, 2, 3, 4, 5].map((value) => (
                            <span
                              key={value}
                              className="importance-meter__dot"
                              data-on={value <= memory.importance}
                            />
                          ))}
                        </span>
                        {memory.importance >= 4 ? (
                          <span className="library-always">{t("library.memory.always")}</span>
                        ) : null}
                        {memory.archived ? <span className="archived-badge">{t("library.archivedBadge")}</span> : null}
                        {memory.tags.map((item) => (
                          <PlainButton
                            className="tag-chip tag-chip--button"
                            key={item}
                            onClick={() => setTag(item)}
                            tooltip={t("library.tag.filter", { tag: item })}
                          >
                            {item}
                          </PlainButton>
                        ))}
                      </div>

                      <p className="library-row__content">{memory.content}</p>

                      <div className="library-memory-meta">
                        <span className="library-row__label">{t("library.memory.scope")}</span>
                        <span className="library-meta">{memoryScopeLabel(memory.scope)}</span>
                        {memory.scope === "profile" ? (
                          scopedProfile ? (
                            <ProfileChip profile={scopedProfile} compact showRole={false} />
                          ) : (
                            <span className="library-usage__none">{t("library.memory.profileRemoved")}</span>
                          )
                        ) : null}
                        {memory.scope === "repo" ? (
                          <span className="library-meta mono" title={memory.repo_path}>
                            {memory.repo_path ? shortPath(memory.repo_path) : t("library.memory.noRepo")}
                          </span>
                        ) : null}
                        <span className="library-row__muted">
                          {t("library.memory.meta", { source: memory.source, time: formatRelative(memory.updated_at) })}
                        </span>
                      </div>

                      {memory.when_to_use ? (
                        <p className="library-row__when">
                          <span className="library-row__label">{t("library.row.when")}</span>
                          {memory.when_to_use}
                        </p>
                      ) : null}
                    </div>

                    <div className="library-row__actions">
                      {operates ? (
                        <IconButton
                          label={t("library.memory.edit")}
                          icon={<Icon name="edit" size={13} />}
                          variant="ghost"
                          size="sm"
                          className="plain-button task-row__action"
                          onClick={() => setDialog({ kind: "memory", memory })}
                          tooltip={t("library.memory.edit")}
                        />
                      ) : null}
                      {operates ? (
                        <IconButton
                          label={memory.archived ? t("library.memory.restore") : t("library.memory.archive")}
                          icon={<Icon name={memory.archived ? "retry" : "archive"} size={13} />}
                          variant="ghost"
                          size="sm"
                          className="plain-button task-row__action"
                          onClick={() => void toggleArchive("memory", memory)}
                          isDisabled={actionBusy === memory.id}
                          tooltip={memory.archived ? t("library.memory.restore") : t("library.memory.archive")}
                        />
                      ) : null}
                      {operates ? (
                        <IconButton
                          label={t("library.memory.delete.label")}
                          icon={<Icon name="trash" size={13} />}
                          variant="destructive"
                          size="sm"
                          className="plain-button task-row__action task-row__action--danger"
                          onClick={() => {
                            setDeleteError(null);
                            setDeleteTarget({ kind: "memory", memory });
                          }}
                          tooltip={t("library.memory.delete.tooltip")}
                        />
                      ) : null}
                    </div>
                  </li>
                );
              })}
            </ul>
          ) : (
            <EmptyState
              title={
                query || scope !== "all" || category !== "all" || tag !== "all" || pinned
                  ? t("library.memories.empty.filtered")
                  : archived
                    ? t("library.memories.empty.archived")
                    : t("library.memories.empty.none")
              }
              body={
                query || scope !== "all" || category !== "all" || tag !== "all" || pinned
                  ? t("library.memories.empty.filteredBody")
                  : t("library.memories.empty.body")
              }
              action={
                query || scope !== "all" || category !== "all" || tag !== "all" || pinned ? (
                  <Button
                    label={t("common.clearFilters")}
                    size="sm"
                    onClick={() =>
                      navigateWith({
                        q: undefined,
                        scope: undefined,
                        category: undefined,
                        tag: undefined,
                        pinned: undefined,
                      })
                    }
                  />
                ) : (
                  (operates ? (
                    <Button
                      label={t("library.new.memory")}
                      size="sm"
                      onClick={() => setDialog({ kind: "memory", memory: null })}
                    />
                  ) : null)
                )
              }
            />
          )}
        </div>
      ) : null}

      {tab === "rubrics" ? (
        <div
          id="panel-library-rubrics"
          role="tabpanel"
          aria-labelledby="tab-library-rubrics"
          className="library-panel"
        >
          {rubricsApi.error && rubricsApi.data ? (
            <div className="inline-banner inline-banner--error" role="status">
              <Icon name="warning" size={14} />
              <span className="error-sentence">
                {tRich("library.refreshFailed", { error: <ErrorText error={rubricsApi.error} /> })}
              </span>
              <PlainButton label={t("common.retry")} className="link-button" onClick={rubricsApi.refresh} />
            </div>
          ) : null}

          {rubricsApi.loading && !rubricsApi.data ? (
            <div className="panel">
              <SkeletonRows rows={3} height={72} />
            </div>
          ) : rubricsApi.error && !rubricsApi.data ? (
            <EmptyState
              title={t("library.rubrics.unavailable")}
              body={errorMessage(rubricsApi.error)}
              action={
                <Button label={t("common.tryAgain")} size="sm" onClick={rubricsApi.refresh} />
              }
            />
          ) : rubrics.length ? (
            <ul className="library-list">
              {rubrics.map((rubric) => (
                <li className="library-row" key={rubric.id} data-archived={rubric.archived}>
                  <div className="library-row__main">
                    <div className="library-row__head">
                      <h2 className="library-row__title">{rubric.name}</h2>
                      {rubric.archived ? <span className="archived-badge">{t("library.archivedBadge")}</span> : null}
                      <span className="rubric-row__meta tabular">
                        {t("library.rubric.meta", {
                          criteria: rubric.criteria.length,
                          automations: rubric.used_by ?? 0,
                        })}
                      </span>
                    </div>
                    {rubric.description ? (
                      <p className="library-row__body">{rubric.description}</p>
                    ) : null}
                    <ul className="rubric-row__criteria">
                      {rubric.criteria.map((criterion, index) => (
                        <li key={index}>
                          <span className="rubric-row__mark" aria-hidden="true">
                            <Icon name="check" size={10} />
                          </span>
                          {criterion}
                        </li>
                      ))}
                    </ul>
                  </div>

                  <div className="library-row__actions">
                    {operates ? (
                      <IconButton
                        label={t("library.rubric.edit.label", { name: rubric.name })}
                        icon={<Icon name="edit" size={13} />}
                        variant="ghost"
                        size="sm"
                        className="plain-button task-row__action"
                        onClick={() => setDialog({ kind: "rubric", rubric })}
                        tooltip={t("library.rubric.edit.tooltip")}
                      />
                    ) : null}
                    {operates ? (
                      <IconButton
                        label={
                          rubric.archived
                            ? t("library.rubric.restore.label", { name: rubric.name })
                            : t("library.rubric.archive.label", { name: rubric.name })
                        }
                        icon={<Icon name={rubric.archived ? "retry" : "archive"} size={13} />}
                        variant="ghost"
                        size="sm"
                        className="plain-button task-row__action"
                        onClick={() => void toggleArchive("rubric", rubric)}
                        isDisabled={actionBusy === rubric.id}
                        tooltip={rubric.archived ? t("library.rubric.restore.tooltip") : t("library.rubric.archive.tooltip")}
                      />
                    ) : null}
                    {operates ? (
                      <IconButton
                        label={t("library.rubric.delete.label", { name: rubric.name })}
                        icon={<Icon name="trash" size={13} />}
                        variant="destructive"
                        size="sm"
                        className="plain-button task-row__action task-row__action--danger"
                        onClick={() => {
                          setDeleteError(null);
                          setDeleteTarget({ kind: "rubric", rubric });
                        }}
                        tooltip={t("library.rubric.delete.tooltip")}
                      />
                    ) : null}
                  </div>
                </li>
              ))}
            </ul>
          ) : (
            <EmptyState
              title={
                query
                  ? t("library.rubrics.empty.search")
                  : archived
                    ? t("library.rubrics.empty.archived")
                    : t("library.rubrics.empty.none")
              }
              body={
                query
                  ? t("library.rubrics.empty.searchBody")
                  : t("library.rubrics.empty.body")
              }
              action={
                query ? (
                  <Button
                    label={t("library.clearSearch")}
                    size="sm"
                    onClick={() => navigateWith({ q: undefined })}
                  />
                ) : (
                  (operates ? (
                    <Button
                      label={t("library.new.rubric")}
                      size="sm"
                      onClick={() => setDialog({ kind: "rubric", rubric: null })}
                    />
                  ) : null)
                )
              }
            />
          )}

          {!archived ? <LibraryChecks onChanged={rubricsApi.refresh} /> : null}
        </div>
      ) : null}

      {tab === "learnings" ? (
        <div
          id="panel-library-learnings"
          role="tabpanel"
          aria-labelledby="tab-library-learnings"
          className="library-panel"
        >
          {learningsApi.error && learningsApi.data ? (
            <div className="inline-banner inline-banner--error" role="status">
              <Icon name="warning" size={14} />
              <span className="error-sentence">
                {tRich("library.refreshFailed", { error: <ErrorText error={learningsApi.error} /> })}
              </span>
              <PlainButton label={t("common.retry")} className="link-button" onClick={learningsApi.refresh} />
            </div>
          ) : null}

          {learningsApi.loading && !learningsApi.data ? (
            <div className="panel">
              <SkeletonRows rows={3} height={88} />
            </div>
          ) : learningsApi.error && !learningsApi.data ? (
            <EmptyState
              title={t("library.learnings.unavailable")}
              body={errorMessage(learningsApi.error)}
              action={
                <Button label={t("common.tryAgain")} size="sm" onClick={learningsApi.refresh} />
              }
            />
          ) : (
            <LearningInbox
              learnings={learnings}
              onChanged={refreshAll}
              empty={
                <EmptyState
                  title={
                    query
                      ? t("library.learnings.empty.search")
                      : learningStatus === "proposed"
                        ? t("library.learnings.empty.proposed")
                        : learningStatus === "accepted"
                          ? t("library.learnings.empty.accepted")
                          : t("library.learnings.empty.dismissed")
                  }
                  body={
                    query
                      ? t("library.learnings.empty.searchBody")
                      : learningStatus === "proposed"
                        ? t("library.learnings.empty.proposedBody")
                        : t("library.learnings.empty.otherBody")
                  }
                  action={
                    query ? (
                      <Button
                        label={t("library.clearSearch")}
                        size="sm"
                        onClick={() => navigateWith({ q: undefined })}
                      />
                    ) : undefined
                  }
                />
              }
            />
          )}
        </div>
      ) : null}

      {/* Every tab names a panel; the inactive ones stay in the DOM, hidden
          and empty, so aria-controls always resolves. */}
      {TAB_ORDER.filter((key) => key !== tab).map((key) => (
        <div
          key={key}
          id={`panel-library-${key}`}
          role="tabpanel"
          aria-labelledby={`tab-library-${key}`}
          hidden
        />
      ))}

      <div className="list-footnote">
        <span>
          {tab === "skills"
            ? t("library.footnote.skills", { count: skills.length, archived: archived ? "yes" : "no" })
            : tab === "memories"
              ? t("library.footnote.memories", { count: memories.length, archived: archived ? "yes" : "no" })
              : tab === "rubrics"
                ? t("library.footnote.rubrics", { count: rubrics.length, archived: archived ? "yes" : "no" })
                : t("library.footnote.learnings", { count: learnings.length })}
        </span>
      </div>

      {dialog ? (
        dialog.kind === "skill" ? (
          <SkillDialog
            skill={dialog.skill}
            groups={groupNames}
            onClose={() => setDialog(null)}
            onSaved={(saved) => {
              setDialog(null);
              if (!saved.archived && archived) navigateWith({ archived: undefined });
              refreshAll();
            }}
          />
        ) : dialog.kind === "rubric" ? (
          <RubricDialog
            rubric={dialog.rubric}
            onClose={() => setDialog(null)}
            onSaved={(saved) => {
              setDialog(null);
              if (!saved.archived && archived) navigateWith({ archived: undefined });
              refreshAll();
            }}
          />
        ) : (
          <MemoryDialog
            memory={dialog.memory}
            agentName={allProfiles.find((profile) => profile.id === dialog.memory?.profile_id)?.name}
            onClose={() => setDialog(null)}
            onSaved={(saved) => {
              setDialog(null);
              if (!saved.archived && archived) navigateWith({ archived: undefined });
              refreshAll();
            }}
          />
        )
      ) : null}

      {importOpen ? (
        <ImportDialog
          open
          onClose={() => setImportOpen(false)}
          onImported={refreshAll}
        />
      ) : null}

      {packImportOpen ? (
        <PackImportDialog
          open
          onClose={() => setPackImportOpen(false)}
          onImported={refreshAll}
        />
      ) : null}

      {githubUrl !== null ? (
        <GitHubSkillsDialog
          open
          initialUrl={githubUrl}
          onClose={() => setGithubUrl(null)}
          onImported={refreshAll}
        />
      ) : null}

      <ConfirmDialog
        open={pullTarget !== null}
        title={pullTarget ? t("library.pull.title", { name: `${pullTarget.owner}/${pullTarget.repo}` }) : ""}
        description={
          pullTarget
            ? pullTarget.ref
              ? t("library.pull.descriptionRef", { ref: pullTarget.ref, count: pullTarget.skill_count })
              : t("library.pull.description", { count: pullTarget.skill_count })
            : undefined
        }
        confirmLabel={t("library.pull.confirm")}
        busyLabel={t("library.pull.busy")}
        busy={pullBusy}
        error={pullError}
        onConfirm={() => void runPull()}
        onClose={() => {
          if (!pullBusy) setPullTarget(null);
        }}
      >
        <p className="confirm-note">
          {t("library.pull.note")}
        </p>
      </ConfirmDialog>

      <ConfirmDialog
        open={deleteTarget !== null}
        title={
          deleteTarget?.kind === "skill"
            ? t("library.delete.titleSkill", { name: deleteTarget.skill.name })
            : deleteTarget?.kind === "rubric"
              ? t("library.delete.titleRubric", { name: deleteTarget.rubric.name })
              : t("library.delete.titleMemory")
        }
        description={t("library.delete.description")}
        confirmLabel={t("library.delete.confirm")}
        busyLabel={t("common.deleting")}
        tone="danger"
        busy={deleteBusy}
        error={deleteError}
        onConfirm={() => void confirmDelete()}
        onClose={() => {
          if (!deleteBusy) {
            setDeleteTarget(null);
            setDeleteError(null);
          }
        }}
      >
        <p className="confirm-note">
          {deleteTarget?.kind === "skill"
            ? t("library.delete.noteSkill")
            : deleteTarget?.kind === "rubric"
              ? t("library.delete.noteRubric")
              : t("library.delete.noteMemory")}
        </p>
      </ConfirmDialog>
    </section>
  );
}

/** Marks a skill loaded from GitHub and links to its folder at the pulled commit. */
function SkillSourceBadge({
  skill,
  source,
}: {
  skill: Skill;
  source: SkillSource | undefined;
}): ReactNode {
  if (!source) {
    return (
      <span className="builtin-badge" title={t("library.sourceBadge.title")}>
        {t("library.sourceBadge.label")}
      </span>
    );
  }
  const ref = source.commit_sha || source.ref || "HEAD";
  const folder = skill.source_path ? `/${skill.source_path}` : "";
  const href = `https://github.com/${source.owner}/${source.repo}/tree/${ref}${folder}`;
  return (
    <a
      className="builtin-badge"
      href={href}
      target="_blank"
      rel="noreferrer noopener"
      title={t("library.sourceBadge.titleRepo", { repo: `${source.owner}/${source.repo}`, folder })}
    >
      {t("library.sourceBadge.label")}
      <Icon name="external" size={11} />
    </a>
  );
}
