package instancelock

import (
	"errors"
	"strings"
	"testing"
)

func TestNoFlockErrorNamesSupportedPath(t *testing.T) {
	err := noFlockError("windows")
	if !errors.Is(err, ErrPlatformUnsupported) || !strings.Contains(err.Error(), "WSL 2") || !strings.Contains(err.Error(), "container image") {
		t.Fatalf("windows = %v", err)
	}
	if err := noFlockError("plan9"); !errors.Is(err, ErrPlatformUnsupported) || !strings.Contains(err.Error(), "Linux and macOS") {
		t.Fatalf("plan9 = %v", err)
	}
}
