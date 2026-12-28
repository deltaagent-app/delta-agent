-- The image a project's task containers run in.
--
-- Additive, in-place upgrade. With [container] enabled every task ran in one
-- image: Platform's built-in one or [container] image. A project now chooses:
--
--   * container_image_source 'auto' (every existing project): the
--     repository's .devcontainer/devcontainer.json when it has one, with the
--     agent CLIs added, else the instance's default image;
--   * 'default': always the instance's default image;
--   * 'image': container_image, with the agent CLIs added.
--
-- container_image is kept while another source is chosen, so switching back
-- restores it.

ALTER TABLE project ADD COLUMN container_image_source TEXT NOT NULL DEFAULT 'auto';
ALTER TABLE project ADD COLUMN container_image TEXT NOT NULL DEFAULT '';
