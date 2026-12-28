package transcript

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func testImageBase64(size int) string {
	data := make([]byte, size)
	for i := range data {
		data[i] = byte('a' + i%26)
	}
	return base64.StdEncoding.EncodeToString(data)
}

func TestReplaceImageBlocks(t *testing.T) {
	png := testImageBase64(345 * 1024)
	small := testImageBase64(3)

	content := fmt.Sprintf(`[{"type":"text","text":"before"},`+
		`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"%s"}},`+
		`{"type":"image","source":{"type":"base64","media_type":"image/jpeg","data":"%s"}}]`, png, small)
	got, changed := ReplaceImageBlocks(content)
	if !changed {
		t.Fatal("ReplaceImageBlocks left image blocks untouched")
	}
	want := `[{"type":"text","text":"before"},` +
		`{"type":"text","text":"[image: PNG, 345 KB]"},` +
		`{"type":"text","text":"[image: JPEG, 3 B]"}]`
	if got != want {
		t.Fatalf("ReplaceImageBlocks = %s\nwant %s", got, want)
	}
	if strings.Contains(got, png[:64]) || strings.Contains(got, `"base64"`) {
		t.Fatalf("replaced content still holds image data: %s", got)
	}
	if again, changed := ReplaceImageBlocks(got); changed || again != got {
		t.Fatalf("second ReplaceImageBlocks changed the row: %q", again)
	}

	// A tool error wrapper is a JSON object around the content array.
	wrapped := fmt.Sprintf(`{"error":true,"content":[{"type":"image","source":{"type":"base64","media_type":"image/webp","data":"%s"}}]}`, small)
	got, changed = ReplaceImageBlocks(wrapped)
	if !changed {
		t.Fatal("ReplaceImageBlocks left a wrapped image block untouched")
	}
	if want := `{"error":true,"content":[{"type":"text","text":"[image: WEBP, 3 B]"}]}`; got != want {
		t.Fatalf("ReplaceImageBlocks(wrapped) = %s, want %s", got, want)
	}

	// Other image block shapes are recognized too: Codex input_image, OpenCode
	// tool files and user uploads, and MCP image results.
	for name, block := range map[string]string{
		"codex input_image": fmt.Sprintf(`{"type":"input_image","image_url":"data:image/png;base64,%s","detail":"original"}`, small),
		"codex image_url":   fmt.Sprintf(`{"type":"image_url","image_url":{"url":"data:image/png;base64,%s"}}`, small),
		"opencode file":     fmt.Sprintf(`{"type":"file","uri":"data:image/png;base64,%s","mime":"image/png"}`, small),
		"opencode user":     fmt.Sprintf(`{"data":"%s","mime":"image/png","name":"shot.png"}`, small),
		"mcp image":         fmt.Sprintf(`{"type":"image","data":"%s","mimeType":"image/png"}`, small),
	} {
		if p, ok := imageBlockPlaceholder([]byte(block)); !ok || p != "[image: PNG, 3 B]" {
			t.Errorf("%s placeholder = %q, %v; want [image: PNG, 3 B]", name, p, ok)
		}
		got, changed := ReplaceImageBlocks("[" + block + "]")
		if !changed || got != `[{"type":"text","text":"[image: PNG, 3 B]"}]` {
			t.Errorf("%s ReplaceImageBlocks = %q, %v", name, got, changed)
		}
	}

	for name, content := range map[string]string{
		"plain text":   "the base64 image was " + png[:64],
		"text json":    `[{"type":"text","text":"no image here"}]`,
		"invalid json": `[{"type":"image",`,
		"not an image": `{"type":"image","source":{"type":"url","url":"https://example.test/a.png"}}`,
		"placeholder":  `[{"type":"text","text":"[image: PNG, 345 KB]"}]`,
	} {
		got, changed := ReplaceImageBlocks(content)
		if changed || got != content {
			t.Errorf("%s changed: %q", name, got)
		}
	}
}

func TestImagePlaceholderFormatting(t *testing.T) {
	cases := []struct {
		mime string
		size int
		want string
	}{
		{"image/png", 345 * 1024, "[image: PNG, 345 KB]"},
		{"image/jpeg", 3, "[image: JPEG, 3 B]"},
		{"image/webp", 1 << 20, "[image: WEBP, 1.0 MB]"},
		{"image/svg+xml", 1500, "[image: SVG, 1 KB]"},
	}
	for _, c := range cases {
		if got := imagePlaceholder(c.mime, int64(c.size)); got != c.want {
			t.Errorf("imagePlaceholder(%s, %d) = %q, want %q", c.mime, c.size, got, c.want)
		}
	}
	if got := base64DecodedLen(testImageBase64(100)); got != 100 {
		t.Errorf("base64DecodedLen(100 bytes) = %d", got)
	}
}

func TestClaudeImageBlocksBecomePlaceholders(t *testing.T) {
	b64 := testImageBase64(12 * 1024)
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)

	toolLine := fmt.Sprintf(`{"type":"user","uuid":"u-img","timestamp":"2026-12-17T09:00:00Z",`+
		`"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1",`+
		`"content":[{"type":"text","text":"shot"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"%s"}}]}]}}`, b64)
	msgs := parseClaudeLine([]byte(toolLine), at)
	if len(msgs) != 1 || msgs[0].Kind != model.KindToolResult {
		t.Fatalf("tool result messages = %+v", msgs)
	}
	want := `[{"type":"text","text":"shot"},{"type":"text","text":"[image: PNG, 12 KB]"}]`
	if msgs[0].Content != want {
		t.Fatalf("tool result content = %s\nwant %s", msgs[0].Content, want)
	}
	if strings.Contains(msgs[0].Content, b64[:64]) || strings.Contains(msgs[0].Content, "base64") {
		t.Fatalf("tool result kept image data: %s", msgs[0].Content)
	}

	errLine := fmt.Sprintf(`{"type":"user","uuid":"u-err","timestamp":"2026-12-17T09:00:01Z",`+
		`"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t2","is_error":true,`+
		`"content":[{"type":"image","source":{"type":"base64","media_type":"image/jpeg","data":"%s"}}]}]}}`, b64)
	msgs = parseClaudeLine([]byte(errLine), at)
	if len(msgs) != 1 || msgs[0].Content != `{"error":true,"content":[{"type":"text","text":"[image: JPEG, 12 KB]"}]}` {
		t.Fatalf("error tool result = %+v", msgs)
	}

	userLine := fmt.Sprintf(`{"type":"user","uuid":"u-pic","timestamp":"2026-12-17T09:00:02Z",`+
		`"message":{"role":"user","content":[{"type":"text","text":"look"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"%s"}}]}}`, b64)
	msgs = parseClaudeLine([]byte(userLine), at)
	if len(msgs) != 2 || msgs[1].Content != "[image: PNG, 12 KB]" || msgs[1].Kind != model.KindText {
		t.Fatalf("user image messages = %+v", msgs)
	}
}

func TestCodexImageBlocksBecomePlaceholders(t *testing.T) {
	b64 := testImageBase64(12 * 1024)
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)

	outputLine := fmt.Sprintf(`{"timestamp":"2026-12-17T09:00:00Z","type":"response_item",`+
		`"payload":{"type":"custom_tool_call_output","call_id":"c1","output":[`+
		`{"type":"input_text","text":"Image read"},`+
		`{"type":"input_image","image_url":"data:image/jpeg;base64,%s","detail":"original"}]}}`, b64)
	msgs := parseCodexLine([]byte(outputLine), at, 0)
	if len(msgs) != 1 || msgs[0].Kind != model.KindToolResult {
		t.Fatalf("codex output = %+v", msgs)
	}
	if want := "Image read\n[image: JPEG, 12 KB]"; msgs[0].Content != want {
		t.Fatalf("codex output content = %q, want %q", msgs[0].Content, want)
	}
	if strings.Contains(msgs[0].Content, b64[:64]) {
		t.Fatal("codex output kept image data")
	}

	messageLine := fmt.Sprintf(`{"timestamp":"2026-12-17T09:00:01Z","type":"response_item",`+
		`"payload":{"type":"message","id":"m1","role":"user","content":[`+
		`{"type":"input_text","text":"look"},`+
		`{"type":"input_image","image_url":"data:image/png;base64,%s"}]}}`, b64)
	msgs = parseCodexLine([]byte(messageLine), at, 0)
	if len(msgs) != 1 || msgs[0].Content != "look\n\n[image: PNG, 12 KB]" {
		t.Fatalf("codex message = %+v", msgs)
	}
}

func TestOpenCodeImageBlocksBecomePlaceholders(t *testing.T) {
	b64 := testImageBase64(12 * 1024)
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)

	userRow := fmt.Sprintf(`{"text":"look at this","files":[`+
		`{"data":"%s","mime":"image/png","name":"shot.png"}]}`, b64)
	msgs, done := opencodeV2Messages("m-user", "user", userRow, at)
	if !done || len(msgs) != 1 || msgs[0].Content != "look at this\n\n[image: PNG, 12 KB]" {
		t.Fatalf("opencode user image = %+v done=%v", msgs, done)
	}
	if strings.Contains(msgs[0].Content, b64[:64]) {
		t.Fatal("opencode user image kept image data")
	}

	toolRow := fmt.Sprintf(`{"time":{"completed":1},"content":[`+
		`{"type":"tool","name":"read","state":{"status":"completed","input":{"filePath":"a.png"},`+
		`"content":[{"type":"text","text":"Image read successfully"},`+
		`{"type":"file","uri":"data:image/png;base64,%s","mime":"image/png"}]}}]}`, b64)
	msgs, done = opencodeV2Messages("m-tool", "assistant", toolRow, at)
	if !done {
		t.Fatal("completed assistant row was not done")
	}
	var result string
	for _, m := range msgs {
		if m.Kind == model.KindToolResult {
			result = m.Content
		}
	}
	if result != "Image read successfully\n[image: PNG, 12 KB]" {
		t.Fatalf("opencode tool result = %q", result)
	}

	legacyTool := fmt.Sprintf(`{"type":"tool","tool":"read","callID":"c1",`+
		`"state":{"status":"completed","input":{},"output":"Image read successfully",`+
		`"attachments":[{"type":"file","mime":"image/png","url":"data:image/png;base64,%s"}]}}`, b64)
	msgs = opencodeMessages("p-tool", legacyTool, model.RoleAssistant, at)
	var legacyResult string
	for _, m := range msgs {
		if m.Kind == model.KindToolResult {
			legacyResult = m.Content
		}
	}
	if legacyResult != "Image read successfully\n[image: PNG, 12 KB]" {
		t.Fatalf("legacy opencode tool result = %q", legacyResult)
	}

	legacyFile := fmt.Sprintf(`{"type":"file","mime":"image/png","filename":"shot.png",`+
		`"url":"data:image/png;base64,%s"}`, b64)
	msgs = opencodeMessages("p-file", legacyFile, model.RoleUser, at)
	if len(msgs) != 1 || msgs[0].Content != "[image: PNG, 12 KB]" {
		t.Fatalf("legacy opencode file = %+v", msgs)
	}
}
