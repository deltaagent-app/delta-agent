// Package artifacts parses the fenced block an agent uses to publish a
// project artifact and validates the small set of artifact kinds.
//
// An artifact is a self-contained HTML document, except the image type, which
// is a raster picture (PNG, JPEG, GIF or WebP) published from a file. The type
// is metadata that chooses a viewer/skill and a starting template; the
// platform renders a document in a sandbox, never as trusted application code.
package artifacts

import (
	"deltaagent.app/delta-agent/internal/fence"
	"net/http"
	"path"
	"strings"
)

const (
	// Fence is the opening marker. Four backticks let the HTML body contain
	// ordinary three-backtick Markdown/code fences.
	Fence = "````delta-agent:artifact"
	// Closing is the line that ends the block.
	Closing = "````"
	// MaxHTMLBytes caps one artifact. Larger documents are skipped rather than
	// silently truncated.
	MaxHTMLBytes = 1536 * 1024
	// MaxImageBytes caps one image artifact, the same limit as an image a
	// human attaches to a brief.
	MaxImageBytes = 10 << 20
	// MaxPerMessage bounds how many artifacts one reply may create.
	MaxPerMessage = 3
)

// Artifact types. Every type but image is rendered as HTML; the type selects
// the skill, the library card and the starter template.
const (
	TypeHTML       = "html"
	TypeDoc        = "doc"
	TypeSlides     = "slides"
	TypeDesign     = "design"
	TypeWhiteboard = "whiteboard"
	TypeImage      = "image"
)

// Types is the stable, ordered type list exposed by the API and UI.
var Types = []string{TypeHTML, TypeDoc, TypeSlides, TypeDesign, TypeWhiteboard, TypeImage}

// IsImage reports whether a normalized type stores image bytes rather than
// HTML.
func IsImage(kind string) bool {
	return kind == TypeImage
}

// SniffImage returns the type of image bytes, sniffed from the data and never
// taken from a name or a header. Only PNG, JPEG, GIF and WebP are accepted, so
// an SVG or HTML file can never be served back as an image.
func SniffImage(data []byte) (string, bool) {
	if len(data) == 0 {
		return "", false
	}
	mime := http.DetectContentType(data)
	if _, ok := ImageExtension(mime); !ok {
		return mime, false
	}
	return mime, true
}

// IsImageFile reports whether a published file name has an image extension.
// It only infers the type of a block that names none; the bytes decide.
func IsImageFile(name string) bool {
	switch strings.ToLower(path.Ext(strings.TrimSpace(name))) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return true
	}
	return false
}

// Proposal is one parsed artifact block.
//
// A block either carries the HTML inline after a '---' line or names a File
// in the run's working directory; File wins when both are present. An image
// is always published from a File. ID updates an existing project artifact;
// Key revises one this task created. Type is empty only on an ID update that
// keeps the stored type.
type Proposal struct {
	ID          string `json:"id,omitempty"`
	Key         string `json:"key,omitempty"`
	Type        string `json:"type"`
	Title       string `json:"title"`
	Description string `json:"description"`
	File        string `json:"file,omitempty"`
	HTML        string `json:"html"`
}

// maxIDLength bounds the id header. Real ids are short; anything longer is
// not a Delta Agent artifact id and must not reach a lookup.
const maxIDLength = 100

// NormalizeType canonicalizes a type name and reports whether it is known.
// A few friendly aliases keep hand-written blocks working.
func NormalizeType(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", TypeHTML, "page", "website", "web":
		return TypeHTML, true
	case TypeDoc, "document", "docs", "report":
		return TypeDoc, true
	case TypeSlides, "slide", "deck", "presentation":
		return TypeSlides, true
	case TypeDesign, "design-system", "mockup", "ui":
		return TypeDesign, true
	case TypeWhiteboard, "board", "diagram", "canvas":
		return TypeWhiteboard, true
	case TypeImage, "img", "picture", "photo", "screenshot":
		return TypeImage, true
	}
	return "", false
}

// Contains reports whether text carries an artifact fence.
func Contains(text string) bool {
	i := fence.Index(text, Fence)
	return i >= 0
}

// Complete reports whether text carries at least one artifact fence with a
// closing line. The tailer only strips complete blocks.
func Complete(text string) bool {
	start := fence.Index(text, Fence)
	if start < 0 {
		return false
	}
	rest := text[start+len(Fence):]
	nl := strings.IndexAny(rest, "\r\n")
	if nl < 0 {
		return false
	}
	return strings.Contains(rest[nl+1:], "\n"+Closing)
}

// Extract strips every complete artifact block from the visible text and
// returns the parsed proposals. Invalid blocks are stripped and skipped. The
// function never fails.
func Extract(text string) (string, []Proposal) {
	var (
		segments []string
		out      []Proposal
		cursor   = text
	)
	for len(out) < MaxPerMessage {
		start := fence.Index(cursor, Fence)
		if start < 0 {
			segments = append(segments, cursor)
			break
		}
		segments = append(segments, cursor[:start])
		rest := cursor[start+len(Fence):]
		nl := strings.IndexAny(rest, "\r\n")
		if nl < 0 {
			break
		}
		bodyOffset := nl + 1
		if rest[nl] == '\r' && bodyOffset < len(rest) && rest[bodyOffset] == '\n' {
			bodyOffset++
		}
		body := rest[bodyOffset:]
		// The closing fence must start a line.
		end := strings.Index(body, "\n"+Closing)
		if end < 0 {
			break
		}
		if proposal, ok := parseBlock(body[:end]); ok {
			out = append(out, proposal)
		}
		// Skip the newline before the closing fence.
		cursor = body[end+1+len(Closing):]
	}
	visible := make([]string, 0, len(segments))
	for _, segment := range segments {
		if segment = strings.TrimSpace(segment); segment != "" {
			visible = append(visible, segment)
		}
	}
	return strings.Join(visible, "\n\n"), out
}

func parseBlock(raw string) (Proposal, bool) {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	head, html, ok := splitHeader(raw)
	if !ok {
		// Without a separator the block is either header-only (a file
		// publish or an update by id) or, in the oldest form, bare HTML.
		if fields := parseHeader(raw); fields["file"] != "" || fields["id"] != "" {
			head, html = raw, ""
		} else {
			head, html = "", raw
		}
	}
	fields := parseHeader(head)
	p := Proposal{
		ID:          strings.TrimSpace(fields["id"]),
		Key:         normalizeKey(fields["key"]),
		Title:       strings.TrimSpace(fields["title"]),
		Description: strings.TrimSpace(fields["description"]),
		File:        strings.TrimSpace(fields["file"]),
	}
	if len(p.ID) > maxIDLength {
		return Proposal{}, false
	}
	// An update by id keeps the stored type unless the block names one; a
	// new artifact defaults to html, or to image when the file is one.
	rawType := strings.TrimSpace(fields["type"])
	if rawType == "" && p.File != "" && IsImageFile(p.File) {
		rawType = TypeImage
	}
	if rawType != "" || p.ID == "" {
		kind, known := NormalizeType(rawType)
		if !known {
			return Proposal{}, false
		}
		p.Type = kind
	}
	if p.File != "" {
		// The file is read when the reply is captured, relative to the run's
		// working directory. An inline body next to it is ignored.
		return p, true
	}
	html = strings.TrimSpace(html)
	if IsImage(p.Type) {
		// An image has no inline form; without a file only an update by id
		// may change its metadata.
		return p, p.ID != "" && html == ""
	}
	if html == "" {
		// Only an update by id may change metadata without a body.
		return p, p.ID != ""
	}
	if len(html) > MaxHTMLBytes || !strings.Contains(html, "<") {
		return Proposal{}, false
	}
	p.HTML = html
	if p.Title == "" && p.ID == "" {
		p.Title = DeriveTitle(html)
	}
	return p, true
}

// splitHeader finds the first line that is exactly '---' and separates the
// metadata from the HTML body.
func splitHeader(raw string) (string, string, bool) {
	offset := 0
	for offset <= len(raw) {
		next := strings.IndexByte(raw[offset:], '\n')
		lineEnd := len(raw)
		if next >= 0 {
			lineEnd = offset + next
		}
		if strings.TrimSpace(raw[offset:lineEnd]) == "---" {
			bodyStart := lineEnd
			if bodyStart < len(raw) && raw[bodyStart] == '\n' {
				bodyStart++
			}
			return raw[:offset], raw[bodyStart:], true
		}
		if next < 0 {
			break
		}
		offset = lineEnd + 1
	}
	return "", raw, false
}

func parseHeader(head string) map[string]string {
	fields := make(map[string]string)
	for _, line := range strings.Split(head, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(line[:colon]))
		switch key {
		case "id", "key", "type", "title", "description", "file":
			fields[key] = strings.TrimSpace(line[colon+1:])
		}
	}
	return fields
}

func normalizeKey(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	lastDash := false
	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastDash = false
		default:
			if !lastDash && b.Len() > 0 {
				b.WriteByte('-')
				lastDash = true
			}
		}
		if b.Len() >= 80 {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

// DeriveTitle extracts a <title> or first <h1> as a fallback. It is deliberately
// a small text scan, not an HTML parser: the value is only a label.
func DeriveTitle(html string) string {
	lower := strings.ToLower(html)
	for _, tag := range []string{"title", "h1"} {
		open := "<" + tag
		if start := strings.Index(lower, open); start >= 0 {
			if end := strings.Index(lower[start:], ">"); end >= 0 {
				begin := start + end + 1
				if close := strings.Index(lower[begin:], "</"+tag+">"); close >= 0 {
					text := stripTags(html[begin : begin+close])
					if text = strings.TrimSpace(text); text != "" {
						return clip(text, 120)
					}
				}
			}
		}
	}
	return "Untitled artifact"
}

// TitleFromFile is the fallback title of an image published without one: the
// file's base name without its extension, with dashes and underscores read
// as spaces.
func TitleFromFile(name string) string {
	base := path.Base(strings.ReplaceAll(strings.TrimSpace(name), `\`, "/"))
	base = strings.TrimSuffix(base, path.Ext(base))
	base = strings.Join(strings.Fields(strings.NewReplacer("-", " ", "_", " ").Replace(base)), " ")
	if base == "" || base == "." || base == "/" {
		return "Untitled image"
	}
	return clip(base, 120)
}

func stripTags(s string) string {
	var b strings.Builder
	inTag := false
	for _, r := range s {
		switch r {
		case '<':
			inTag = true
		case '>':
			inTag = false
		default:
			if !inTag {
				b.WriteRune(r)
			}
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func clip(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return strings.TrimSpace(string(r[:max])) + "…"
}
