package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	artifactspkg "deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

const (
	// MaxImageBytes caps one uploaded image.
	MaxImageBytes = 10 << 20
	// maxImageRefs bounds the images one brief or message may carry.
	maxImageRefs = 8
	// unsentImageTTL is how long an upload that was never sent is kept.
	unsentImageTTL = 24 * time.Hour
	// maxImageNameRunes caps the display name kept for an upload.
	maxImageNameRunes = 120
)

// imageRefsHeading starts the list appended to a brief or message. The web UI
// splits a user message on it to render the images, so the heading and the
// line format below are a contract with web/src/lib/images.ts.
const imageRefsHeading = "## Attached images"

// UploadImage stores an image a human is about to send with a brief or
// message. The type is sniffed from the bytes, never taken from the client:
// only PNG, JPEG, GIF and WebP are accepted, so an SVG or HTML file cannot be
// served back as an image. Uploads that are never sent are pruned after a day;
// each upload runs that pruning, so no extra loop is needed.
func (o *Orchestrator) UploadImage(ctx context.Context, projectID, name string, data []byte) (*model.Image, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("%w: image is empty", ErrInvalid)
	}
	if len(data) > MaxImageBytes {
		return nil, fmt.Errorf("%w: image is larger than %d MiB", ErrInvalid, MaxImageBytes>>20)
	}
	mime := http.DetectContentType(data)
	if _, ok := artifactspkg.ImageExtension(mime); !ok {
		return nil, fmt.Errorf("%w: unsupported image type %s; use PNG, JPEG, GIF or WebP", ErrInvalid, mime)
	}
	project, err := o.projectFor(ctx, projectID)
	if err != nil {
		return nil, err
	}
	pid := ""
	if project != nil {
		pid = project.ID
	}
	if n, err := o.st.DeleteUnsentImagesBefore(ctx, time.Now().UTC().Add(-unsentImageTTL)); err != nil {
		o.log.Warn("prune unsent images", "err", err)
	} else if n > 0 {
		o.log.Info("pruned unsent images", "deleted", n)
	}
	return o.st.CreateImage(ctx, model.Image{
		ID:        newID("img_"),
		ProjectID: pid,
		Name:      cleanImageName(name),
		MIME:      mime,
	}, data)
}

// GetImage returns an image's metadata and bytes.
func (o *Orchestrator) GetImage(ctx context.Context, id string) (*model.Image, []byte, error) {
	img, data, err := o.st.GetImageData(ctx, strings.TrimSpace(id))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil, fmt.Errorf("%w: image %s", ErrNotFound, id)
		}
		return nil, nil, err
	}
	return img, data, nil
}

// cleanImageName keeps a short single-line base name for display. Pasted
// images arrive without a useful name, so an empty one becomes "image".
func cleanImageName(name string) string {
	name = strings.Join(strings.Fields(filepath.Base(strings.ReplaceAll(name, `\`, "/"))), " ")
	if name == "." || name == "/" {
		name = ""
	}
	if utf8.RuneCountInString(name) > maxImageNameRunes {
		name = string([]rune(name)[:maxImageNameRunes])
	}
	if name == "" {
		return "image"
	}
	return name
}

// resolveImageRefs loads the attached images in request order. Every id must
// exist, belong to projectID and still be unclaimed; anything else is invalid
// input. An image belongs to exactly one task because task retention deletes it.
func (o *Orchestrator) resolveImageRefs(ctx context.Context, projectID string, ids []string) ([]model.Image, error) {
	ids = dedupeIDs(ids)
	if len(ids) == 0 {
		return nil, nil
	}
	if len(ids) > maxImageRefs {
		return nil, fmt.Errorf("%w: attach at most %d images", ErrInvalid, maxImageRefs)
	}
	out := make([]model.Image, 0, len(ids))
	for _, id := range ids {
		img, err := o.st.GetImage(ctx, id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, fmt.Errorf("%w: image %s not found", ErrInvalid, id)
			}
			return nil, err
		}
		if img.ProjectID != projectID {
			return nil, fmt.Errorf("%w: image %s belongs to another project", ErrInvalid, id)
		}
		if img.TaskID != "" {
			return nil, fmt.Errorf("%w: image %s is already attached to task %s; upload it again", ErrInvalid, id, img.TaskID)
		}
		out = append(out, *img)
	}
	return out, nil
}

func imageRefsOf(imgs []model.Image) []model.ImageRef {
	if len(imgs) == 0 {
		return nil
	}
	out := make([]model.ImageRef, 0, len(imgs))
	for _, img := range imgs {
		out = append(out, model.ImageRef{ID: img.ID, Name: img.Name, MIME: img.MIME, Size: img.Size})
	}
	return out
}

func imageIDsOf(imgs []model.Image) []string {
	out := make([]string, 0, len(imgs))
	for _, img := range imgs {
		out = append(out, img.ID)
	}
	return out
}

// prepareBakeOffImages resolves the shared upload once, then gives every
// contender its own image ids and metadata. CreateBakeOff copies the bytes in
// the same transaction as the tasks, so deleting one contender cannot remove
// an image another contender still carries.
func (o *Orchestrator) prepareBakeOffImages(ctx context.Context, projectID string, ids []string, prepared []*preparedTask) (map[string][]store.BakeOffImageCopy, error) {
	images, err := o.resolveImageRefs(ctx, projectID, ids)
	if err != nil {
		return nil, err
	}
	if len(images) == 0 {
		return nil, nil
	}
	copies := make(map[string][]store.BakeOffImageCopy, len(prepared))
	for _, p := range prepared {
		p.images = make([]model.Image, 0, len(images))
		for _, source := range images {
			image := source
			image.ID = newID("img_")
			image.TaskID = p.task.ID
			p.images = append(p.images, image)
			copies[p.task.ID] = append(copies[p.task.ID], store.BakeOffImageCopy{
				SourceID: source.ID,
				ID:       image.ID,
			})
		}
		p.task.ImageRefs = imageRefsOf(p.images)
	}
	return copies, nil
}

// withImageRefs appends the image list to a brief or message. It goes last,
// after the requested skills and referenced artifacts.
func withImageRefs(text string, refs []model.ImageRef) string {
	if len(refs) == 0 {
		return text
	}
	text = strings.TrimRight(text, " \t\r\n")
	if text == "" {
		return renderImageRefs(refs)
	}
	return text + "\n\n" + renderImageRefs(refs)
}

// renderImageRefs is the list the agent reads. One line per image:
//
//   - <name> (<mime>, id <id>) → <file>
func renderImageRefs(refs []model.ImageRef) string {
	var b strings.Builder
	b.WriteString(imageRefsHeading)
	b.WriteString("\nThe human attached these images. Delta Agent wrote each one to the file shown;")
	b.WriteString(" open every one with your image or file-reading tool and look at it before you act.")
	for _, ref := range refs {
		name := strings.Join(strings.Fields(ref.Name), " ")
		if name == "" {
			name = "image"
		}
		fmt.Fprintf(&b, "\n- %s (%s, id %s) → %s", name, ref.MIME, ref.ID, artifactspkg.ImagePath(ref.ID, ref.MIME))
	}
	return b.String()
}

// exportImages writes each image into the working directory, where the list
// says it is. Every image is loaded before any is written.
func (o *Orchestrator) exportImages(ctx context.Context, cwd string, ids []string) error {
	type loaded struct {
		img  *model.Image
		data []byte
	}
	all := make([]loaded, 0, len(ids))
	for _, id := range ids {
		img, data, err := o.st.GetImageData(ctx, id)
		if err != nil {
			return fmt.Errorf("load image %s: %w", id, err)
		}
		all = append(all, loaded{img, data})
	}
	for _, l := range all {
		if err := artifactspkg.ExportImage(cwd, l.img.ID, l.img.MIME, l.data); err != nil {
			return fmt.Errorf("export image %s: %w", l.img.ID, err)
		}
	}
	return nil
}

var msgImagesNotWritten = i18n.Define("server.status.imagesNotWritten",
	"Could not write attached images: {problems}.",
	"Status line in a task's conversation. {problems} lists each image's quoted name with the error, in English, separated by semicolons.")

// prepareBriefImages writes the brief's images into the working directory
// before the agent starts. A resumed run gets them again too: the files are
// immutable, and a worktree may have been recreated since. Problems become a
// status line rather than stopping the run, like the artifact exports.
func (o *Orchestrator) prepareBriefImages(ctx context.Context, task model.Task, run model.Run, cwd string) {
	if len(task.ImageRefs) == 0 {
		return
	}
	if strings.TrimSpace(cwd) == "" {
		return
	}
	var missing []string
	for _, ref := range task.ImageRefs {
		if err := o.exportImages(ctx, cwd, []string{ref.ID}); err != nil {
			missing = append(missing, fmt.Sprintf("%q (%v)", ref.Name, err))
		}
	}
	if len(missing) > 0 {
		o.appendRunStatus(ctx, task.ID, run.ID, msgImagesNotWritten, i18n.Args{"problems": strings.Join(missing, "; ")})
	}
}
