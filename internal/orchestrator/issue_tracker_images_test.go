package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/issuetracker"
	"deltaagent.app/delta-agent/internal/model"
)

func TestTrackerBody(t *testing.T) {
	const nothingToLoad = "Use `vec![1, 2]` and `#![allow(x)]`.\n\n[docs](//x.test)\n\n" +
		"```ts\nlet a: Array<Image>\n```\n\n```\nplain\n```"
	cases := []struct{ name, in, want string }{
		{"image", "See ![the plan](https://x.test/a.png?d=1 \"t\").", "See Image: [the plan](https://x.test/a.png?d=1 \"t\")."},
		{"no alt text", "![](https://x.test/a.png) ![ ][ref]", "Image: [link](https://x.test/a.png) Image: [link][ref]"},
		{"after an exclamation mark", "wow!![a](//x.test)", "wow!Image: [a](//x.test)"},
		{"alt text over two lines", "![a\nb](//x.test)", "Image: [a\nb](//x.test)"},
		{"image in a link", "[![a](//x.test/i)](//x.test)", "[Image: [a](//x.test/i)](//x.test)"},
		{"reference", "![plan]\n\n[plan]: https://x.test/a.png", "Image: [plan]\n\n[plan]: https://x.test/a.png"},
		{"in what may be code", "`![a](//x.test)`", "`Image: [a](//x.test)`"},
		{"html", "<IMG src=//x.test/a><img/src=//x.test/a>\n<picture><source\nsrcset=//x.test/a></picture>",
			"< IMG src=//x.test/a>< img/src=//x.test/a>\n<picture>< source\nsrcset=//x.test/a></picture>"},
		{"html diagram", `<pre lang="mermaid"><code>graph TD</code></pre>`, `< pre lang="mermaid"><code>graph TD</code></pre>`},
		{"mermaid", "```mermaid\ngraph TD\n```", "```text mermaid\ngraph TD\n```"},
		{"mermaid in a list", "- ~~~~ Mermaid {a=b}\n  graph TD\n  ~~~~", "- ~~~~text Mermaid {a=b}\n  graph TD\n  ~~~~"},
		{"mermaid by reference", "```mer&#109;aid\n```\n```&#32; mermaid\n```", "```text mer&#109;aid\n```\n```text &#32; mermaid\n```"},
		{"mermaid after a label with a fence", "[^~~~a]: ~~~mermaid", "[^~~~a]: ~~~text mermaid"},
		{"gitlab diagrams", "```plantuml\n```\n```json:table\n```", "```text plantuml\n```\n```text json:table\n```"},
		{"nothing to load", nothingToLoad, nothingToLoad},
	}
	for _, c := range cases {
		got := trackerBody(issuetracker.GitHub, model.IssueSourceAgentThread, c.in)
		if got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
		if again := trackerBody(issuetracker.GitHub, model.IssueSourceAgentThread, got); again != got {
			t.Errorf("%s: a second pass changed it: %q", c.name, again)
		}
		for _, source := range []string{model.IssueSourceHuman, model.IssueSourceAgent, model.IssueSourceTracker} {
			if other := trackerBody(issuetracker.GitHub, source, c.in); other != c.in {
				t.Errorf("%s: an issue from %s was rewritten: %q", c.name, source, other)
			}
		}
		if jira := trackerBody(issuetracker.Jira, model.IssueSourceAgentThread, c.in); jira != c.in {
			t.Errorf("%s: Jira's plain text was rewritten: %q", c.name, jira)
		}
	}
	full := strings.Repeat("![a](b)\n", maxIssueDescriptionBytes/8)
	got := trackerBody(issuetracker.GitHub, model.IssueSourceAgentThread, full)
	if n := normalizeRemote(issuetracker.RemoteIssue{Body: got}); len(got) > maxIssueDescriptionBytes || n.Body != got {
		t.Errorf("a full description comes back different: %d bytes sent, %d read", len(got), len(n.Body))
	}
}

const briefWithImages = "Context ![plan](https://x.test/a.png?d=1)\n\n```mermaid\ngraph TD\n```\n\n* one"

const briefAsSent = "Context Image: [plan](https://x.test/a.png?d=1)\n\n```text mermaid\ngraph TD\n```\n\n* one"

// exportBrief files a brief from an Agent thread, accepts it and exports it.
func exportBrief(t *testing.T, o *Orchestrator, projectID string) *model.Issue {
	t.Helper()
	p := proposal("k1", "Fix the login")
	p.Description = briefWithImages
	filed := fileProposals(t, o, chatOwner, testThread(t, o), projectID, p)[0]
	if filed.Err != nil {
		t.Fatal(filed.Err)
	}
	if _, err := o.AcceptIssue(t.Context(), projectID, filed.Issue.ID, model.IssueTodo); err != nil {
		t.Fatalf("AcceptIssue: %v", err)
	}
	o.FlushIssueTrackers(t.Context())
	iss, err := o.st.GetIssue(t.Context(), filed.Issue.ID)
	if err != nil || iss.External == nil {
		t.Fatalf("not exported: %+v, %v", iss, err)
	}
	return iss
}

// The tracker gets an Agent-filed brief without images, and neither the pull
// nor a later push takes the rewritten text for an edit.
func TestIssueTrackerSendsNoImagesOfAgentBriefs(t *testing.T) {
	o, fake, projectID := withFakeTracker(t, true)
	ctx := t.Context()
	iss := exportBrief(t, o, projectID)
	remote := iss.External.ID
	if r := fake.get(remote); r.Body != briefAsSent {
		t.Fatalf("exported body = %q", r.Body)
	}
	description := func() string {
		t.Helper()
		cur, err := o.st.GetIssue(ctx, iss.ID)
		if err != nil {
			t.Fatal(err)
		}
		return cur.Description
	}

	// Pulled back unchanged, and again after a change to another field there.
	mustSync(t, o, projectID)
	fake.edit(remote, func(r *issuetracker.RemoteIssue) { r.Title = "Renamed upstream" })
	mustSync(t, o, projectID)
	if got := description(); got != briefWithImages {
		t.Fatalf("the pull changed the description: %q", got)
	}
	// Another field changed here, and the human's push: neither sends the body.
	if _, err := o.UpdateIssue(ctx, projectID, iss.ID, IssueInput{Title: strp("Renamed here")}); err != nil {
		t.Fatal(err)
	}
	o.FlushIssueTrackers(ctx)
	if _, err := o.IssueExternalAction(ctx, projectID, iss.ID, IssueExternalInput{Action: "push"}); err != nil {
		t.Fatal(err)
	}
	for _, u := range fakeUpdates(fake) {
		if u.Body != nil {
			t.Fatalf("an unchanged description was sent again: %q", *u.Body)
		}
	}
	// An edit here goes out without images too.
	if _, err := o.UpdateIssue(ctx, projectID, iss.ID, IssueInput{Description: strp("New ![b](//x.test/b)")}); err != nil {
		t.Fatal(err)
	}
	o.FlushIssueTrackers(ctx)
	if r := fake.get(remote); r.Body != "New Image: [b](//x.test/b)" {
		t.Fatalf("body after an edit = %q", r.Body)
	}
	// An edit there is adopted, and the image someone added there stays when
	// another field goes out.
	const theirs = "Theirs ![shot](https://tracker.test/shot.png)"
	fake.edit(remote, func(r *issuetracker.RemoteIssue) { r.Body = theirs })
	mustSync(t, o, projectID)
	if got := description(); got != theirs {
		t.Fatalf("a remote edit was not adopted: %q", got)
	}
	if _, err := o.UpdateIssue(ctx, projectID, iss.ID, IssueInput{Title: strp("Renamed again")}); err != nil {
		t.Fatal(err)
	}
	o.FlushIssueTrackers(ctx)
	if r := fake.get(remote); r.Title != "Renamed again" || r.Body != theirs {
		t.Fatalf("remote after an unrelated push = %+v", r)
	}
}

// linearLike is the fake tracker answering as Linear.
type linearLike struct{ *fakeTracker }

func (linearLike) Provider() string { return issuetracker.Linear }

// Linear writes the text it gets in its own Markdown style. That must not
// replace the brief with the rewritten copy, while a real edit still counts.
func TestIssueTrackerKeepsBriefLinearReflowed(t *testing.T) {
	o, fake, projectID := withFakeTracker(t, true)
	ctx := t.Context()
	iss := exportBrief(t, o, projectID)
	pull := func(body string) *model.Issue {
		t.Helper()
		r := fake.get(iss.External.ID)
		r.Body, r.UpdatedAt = body, time.Now()
		if _, err := o.pullIssue(context.WithoutCancel(ctx), linearLike{fake}, iss.ID, r); err != nil {
			t.Fatal(err)
		}
		cur, err := o.st.GetIssue(ctx, iss.ID)
		if err != nil {
			t.Fatal(err)
		}
		return cur
	}
	reflowed := strings.Replace(briefAsSent, "* one", "- one", 1)
	for range 2 {
		cur := pull(reflowed)
		if cur.Description != briefWithImages || parseSnapshot(cur.External.Snapshot).Body != briefAsSent {
			t.Fatalf("after Linear's rewrite: description %q, snapshot %s", cur.Description, cur.External.Snapshot)
		}
	}
	if cur := pull(reflowed + " and two"); cur.Description != reflowed+" and two" {
		t.Fatalf("an edit in Linear was not adopted: %q", cur.Description)
	}
}
