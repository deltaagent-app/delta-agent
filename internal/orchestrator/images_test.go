package orchestrator

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	artifactspkg "deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// testPNG is a valid 1×1 PNG.
var testPNG = []byte{
	0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d,
	0x49, 0x48, 0x44, 0x52, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89, 0x00, 0x00, 0x00,
	0x0d, 0x49, 0x44, 0x41, 0x54, 0x78, 0x9c, 0x63, 0xf8, 0xcf, 0xc0, 0xf0,
	0x1f, 0x00, 0x05, 0x00, 0x01, 0xff, 0x89, 0x99, 0x3d, 0x1d, 0x00, 0x00,
	0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae, 0x42, 0x60, 0x82,
}

func TestUploadImageSniffsTheType(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())

	img, err := o.UploadImage(ctx, project.ID, `C:\Users\me\Screen Shot  1.png`, testPNG)
	if err != nil {
		t.Fatalf("UploadImage: %v", err)
	}
	if img.MIME != "image/png" || img.Size != int64(len(testPNG)) || img.Name != "Screen Shot 1.png" ||
		img.ProjectID != project.ID || img.TaskID != "" || !strings.HasPrefix(img.ID, "img_") {
		t.Fatalf("image = %+v", img)
	}
	got, data, err := o.GetImage(ctx, img.ID)
	if err != nil || !bytes.Equal(data, testPNG) || got.Name != img.Name {
		t.Fatalf("GetImage = %+v, %d bytes, %v", got, len(data), err)
	}
	if pasted, err := o.UploadImage(ctx, project.ID, "", testPNG); err != nil || pasted.Name != "image" {
		t.Fatalf("unnamed upload = %+v, %v", pasted, err)
	}

	// The claimed name and type are never trusted: an SVG, HTML or empty body
	// is refused whatever it is called.
	for name, body := range map[string][]byte{
		"evil.png":  []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`),
		"page.png":  []byte("<!doctype html><p>hi"),
		"empty.png": nil,
	} {
		if _, err := o.UploadImage(ctx, project.ID, name, body); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	if _, err := o.UploadImage(ctx, project.ID, "big.png", append(append([]byte{}, testPNG...), make([]byte, MaxImageBytes)...)); !errors.Is(err, ErrInvalid) {
		t.Errorf("oversized: err = %v, want ErrInvalid", err)
	}
	if _, err := o.UploadImage(ctx, "prj_missing", "a.png", testPNG); err == nil {
		t.Error("unknown project accepted")
	}
	if _, _, err := o.GetImage(ctx, "img_missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing image: err = %v, want ErrNotFound", err)
	}
}

func TestUnsentImagesArePrunedAfterADay(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	stale, err := st.CreateImage(ctx, model.Image{
		ID: "img_stale", MIME: "image/png", CreatedAt: time.Now().UTC().Add(-25 * time.Hour),
	}, testPNG)
	if err != nil {
		t.Fatal(err)
	}
	sent, err := st.CreateImage(ctx, model.Image{
		ID: "img_sent", MIME: "image/png", CreatedAt: time.Now().UTC().Add(-25 * time.Hour),
	}, testPNG)
	if err != nil {
		t.Fatal(err)
	}
	createAgentTask(t, st, "tsk_owner", "", t.TempDir())
	if err := st.LinkImages(ctx, "tsk_owner", []string{sent.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.UploadImage(ctx, "", "fresh.png", testPNG); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetImage(ctx, stale.ID); err == nil {
		t.Error("stale unsent upload survived")
	}
	if img, err := st.GetImage(ctx, sent.ID); err != nil || img.TaskID != "tsk_owner" {
		t.Errorf("sent image = %+v, %v", img, err)
	}
}

func TestClaimedImageCannotBeAttachedToAnotherTask(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	img, err := o.UploadImage(ctx, project.ID, "shot.png", testPNG)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "Inspect this", ProjectID: project.ID, AgentKind: "claude",
		Autostart: boolp(false), ImageIDs: []string{img.ID},
	})
	if err != nil {
		t.Fatalf("CreateTask owner: %v", err)
	}

	for _, tc := range []struct {
		name   string
		attach func() error
	}{
		{
			name: "create",
			attach: func() error {
				_, err := o.CreateTask(ctx, CreateTaskInput{
					Prompt: "Inspect it again", ProjectID: project.ID, AgentKind: "claude",
					Autostart: boolp(false), ImageIDs: []string{img.ID},
				})
				return err
			},
		},
		{
			name: "followup",
			attach: func() error {
				_, err := o.FollowUp(ctx, owner.ID, FollowupInput{
					Prompt: "Inspect it again", ImageIDs: []string{img.ID},
				})
				return err
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.attach()
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}
			if !strings.Contains(err.Error(), img.ID) || !strings.Contains(err.Error(), owner.ID) {
				t.Fatalf("err = %v, want image and owner ids", err)
			}
		})
	}

	tasks, err := st.ListTasks(ctx, store.TaskFilter{ProjectID: project.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].ID != owner.ID {
		t.Fatalf("tasks = %+v, want only the original owner", tasks)
	}
	if got, err := st.GetImage(ctx, img.ID); err != nil || got.TaskID != owner.ID {
		t.Fatalf("image owner = %+v, %v; want %s", got, err, owner.ID)
	}
}

func TestRenderImageRefs(t *testing.T) {
	got := withImageRefs("Fix the layout  \n", []model.ImageRef{
		{ID: "img_a", Name: "before\nshot.png", MIME: "image/png"},
		{ID: "img_b", Name: "", MIME: "image/jpeg"},
	})
	want := "Fix the layout\n\n" + imageRefsHeading +
		"\nThe human attached these images. Delta Agent wrote each one to the file shown;" +
		" open every one with your image or file-reading tool and look at it before you act." +
		"\n- before shot.png (image/png, id img_a) → .delta-agent-artifacts/images/img_a.png" +
		"\n- image (image/jpeg, id img_b) → .delta-agent-artifacts/images/img_b.jpg"
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	if only := withImageRefs("", []model.ImageRef{{ID: "img_a", Name: "a.png", MIME: "image/png"}}); !strings.HasPrefix(only, imageRefsHeading) {
		t.Fatalf("image-only message = %q", only)
	}
	if plain := withImageRefs("text", nil); plain != "text" {
		t.Fatalf("no images = %q", plain)
	}
}

func TestImagesReachTheAgent(t *testing.T) {
	o, st, fake := newPhase3Test(t, nil)
	ctx := context.Background()
	repo := t.TempDir()
	project := createTestProject(t, o, "Atlas", repo)
	shot, err := o.UploadImage(ctx, project.ID, "broken layout.png", testPNG)
	if err != nil {
		t.Fatal(err)
	}

	// Validation: unknown ids, other projects and too many images.
	other := createTestProject(t, o, "Pulse", t.TempDir())
	theirs, err := o.UploadImage(ctx, other.ID, "theirs.png", testPNG)
	if err != nil {
		t.Fatal(err)
	}
	many := make([]string, 0, maxImageRefs+1)
	for i := 0; i <= maxImageRefs; i++ {
		img, err := o.UploadImage(ctx, project.ID, "n.png", testPNG)
		if err != nil {
			t.Fatal(err)
		}
		many = append(many, img.ID)
	}
	for _, ids := range [][]string{{"img_missing"}, {theirs.ID}, many} {
		if _, err := o.CreateTask(ctx, CreateTaskInput{
			Prompt: "x", ProjectID: project.ID, AgentKind: "claude", Autostart: boolp(false), ImageIDs: ids,
		}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("image_ids %v: err = %v, want ErrInvalid", ids, err)
		}
	}

	task, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "Fix this layout", ProjectID: project.ID, AgentKind: "claude",
		Autostart: boolp(false), ImageIDs: []string{shot.ID, shot.ID},
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	wantRef := model.ImageRef{ID: shot.ID, Name: "broken layout.png", MIME: "image/png", Size: int64(len(testPNG))}
	if len(task.ImageRefs) != 1 || task.ImageRefs[0] != wantRef {
		t.Fatalf("image refs = %+v", task.ImageRefs)
	}
	// Creating the task claims the upload, so pruning leaves it alone.
	if img, err := st.GetImage(ctx, shot.ID); err != nil || img.TaskID != task.ID {
		t.Fatalf("brief image = %+v, %v", img, err)
	}
	if _, err := o.StartTask(ctx, task.ID); err != nil {
		t.Fatalf("StartTask: %v", err)
	}

	// The brief lists the image last and the file holds its bytes.
	prompts := fake.promptsCopy()
	if len(prompts) != 1 {
		t.Fatalf("prompts = %q", prompts)
	}
	path := artifactspkg.ImagePath(shot.ID, "image/png")
	wantLine := "- broken layout.png (image/png, id " + shot.ID + ") → " + path
	if !strings.Contains(prompts[0], "## Task\nFix this layout\n\n"+imageRefsHeading) || !strings.HasSuffix(prompts[0], wantLine) {
		t.Fatalf("initial prompt =\n%s", prompts[0])
	}
	if body, err := os.ReadFile(filepath.Join(repo, path)); err != nil || !bytes.Equal(body, testPNG) {
		t.Fatalf("export = %d bytes, %v", len(body), err)
	}

	// A follow-up message may carry images alone.
	waitTaskStatus(t, st, task.ID, model.TaskReview)
	second, err := o.UploadImage(ctx, project.ID, "after.png", testPNG)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.SendMessage(ctx, task.ID, "  ", nil, []string{second.ID}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	prompts = fake.promptsCopy()
	last := prompts[len(prompts)-1]
	if !strings.HasPrefix(last, imageRefsHeading) || !strings.Contains(last, "- after.png (image/png, id "+second.ID+")") {
		t.Fatalf("follow-up prompt =\n%s", last)
	}
	if _, err := os.Stat(filepath.Join(repo, artifactspkg.ImagePath(second.ID, "image/png"))); err != nil {
		t.Fatalf("follow-up export: %v", err)
	}
	if img, err := st.GetImage(ctx, second.ID); err != nil || img.TaskID != task.ID {
		t.Fatalf("message image = %+v, %v", img, err)
	}
	if _, err := o.SendMessage(ctx, task.ID, "", nil, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty message: err = %v, want ErrInvalid", err)
	}
	if _, err := o.SendMessage(ctx, task.ID, "and theirs", nil, []string{theirs.ID}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("foreign image: err = %v, want ErrInvalid", err)
	}
}
