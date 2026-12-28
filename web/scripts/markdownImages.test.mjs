import test from "node:test";
import assert from "node:assert/strict";
import { diagramMayFetch, imageLink } from "../src/lib/markdownImages.ts";

test("a web image becomes a link that names its host", () => {
  assert.deepEqual(imageLink("https://evil.test/p.png?d=ABC-12%20total%20400", "chart"), {
    href: "https://evil.test/p.png?d=ABC-12%20total%20400",
    host: "evil.test",
    label: "chart",
  });
  assert.equal(imageLink("http://example.test:8080/a.png", "").host, "example.test:8080");
});

test("an image without a web address is plain text, never a link", () => {
  for (const src of ["data:image/png;base64,AAAA", "javascript:alert(1)", "/api/x.png", "x.png", "", undefined, 42]) {
    assert.equal(imageLink(src, "alt").href, undefined, String(src));
  }
});

test("alt text is trimmed onto one line", () => {
  assert.equal(imageLink("https://a.test/x", "  two\n lines \t").label, "two lines");
  assert.equal(imageLink("https://a.test/x", undefined).label, "");
});

test("a diagram that could load something from outside is held", () => {
  const url = "https://evil.test/x";
  for (const source of [
    `flowchart TD\n A@{ img: "${url}", w: 60 }`,
    `flowchart TD\n A@{ "\\x69mg": "${url}" }`,
    `flowchart TD\n A@{ "im\\\ng": "${url}" }`,
    `flowchart TD\n A@{ i%%{init: {}}%%mg: "${url}" }`,
    `flowchart TD\n A["<img src='${url}'>"]`,
    `flowchart TD\n A["#60;video poster='${url}'>"]`,
    `flowchart TD\n A["<table background='${url}'><tr><td>x</td></tr></table>"]`,
    `flowchart TD\n A["<input type=image src='${url}'>"]`,
    `classDiagram\n class A { ~video src=${url}~ }`,
    `%%{init: {"themeCSS": ".node{background:url(${url})}"}}%%\nflowchart TD\n A-->B`,
    `%%{init: {"themeCSS": "@import '${url}';"}}%%\nflowchart TD\n A-->B`,
    `---\nconfig:\n  themeCSS: ".node{background:\\75rl(${url})}"\n---\nflowchart TD\n A-->B`,
    `flowchart TD\n A-->B\n style A background:#117;rl('${url}')`,
    `flowchart TD\n A-->B\n style A background:image-set('${url}' 1x)`,
  ]) {
    assert.equal(diagramMayFetch(source), true, source);
  }
});

test("an ordinary diagram is drawn at once", () => {
  for (const source of [
    "flowchart TD\n A[Build image] -->|yes| B{Done?}\n B <--> C\n style A fill:#333;",
    'flowchart LR\n A["first<br/>second<br>third\\nnext"] --> B["<b>x</b> #quot;y#quot; #35;1"]\n click A href "https://a.test/"',
    "sequenceDiagram\n A->>B: GET https://a.test/x\n B-->>A: 200",
    "classDiagram\n class A { +List~int~ items\n +address() string }",
    '%%{init: {"theme": "base"}}%%\npie title Cost\n "a" : 3',
    "%% a comment\nstateDiagram-v2\n [*] --> queued",
  ]) {
    assert.equal(diagramMayFetch(source), false, source);
  }
});
