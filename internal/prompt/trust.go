package prompt

import (
	"path/filepath"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
)

// trustShape is one way an agent draws its folder-trust dialog. The folder opens
// the dialog's context and body is all that follows it.
type trustShape struct {
	title, question, body, allow, deny string
}

var trustShapes = map[string][]trustShape{
	"agy": {{
		title:    "Accessing workspace",
		question: "Do you trust the contents of this project?",
		body:     "Antigravity CLI requires permission to read, edit, and execute files here.",
		allow:    "Yes, I trust this folder",
		deny:     "No, exit",
	}},
	// As Claude Code 2.1.358 draws it when it starts without its own checks,
	// and as 2.1.337 always does: a container image can hold an older one.
	"claude": {{
		question: "Trust this folder?",
		body:     "Files here can run code without asking. Learn more: https://code.claude.com/docs/en/permissions",
		allow:    "Yes, I trust this folder",
		deny:     "No, exit",
	}, {
		title: "Accessing workspace",
		question: "Quick safety check: Is this a project you created or one you trust? " +
			"(Like your own code, a well-known open source project, or work from your team). " +
			"If not, take a moment to review what's in this folder first.",
		body:  "Claude Code'll be able to read, edit, and execute files here. Security guide",
		allow: "Yes, I trust this folder",
		deny:  "No, exit",
	}},
	// In a subfolder Codex adds that the answer goes for the whole repository,
	// which is another question.
	"codex": {{
		title: "Folder access",
		question: "Trust this folder? Codex can read, edit, and run files here, subject to your permission settings. " +
			"Folder settings can run code automatically, even without a model request. " +
			"Continue only if you trust these files. Your trust decision will be saved.",
		allow: "Trust and continue",
		deny:  "Back to Agent Command Center",
	}},
}

// FolderTrust holds the details of a recognised agent folder-trust dialog.
type FolderTrust struct {
	// Path is the cleaned absolute folder path the dialog asks to trust.
	Path string
	// Allow is the index of the option that trusts the folder.
	Allow int
}

// ParseFolderTrust recognises an agent's folder-trust dialog when it is drawn
// in an exact shape Delta Agent knows.
func ParseFolderTrust(agent string, d *model.Dialog) *FolderTrust {
	if d == nil || d.Multi || len(d.Steps) > 0 || d.Layout != LayoutList {
		return nil
	}
	for _, shape := range trustShapes[agent] {
		if ft := shape.read(d); ft != nil {
			return ft
		}
	}
	return nil
}

// read is the folder trust that d asks for in this shape, nil in any other.
func (shape trustShape) read(d *model.Dialog) *FolderTrust {
	if d.Title != shape.title || d.Question != shape.question {
		return nil
	}
	folder, body, _ := strings.Cut(d.Context, "\n\n")
	if strings.Join(strings.Fields(body), " ") != shape.body {
		return nil
	}
	folder = strings.TrimSpace(folder)
	if folder == "" || !filepath.IsAbs(folder) || !plainText(folder) {
		return nil
	}
	if len(d.Options) != 2 {
		return nil
	}
	allow := allowOption(d, shape.allow)
	deny := allowOption(d, shape.deny)
	if allow < 0 || deny < 0 || allow == deny {
		return nil
	}
	return &FolderTrust{Path: filepath.Clean(folder), Allow: allow}
}
