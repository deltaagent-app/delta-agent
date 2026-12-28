import { useState, type FormEvent, type ReactNode } from "react";
import {
  createFollowup,
  createTask,
  errorMessage,
  type ArtifactRef,
  type Task,
} from "../../lib/api";
import { toast } from "../../hooks/useToasts";
import { useImageAttachments } from "../../hooks/useImageAttachments";
import { clearReviewComments } from "../../lib/review";
import { useNavigate } from "../../lib/router";
import { t } from "../../i18n";
import { ArtifactPicker, ArtifactRefChips } from "../../components/ArtifactPicker";
import {
  ImageAttachButton,
  PendingImageStrip,
  pasteImages,
  useImageDrop,
} from "../../components/ImageAttachments";
import { Dialog } from "../../components/Dialog";
import { ErrorText } from "../../components/ErrorText";
import { VStack } from "@astryxdesign/core/VStack";
import { Button } from "@astryxdesign/core/Button";
import { TextInput } from "../../lib/astryx";
import { TextArea } from "@astryxdesign/core/TextArea";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";

/** The follow-up dialog's own state, its images included. */
export function useFollowupDialog(projectId: string | undefined) {
  const [open, setOpen] = useState(false);
  const [prompt, setPrompt] = useState("");
  const [title, setTitle] = useState("");
  const [wait, setWait] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [refs, setRefs] = useState<ArtifactRef[]>([]);
  const [fromReview, setFromReview] = useState(false);
  const images = useImageAttachments(projectId);
  const drop = useImageDrop(images, open && !busy);
  return {
    open,
    setOpen,
    prompt,
    setPrompt,
    title,
    setTitle,
    wait,
    setWait,
    busy,
    setBusy,
    error,
    setError,
    refs,
    setRefs,
    fromReview,
    setFromReview,
    images,
    drop,
  };
}

export type FollowupDialogState = ReturnType<typeof useFollowupDialog>;

/** The title a follow-up that addresses a review starts with. */
export function reviewFollowupTitle(taskTitle: string): string {
  return t("taskDetail.followup.reviewTitle", { title: taskTitle }).slice(0, 140);
}

/** A child task that inherits this one's setup, optionally waiting for it. */
export function FollowupDialog({
  followup,
  id,
  task,
}: {
  followup: FollowupDialogState;
  id: string;
  task: Task;
}): ReactNode {
  const navigate = useNavigate();
  const {
    open: followupOpen,
    setOpen: setFollowupOpen,
    prompt: followupPrompt,
    setPrompt: setFollowupPrompt,
    title: followupTitle,
    setTitle: setFollowupTitle,
    wait: followupWait,
    setWait: setFollowupWait,
    busy: followupBusy,
    setBusy: setFollowupBusy,
    error: followupError,
    setError: setFollowupError,
    refs: followupRefs,
    setRefs: setFollowupRefs,
    fromReview: followupFromReview,
    images: followupImages,
    drop: followupDrop,
  } = followup;

  const submitFollowup = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (followupBusy) return;
    const prompt = followupPrompt.trim();
    if (!prompt) {
      setFollowupError(t("taskDetail.followup.promptRequired"));
      return;
    }
    if (followupImages.uploading) {
      setFollowupError(t("taskDetail.followup.imagesUploading"));
      return;
    }
    if (followupImages.failed) {
      setFollowupError(t("taskDetail.followup.imageFailed"));
      return;
    }
    const imageIds = followupImages.ids;
    setFollowupBusy(true);
    setFollowupError(null);
    const artifactIds = followupRefs.map((ref) => ref.id);
    try {
      const child = followupWait
        ? await createFollowup(id, {
            prompt,
            title: followupTitle.trim() || undefined,
            depends_on: id,
            artifact_ids: artifactIds.length ? artifactIds : undefined,
            image_ids: imageIds.length ? imageIds : undefined,
          })
        : await createTask({
            prompt,
            title: followupTitle.trim() || undefined,
            artifact_ids: artifactIds.length ? artifactIds : undefined,
            image_ids: imageIds.length ? imageIds : undefined,
            repo_path: task.repo_path,
            agent_kind: task.agent_kind,
            // "" is sent on purpose: the parent ran the agent's default, and
            // an absent field would inherit its kept settings' model instead.
            agent_model: task.agent_model ?? "",
            agent_effort: task.agent_effort ?? "",
            autostart: true,
            worktree: task.worktree,
            parent_id: id,
          });
      toast.success(
        followupWait
          ? t("taskDetail.followup.createdWaiting")
          : t("taskDetail.followup.createdNow"),
      );
      setFollowupOpen(false);
      followupImages.clear();
      // The review went into the child's brief; the comments are spent.
      if (followupFromReview) clearReviewComments(id);
      navigate(`/tasks/${encodeURIComponent(child.id)}`);
    } catch (actionError) {
      setFollowupError(errorMessage(actionError));
    } finally {
      setFollowupBusy(false);
    }
  };

  return (
    <Dialog
      open={followupOpen}
      onClose={() => {
        if (!followupBusy) setFollowupOpen(false);
      }}
      title={t("taskDetail.followup.title")}
      description={t("taskDetail.followup.description")}
      width={560}
      footer={
        <>
          <Button
            label={t("common.cancel")}
            variant="ghost"
            isDisabled={followupBusy}
            onClick={() => setFollowupOpen(false)}
          />
          <Button
            label={followupBusy ? t("common.creating") : t("taskDetail.followup.title")}
            variant="primary"
            type="submit"
            form="task-followup-form"
            isDisabled={followupBusy || followupImages.uploading}
          />
        </>
      }
    >
      <form
        id="task-followup-form"
        className="followup-form"
        onSubmit={submitFollowup}
        data-dragging={followupDrop.dragging ? "true" : undefined}
        {...followupDrop.dropProps}
      >
        <VStack gap={4}>
          <TextArea
            label={t("taskDetail.followup.prompt")}
            isRequired
            hasAutoFocus
            controlClassName="prompt-input"
            value={followupPrompt}
            onChange={(value) => {
              setFollowupPrompt(value);
              setFollowupError(null);
            }}
            onPaste={(event) => {
              if (!followupBusy) pasteImages(event, followupImages);
            }}
            placeholder={t("taskDetail.followup.promptPlaceholder")}
            rows={5}
          />
          <PendingImageStrip attachments={followupImages} />
          <div className="form-field artifact-refs-field">
            <ArtifactRefChips
              refs={followupRefs}
              onRemove={(refId) =>
                setFollowupRefs((current) => current.filter((ref) => ref.id !== refId))
              }
            />
            <ArtifactPicker
              selectedIds={followupRefs.map((ref) => ref.id)}
              onPick={(ref) => setFollowupRefs((current) => [...current, ref])}
              projectId={task.project_id}
              disabled={followupBusy}
            />
            <ImageAttachButton attachments={followupImages} disabled={followupBusy} />
          </div>
          <TextInput
            label={t("common.field.title")}
            isOptional
            value={followupTitle}
            onChange={(value) => setFollowupTitle(value)}
            placeholder={t("taskDetail.followup.titlePlaceholder")}
            maxLength={140}
          />
          <CheckboxInput
            size="sm"
            label={t("taskDetail.followup.wait")}
            description={followupWait
                  ? t("taskDetail.followup.waitOn")
                  : t("taskDetail.followup.waitOff")}
            value={followupWait}
            onChange={(checked) => setFollowupWait(checked)}
            className="checkbox-row"
          />
          {followupError ? (
            <div className="form-error-banner" role="alert">
              <ErrorText message={followupError} />
            </div>
          ) : null}
        </VStack>
      </form>
    </Dialog>
  );
}
