import test from "node:test";
import assert from "node:assert/strict";
const { MAX_ISSUE_FORM_LINK, issueForm, issueFormFits, issueFormUrl } = await import("../src/lib/issueForm.ts");

const github = "https://github.com/acme/platform/issues";
const gitlab = "https://gitlab.example.com/group/platform/-/issues";
const short = "**What happened**\n\n_Paste it here._\n\n**Environment**\n\n- Delta Agent: v1\n";

test("a form's link names the fields its tracker reads", () => {
  const form = new URL(issueFormUrl(`${github}/new/`, "Tasks hang", short));
  assert.equal(form.pathname, "/acme/platform/issues/new");
  assert.deepEqual([form.searchParams.get("title"), form.searchParams.get("body")], ["Tasks hang", short]);
  const lab = new URL(issueFormUrl(gitlab, "Tasks hang", short));
  assert.deepEqual([lab.searchParams.get("issue[title]"), lab.searchParams.get("issue[description]")], ["Tasks hang", short]);
  for (const bad of ["", "not a url", "ftp://x/issues"]) assert.equal(issueFormUrl(bad, "t", "b"), "");
});

test("the limit is on the link as a sign-in page encodes it again", () => {
  const room = MAX_ISSUE_FORM_LINK - encodeURIComponent(issueFormUrl(github, "t", "")).length;
  assert.equal(issueFormFits(issueFormUrl(github, "t", "a".repeat(room))), true);
  assert.equal(issueFormFits(issueFormUrl(github, "t", "a".repeat(room + 1))), false);
  // A line break is %0A in the link and %250A in the sign-in page's.
  assert.equal(issueFormFits(issueFormUrl(github, "t", "\n".repeat(Math.floor(room / 5)))), true);
  assert.equal(issueFormFits(issueFormUrl(github, "t", "\n".repeat(Math.floor(room / 5) + 1))), false);
});

test("a description too long for the link is left out, and said to be", () => {
  const fits = issueForm(github, "Tasks hang", `It hung.\n${short}`, short);
  assert.equal(fits.missing, "none");
  assert.match(new URL(fits.url).searchParams.get("body"), /^It hung\./);
  for (const tracker of [github, gitlab]) {
    for (const log of ["x".repeat(200_000), "12:00 level=ERROR msg=…\n".repeat(5000), "日志".repeat(3000)]) {
      const form = issueForm(tracker, "字".repeat(200), log + short, short);
      assert.equal(form.missing, "description");
      assert.equal(issueFormFits(form.url), true);
      const params = new URL(form.url).searchParams;
      assert.equal(params.get("body") ?? params.get("issue[description]"), short);
    }
  }
});

test("when even the short text is too long, the form opens empty", () => {
  const form = issueForm(github, "t".repeat(9000), short, short);
  assert.equal(form.missing, "all");
  assert.equal(issueFormFits(form.url), true);
  assert.equal(new URL(form.url).searchParams.get("title"), "");
  assert.deepEqual(issueForm("", "t", "x".repeat(9000), short), { url: "", missing: "none" });
});
