import { useEffect, useState, type ReactNode } from "react";
import { Banner } from "@astryxdesign/core/Banner";
import { Selector } from "@astryxdesign/core/Selector";
import {
  errorMessage,
  getProjectContainerImage,
  type ContainerFeature,
  type ContainerImageSource,
  type ProjectContainerImage,
} from "../lib/api";
import { TextInput } from "../lib/astryx";
import { Link } from "../lib/router";
import { serverText, t, tRich } from "../i18n";

/** Where the image may come from, with a sentence on each (read at render). */
function sources(): { value: ContainerImageSource; label: string; description: string }[] {
  return [
    {
      value: "auto",
      label: t("containerImageField.source.auto.label"),
      description: t("containerImageField.source.auto.description"),
    },
    {
      value: "default",
      label: t("containerImageField.source.default.label"),
      description: t("containerImageField.source.default.description"),
    },
    {
      value: "image",
      label: t("containerImageField.source.image.label"),
      description: t("containerImageField.source.image.description"),
    },
  ];
}

/** Where the image comes from, as a sentence. */
function describeImage(image: ProjectContainerImage): string {
  switch (image.kind) {
    case "builtin":
      return t("containerImageField.image.builtin");
    case "configured":
      return t("containerImageField.image.configured");
    case "image":
      return t("containerImageField.image.named", { base: image.base });
    case "devcontainer": {
      const from = image.service
        ? t("containerImageField.image.composeService", {
            service: image.service,
            files: (image.compose_files ?? []).join(" + "),
          })
        : (image.definition ?? "");
      const features = image.features?.length ? "yes" : "no";
      return image.dockerfile
        ? t("containerImageField.image.dockerfile", { dockerfile: image.dockerfile, from, features })
        : t("containerImageField.image.devcontainer", { base: image.base, from, features });
    }
    default:
      return image.kind ? t("containerImageField.image.other", { kind: image.kind }) : "";
  }
}

/** One feature: its id and version once installed, else its reference. */
function featureLabel(feature: ContainerFeature): string {
  if (!feature.id) return feature.ref;
  return feature.version ? `${feature.id} ${feature.version}` : feature.id;
}

/** Whether the engine has the image, as a sentence; empty while isolation is off. */
function describeStatus(image: ProjectContainerImage): string {
  switch (image.status) {
    case "ready":
      return t("containerImageField.status.ready");
    case "missing":
      if (image.kind === "configured") return t("containerImageField.status.pulled");
      return image.kind === "builtin"
        ? t("containerImageField.status.built")
        : t("containerImageField.status.builtSlow");
    case "outdated":
      return t("containerImageField.status.outdated");
    case "unknown": {
      const error = image.status_error ?? t("containerImageField.status.noReason");
      return image.runtime
        ? t("containerImageField.status.unknown", { runtime: image.runtime, error })
        : t("containerImageField.status.unknownEngine", { error });
    }
    default:
      return "";
  }
}

/**
 * The image a project's task containers run in: the source picker, the image
 * a person names, and what the saved setting resolves to now. It renders
 * nothing while container isolation is off, unless the project already picked
 * something other than its devcontainer, so the setting is never hidden.
 */
export function ContainerImageField({
  projectId,
  source,
  image,
  savedSource,
  savedImage,
  onSourceChange,
  onImageChange,
  disabled,
}: {
  projectId: string;
  source: ContainerImageSource;
  image: string;
  savedSource: ContainerImageSource;
  savedImage: string;
  onSourceChange: (next: ContainerImageSource) => void;
  onImageChange: (next: string) => void;
  disabled?: boolean;
}): ReactNode {
  const [state, setState] = useState<{ data: ProjectContainerImage | null; error: unknown; loading: boolean }>({
    data: null,
    error: null,
    loading: true,
  });

  useEffect(() => {
    const controller = new AbortController();
    setState({ data: null, error: null, loading: true });
    getProjectContainerImage(projectId, controller.signal)
      .then((data) => setState({ data, error: null, loading: false }))
      .catch((error: unknown) => {
        if (!controller.signal.aborted) setState({ data: null, error, loading: false });
      });
    return () => controller.abort();
    // The status follows the saved setting, which a save reloads.
  }, [projectId, savedSource, savedImage]);

  const { data, error, loading } = state;
  if (loading) return null;
  if (!error && !data?.enabled && savedSource === "auto") return null;

  const dirty = source !== savedSource || (source === "image" && image.trim() !== savedImage);
  const status = data ? describeStatus(data) : "";
  const options = sources();

  return (
    <div className="container-image-field">
      <Selector
        label={t("containerImageField.label")}
        description={options.find((item) => item.value === source)?.description}
        value={source}
        onChange={(next) => {
          if (next) onSourceChange(next as ContainerImageSource);
        }}
        isDisabled={disabled}
        options={options}
      />

      {source === "image" ? (
        <TextInput
          label={t("containerImageField.imageField.label")}
          value={image}
          onChange={(value) => onImageChange(value)}
          placeholder="ghcr.io/acme/dev:latest"
          autoComplete="off"
          isDisabled={disabled}
          description={t("containerImageField.imageField.description")}
        />
      ) : null}

      {error ? (
        <p className="form-hint">{t("containerImageField.error.load", { error: errorMessage(error) })}</p>
      ) : data?.error ? (
        <Banner
          status="error"
          title={t("containerImageField.error.title")}
          description={t("containerImageField.error.description", { error: data.error })}
        />
      ) : data ? (
        <div className="container-image-status" role="status">
          <p className="form-hint">
            {tRich(dirty ? "containerImageField.startsInUnsaved" : "containerImageField.startsIn", {
              image: <code className="container-image-status__image">{data.image}</code>,
            })}
          </p>
          <p className="form-hint">
            {[describeImage(data), data.enabled ? status : t("containerImageField.isolationOff")]
              .filter(Boolean)
              .join(" ")}
          </p>
          {data.features?.length ? (
            <div className="container-image-status__features">
              <p className="form-hint">
                {data.features.some((feature) => feature.id)
                  ? t("containerImageField.features.installed")
                  : t("containerImageField.features.pending")}
              </p>
              <ul className="container-image-status__feature-list">
                {data.features.map((feature, index) => (
                  <li key={`${feature.ref}-${index}`} className="form-hint">
                    {feature.dependency
                      ? tRich("containerImageField.features.dependency", {
                          feature: (
                            <code className="container-image-status__image" title={feature.resolved ?? feature.ref}>
                              {featureLabel(feature)}
                            </code>
                          ),
                        })
                      : (
                          <code className="container-image-status__image" title={feature.resolved ?? feature.ref}>
                            {featureLabel(feature)}
                          </code>
                        )}
                  </li>
                ))}
              </ul>
              <p className="form-hint">
                {tRich("containerImageField.features.registryLogin", {
                  link: (chunks) => <Link to="/settings#registries">{chunks}</Link>,
                })}
              </p>
            </div>
          ) : null}
          {data.notes?.length ? (
            <ul className="container-image-status__notes">
              {data.notes.map((note, index) => (
                <li key={`${index}-${note}`} className="form-hint">
                  {serverText(data.notes_msg?.[index], note)}
                </li>
              ))}
            </ul>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}
