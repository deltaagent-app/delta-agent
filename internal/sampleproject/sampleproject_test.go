package sampleproject

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestWriteCopiesTheSample(t *testing.T) {
	dir := filepath.Join(t.TempDir(), Name)
	if err := Write(dir); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"README.md", ".gitignore", "shop/cart.py", "tests/test_cart.py"} {
		if !slices.Contains(Files(), want) {
			t.Errorf("Files() lacks %s", want)
		}
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(want))); err != nil {
			t.Errorf("Write did not write %s: %v", want, err)
		}
	}
	// The suggested briefs name the TODO and the failing test.
	cart, err := os.ReadFile(filepath.Join(dir, "shop", "cart.py"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cart), "TODO: discount codes") {
		t.Error("shop/cart.py lost its TODO, which a suggested brief names")
	}
	if err := Write(dir); err == nil {
		t.Error("Write over an existing folder succeeded")
	}
}

func TestFreeDirSkipsTakenNames(t *testing.T) {
	parent := t.TempDir()
	first, err := FreeDir(parent)
	if err != nil || filepath.Base(first) != Name {
		t.Fatalf("FreeDir = %q, %v; want %s", first, err, Name)
	}
	if err := os.Mkdir(first, 0o755); err != nil {
		t.Fatal(err)
	}
	second, err := FreeDir(parent)
	if err != nil || filepath.Base(second) != Name+"-2" {
		t.Fatalf("FreeDir = %q, %v; want %s-2", second, err, Name)
	}
}

// The sample promises exactly one failing test, which the "fix the failing
// test" brief is about. It needs python3, as the sample itself does.
func TestTheSampleHasOneFailingTest(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is not on PATH")
	}
	dir := filepath.Join(t.TempDir(), Name)
	if err := Write(dir); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(python, "-m", "unittest")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "PYTHONDONTWRITEBYTECODE=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("the sample's tests all pass; one should fail:\n%s", out)
	}
	text := string(out)
	if !strings.Contains(text, "FAILED (failures=1)") ||
		!strings.Contains(text, "test_adding_an_item_again_adds_to_its_quantity") {
		t.Fatalf("want exactly the quantity test to fail:\n%s", text)
	}
	run := exec.Command(python, "-m", "shop")
	run.Dir = dir
	run.Env = cmd.Env
	if out, err := run.CombinedOutput(); err != nil || !strings.Contains(string(out), "Total") {
		t.Fatalf("python3 -m shop: %v\n%s", err, out)
	}
}
