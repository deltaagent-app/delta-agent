package orchestrator

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	artifactspkg "deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/model"
)

// testGIF is enough of a GIF for the type sniffer.
var testGIF = []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;")

func writeTestBytes(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCaptureImageArtifactFromFile(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	repo := t.TempDir()
	project := createTestProject(t, o, "Atlas", repo)
	createAgentTask(t, st, "tsk_img", project.ID, repo)

	// No type: the .png extension makes it an image.
	writeTestBytes(t, filepath.Join(repo, artifactspkg.WorkDir, "home-desktop.png"), testPNG)
	block := "````delta-agent:artifact\nkey: home\ndescription: Home page at 1440x900\nfile: .delta-agent-artifacts/home-desktop.png\n````\n"
	o.captureArtifacts(ctx, "tsk_img", replyRef{runID: "run_tsk_img"}, "Captured.\n\n"+block)
	list, err := o.TaskArtifacts(ctx, "tsk_img")
	if err != nil || len(list) != 1 {
		t.Fatalf("created = %+v, %v", list, err)
	}
	if s := list[0]; s.Type != model.ArtifactTypeImage || s.MIME != "image/png" ||
		s.SizeBytes != len(testPNG) || s.Title != "home desktop" {
		t.Fatalf("summary = %+v", s)
	}
	img, err := o.GetArtifact(ctx, list[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(img.Data, testPNG) || img.HTML != "" || img.Version != 1 {
		t.Fatalf("image = %+v", img)
	}

	// The same bytes again are a no-op.
	o.captureArtifacts(ctx, "tsk_img", replyRef{runID: "run_tsk_img"}, block)
	if a, _ := o.GetArtifact(ctx, img.ID); a.Version != 1 {
		t.Fatalf("unchanged republish bumped version to %d", a.Version)
	}

	// A new picture under the same key replaces the bytes and the type.
	writeTestBytes(t, filepath.Join(repo, artifactspkg.WorkDir, "home.gif"), testGIF)
	o.captureArtifacts(ctx, "tsk_img", replyRef{runID: "run_tsk_img"},
		"````delta-agent:artifact\nkey: home\ntype: image\nfile: .delta-agent-artifacts/home.gif\n````\n")
	updated, err := o.GetArtifact(ctx, img.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Version != 2 || updated.MIME != "image/gif" || !bytes.Equal(updated.Data, testGIF) {
		t.Fatalf("updated = %+v", updated)
	}
}

func TestCaptureImageArtifactRejectsWrongBodies(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	repo := t.TempDir()
	project := createTestProject(t, o, "Atlas", repo)
	createAgentTask(t, st, "tsk_badimg", project.ID, repo)

	writeTestFile(t, filepath.Join(repo, "page.html"), "<!doctype html><title>Page</title>")
	writeTestFile(t, filepath.Join(repo, "logo.svg"), `<svg xmlns="http://www.w3.org/2000/svg"></svg>`)
	writeTestBytes(t, filepath.Join(repo, "shot.png"), testPNG)
	for _, block := range []string{
		"type: image\nfile: page.html",                   // HTML is not an image
		"type: image\nfile: logo.svg",                    // SVG is not accepted
		"type: doc\nfile: shot.png",                      // an image needs type image
		"key: inline\ntype: image\n---\n<img src=x.png>", // no inline form
	} {
		o.captureArtifacts(ctx, "tsk_badimg", replyRef{runID: "run_tsk_badimg"}, "````delta-agent:artifact\n"+block+"\n````\n")
	}
	if list, _ := o.TaskArtifacts(ctx, "tsk_badimg"); len(list) != 0 {
		t.Fatalf("bad image blocks created artifacts: %+v", list)
	}
	lines := strings.Join(statusLines(t, o, "tsk_badimg"), "\n")
	for _, want := range []string{"not a PNG, JPEG, GIF or WebP image",
		"is an image; publish it with type: image", "an image needs a file: line"} {
		if !strings.Contains(lines, want) {
			t.Errorf("status lines lack %q:\n%s", want, lines)
		}
	}
}

func TestImageArtifactFromUploadAndTypeChanges(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	upload, err := o.UploadImage(ctx, project.ID, "shot.png", testPNG)
	if err != nil {
		t.Fatal(err)
	}

	// image_id alone makes an image artifact.
	a, err := o.CreateArtifact(ctx, project.ID, ArtifactInput{Title: strp("Shot"), ImageID: strp(upload.ID)})
	if err != nil {
		t.Fatalf("CreateArtifact: %v", err)
	}
	if a.Type != model.ArtifactTypeImage || a.MIME != "image/png" || !bytes.Equal(a.Data, testPNG) ||
		a.HTML != "" || a.SizeBytes != len(testPNG) {
		t.Fatalf("created = %+v", a)
	}

	for name, in := range map[string]ArtifactInput{
		"html on an image":      {HTML: strp("<html>x</html>")},
		"image_id on html type": {Type: strp("html"), ImageID: strp(upload.ID)},
		"image type without bytes": {
			Type: strp("image"), ImageID: nil,
		},
		"unknown upload": {ImageID: strp("img_missing")},
	} {
		target := a.ID
		if name == "image type without bytes" {
			page, err := o.CreateArtifact(ctx, project.ID, ArtifactInput{Title: strp("Page"), HTML: strp("<html>p</html>")})
			if err != nil {
				t.Fatal(err)
			}
			target = page.ID
		}
		if _, err := o.UpdateArtifact(ctx, target, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}

	other := createTestProject(t, o, "Pulse", t.TempDir())
	theirs, err := o.UploadImage(ctx, other.ID, "theirs.png", testPNG)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.CreateArtifact(ctx, project.ID, ArtifactInput{Title: strp("Theirs"), ImageID: strp(theirs.ID)}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("another project's upload: err = %v, want ErrInvalid", err)
	}

	// Turning the image into a page drops the bytes and bumps the version.
	page, err := o.UpdateArtifact(ctx, a.ID, ArtifactInput{Type: strp("html"), HTML: strp("<html>now a page</html>")})
	if err != nil {
		t.Fatalf("UpdateArtifact to html: %v", err)
	}
	if page.Type != model.ArtifactTypeHTML || len(page.Data) != 0 || page.MIME != "" || page.Version != 2 {
		t.Fatalf("page = %+v", page)
	}
}

func TestImageArtifactReferenceExportsTheImage(t *testing.T) {
	o, _, fake := newPhase3Test(t, nil)
	ctx := context.Background()
	repo := t.TempDir()
	project := createTestProject(t, o, "Atlas", repo)
	upload, err := o.UploadImage(ctx, project.ID, "shot.png", testPNG)
	if err != nil {
		t.Fatal(err)
	}
	shot, err := o.CreateArtifact(ctx, project.ID, ArtifactInput{Title: strp("Home shot"), ImageID: strp(upload.ID)})
	if err != nil {
		t.Fatal(err)
	}
	task, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "Crop the shot", ProjectID: project.ID, AgentKind: "claude",
		Autostart: boolp(false), ArtifactIDs: []string{shot.ID},
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if want := (model.ArtifactRef{ID: shot.ID, Title: "Home shot", Type: "image", MIME: "image/png"}); len(task.ArtifactRefs) != 1 || task.ArtifactRefs[0] != want {
		t.Fatalf("artifact refs = %+v", task.ArtifactRefs)
	}
	if _, err := o.StartTask(ctx, task.ID); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	path := artifactspkg.WorkDir + "/" + shot.ID + ".png"
	prompts := fake.promptsCopy()
	if len(prompts) != 1 || !strings.Contains(prompts[0], "- Home shot (image, id "+shot.ID+") → "+path) {
		t.Fatalf("initial prompt = %q", prompts)
	}
	exported, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(path)))
	if err != nil || !bytes.Equal(exported, testPNG) {
		t.Fatalf("export = %v bytes, %v", len(exported), err)
	}
	if _, err := os.Stat(filepath.Join(repo, artifactspkg.GuidePath("artifact-image"))); err != nil {
		t.Fatalf("image guide: %v", err)
	}
}
