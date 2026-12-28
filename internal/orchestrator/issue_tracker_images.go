package orchestrator

import (
	"html"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/issuetracker"
	"deltaagent.app/delta-agent/internal/model"
)

// An issue filed from a private Agent thread can repeat text someone else
// wrote, and an image address in it can carry data. Work shows such images as
// links (IssueDescription), so the person who accepts the issue never sees one
// load. A tracker would load it, or have its image proxy or its own server
// fetch it, for everyone who opens the issue. The tracker therefore gets the
// images as links and the diagrams as source; the description in Delta Agent
// stays as it was filed.
//
// The rewrite works on the text and does not parse Markdown. Trackers extend
// Markdown each in their own way, so a parser here could take for code what
// the tracker shows as an image. The price is that a code sample holding an
// image changes in the tracker's copy too.

var (
	imageStartRE = regexp.MustCompile(`!\[(\s*\])?`)
	blankLineRE  = regexp.MustCompile(`\n[ \t]*\n`)
	// mediaTagRE finds the tags with attributes that GitHub and GitLab keep and
	// that load something, or (pre, code) name a language to draw.
	mediaTagRE = regexp.MustCompile(`(?i)<((?:img|image|picture|source|video|audio|pre|code)[\s/])`)
	// trackerFenceRE finds a code fence and what follows it on the line, wherever it
	// stands: a fence can open inside a quote, a list or a footnote.
	trackerFenceRE = regexp.MustCompile("(`{3,}|~{3,})([^`~\\n]*)")
)

// drawnLanguages are the code block languages a tracker draws instead of
// showing: Mermaid everywhere, on GitLab also PlantUML, Kroki's and
// json:table, whose cells can hold Markdown.
var drawnLanguages = map[string]bool{
	"mermaid": true, "plantuml": true, "c4plantuml": true, "table": true,
	"actdiag": true, "blockdiag": true, "bpmn": true, "bytefield": true, "d2": true, "dbml": true,
	"ditaa": true, "erd": true, "excalidraw": true, "graphviz": true, "nomnoml": true, "nwdiag": true,
	"packetdiag": true, "pikchr": true, "rackdiag": true, "seqdiag": true, "structurizr": true,
	"svgbob": true, "umlet": true, "vega": true, "vegalite": true, "wavedrom": true,
}

// trackerBody is the description as the tracker gets it: unchanged, except
// for an issue filed from an Agent thread. The snapshot records this text, and
// applying it twice changes nothing, so the rewrite is not a remote edit on
// the next pull. Jira gets plain text, which loads nothing.
func trackerBody(provider, source, body string) string {
	if source != model.IssueSourceAgentThread || provider == issuetracker.Jira {
		return body
	}
	body = imagesAsLinks(body)
	body = mediaTagRE.ReplaceAllString(body, "< $1")
	body = trackerFenceRE.ReplaceAllStringFunc(body, fenceAsText)
	// The rewrite adds text; past the limit the next pull would clip it and
	// see an edit.
	return clipIssueBody(body)
}

// imagesAsLinks turns ![alt](address), ![alt][ref] and ![ref] into the word
// Image and a link. An "![" that no link can follow, as in Rust's vec![1],
// stays.
func imagesAsLinks(body string) string {
	defines := strings.Contains(body, "]:") // a link definition, which ![ref] needs
	var b strings.Builder
	for body != "" {
		// An image's text cannot span a blank line.
		para := body
		if at := blankLineRE.FindStringIndex(body); at != nil {
			para = body[:at[1]]
		}
		body = body[len(para):]
		end := max(strings.LastIndex(para, "]("), strings.LastIndex(para, "][")) + 1
		if defines {
			end = len(para)
		}
		b.WriteString(imageStartRE.ReplaceAllStringFunc(para[:end], func(m string) string {
			if strings.HasSuffix(m, "]") {
				return "Image: [link]" // no alt text: the link would be invisible
			}
			return "Image: ["
		}))
		b.WriteString(para[end:])
	}
	return b.String()
}

// fenceAsText makes a code block the tracker would draw show its source: the
// first word after the fence is its language.
func fenceAsText(fence string) string {
	info := strings.TrimLeft(fence, "`~")
	words := strings.FieldsFunc(strings.ToLower(html.UnescapeString(info)), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	if len(words) == 0 || words[0] == "text" {
		return fence
	}
	// Two words, for json:table.
	for _, w := range words[:min(len(words), 2)] {
		if drawnLanguages[w] {
			return fence[:len(fence)-len(info)] + "text " + strings.TrimLeft(info, " \t")
		}
	}
	return fence
}

// clipIssueBody cuts a body at what a description can hold.
func clipIssueBody(body string) string {
	const marker = "\n\n[truncated]"
	if len(body) <= maxIssueDescriptionBytes {
		return body
	}
	cut := maxIssueDescriptionBytes - len(marker)
	for cut > 0 && !utf8.RuneStart(body[cut]) {
		cut--
	}
	return body[:cut] + marker
}

// onlyReflowed reports that Linear merely wrote the body it was sent in its
// own Markdown style. For other issues the sync adopts that text once; here it
// would replace the description with the rewritten copy.
func onlyReflowed(provider string, iss *model.Issue, remote, sent string) bool {
	return provider == issuetracker.Linear && remote != sent &&
		trackerBody(provider, iss.Source, iss.Description) != iss.Description &&
		lettersAndDigits(remote) == lettersAndDigits(sent)
}

func lettersAndDigits(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r
		}
		return -1
	}, s)
}
