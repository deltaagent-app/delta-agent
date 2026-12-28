package transcript

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// Image blocks in transcripts carry their pixels as base64 text. Stored whole
// they bloat message.content, its full-text index and every backup, and the
// conversation view prints them as gibberish. The adapters replace each image
// block with a short text placeholder; ReplaceImageBlocks does the same for
// rows stored before that.

// ReplaceImageBlocks replaces every base64 image block in content (a stored
// JSON document, such as a tool result's structured content) with a text block
// holding "[image: TYPE, SIZE]". It returns false when content is not JSON or
// holds no image block, leaving it untouched.
func ReplaceImageBlocks(content string) (string, bool) {
	out, changed := replaceImageBlocksJSON([]byte(content))
	if !changed {
		return content, false
	}
	return string(out), true
}

func replaceImageBlocksJSON(raw []byte) ([]byte, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return raw, false
	}
	switch trimmed[0] {
	case '{':
		if placeholder, ok := imageBlockPlaceholder(trimmed); ok {
			return textBlockJSON(placeholder), true
		}
		return replaceObjectImages(raw)
	case '[':
		return replaceArrayImages(raw)
	default:
		return raw, false
	}
}

func replaceArrayImages(raw []byte) ([]byte, bool) {
	trimmed := bytes.TrimSpace(raw)
	var items []json.RawMessage
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return raw, false
	}
	changed := false
	for i, item := range items {
		next, ch := replaceImageBlocksJSON(item)
		if ch {
			items[i] = bytes.TrimSpace(next)
			changed = true
		}
	}
	if !changed {
		return raw, false
	}
	var out bytes.Buffer
	out.WriteByte('[')
	for i, item := range items {
		if i > 0 {
			out.WriteByte(',')
		}
		out.Write(item)
	}
	out.WriteByte(']')
	return out.Bytes(), true
}

func replaceObjectImages(raw []byte) ([]byte, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return raw, false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil {
		return raw, false
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return raw, false
	}
	var out bytes.Buffer
	out.WriteByte('{')
	changed := false
	first := true
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return raw, false
		}
		key, ok := keyTok.(string)
		if !ok {
			return raw, false
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return raw, false
		}
		next, ch := replaceImageBlocksJSON(value)
		if ch {
			value = next
			changed = true
		}
		if !first {
			out.WriteByte(',')
		}
		first = false
		encodedKey, _ := json.Marshal(key)
		out.Write(encodedKey)
		out.WriteByte(':')
		out.Write(bytes.TrimSpace(value))
	}
	if _, err := dec.Token(); err != nil {
		return raw, false
	}
	if !changed {
		return raw, false
	}
	out.WriteByte('}')
	return out.Bytes(), true
}

type textBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func textBlockJSON(text string) []byte {
	encoded, _ := json.Marshal(textBlock{Type: "text", Text: text})
	return encoded
}

// imageBlockPlaceholder recognizes the image block shapes the adapters and
// tools write, returning the placeholder that replaces the block.
func imageBlockPlaceholder(raw []byte) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return "", false
	}
	var block struct {
		Type   string `json:"type"`
		Source *struct {
			Type      string `json:"type"`
			MediaType string `json:"media_type"`
			Data      string `json:"data"`
		} `json:"source"`
		Data      string          `json:"data"`
		Mime      string          `json:"mime"`
		MimeType  string          `json:"mimeType"`
		MediaType string          `json:"media_type"`
		URL       string          `json:"url"`
		URI       string          `json:"uri"`
		ImageURL  json.RawMessage `json:"image_url"`
	}
	if err := json.Unmarshal(trimmed, &block); err != nil {
		return "", false
	}
	mediaType := firstNonEmpty(block.MimeType, block.Mime, block.MediaType)

	switch block.Type {
	case "image":
		if block.Source != nil && block.Source.Data != "" && !isPlaceholderData(block.Source.Data) {
			media := firstNonEmpty(block.Source.MediaType, mediaType)
			if media == "" {
				return "", false
			}
			return imagePlaceholder(media, base64DecodedLen(block.Source.Data)), true
		}
		if block.Data != "" && isImageMime(mediaType) && !isPlaceholderData(block.Data) {
			return imagePlaceholder(mediaType, base64DecodedLen(block.Data)), true
		}
	case "input_image", "image_url":
		if len(block.ImageURL) > 0 {
			if placeholder, ok := placeholderFromImageURL(block.ImageURL); ok {
				return placeholder, true
			}
		}
		if placeholder, ok := placeholderFromDataURL(firstNonEmpty(block.URI, block.URL)); ok {
			return placeholder, true
		}
		if block.Data != "" && isImageMime(mediaType) && !isPlaceholderData(block.Data) {
			return imagePlaceholder(mediaType, base64DecodedLen(block.Data)), true
		}
	case "file":
		if placeholder, ok := placeholderFromDataURL(firstNonEmpty(block.URI, block.URL)); ok {
			return placeholder, true
		}
		if block.Data != "" && isImageMime(mediaType) && !isPlaceholderData(block.Data) {
			return imagePlaceholder(mediaType, base64DecodedLen(block.Data)), true
		}
	}

	// OpenCode user uploads and MCP image results may have no type field: an
	// inline data payload with an image mime is an image block too.
	if block.Data != "" && isImageMime(mediaType) && !isPlaceholderData(block.Data) {
		return imagePlaceholder(mediaType, base64DecodedLen(block.Data)), true
	}
	if placeholder, ok := placeholderFromDataURL(firstNonEmpty(block.URI, block.URL)); ok {
		return placeholder, true
	}
	if len(block.ImageURL) > 0 {
		if placeholder, ok := placeholderFromImageURL(block.ImageURL); ok {
			return placeholder, true
		}
	}
	return "", false
}

func placeholderFromImageURL(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", false
	}
	if trimmed[0] == '"' {
		var url string
		if json.Unmarshal(trimmed, &url) == nil {
			return placeholderFromDataURL(url)
		}
		return "", false
	}
	if trimmed[0] == '{' {
		var wrapped struct {
			URL string `json:"url"`
		}
		if json.Unmarshal(trimmed, &wrapped) == nil {
			return placeholderFromDataURL(wrapped.URL)
		}
	}
	return "", false
}

func placeholderFromDataURL(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(strings.ToLower(raw), "data:") {
		return "", false
	}
	comma := strings.IndexByte(raw, ',')
	if comma < 0 {
		return "", false
	}
	meta := raw[len("data:"):comma]
	parts := strings.Split(meta, ";")
	if len(parts) < 2 {
		return "", false
	}
	isBase64 := false
	for _, part := range parts[1:] {
		if strings.EqualFold(strings.TrimSpace(part), "base64") {
			isBase64 = true
			break
		}
	}
	mediaType := strings.TrimSpace(parts[0])
	if !isBase64 || !isImageMime(mediaType) {
		return "", false
	}
	data := raw[comma+1:]
	if isPlaceholderData(data) {
		return "", false
	}
	return imagePlaceholder(mediaType, base64DecodedLen(data)), true
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func isImageMime(mime string) bool {
	mime = strings.TrimSpace(mime)
	if i := strings.IndexAny(mime, ";,"); i >= 0 {
		mime = mime[:i]
	}
	return strings.HasPrefix(strings.ToLower(mime), "image/")
}

func isPlaceholderData(data string) bool {
	return strings.HasPrefix(strings.TrimSpace(data), "[image:")
}

// base64DecodedLen returns the decoded byte length of base64 text without
// decoding (and copying) the data itself.
func base64DecodedLen(data string) int64 {
	var n, padding int64
	for i := 0; i < len(data); i++ {
		switch data[i] {
		case ' ', '\t', '\n', '\r':
			continue
		case '=':
			padding++
		}
		n++
	}
	if n == 0 {
		return 0
	}
	var size int64
	if n%4 == 0 {
		size = n/4*3 - padding
	} else {
		size = n/4*3 + (n%4)*3/4
	}
	if size < 0 {
		return 0
	}
	return size
}

func imagePlaceholder(mediaType string, decodedBytes int64) string {
	return fmt.Sprintf("[image: %s, %s]", mediaTypeLabel(mediaType), imageSizeText(decodedBytes))
}

func mediaTypeLabel(mediaType string) string {
	mime := strings.ToLower(strings.TrimSpace(mediaType))
	if i := strings.IndexAny(mime, ";,"); i >= 0 {
		mime = mime[:i]
	}
	mime = strings.TrimPrefix(mime, "image/")
	switch mime {
	case "":
		return "IMAGE"
	case "svg+xml":
		return "SVG"
	case "x-icon", "vnd.microsoft.icon":
		return "ICO"
	case "jpeg", "jpg":
		return "JPEG"
	default:
		return strings.ToUpper(mime)
	}
}

func imageSizeText(n int64) string {
	if n < 0 {
		n = 0
	}
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d KB", (n+512)/1024)
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// contentBlockText extracts a content block's text, or the placeholder of an
// image block. It is shared by the adapters that flatten block arrays into
// text.
func contentBlockText(raw json.RawMessage) (string, bool) {
	if placeholder, ok := imageBlockPlaceholder(raw); ok {
		return placeholder, true
	}
	var block struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &block); err == nil && block.Text != "" {
		return block.Text, true
	}
	return "", false
}
