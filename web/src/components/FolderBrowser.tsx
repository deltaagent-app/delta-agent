import { useCallback, useEffect, useMemo, useState, type ReactNode } from "react";
import { errorMessage, listFolders, type FsListing } from "../lib/api";
import { Dialog } from "./Dialog";
import { Icon } from "./Icon";
import { t } from "../i18n";
import { Skeleton } from "./Skeleton";
import { Button } from "@astryxdesign/core/Button";
import { IconButton } from "@astryxdesign/core/IconButton";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { PlainButton, TextInput } from "../lib/astryx";
import { VStack } from "@astryxdesign/core/VStack";
import { ErrorText } from "./ErrorText";

/**
 * Working-directory picker. It lists real folders on the machine, one level at
 * a time: the operator can walk down, jump up, go home, or type a path. Only
 * directories are shown, because a project is a folder.
 *
 * It is its own dialog, shown in place of the project form while open (the
 * caller hides the form), so the picker reads as a step of that form rather
 * than a second modal over it. Back returns to the form.
 *
 * With a runner id it lists the folders of that connected remote runner
 * instead; the caller names the runner in the description.
 */
export function FolderBrowser({
  open,
  title,
  description,
  initialPath,
  runnerId,
  onCancel,
  onChoose,
}: {
  open: boolean;
  title: string;
  description?: string;
  /** Start here when set; the picker falls back to home. */
  initialPath?: string;
  /** List the folders of this connected runner instead of this server's. */
  runnerId?: string;
  onCancel: () => void;
  onChoose: (path: string) => void;
}): ReactNode {
  const [listing, setListing] = useState<FsListing | null>(null);
  const [typed, setTyped] = useState(initialPath ?? "");
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [showHidden, setShowHidden] = useState(false);

  /** Lists one folder; false when it could not be read. */
  const go = useCallback(async (target?: string): Promise<boolean> => {
    setLoading(true);
    setError(null);
    try {
      const next = await listFolders(target || undefined, undefined, runnerId || undefined);
      setListing(next);
      setTyped(next.path);
      return true;
    } catch (err) {
      setError(errorMessage(err));
      return false;
    } finally {
      setLoading(false);
    }
  }, [runnerId]);

  useEffect(() => {
    setListing(null);
    setTyped(initialPath ?? "");
    setShowHidden(false);
    const start = initialPath && initialPath.trim() ? initialPath : undefined;
    void go(start).then((ok) => {
      // A starting folder that is not on a runner (or no longer here) falls
      // back to home, so the picker never opens on an error alone.
      if (!ok && start && runnerId) void go(undefined);
    });
  }, [initialPath, go, runnerId]);

  const entries = useMemo(() => {
    if (!listing) return [];
    return showHidden
      ? listing.entries
      : listing.entries.filter((entry) => !entry.hidden);
  }, [listing, showHidden]);

  const crumbs = useMemo(() => {
    if (!listing) return [];
    const parts = listing.path.split("/").filter(Boolean);
    const out: { label: string; path: string }[] = [{ label: "/", path: "/" }];
    let acc = "";
    for (const part of parts) {
      acc += `/${part}`;
      out.push({ label: part, path: acc });
    }
    return out;
  }, [listing]);

  return (
    <Dialog
      open={open}
      onClose={onCancel}
      title={title}
      description={description}
      width={720}
      className="folder-browser"
      footerNote={
        <span className="folder-browser__status">
          <CheckboxInput
            size="sm"
            label={t("folderBrowser.showHidden")}
            className="folder-browser__toggle"
            value={showHidden}
            onChange={(checked) => setShowHidden(checked)}
          />
          <span className="folder-browser__current mono" title={listing?.path}>
            {listing?.path ?? "…"}
          </span>
        </span>
      }
      footer={
        <>
          <Button label={t("common.back")} onClick={onCancel} />
          <Button
            label={t("folderBrowser.useThis")}
            variant="primary"
            isDisabled={!listing}
            onClick={() => listing && onChoose(listing.path)}
          />
        </>
      }
    >
      <VStack gap={2}>
        <div className="folder-browser__bar">
          <IconButton
            label={t("folderBrowser.up")}
            icon={<Icon name="arrow-left" size={16} />}
            variant="ghost"
            tooltip={t("folderBrowser.up")}
            onClick={() => listing?.parent && void go(listing.parent)}
            isDisabled={!listing?.parent || loading}
          />
          <Button
            label={t("folderBrowser.home")}
            variant="ghost"
            isDisabled={loading}
            onClick={() => listing?.home && void go(listing.home)}
          />
          <form
            className="folder-browser__path"
            onSubmit={(event) => {
              event.preventDefault();
              void go(typed.trim());
            }}
          >
            <TextInput
              label={t("folderBrowser.path")}
              isLabelHidden
              containerClassName="folder-browser__path-field"
              controlClassName="input--mono"
              value={typed}
              onChange={(value) => setTyped(value)}
              hasSpellCheck={false}
              placeholder="/home/you/dev/repo"
            />
            <Button label={t("folderBrowser.go")} type="submit" isDisabled={loading || !typed.trim()} />
          </form>
        </div>

        <nav className="folder-browser__crumbs" aria-label={t("folderBrowser.breadcrumb")}>
          {crumbs.map((crumb, index) => (
            <span key={crumb.path} className="folder-browser__crumb">
              {index > 1 ? <span aria-hidden="true">/</span> : null}
              <PlainButton
                label={crumb.label}
                className="folder-browser__crumb-button"
                onClick={() => void go(crumb.path)}
                isDisabled={loading}
              />
            </span>
          ))}
          {listing?.git ? <span className="folder-browser__git">{t("folderBrowser.git")}</span> : null}
        </nav>

        <div className="folder-browser__list" role="listbox" aria-label={t("folderBrowser.folders")}>
          {loading ? (
            <div className="folder-browser__loading">
              <Skeleton width="60%" height={14} />
              <Skeleton width="45%" height={14} />
              <Skeleton width="70%" height={14} />
            </div>
          ) : null}

          {!loading && error ? (
            <p className="folder-browser__error"><ErrorText message={error} /></p>
          ) : null}

          {!loading && !error && entries.length === 0 ? (
            <p className="folder-browser__empty">{t("folderBrowser.empty")}</p>
          ) : null}

          {!loading && !error
            ? entries.map((entry) => (
                <div key={entry.path} className="folder-browser__row">
                  <PlainButton
                    className="folder-browser__open"
                    onDoubleClick={() => void go(entry.path)}
                    onClick={() => void go(entry.path)}
                    tooltip={entry.path}
                  >
                    <Icon name="folder" size={16} />
                    <span className="folder-browser__name">{entry.name}</span>
                  </PlainButton>
                  <Button
                    label={t("folderBrowser.choose")}
                    variant="ghost"
                    size="sm"
                    className="folder-browser__pick"
                    onClick={() => onChoose(entry.path)}
                  />
                </div>
              ))
            : null}
        </div>
      </VStack>
    </Dialog>
  );
}
