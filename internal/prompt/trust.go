package prompt

import (
	"path/filepath"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
)

const (
	agyTrustTitle    = "Accessing workspace"
	agyTrustQuestion = "Do you trust the contents of this project?"
	agyTrustBody     = "Antigravity CLI requires permission to read, edit, and execute files here."
	agyTrustAllow    = "Yes, I trust this folder"
	agyTrustDeny     = "No, exit"
)

// FolderTrust holds the details of a recognised agent folder-trust dialog.
type FolderTrust struct {
	// Path is the cleaned absolute folder path the dialog asks to trust.
	Path string
	// Allow is the index of the option that trusts the folder.
	Allow int
}

// ParseFolderTrust recognises an agent's folder-trust dialog when it is drawn
// in the exact shape Delta Agent knows. Currently supported: Antigravity CLI.
func ParseFolderTrust(agent string, d *model.Dialog) *FolderTrust {
	if agent != "agy" || d == nil || d.Multi || len(d.Steps) > 0 || d.Layout != LayoutList {
		return nil
	}
	if d.Title != agyTrustTitle || d.Question != agyTrustQuestion {
		return nil
	}
	folder, body, ok := strings.Cut(d.Context, "\n\n")
	if !ok || strings.Join(strings.Fields(body), " ") != agyTrustBody {
		return nil
	}
	folder = strings.TrimSpace(folder)
	if folder == "" || !filepath.IsAbs(folder) || !plainText(folder) {
		return nil
	}
	if len(d.Options) != 2 {
		return nil
	}
	allow := allowOption(d, agyTrustAllow)
	deny := allowOption(d, agyTrustDeny)
	if allow < 0 || deny < 0 || allow == deny {
		return nil
	}
	return &FolderTrust{Path: filepath.Clean(folder), Allow: allow}
}
