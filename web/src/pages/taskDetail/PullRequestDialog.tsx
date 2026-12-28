import { useEffect, useRef, useState, type FormEvent, type ReactNode } from "react";
import {
  ApiError,
  errorMessage,
  openPullRequest,
  type PullRequestTarget,
  type RequestProvider,
  type Task,
  type TaskBranch,
} from "../../lib/api";
import { toast } from "../../hooks/useToasts";
import {
  DEFAULT_REQUEST_PROVIDERS,
  connectionHint,
  requestDestination,
  usesForgeAPI,
  requestCLI,
  requestCommand,
  saveRequestProvider,
} from "../../lib/requestProvider";
import { t } from "../../i18n";
import { Dialog } from "../../components/Dialog";
import { ErrorText } from "../../components/ErrorText";
import { VStack } from "@astryxdesign/core/VStack";
import { Button } from "@astryxdesign/core/Button";
import { TextInput } from "../../lib/astryx";
import { TextArea } from "@astryxdesign/core/TextArea";
import { RadioList, RadioListItem } from "@astryxdesign/core/RadioList";

/** The Open PR / Open MR dialog's own state. */
export function usePullRequestDialog() {
  const [open, setOpen] = useState(false);
  const [title, setTitle] = useState("");
  const [body, setBody] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // Outlives the dialog: what holds the sign-in up is fixed elsewhere, so the
  // task's card keeps saying it until the next try.
  const [signInProblem, setSignInProblem] = useState<string | null>(null);
  const errorRef = useRef<HTMLDivElement | null>(null);
  const [provider, setProvider] = useState<RequestProvider>("github");

  // The request dialog's body scrolls and the refusal sits below the
  // description; bring it into view or the click seems to do nothing.
  useEffect(() => {
    if (error) errorRef.current?.scrollIntoView({ block: "nearest" });
  }, [error]);

  /** Opens the dialog with the task's title and brief, on a provider. */
  const show = (next: { title: string; body: string; provider: RequestProvider }) => {
    setTitle(next.title);
    setBody(next.body);
    setError(null);
    setProvider(next.provider);
    setOpen(true);
  };

  return {
    open,
    setOpen,
    title,
    setTitle,
    body,
    setBody,
    busy,
    setBusy,
    error,
    setError,
    signInProblem,
    setSignInProblem,
    errorRef,
    provider,
    setProvider,
    show,
  };
}

export type PullRequestDialogState = ReturnType<typeof usePullRequestDialog>;

/** Pushes the task's branch and opens (or updates) a pull or merge request. */
export function PullRequestDialog({
  pr,
  id,
  task,
  target,
  runBranch,
  prURL,
  prURLProvider,
  taskBranch,
  onOpened,
}: {
  pr: PullRequestDialogState;
  id: string;
  task: Task;
  target: PullRequestTarget | null;
  runBranch: string | undefined;
  prURL: string | undefined;
  prURLProvider: RequestProvider | undefined;
  taskBranch: TaskBranch | null;
  onOpened: () => void;
}): ReactNode {
  const {
    open: prOpen,
    setOpen: setPrOpen,
    title: prTitle,
    setTitle: setPrTitle,
    body: prBody,
    setBody: setPrBody,
    busy: prBusy,
    setBusy: setPrBusy,
    error: prError,
    setError: setPrError,
    errorRef: prErrorRef,
    provider: prProvider,
    setProvider: setPrProvider,
  } = pr;
  const prTarget = target;
  const dialogInfo = prTarget?.providers.find((item) => item.provider === prProvider);
  const apiProvider = usesForgeAPI(prProvider);
  const expected = requestDestination(prTarget);
  const needsConnection = apiProvider && !dialogInfo?.installed;
  const dialogUpdates = Boolean(prURL) && prURLProvider === prProvider;

  const submitPR = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (prBusy || needsConnection || !expected) return;
    if (!prTitle.trim()) {
      setPrError(t("taskDetail.pr.titleRequired", { provider: prProvider }));
      return;
    }
    setPrBusy(true);
    setPrError(null);
    pr.setSignInProblem(null);
    try {
      const result = await openPullRequest(id, {
        title: prTitle.trim(),
        body: prBody,
        provider: prProvider,
        expected,
      });
      saveRequestProvider(task.repo_path, prProvider);
      const provider = result.provider ?? prProvider;
      toast.success(
        result.existing
          ? t("taskDetail.pr.toastExisting", { provider, branch: result.branch })
          : t("taskDetail.pr.toastOpened", { provider, branch: result.branch }),
      );
      setPrOpen(false);
      onOpened();
    } catch (actionError) {
      const words = errorMessage(actionError);
      setPrError(words);
      if (actionError instanceof ApiError && actionError.code === "sign_in_no_answer") pr.setSignInProblem(words);
    } finally {
      setPrBusy(false);
    }
  };

  return (
    <Dialog
      open={prOpen}
      onClose={() => {
        if (!prBusy) setPrOpen(false);
      }}
      title={
        dialogUpdates
          ? t("taskDetail.pr.titleUpdate", { provider: prProvider })
          : t("taskDetail.pr.titleOpen", { provider: prProvider })
      }
      description={apiProvider ? t("requestProvider.apiDescription") : t("taskDetail.pr.description", { command: requestCommand(prProvider) })}
      width={560}
      footer={
        <>
          <Button
            label={t("common.cancel")}
            variant="ghost"
            isDisabled={prBusy}
            onClick={() => setPrOpen(false)}
          />
          <Button
            label={
              prBusy
                ? t("taskDetail.pr.pushing")
                : dialogUpdates
                  ? t("taskDetail.pr.pushUpdate")
                  : t("taskDetail.pr.pushOpen", { provider: prProvider })
            }
            variant="primary"
            type="submit"
            form="task-pr-form"
            isDisabled={prBusy || needsConnection || !expected}
          />
        </>
      }
    >
      <form id="task-pr-form" onSubmit={submitPR}>
        <VStack gap={4}>
          <RadioList
            label={t("taskDetail.pr.openOn")}
            orientation="horizontal"
            size="sm"
            controlClassName="provider-options"
            value={prProvider}
            isDisabled={prBusy}
            onChange={(value) => {
              setPrProvider(value as RequestProvider);
              setPrError(null);
            }}
          >
            {(prTarget?.providers ?? DEFAULT_REQUEST_PROVIDERS).map((item) => {
              const hints: string[] = [];
              if (prTarget?.detected === item.provider) {
                hints.push(
                  t("taskDetail.pr.detectedFrom", {
                    remote: prTarget.remote ?? t("taskDetail.pr.theRemote"),
                  }),
                );
              }
              if (usesForgeAPI(item.provider)) {
                hints.push(item.installed ? t("requestProvider.connected") : t("requestProvider.needsConnection"));
              } else if (prTarget && !item.installed) {
                hints.push(t("taskDetail.pr.notInstalled", { cli: item.cli }));
              }
              return (
                <RadioListItem
                  key={item.provider}
                  value={item.provider}
                  align="first-line"
                  label={
                    <>
                      {item.label} {item.cli ? <span className="provider-option__cli mono">{item.cli}</span> : null}
                    </>
                  }
                  aria-label={item.label}
                  description={
                    hints.length
                      ? hints.join(" · ")
                      : t("taskDetail.pr.providerNoun", { provider: item.provider })
                  }
                />
              );
            })}
          </RadioList>
          <dl className="confirm-facts">
            <div>
              <dt>{t("taskDetail.field.branch")}</dt>
              <dd className="mono">{runBranch ?? "—"}</dd>
            </div>
            <div>
              <dt>{t("taskDetail.field.into")}</dt>
              <dd className="mono">{task.run?.base_branch || t("taskDetail.pr.repositoryDefault")}</dd>
            </div>
            {prTarget?.remote ? (
              <div>
                <dt>{t("taskDetail.pr.remote")}</dt>
                <dd className="mono">
                  {prTarget.remote}
                  {prTarget.remote_url ? ` · ${prTarget.remote_url}` : ""}
                </dd>
              </div>
            ) : null}
            {prTarget?.push_url && prTarget.push_url !== prTarget.remote_url ? (
              <div>
                <dt>{t("requestProvider.push")}</dt>
                <dd className="mono">{prTarget.push_url}</dd>
              </div>
            ) : null}
            {prTarget?.target_url && prTarget.target_url !== prTarget.remote_url ? (
              <div>
                <dt>{t("requestProvider.target")}</dt>
                <dd className="mono">{prTarget.target_remote} · {prTarget.target_url}</dd>
              </div>
            ) : null}
            {prURL ? (
              <div>
                <dt>{t("taskDetail.pr.openRequest", { provider: prURLProvider ?? "" })}</dt>
                <dd className="mono">{prURL}</dd>
              </div>
            ) : null}
          </dl>
          {!expected ? (
            <p className="confirm-note provider-warning">{prTarget?.remote_error || t("requestProvider.previewUnavailable")}</p>
          ) : null}
          {taskBranch?.branch.checkout?.dirty ? (
            <p className="confirm-note provider-warning">{t("taskDetail.pr.dirty")}</p>
          ) : null}
          <TextInput
            label={t("common.field.title")}
            isRequired
            hasAutoFocus
            value={prTitle}
            onChange={(value) => {
              setPrTitle(value);
              setPrError(null);
            }}
            maxLength={256}
          />
          <TextArea
            label={t("common.field.description")}
            description={t("taskDetail.pr.markdown")}
            controlClassName="prompt-input"
            value={prBody}
            onChange={(value) => setPrBody(value)}
            rows={8}
          />
          <p className={needsConnection ? "confirm-note provider-warning" : "confirm-note"}>
            {apiProvider
              ? needsConnection ? connectionHint(prProvider) : t("requestProvider.apiNote")
              : t("taskDetail.pr.note", { provider: prProvider, cli: dialogInfo?.cli ?? requestCLI(prProvider) })}
          </p>
          {prError ? (
            <div ref={prErrorRef} className="form-error-banner" role="alert">
              <ErrorText message={prError} />
            </div>
          ) : null}
        </VStack>
      </form>
    </Dialog>
  );
}
