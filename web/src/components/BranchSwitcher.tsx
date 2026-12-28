import { PlainButton } from "../lib/astryx";
import {
  useCallback,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent,
  type ReactNode,
} from "react";
import {
  errorMessage,
  getProjectCheckout,
  switchProjectBranch,
  type CheckoutBranch,
  type Project,
  type ProjectCheckout,
  type ProjectGitStatus,
} from "../lib/api";
import { shortSha } from "../lib/branches";
import { formatDateTime, formatRelative, shortPath } from "../lib/format";
import { t } from "../i18n";
import { Link } from "../lib/router";
import { useServerEvents } from "../lib/serverEvents";
import { Icon } from "./Icon";
import { Skeleton } from "./Skeleton";
import { TextInput } from "../lib/astryx";
import { StatusPill } from "./StatusPill";
import { Button } from "@astryxdesign/core/Button";

type Load =
  | { status: "loading" }
  | { status: "ready"; checkout: ProjectCheckout }
  | { status: "error"; message: string };

/**
 * The file pane's branch bar: the branch the project's work tree has checked
 * out, and a panel to switch it. The panel reads the checkout fresh each time
 * it opens and offers the local branches only while no active task works in
 * that work tree; otherwise it names the tasks it is waiting for and follows
 * their status live. The server refuses a busy switch either way.
 */
export function BranchSwitcher({
  project,
  status,
  onSwitched,
  onOutdated,
}: {
  project: Project;
  /** The pane's git status, which carries the branch the bar shows. */
  status: ProjectGitStatus;
  onSwitched: (checkout: ProjectCheckout) => void;
  /** The fresh checkout disagrees with `status`: the pane should reload. */
  onOutdated: () => void;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const [load, setLoad] = useState<Load>({ status: "loading" });
  const [filter, setFilter] = useState("");
  const [active, setActive] = useState(0);
  const [switching, setSwitching] = useState<string | null>(null);
  const [failure, setFailure] = useState<string | null>(null);

  const ids = useId();
  const panelId = `${ids}-panel`;
  const listId = `${ids}-list`;
  const wrapRef = useRef<HTMLDivElement | null>(null);
  const buttonRef = useRef<HTMLButtonElement | null>(null);
  const panelRef = useRef<HTMLDivElement | null>(null);
  const inputRef = useRef<HTMLInputElement | null>(null);
  const alive = useRef(true);
  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);

  const statusRef = useRef(status);
  statusRef.current = status;
  const outdatedRef = useRef(onOutdated);
  outdatedRef.current = onOutdated;

  /** Reads the checkout; only the latest request may land. */
  const request = useRef(0);
  const fetchCheckout = useCallback(
    async (quiet: boolean) => {
      const ticket = ++request.current;
      if (!quiet) setLoad({ status: "loading" });
      try {
        const checkout = await getProjectCheckout(project.id);
        if (!alive.current || ticket !== request.current) return;
        setLoad({ status: "ready", checkout });
        // Start on the checked-out branch, so a stray Enter changes nothing.
        if (!quiet) setActive(Math.max(0, checkout.branches.findIndex((b) => b.name === checkout.branch)));
        const shown = statusRef.current;
        if (
          (checkout.branch ?? "") !== (shown.branch ?? "") ||
          (checkout.head ?? "") !== (shown.head ?? "")
        ) {
          outdatedRef.current();
        }
      } catch (error) {
        if (!alive.current || ticket !== request.current) return;
        if (!quiet) setLoad({ status: "error", message: errorMessage(error) });
      }
    },
    [project.id],
  );

  const close = useCallback((refocus: boolean) => {
    setOpen(false);
    if (refocus) buttonRef.current?.focus();
  }, []);

  const toggle = () => {
    if (open) {
      close(false);
      return;
    }
    setFilter("");
    setActive(0);
    setFailure(null);
    setOpen(true);
    void fetchCheckout(false);
  };

  // A task that settles, stops or starts changes whether the work tree may
  // switch, so the open panel follows task events.
  useServerEvents((event) => {
    if (!open) return;
    if (event.type.startsWith("task.") || event.type === "resync") void fetchCheckout(true);
  });

  // Click outside closes; Escape is handled on the panel so the pane's own
  // Escape (close the pane) does not fire as well.
  useEffect(() => {
    if (!open) return;
    const onPointer = (event: MouseEvent) => {
      if (wrapRef.current?.contains(event.target as Node)) return;
      setOpen(false);
    };
    document.addEventListener("mousedown", onPointer);
    return () => document.removeEventListener("mousedown", onPointer);
  }, [open]);

  const checkout = load.status === "ready" ? load.checkout : null;
  const busy = checkout?.busy ?? [];
  const blocked = busy.length > 0;

  const branches = useMemo(() => {
    const all = checkout?.branches ?? [];
    const needle = filter.trim().toLowerCase();
    return needle ? all.filter((b) => b.name.toLowerCase().includes(needle)) : all;
  }, [checkout, filter]);

  const current = checkout ? checkout.branch : status.branch;
  const selectable = (b: CheckoutBranch) => !b.checked_out_at && b.name !== current;

  // Land focus where the panel's work is once it has loaded: the filter when
  // the branches are offered, the panel itself otherwise.
  useEffect(() => {
    if (!open || load.status === "loading") return;
    if (load.status === "ready" && !blocked) inputRef.current?.focus();
    else panelRef.current?.focus();
  }, [open, load.status, blocked]);

  useEffect(() => {
    if (active >= branches.length) setActive(Math.max(0, branches.length - 1));
  }, [active, branches.length]);

  const choose = async (b: CheckoutBranch) => {
    if (switching) return;
    if (b.name === current) {
      close(true);
      return;
    }
    if (!selectable(b)) return;
    setSwitching(b.name);
    setFailure(null);
    try {
      const next = await switchProjectBranch(project.id, b.name);
      if (!alive.current) return;
      setLoad({ status: "ready", checkout: next });
      close(true);
      onSwitched(next);
    } catch (error) {
      if (!alive.current) return;
      setFailure(errorMessage(error));
      // The refusal may come from a task that started meanwhile.
      void fetchCheckout(true);
    } finally {
      if (alive.current) setSwitching(null);
    }
  };

  const step = (from: number, by: 1 | -1): number => {
    for (let i = from + by; i >= 0 && i < branches.length; i += by) {
      if (selectable(branches[i]) || branches[i].name === current) return i;
    }
    return from;
  };

  const onInputKeyDown = (event: KeyboardEvent<HTMLInputElement>) => {
    switch (event.key) {
      case "ArrowDown":
        setActive((i) => step(i, 1));
        break;
      case "ArrowUp":
        setActive((i) => step(i, -1));
        break;
      case "Enter": {
        const b = branches[active];
        if (b) void choose(b);
        break;
      }
      default:
        return;
    }
    event.preventDefault();
  };

  useEffect(() => {
    if (!open) return;
    document.getElementById(`${listId}-${active}`)?.scrollIntoView({ block: "nearest" });
  }, [open, active, listId]);

  const label = status.branch
    ? status.branch
    : status.detached
      ? t("branchSwitcher.detachedAt", { sha: shortSha(status.head) })
      : t("branchSwitcher.noBranch");

  return (
    <div className="files-branch" ref={wrapRef}>
      <PlainButton
        ref={buttonRef}
        className="files-branch__button"
        aria-haspopup="dialog"
        aria-expanded={open}
        aria-controls={open ? panelId : undefined}
        aria-label={t("branchSwitcher.button.aria", { branch: label })}
        tooltip={
          status.branch
            ? t("branchSwitcher.button.tooltipOn", { branch: status.branch })
            : t("branchSwitcher.button.tooltip")
        }
        onClick={toggle}
      >
        <Icon name="branch" size={14} className="files-branch__icon" />
        <span className="files-branch__name mono" data-detached={status.detached || undefined}>
          {label}
        </span>
        <Icon name={open ? "chevron-up" : "chevron-down"} size={13} className="files-branch__chevron" />
      </PlainButton>

      {open ? (
        <div
          ref={panelRef}
          id={panelId}
          className="files-branch__panel"
          role="dialog"
          aria-label={t("branchSwitcher.panel.aria")}
          tabIndex={-1}
          onKeyDown={(event) => {
            if (event.key === "Escape") {
              event.preventDefault();
              event.stopPropagation();
              close(true);
            }
          }}
        >
          {load.status === "loading" ? (
            <div className="files-branch__loading" aria-label={t("branchSwitcher.loading")}>
              <Skeleton width="70%" height={13} />
              <Skeleton width="52%" height={13} />
              <Skeleton width="64%" height={13} />
            </div>
          ) : null}

          {load.status === "error" ? (
            <div className="files-branch__state" role="alert">
              <p>{load.message}</p>
              <Button label={t("common.tryAgain")} size="sm" onClick={() => void fetchCheckout(false)} />
            </div>
          ) : null}

          {checkout && blocked ? (
            <div className="files-branch__busy">
              <p className="files-branch__busy-lead">
                <Icon name="clock" size={14} />
                <span>
                  {t("branchSwitcher.busy", { count: busy.length })}
                </span>
              </p>
              <ul className="files-branch__tasks">
                {busy.map((task) => (
                  <li key={task.id}>
                    <Link
                      to={`/tasks/${encodeURIComponent(task.id)}`}
                      className="files-branch__task"
                      onClick={() => close(false)}
                    >
                      <span className="files-branch__task-title">{task.title || task.id}</span>
                      <StatusPill status={task.status} />
                    </Link>
                  </li>
                ))}
              </ul>
            </div>
          ) : null}

          {checkout && !blocked ? (
            <>
              <TextInput
                ref={inputRef}
                label={t("branchSwitcher.filter")}
                isLabelHidden
                size="sm"
                containerClassName="files-branch__filter"
                startIcon={<Icon name="search" size={13} />}
                role="combobox"
                aria-expanded="true"
                aria-controls={listId}
                aria-autocomplete="list"
                aria-activedescendant={branches[active] ? `${listId}-${active}` : undefined}
                placeholder={t("branchSwitcher.filter")}
                hasSpellCheck={false}
                autoComplete="off"
                value={filter}
                isDisabled={switching !== null}
                onChange={(value) => {
                  setFilter(value);
                  setActive(0);
                }}
                onKeyDown={onInputKeyDown}
              />

              {failure ? (
                <p className="files-branch__failure" role="alert">
                  <Icon name="warning" size={14} />
                  <span>{failure}</span>
                </p>
              ) : null}

              <ul id={listId} className="files-branch__list" role="listbox" aria-label={t("branchSwitcher.list.aria")}>
                {branches.map((b, index) => {
                  const isCurrent = b.name === current;
                  const disabled = !isCurrent && !selectable(b);
                  return (
                    <li
                      key={b.name}
                      id={`${listId}-${index}`}
                      role="option"
                      aria-selected={isCurrent}
                      aria-disabled={disabled || undefined}
                      aria-busy={switching === b.name || undefined}
                      className="files-branch__option"
                      data-active={index === active || undefined}
                      data-current={isCurrent || undefined}
                      title={
                        b.checked_out_at
                          ? t("branchSwitcher.option.checkedOutTitle", { branch: b.name, path: b.checked_out_at })
                          : b.name
                      }
                      onMouseDown={(event) => event.preventDefault()}
                      onMouseEnter={() => {
                        if (!disabled) setActive(index);
                      }}
                      onClick={() => void choose(b)}
                    >
                      <span className="files-branch__mark" aria-hidden="true">
                        {isCurrent ? <Icon name="check" size={13} /> : null}
                      </span>
                      <span className="files-branch__text">
                        <span className="files-branch__option-name mono">{b.name}</span>
                        <span className="files-branch__meta">
                          {b.checked_out_at ? (
                            <>{t("branchSwitcher.option.inWorktree", { path: shortPath(b.checked_out_at) })}</>
                          ) : (
                            <>
                              {b.subject || shortSha(b.head)}
                              {b.committed_at ? (
                                <>
                                  {" · "}
                                  <time dateTime={b.committed_at} title={formatDateTime(b.committed_at)}>
                                    {formatRelative(b.committed_at)}
                                  </time>
                                </>
                              ) : null}
                            </>
                          )}
                        </span>
                      </span>
                      {switching === b.name ? <span className="files-branch__spinner" aria-hidden="true" /> : null}
                    </li>
                  );
                })}
                {branches.length === 0 ? (
                  <li className="files-branch__empty" role="presentation">
                    {filter.trim() ? t("branchSwitcher.empty.noMatch") : t("branchSwitcher.empty.none")}
                  </li>
                ) : null}
              </ul>

              {checkout.truncated ? (
                <p className="files-branch__note">
                  {t("branchSwitcher.truncated", { count: checkout.branches.length })}
                </p>
              ) : null}
              {checkout.dirty ? (
                <p className="files-branch__note">
                  {t("branchSwitcher.dirty")}
                </p>
              ) : null}
            </>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}
