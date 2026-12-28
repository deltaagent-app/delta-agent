import { useEffect, useRef, useState, type FormEvent, type ReactNode } from "react";
import {
  artifactRawUrl,
  createArtifact,
  errorMessage,
  updateArtifact,
  uploadImage,
  type Artifact,
  type ArtifactType,
} from "../lib/api";
import { artifactTemplate, artifactTypes, formatBytes } from "../lib/artifacts";
import { ACCEPTED_IMAGE_TYPES, MAX_IMAGE_BYTES } from "../lib/images";
import { t } from "../i18n";
import { toast } from "../hooks/useToasts";
import { Dialog } from "./Dialog";
import { Icon } from "./Icon";
import { Button } from "@astryxdesign/core/Button";
import { TextInput } from "../lib/astryx";
import { Selector } from "@astryxdesign/core/Selector";
import { TextArea } from "@astryxdesign/core/TextArea";
import { VStack } from "@astryxdesign/core/VStack";
import { ErrorText } from "./ErrorText";

export function ArtifactDialog({
  artifact,
  initialType = "html",
  onClose,
  onSaved,
}: {
  artifact?: Artifact | null;
  initialType?: ArtifactType;
  onClose: () => void;
  onSaved: (artifact: Artifact) => void;
}): ReactNode {
  const editing = Boolean(artifact);
  const [title, setTitle] = useState(artifact?.title ?? "");
  const [description, setDescription] = useState(artifact?.description ?? "");
  const [type, setType] = useState<ArtifactType>(artifact?.type ?? initialType);
  const [html, setHTML] = useState(artifact?.html ?? "");
  const [file, setFile] = useState<File | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const image = type === "image";
  // An edit stays on its side of the line between an image and a document:
  // the body cannot be converted in place.
  const allTypes = artifactTypes();
  const typeOptions = artifact
    ? allTypes.filter((item) => (item.value === "image") === (artifact.type === "image"))
    : allTypes;

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy) return;
    if (!title.trim()) {
      setError(t("artifactDialog.error.title"));
      return;
    }
    if (image && !artifact && !file) {
      setError(t("artifactDialog.error.image"));
      return;
    }
    setBusy(true);
    setError(null);
    try {
      let saved: Artifact;
      if (image) {
        // The picture goes up first; the artifact copies its bytes by id.
        const upload = file ? await uploadImage(file) : null;
        const fields = {
          title: title.trim(),
          description: description.trim(),
          type,
          ...(upload ? { image_id: upload.id } : {}),
        };
        saved = artifact ? await updateArtifact(artifact.id, fields) : await createArtifact(fields);
      } else {
        saved = artifact
          ? await updateArtifact(artifact.id, {
              title: title.trim(),
              description: description.trim(),
              type,
              html,
            })
          : await createArtifact({
              title: title.trim(),
              description: description.trim(),
              type,
              html: artifactTemplate(type, title.trim()),
            });
      }
      toast.success(
        editing
          ? t("artifactDialog.toast.saved", { title: saved.title })
          : t("artifactDialog.toast.created", { title: saved.title }),
      );
      onSaved(saved);
    } catch (saveError) {
      setError(errorMessage(saveError));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog
      open
      onClose={() => {
        if (!busy) onClose();
      }}
      title={
        artifact
          ? t("artifactDialog.title.edit", { title: artifact.title })
          : t("artifactDialog.title.new")
      }
      description={
        artifact
          ? image
            ? t("artifactDialog.description.editImage")
            : t("artifactDialog.description.editHtml")
          : image
            ? t("artifactDialog.description.newImage")
            : t("artifactDialog.description.newHtml")
      }
      width={artifact && !image ? 980 : 620}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button
            label={
              busy
                ? t("common.saving")
                : artifact
                  ? t("artifactDialog.action.save")
                  : t("artifactDialog.action.create")
            }
            variant="primary"
            type="submit"
            form="artifact-form"
            isDisabled={busy}
          />
        </>
      }
    >
      <form id="artifact-form" onSubmit={submit} noValidate>
        <VStack gap={5}>
          <TextInput
            label={t("common.field.title")}
            isRequired
            hasAutoFocus
            value={title}
            onChange={(value) => {
              setTitle(value);
              setError(null);
            }}
            placeholder={
              image ? t("artifactDialog.title.placeholderImage") : t("artifactDialog.title.placeholder")
            }
            maxLength={200}
            autoComplete="off"
          />

          <div className="form-grid">
            <Selector
              label={t("artifactDialog.type.label")}
              value={type}
              onChange={(value) => {
                setType(value as ArtifactType);
                setError(null);
              }}
              isDisabled={typeOptions.length < 2}
              options={typeOptions.map((item) => ({ value: item.value, label: t("artifactDialog.type.option", { label: item.label, description: item.description }) }))}
            />

            <TextInput
              label={t("common.field.description")}
              isOptional
              value={description}
              onChange={(value) => setDescription(value)}
              placeholder={
                image
                  ? t("artifactDialog.description.placeholderImage")
                  : t("artifactDialog.description.placeholder")
              }
              maxLength={1000}
            />
          </div>

          {image ? (
            <ImageField
              file={file}
              current={artifact ?? null}
              onChange={(next, problem) => {
                setFile(next);
                setError(problem);
                if (next && !title.trim()) setTitle(titleFromFileName(next.name));
              }}
            />
          ) : artifact ? (
            <TextArea
              label={t("artifactDialog.source.label")}
              description={t("artifactDialog.source.description")}
              isRequired
              controlClassName="input--mono artifact-source-input"
              value={html}
              onChange={(value) => setHTML(value)}
              hasSpellCheck={false}
              rows={20}
            />
          ) : (
            <div className="callout" role="note">
              <Icon name="artifacts" size={15} />
              <div className="callout__body">
                <p className="callout__title">
                  {t("artifactDialog.template.title", {
                    type: allTypes.find((item) => item.value === type)?.label,
                  })}
                </p>
                <p className="callout__text">
                  {t("artifactDialog.template.text")}
                </p>
              </div>
            </div>
          )}

          {error ? (
            <div className="form-error-banner" role="alert">
              <ErrorText message={error} />
            </div>
          ) : null}
        </VStack>
      </form>
    </Dialog>
  );
}

/**
 * Picks the picture of an image artifact and previews it. When editing, the
 * stored image shows until a replacement is chosen.
 */
function ImageField({
  file,
  current,
  onChange,
}: {
  file: File | null;
  current: Artifact | null;
  onChange: (file: File | null, problem: string | null) => void;
}): ReactNode {
  const inputRef = useRef<HTMLInputElement | null>(null);
  const [preview, setPreview] = useState<string | null>(null);

  useEffect(() => {
    if (!file) {
      setPreview(null);
      return;
    }
    const url = URL.createObjectURL(file);
    setPreview(url);
    return () => URL.revokeObjectURL(url);
  }, [file]);

  const src =
    preview ??
    (current?.type === "image" ? artifactRawUrl(current.id, { version: current.version }) : null);

  const pick = (chosen: File | undefined) => {
    if (!chosen) return;
    if (!ACCEPTED_IMAGE_TYPES.includes(chosen.type)) {
      onChange(null, t("artifactDialog.image.error.type", { name: chosen.name }));
      return;
    }
    if (chosen.size > MAX_IMAGE_BYTES) {
      onChange(null, t("artifactDialog.image.error.size", { name: chosen.name }));
      return;
    }
    onChange(chosen, null);
  };

  return (
    <div className="form-field">
      <span className="form-label">
        {t("artifactDialog.image.label")}{" "}
        {current ? (
          <span className="form-optional">{t("artifactDialog.image.optional")}</span>
        ) : (
          <span className="form-required">{t("artifactDialog.image.required")}</span>
        )}
      </span>
      <span className="form-hint">
        {current ? t("artifactDialog.image.hintReplace") : t("artifactDialog.image.hint")}
      </span>
      <div className="artifact-image-field">
        {src ? (
          <img className="artifact-image-field__preview" src={src} alt="" />
        ) : (
          <span className="artifact-image-field__empty" aria-hidden="true">
            <Icon name="image" size={18} />
          </span>
        )}
        <div className="artifact-image-field__body">
          <Button
            label={
              file || current
                ? t("artifactDialog.image.chooseAnother")
                : t("artifactDialog.image.choose")
            }
            size="sm"
            icon={<Icon name="image" size={13} />}
            onClick={() => inputRef.current?.click()}
          />
          <span className="artifact-image-field__name">
            {file
              ? t("artifactDialog.image.fileName", {
                  name: file.name,
                  size: formatBytes(file.size),
                })
              : current
                ? t("artifactDialog.image.current")
                : t("artifactDialog.image.none")}
          </span>
        </div>
        {/* Stays native: a hidden picker behind the Astryx button above (FileInput would add its own drop zone). */}
        <input
          ref={inputRef}
          type="file"
          accept={ACCEPTED_IMAGE_TYPES.join(",")}
          hidden
          tabIndex={-1}
          onChange={(event) => {
            pick(event.currentTarget.files?.[0]);
            event.currentTarget.value = "";
          }}
        />
      </div>
    </div>
  );
}

/** A starting title from an image's file name: no extension, words spaced. */
function titleFromFileName(name: string): string {
  return name
    .replace(/\.[^.]+$/, "")
    .replace(/[-_]+/g, " ")
    .replace(/\s+/g, " ")
    .trim();
}
