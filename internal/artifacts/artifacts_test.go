package artifacts

import (
	"strings"
	"testing"
)

func TestExtractParsesHTMLWithInnerCodeFence(t *testing.T) {
	html := "<!doctype html><html><head><title>Demo</title></head><body>" +
		"<pre>```go\nfmt.Println(\"hi\")\n```</pre></body></html>"
	text := "Here is the page.\n\n" +
		"````delta-agent:artifact\n" +
		"key: demo-page\n" +
		"type: html\n" +
		"title: Demo page\n" +
		"description: A small interactive page\n" +
		"---\n" +
		html +
		"\n````\n"

	clean, proposals := Extract(text)
	if strings.Contains(clean, "delta-agent:artifact") {
		t.Fatalf("fence not stripped: %q", clean)
	}
	if !strings.Contains(clean, "Here is the page.") {
		t.Fatalf("visible text lost: %q", clean)
	}
	if len(proposals) != 1 {
		t.Fatalf("proposals = %+v", proposals)
	}
	p := proposals[0]
	if p.Key != "demo-page" || p.Type != TypeHTML || p.Title != "Demo page" ||
		p.Description != "A small interactive page" {
		t.Fatalf("metadata = %+v", p)
	}
	if !strings.Contains(p.HTML, "```go") {
		t.Fatalf("HTML body lost its inner fence: %q", p.HTML)
	}
}

func TestExtractMultipleBlocksAndAliases(t *testing.T) {
	text := "````delta-agent:artifact\n" +
		"type: presentation\n" +
		"title: Q4\n" +
		"---\n" +
		"<html><body>slide</body></html>\n" +
		"````\n\n" +
		"````delta-agent:artifact\n" +
		"type: board\n" +
		"description: Sketch\n" +
		"---\n" +
		"<html><body><h1>Planning board</h1></body></html>\n" +
		"````\n"
	clean, proposals := Extract(text)
	if strings.TrimSpace(clean) != "" {
		t.Fatalf("visible text = %q", clean)
	}
	if len(proposals) != 2 {
		t.Fatalf("proposals = %+v", proposals)
	}
	if proposals[0].Type != TypeSlides || proposals[0].Title != "Q4" {
		t.Fatalf("slide = %+v", proposals[0])
	}
	if proposals[1].Type != TypeWhiteboard || proposals[1].Title != "Planning board" {
		t.Fatalf("whiteboard title = %+v", proposals[1])
	}
}

func TestExtractHandlesCRLFAndSkipsEmpty(t *testing.T) {
	text := "````delta-agent:artifact\r\n" +
		"type: doc\r\n" +
		"---\r\n" +
		"   \r\n" +
		"````\r\n"
	_, proposals := Extract(text)
	if len(proposals) != 0 {
		t.Fatalf("empty artifact produced proposals: %+v", proposals)
	}
}

func TestExtractStopsAtPerMessageCap(t *testing.T) {
	var b strings.Builder
	for i := 0; i < MaxPerMessage+2; i++ {
		b.WriteString("````delta-agent:artifact\n")
		b.WriteString("type: html\n")
		b.WriteString("title: Page\n")
		b.WriteString("---\n")
		b.WriteString("<html><body>page</body></html>\n")
		b.WriteString("````\n")
	}
	_, proposals := Extract(b.String())
	if len(proposals) != MaxPerMessage {
		t.Fatalf("proposals = %d, want %d", len(proposals), MaxPerMessage)
	}
}

func TestExtractRejectsPlaceholderBody(t *testing.T) {
	text := "````delta-agent:artifact\ntype: html\ntitle: …\n---\n…\n````"
	if _, proposals := Extract(text); len(proposals) != 0 {
		t.Fatalf("placeholder artifact was accepted: %+v", proposals)
	}
}

func TestExtractRejectsOversizedAndUnknownTypes(t *testing.T) {
	huge := strings.Repeat("x", MaxHTMLBytes+1)
	text := "````delta-agent:artifact\n" +
		"type: html\n" +
		"---\n" + huge + "\n````\n" +
		"````delta-agent:artifact\n" +
		"type: hologram\n" +
		"---\n<html></html>\n````\n"
	_, proposals := Extract(text)
	if len(proposals) != 0 {
		t.Fatalf("invalid artifacts were accepted: %+v", proposals)
	}
}

func TestCompleteRequiresClosingFence(t *testing.T) {
	if Complete("````delta-agent:artifact\ntype: html\n---\n<html>") {
		t.Fatal("incomplete block reported complete")
	}
	if !Complete("````delta-agent:artifact\ntype: html\n---\n<html></html>\n````") {
		t.Fatal("complete block reported incomplete")
	}
}

func TestNormalizeType(t *testing.T) {
	cases := map[string]string{
		"":              TypeHTML,
		"page":          TypeHTML,
		"document":      TypeDoc,
		"deck":          TypeSlides,
		"design-system": TypeDesign,
		"board":         TypeWhiteboard,
		"screenshot":    TypeImage,
		"picture":       TypeImage,
	}
	for input, want := range cases {
		got, ok := NormalizeType(input)
		if !ok || got != want {
			t.Errorf("NormalizeType(%q) = %q, %v; want %q", input, got, ok, want)
		}
	}
	if _, ok := NormalizeType("hologram"); ok {
		t.Error("unknown type accepted")
	}
}

func TestExtractImageBlocks(t *testing.T) {
	text := "````delta-agent:artifact\nkey: home\nfile: .delta-agent-artifacts/Home_Desktop.PNG\n````\n" +
		"````delta-agent:artifact\nkey: shot\ntype: screenshot\ntitle: Shot\nfile: shot.webp\n````\n" +
		"````delta-agent:artifact\nkey: inline\ntype: image\n---\n<img src=\"x.png\">\n````\n"
	_, got := Extract(text)
	if len(got) != 2 {
		t.Fatalf("proposals = %+v", got)
	}
	if got[0].Type != TypeImage || got[0].File != ".delta-agent-artifacts/Home_Desktop.PNG" {
		t.Fatalf("inferred image = %+v", got[0])
	}
	if got[1].Type != TypeImage || got[1].Title != "Shot" {
		t.Fatalf("aliased image = %+v", got[1])
	}
	// A metadata-only update by id needs no file.
	_, got = Extract("````delta-agent:artifact\nid: art_1\ntype: image\ntitle: Renamed\n````\n")
	if len(got) != 1 || got[0].Type != TypeImage || got[0].File != "" {
		t.Fatalf("metadata update = %+v", got)
	}
}

func TestTitleFromFile(t *testing.T) {
	for input, want := range map[string]string{
		".delta-agent-artifacts/home-desktop.png": "home desktop",
		"shots/Pricing_Page  v2.jpg":              "Pricing Page v2",
		"":                                        "Untitled image",
	} {
		if got := TitleFromFile(input); got != want {
			t.Errorf("TitleFromFile(%q) = %q, want %q", input, got, want)
		}
	}
}
