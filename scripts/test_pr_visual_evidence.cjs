const test = require("node:test");
const assert = require("node:assert/strict");
const { spawnSync } = require("node:child_process");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");

const scriptPath = path.join(__dirname, "check_pr_visual_evidence.sh");

function runCheck({ files, body, author = "contributor" }) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "tollarch-vis-test-"));
  try {
    const filesPath = path.join(dir, "files.txt");
    const bodyPath = path.join(dir, "body.md");
    fs.writeFileSync(filesPath, files.join("\n") + "\n", "utf8");
    fs.writeFileSync(bodyPath, body, "utf8");
    return spawnSync(
      "sh",
      [scriptPath, "--files", filesPath, "--body-file", bodyPath, "--author", author],
      { encoding: "utf8" },
    );
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
}

test("passes backend-only and markdown-only PRs without screenshots", () => {
  const res = runCheck({
    files: ["internal/model/ir.go", "internal/gateway/model_dispatch.go", "README.md"],
    body: "## Visual Evidence (Before & After)\nN/A — no frontend or site visual changes\n",
  });
  assert.equal(res.status, 0, res.stderr);
});

test("passes frontend test-only PRs without screenshots", () => {
  const res = runCheck({
    files: ["web/src/pages/vendors/account.test.ts", "web/src/test/guards.test.ts"],
    body: "## Visual Evidence (Before & After)\nN/A — test-only\n",
  });
  assert.equal(res.status, 0, res.stderr);
});

test("exempts dependabot PRs touching web lockfiles or packages", () => {
  const res = runCheck({
    files: ["web/package.json", "web/package-lock.json"],
    body: "Bumps lucide-react from 1.90.0 to 1.94.0.",
    author: "dependabot[bot]",
  });
  assert.equal(res.status, 0, res.stderr);
});

test("rejects web/src UI PR when Visual Evidence screenshots are missing", () => {
  const res = runCheck({
    files: ["web/src/pages/models/index.tsx"],
    body: "## What changed for the user\nUpdated model table.\n\n## Visual Evidence (Before & After)\nN/A\n",
  });
  assert.notEqual(res.status, 0);
  assert.match(res.stderr, /Before|screenshot/i);
});

test("rejects web/src UI PR when only After screenshot is provided without Before", () => {
  const res = runCheck({
    files: ["web/src/pages/overview/index.tsx"],
    body: [
      "## Visual Evidence (Before & After)",
      "### After",
      "![After overview](https://github.com/caoergou/tollarch/blob/assets/ux-pr-screenshots/pr-500/after.png?raw=true)",
      "## Docs synced",
    ].join("\n"),
  });
  assert.notEqual(res.status, 0);
  assert.match(res.stderr, /Before and After|at least 2/i);
});

test("passes web/src and docs/assets UI PRs with matching Before & After screenshots", () => {
  for (const changed of [["web/src/pages/models/index.tsx"], ["docs/assets/landing.css", "scripts/gen_site.py"]]) {
    const res = runCheck({
      files: changed,
      body: [
        "## Card type",
        "- [ ] move-only: no existing test assertion changed",
        "- [x] behavior: updated layout",
        "",
        "## Visual Evidence (Before & After)",
        "| View | Before (`main`) | After (this PR) |",
        "| --- | --- | --- |",
        "| Models 1440x900 light zh | ![Before](https://github.com/caoergou/tollarch/blob/assets/ux-pr-screenshots/pr-500/before-models.png?raw=true) | ![After](https://github.com/caoergou/tollarch/blob/assets/ux-pr-screenshots/pr-500/after-models.png?raw=true) |",
        "",
        "## Design check",
        "- New or moved controls: none, the column order changed",
        "- **Cold read:** an agent named every control from the two pictures; nothing was unclear",
        "",
        "## Docs synced",
      ].join("\n"),
    });
    assert.equal(res.status, 0, res.stderr);
  }
});

test("asks for a design check with a cold read when pages or components change", () => {
  const pictures = [
    "## Visual Evidence (Before & After)",
    "![Before](https://github.com/caoergou/tollarch/blob/assets/ux-pr-screenshots/pr-500/before.png?raw=true)",
    "![After](https://github.com/caoergou/tollarch/blob/assets/ux-pr-screenshots/pr-500/after.png?raw=true)",
  ];
  const check = (files, section) => runCheck({ files, body: [...pictures, ...section, "## Docs synced"].join("\n") });
  for (const files of [["web/src/pages/connect/models.tsx"], ["web/src/components/filters.tsx"]]) {
    for (const section of [[], ["## Design check", "- New or moved controls:", "- Cold read:"], ["## Design check", "- New or moved controls: none", "- Cold read: yes"],
      ["## Design check", "- New or moved controls:", "- Cold read: a reader who saw only the pictures understood every control"],
      ["## Design check", "- Cold read: a reader who saw only the pictures understood every control"],
      ["## Design check", "- New or moved controls: none", "- Cold read: <!-- who read which pictures, what they misunderstood -->"]]) {
      const res = check(files, section);
      assert.notEqual(res.status, 0, section.join());
      assert.match(res.stderr, /Design check.*F14/);
    }
    const read = "a reader who saw only the pictures understood every control";
    const hidden = check(files, ["<!--", "## Design check", "- New or moved controls: none", "- Cold read: " + read, "-->"]);
    assert.notEqual(hidden.status, 0, "a section in a comment");
    for (const section of [["1. New or moved controls: none", "2. Cold read: " + read], ["- New or moved controls: none", "<!--", "## Notes", "-->", "- Cold read: " + read]]) {
      const res = check(files, ["## Design check", ...section]);
      assert.equal(res.status, 0, res.stderr);
    }
    for (const read of [["- Cold read: a reader who saw only the pictures took the button for a setting; removed"], ["- **Cold read:**", "", "  A reader who saw only the pictures", "  named every control."],
      ["### Cold read", "A reader who saw only the pictures named every control; nothing was unclear in the second cold read."]]) {
      const res = check(files, ["## Design check", "- New or moved controls: none", ...read]);
      assert.equal(res.status, 0, res.stderr);
    }
  }
  assert.equal(check(["web/src/i18n/connect.ts"], []).status, 0);
});

test("allows strictly move-only frontend file splits when checked in Card type", () => {
  const res = runCheck({
    files: ["web/src/pages/vendors/paste-parsers.ts", "web/src/pages/vendors/account.ts"],
    body: [
      "## Card type",
      "- [x] move-only: no existing test assertion changed, black-box baseline shows zero difference",
      "- [ ] behavior: every expected difference is listed above",
      "",
      "## Visual Evidence (Before & After)",
      "N/A — strictly move-only parser file extraction with zero UI diff.",
    ].join("\n"),
  });
  assert.equal(res.status, 0, res.stderr);
});

test("rejects stray binary screenshot files committed directly onto main tree", () => {
  const res = runCheck({
    files: ["web/src/pages/models/index.tsx", "screenshots/after-models.png"],
    body: [
      "## Visual Evidence (Before & After)",
      "![Before](https://github.com/caoergou/tollarch/blob/assets/ux-pr-screenshots/pr-500/before.png?raw=true)",
      "![After](https://github.com/caoergou/tollarch/blob/assets/ux-pr-screenshots/pr-500/after.png?raw=true)",
    ].join("\n"),
  });
  assert.notEqual(res.status, 0);
  assert.match(res.stderr, /assets\/ux-pr-screenshots/);
});

const section = (...lines) => ["## What changed for the user", "Reworded a step.", "", "## Visual Evidence (Before & After)", ...lines, "", "## Docs synced"].join("\n");
const picture = (name) => `![${name}](https://github.com/caoergou/tollarch/blob/assets/ux-pr-screenshots/pr-500/${name}.png?raw=true)`;
const notNeeded = section("N/A — only the wording of the guide changed");
// A change that needs no screenshots passes with any description.
const anyDescription = ["", "## Docs synced\n", notNeeded];
const pictures = section(picture("Before"), picture("After"));

// The shape of a page from scripts/gen_site.py, written by hand.
const page = (prose, { body = "<body>", toc = "", nav = "Docs", head = "" } = {}) => `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <title>Install — Tollarch Docs</title>${head}
  <link rel="stylesheet" href="../assets/landing.css">
</head>
${body}
  <header class="site-header"><nav><a href="../index.html#docs" class="active">${nav}</a></nav></header>
  <div class="docs-shell">
    <article class="docs-article task-guide">
      <div class="docs-breadcrumb">Get started · <a href="https://example.com/install.md">Markdown</a></div>
      <h1 id="install">Install</h1>
${prose}
    </article>
    <aside class="docs-toc"><div class="toc">
<ul>
<li><a href="#install">Install</a></li>${toc}
</ul>
</div></aside>
  </div>
<script>
document.querySelectorAll('pre > code').forEach(code => { code.title = 'a < b'; });
</script>
</body>
</html>
`;
const PROSE = `<p>Old step.</p>
<p>Look: <img alt="Console" src="../media/console.png"> then continue.</p>
<p><img alt="Wide"
  width="160"
  src="../media/wide.png"></p>
<div class="setup-flow"><p><a href="#agent"><strong>Agent</strong> key</a></p></div>
<details>
<summary><h3 id="agent">Agent</h3></summary>
<p><a id="old-agent"></a></p>
<p>Ask for a key.</p>
<details>
<summary><h4 id="lost-key">Lost key</h4></summary>
<p>Ask again.</p>
</details>
</details>`;
const EN = "docs/site-docs/install.html";
const ZH = "docs/zh/site-docs/install.html";
const BASE_FILES = {
  "README.md": "old\n",
  "docs/guide/install.md": "old\n",
  "docs/guide/install.zh-CN.md": "old\n",
  "docs/api.md": "old\n",
  "docs/index.html": "old\n",
  "docs/assets/landing.css": "old rule\nof the stylesheet\n",
  "docs/media/console.png": "old",
  [EN]: page(PROSE),
  [ZH]: page(PROSE),
  "docs/zh/site-docs/api.html": page(PROSE),
};
const reworded = PROSE.replace("Old step.", "New step.");
const withProse = (extra) => ({ [EN]: page(`${PROSE}\n${extra}`) });
const swapped = (from, to) => {
  assert.ok(PROSE.includes(from), from);
  return { [EN]: page(PROSE.replace(from, to)) };
};

// Runs the check on real commits. `commit` puts files (null deletes one) on top
// of another commit, `check` compares two of them.
function withRepo(run) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "tollarch-vis-git-"));
  const dir = path.join(root, "repo");
  const env = { PATH: process.env.PATH, HOME: root, GIT_CONFIG_NOSYSTEM: "1" };
  const git = (...args) => {
    const res = spawnSync("git", ["-C", dir, "-c", "user.name=test", "-c", "user.email=test@example.com", ...args], { encoding: "utf8", env });
    assert.equal(res.status, 0, res.stderr);
    return res.stdout.trim();
  };
  const commit = (files, parent) => {
    if (parent) git("checkout", "-q", "--detach", parent);
    for (const [name, content] of Object.entries(files)) {
      const file = path.join(dir, name);
      if (content === null) fs.rmSync(file);
      else {
        fs.mkdirSync(path.dirname(file), { recursive: true });
        fs.writeFileSync(file, content);
      }
    }
    git("add", "-A");
    git("commit", "-q", "--allow-empty", "-m", "change");
    return git("rev-parse", "HEAD");
  };
  try {
    fs.mkdirSync(dir);
    git("init", "-q");
    const base = commit(BASE_FILES);
    const check = ({ files, head = commit(files, base), from = base, body = notNeeded, path: PATH = env.PATH }) =>
      spawnSync("sh", [scriptPath], { cwd: dir, encoding: "utf8", env: { ...env, PATH, BASE_SHA: from, HEAD_SHA: head, PR_BODY: body } });
    const passes = (name, input) => {
      const res = check(input);
      assert.equal(res.status, 0, `${name}\n${res.stdout}${res.stderr}`);
      return res.stdout;
    };
    const needsNothing = (name, input) => {
      const head = input.head ?? commit(input.files, input.from ?? base);
      for (const body of anyDescription) assert.match(passes(name, { ...input, head, body }), /OK — no frontend or site visual files changed/, name);
    };
    const refuses = (name, input, error) => {
      const res = check(input);
      assert.equal(res.status, 1, `accepted: ${name}\n${res.stdout}${res.stderr}`);
      assert.match(res.stderr, error, name);
      return res.stderr;
    };
    run({ base, commit, git, needsNothing, passes, refuses, root });
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
}

const inHeader = (html) => ({ [EN]: page(PROSE).replace("</header>", () => `${html}</header>`) });
const withScript = (code) => ({ [EN]: page(PROSE).replace("<script>\n", () => `<script>\n${code}\n`) });

// Each case: what changed, the files (or the files before and after), and the first difference that the message names.
const visualChanges = {
  "a script or space between words outside the prose": [
    ["line break in the script", { from: withScript('// comment\ndocument.getElementById("sample").textContent="Updated";'), files: withScript('// comment document.getElementById("sample").textContent="Updated";') }, /install\.html \(was '.*comment\\ndocument.*is now '.*comment document/],
    ["spaces in the header", { from: inHeader("<pre>one  two</pre>"), files: inHeader("<pre>one two</pre>") }, /was 'one  two', is now 'one two'/],
    ["space between two tags", { from: inHeader("<b>one</b> <b>two</b>"), files: inHeader("<b>one</b><b>two</b>") }, /removed: ' '/],
    ["reference that loses its semicolon", { from: inHeader("a&notit;b"), files: inHeader("a&notit b") }, /was '&notit;', is now '&notit'\)/],
  ],
  "a value that contains the text of an attribute": [
    ["hidden", { from: withProse("<div title='note&quot; hidden=&quot;hidden'>Visible sample.</div>"), files: withProse('<div title="note" hidden="hidden">Visible sample.</div>') }, /was "<div title=.*is now '<div title="note" hidden="hidden">'/],
  ],
  "another way to write a tag outside the prose": [
    ["control character in the address of the stylesheet", { [EN]: page(PROSE).replace("landing.css", "land&#11;ing.css") }, /is now '<link rel="stylesheet" href="\.\.\/assets\/land&#11;ing\.css">'/],
    ["reference without a semicolon", { from: inHeader('<img src="x?a&copy=1">'), files: inHeader('<img src="x?a©=1">') }, /was '<img src="x\?a&copy=1">', is now '<img src="x\?a©=1">'/],
    ["single quotes", { [EN]: page(PROSE).replace('<header class="site-header">', "<header class='site-header'>") }, /is now "<header class='site-header'>"/],
    ["one more space", { [EN]: page(PROSE).replace("<header class", "<header  class") }, /is now '<header {2}class="site-header">'/],
    ["end tag", { [EN]: page(PROSE).replace("</header>", "</header >") }, /was '<\/header>', is now '<\/header >'/],
  ],
  "another way to write a tag of plain Markdown": [
    ["link without an attribute", withProse("<p><a>Text</a></p>"), /new: '<a>'/],
    ["link without an address", withProse("<p><a href>Text</a></p>"), /new: '<a href>'/],
    ["link in single quotes", withProse("<p><a href='x'>Text</a></p>"), /new: "<a href='x'>"/],
    ["link with an empty address", withProse('<p><a href="">Text</a></p>'), /new: '<a href="">'/],
    ["paragraph with a space", withProse("<p >Text</p>"), /new: '<p >'/],
    ["capitals", withProse("<P>Text</p>"), /new: '<P>'/],
    ["line break without a slash", withProse("<p>One<br>two</p>"), /new: '<br>'/],
    ["end tag with a space", withProse("<p>Text</p >"), /'<\/p >' in the prose/],
    ["end tag without a name", withProse("<p>Text</p></>"), /cannot be read as a guide page/],
  ],
  "words in an article, an outline or a step that is not the one of the guide": [
    ["article in the overview", { from: withProse('<div class="setup-flow"><article class="docs-article"><p>Old overview</p></article></div>'), files: withProse('<div class="setup-flow"><article class="docs-article"><p>New overview</p></article></div>') }, /was 'Old overview', is now 'New overview'/],
    ["outline in the header", { from: inHeader('<div class="toc"><p>Old words</p></div>'), files: inHeader('<div class="toc"><p>New words</p></div>') }, /was 'Old words', is now 'New words'/],
    ["folded step in the overview", { from: withProse('<div class="setup-flow"><details><summary>Old step</summary></details></div>'), files: withProse('<div class="setup-flow"><details><summary>New step</summary></details></div>') }, /was 'Old step', is now 'New step'/],
    ["step that is open from the start", { from: withProse("<details open><summary>Old step</summary></details>"), files: withProse("<details open><summary>New step</summary></details>") }, /was 'Old step', is now 'New step'/],
    ["article in the article", { from: withProse('<article class="docs-article"><p>Old words</p></article>'), files: withProse('<article class="docs-article"><p>New words</p></article>') }, /was 'Old words'/],
  ],
  "a style attribute, also with spaces or a line break": [
    ["spaces around the equals sign", withProse('<p style = "font-size:80px">Big</p>'), /new: '<p style = "font-size:80px">'/],
    ["on the next line", withProse('<p\n  style="font-size:80px">Big</p>'), /new: '<p\\n {2}style=/],
    ["on an existing paragraph", swapped("<p>Old", '<p style="color:red">Old'), /new: '<p style="color:red">'/],
  ],
  "a tag that is spread over several lines": [
    ["new picture", withProse('<p><img\n alt="New"\n src="../media/console.png"\n></p>'), /new: '<img\\n alt="New"/],
    ["new style element", withProse("<style\n>p { color: red }</style>"), /new: '<style\\n>'/],
    ["wider picture", swapped('width="160"', 'width="640"'), /was '<img alt="Wide"\\n {2}width="160".*is now '<img alt="Wide"\\n {2}width="640"/],
  ],
  "a folded step that opens": [["details open", swapped("<details>", '<details open="open">'), /was '<details>', is now '<details open="open">'/]],
  "an element or attribute that plain Markdown does not make": [
    ["object", withProse('<object data="x.svg"></object>'), /new: '<object/],
    ["embed", withProse('<embed src="x.svg">'), /new: '<embed/],
    ["canvas", withProse("<canvas></canvas>"), /new: '<canvas>'/],
    ["class", withProse('<p class="hero">Text</p>'), /new: '<p class="hero">'/],
    ["class on code", withProse('<pre><code class="btn">x</code></pre>'), /new: '<code class="btn">'/],
    ["link with a title", withProse('<p><a href="x.html" title="More">Text</a></p>'), /new: '<a href="x\.html" title="More">'/],
    ["code language with a dot", withProse('<pre><code class="language-a.b">x</code></pre>'), /new: '<code class="language-a\.b">'/],
    ["table with column alignment", withProse('<table><thead><tr><th align="left">A</th></tr></thead></table>'), /new: '<th align="left">'/],
    ["stylesheet in single quotes", withProse("<link rel='stylesheet' href='x.css'>"), /new: "<link rel='stylesheet' href='x\.css'>"/],
    ["script", withProse("<script>document.body.hidden = true</script>"), /new: '<script>'/],
    ["comment", withProse("<!-- note -->"), /new: '<!-- note -->'/],
    ["picture removed", swapped('<img alt="Console" src="../media/console.png">', "the console"), /removed: '<img alt="Console"/],
    ["picture moved into a heading", swapped('<p>Look: <img alt="Console" src="../media/console.png"> then continue.</p>', '<h2 id="x"><img alt="Console" src="../media/console.png"></h2>'), /moved: '<img alt="Console"/],
    ["link target with content", withProse('<p><a id="x">Text</a></p>'), /new: '<a id="x">'/],
    ["link target that is a link", withProse('<p><a id="x" href="y">Text</a></p>'), /new: '<a id="x" href="y">'/],
  ],
  "a page with <body hidden>, whatever Markdown changed with it": [
    ["Markdown of the same name elsewhere", { "docs/install.md": "new\n", [EN]: page(PROSE, { body: "<body hidden>" }) }, /install\.html \(was '<body>', is now '<body hidden>'\)/],
    ["English Markdown, Chinese page", { "docs/guide/install.md": "new\n", [ZH]: page(PROSE, { body: "<body hidden>" }) }, /zh\/site-docs\/install\.html \(was '<body>'/],
    ["Chinese Markdown without a page of its own", { "docs/api.zh-CN.md": "new\n", "docs/zh/site-docs/api.html": page(PROSE, { body: "<body hidden>" }) }, /zh\/site-docs\/api\.html \(was '<body>'/],
  ],
  "a Chinese page that changes with the English Markdown only": [
    ["new picture", { "docs/guide/install.md": "new\n", [EN]: page(reworded), [ZH]: page(`${PROSE}\n<p><img src="x.png"></p>`) }, /^ {2}- docs\/zh\/site-docs\/install\.html \(new: '<img src="x\.png">'\)$/m],
  ],
  "words outside the prose": [
    ["navigation", { [EN]: page(PROSE, { nav: "Guides" }) }, /was 'Docs', is now 'Guides'/],
    ["link in the navigation", { [EN]: page(PROSE, { nav: 'Docs</a><a href="x.html">More' }) }, /new: '<a href="x\.html">'/],
    ["overview at the top of a guide", swapped("</strong> key", "</strong> A much longer label"), /is now ' A much longer label'/],
    ["code of the script", { [EN]: page(PROSE).replace("a < b", "b < a") }, /b < a/],
  ],
  "a page that cannot be parsed": [
    ["tag left open", withProse("<p><strong>Bold from here on</p>"), /cannot be read as a guide page: <\/p> closes nothing/],
    ["tag closed the XML way", withProse("<p><strong/>Bold from here on</p>"), /<strong\/> is not closed/],
    ["article closed early", withProse("</article>\n<p>Outside</p>"), /closes nothing/],
    ["comment left open", withProse("<p>Text <!-- hidden from here on</p>"), /cannot be read/],
    ["comment left open before balanced tags", withProse("<p>Text <!-- hidden > from here on</p>"), /cannot be read/],
    ["angle bracket that is not escaped", withProse("<p>a < b</p>"), /cannot be read as a guide page: '.*<.*' in the prose/],
    ["no article", { [EN]: "<p>Text</p>" }, /no guide article/],
    ["not UTF-8", { [EN]: Buffer.from([0x3c, 0x70, 0x3e, 0xff]) }, /cannot be read/],
  ],
  "a new or deleted page": [
    ["new", { "docs/site-docs/new.html": page(PROSE) }, /new\.html \(new page\)/],
    ["deleted", { [ZH]: null }, /zh\/site-docs\/install\.html \(deleted page\)/],
    ["renamed", { [ZH]: null, "docs/zh/site-docs/setup.html": page(PROSE) }, /install\.html \(deleted page\)\n.*setup\.html \(new page\)/],
  ],
  "a page name with a wildcard or a space": [
    ["wildcard that matches another page", { "docs/site-docs/instal[l].html": page(PROSE) }, /instal\[l\]\.html \(new page\)/],
    ["space", { "docs/site-docs/in stall.html": page(PROSE) }, /docs\/site-docs\/in stall\.html \(new page\)/],
  ],
  "any file in docs/media or docs/assets, also without a guide page": [
    ["picture replaced", { "docs/media/console.png": "new" }, /docs\/media\/console\.png/],
    ["name that git quotes", { "docs/media/图.png": "new" }, /docs\/media\/图\.png/],
    ["text file", { "docs/media/notes.md": "new" }, /docs\/media\/notes\.md/],
    ["text file beside the stylesheet", { "docs/assets/README.md": "new" }, /docs\/assets\/README\.md/],
  ],
  "what draws the site, also beside new wording in a guide": [
    ["generator", { [EN]: page(reworded), "scripts/gen_site.py": "new\n" }, /scripts\/gen_site\.py/],
    ["stylesheet", { [EN]: page(reworded), "docs/assets/landing.css": "new\n" }, /docs\/assets\/landing\.css/],
    ["stylesheet moved away", { "docs/assets/landing.css": null, "old/landing.css": BASE_FILES["docs/assets/landing.css"] }, /docs\/assets\/landing\.css/],
    ["landing page", { "docs/index.html": "new\n" }, /docs\/index\.html/],
    ["Chinese landing page", { [EN]: page(reworded), "docs/zh/index.html": "new\n" }, /docs\/zh\/index\.html/],
    ["portal delivery", { [EN]: page(reworded), "internal/gateway/portal.go": "new\n" }, /portal\.go/],
    ["console", { [EN]: page(reworded), "web/src/lib/routes.ts": "new\n" }, /web\/src\/lib\/routes\.ts/],
  ],
};

for (const [name, cases] of Object.entries(visualChanges)) {
  test(`asks for screenshots: ${name}`, () => withRepo(({ base, commit, passes, refuses }) => {
    for (const [what, change, error] of cases) {
      const from = change.from ? commit(change.from, base) : base;
      const head = commit(change.from ? change.files : change, from);
      const message = refuses(what, { from, head }, error);
      assert.match(message, /must explicitly label both Before and After views\.\nChanged visual files:\n {2}- /, what);
      passes(what, { from, head, body: pictures });
    }
  }));
}

test("asks for screenshots: every tag that is not prose, without any attribute", () => withRepo(({ base, commit, refuses }) => {
  const tags = `abbr address area article aside audio b base bdi bdo big blink button canvas caption center cite col colgroup data
    datalist dd del details dfn dialog dir div dl dt embed fieldset figcaption figure font footer form frame frameset h5 h6 header
    hgroup i iframe img input ins kbd label legend link main map mark marquee math menu meta meter nav noscript object optgroup option
    output param picture portal progress q s samp script search section select slot small source span strike style sub summary sup svg
    template textarea tfoot time track tt u var video wbr my-element`.split(/\s+/);
  const empty = new Set("area base col embed frame img input link meta param source track wbr".split(" "));
  const name = (tag) => `docs/site-docs/tag-${tag}.html`;
  const pages = (prose) => Object.fromEntries(tags.map((tag) => [name(tag), page(prose(tag))]));
  const from = commit(pages(() => PROSE), base);
  const closed = pages((tag) => `${PROSE}\n<${tag}>${empty.has(tag) ? "" : `</${tag}>`}`);
  const message = refuses("tags", { from, head: commit(closed, from) }, /Changed visual files:/);
  for (const tag of tags) assert.ok(message.includes(`${name(tag)} (`), `<${tag}> passed as prose`);
}));

test("asks for no screenshots: words change beside an unchanged picture", () => withRepo(({ needsNothing }) => {
  needsNothing("same line", { files: swapped("Look: <img", "See here: <img") });
}));

test("asks for no screenshots: everything that plain Markdown makes", () => withRepo(({ needsNothing }) => {
  for (const [name, prose] of Object.entries({
    paragraph: "<p>A <strong>new</strong> <em>paragraph</em> with a < in <code>&lt;img src=x&gt;</code>,<br />\n&amp; a second line.</p>".replace("a < in", "a &lt; in"),
    "list item": '<ul>\n<li>One</li>\n</ul>\n<ol start="3">\n<li>Three</li>\n</ol>',
    table: "<table>\n<thead>\n<tr>\n<th>A</th>\n</tr>\n</thead>\n<tbody>\n<tr>\n<td>1</td>\n</tr>\n</tbody>\n</table>",
    "code block": '<pre><code class="language-sh">echo &quot;$HOME&quot;\n</code></pre>\n<pre><code>plain\n</code></pre>',
    link: '<p><a href="../index.html">Home</a> <a id="target"></a></p>',
    "link with a space in its address": '<p><a href="../notes/Release notes.html#First run">Read the notes</a></p>',
    "link with a line break in its address": '<p><a href="../notes/docs/\nrelease-notes#Release-\nnotes">Read the notes</a></p>',
    "link with a reference in its address": '<p><a href="x?a=1&amp;b=2">Text</a></p>',
    "link target with a dot in its name": '<p><a id="step.one"></a></p>',
    quote: "<blockquote>\n<p>Note</p>\n</blockquote>\n<hr />",
  })) needsNothing(name, { files: withProse(prose) });
  needsNothing("heading and its entry in the outline", { files: { [EN]: page(`${PROSE}\n<h2 id="next">Next</h2>\n<h3 id="a">A</h3>\n<h4 id="b">B</h4>`, { toc: '\n<li><a href="#next">Next</a><ul>\n<li><a href="#a">A</a></li>\n</ul></li>' }) } });
  needsNothing("text in a folded step", { files: swapped("Ask for a key.", "Ask the owner for a key.") });
  needsNothing("name of a folded step", { files: swapped("Lost key", "Lost or stolen key") });
  needsNothing("address of a link", { files: swapped('<p>Old step.</p>', '<p><a href="https://example.com/">Old step.</a></p>') });
}));

test("asks for no screenshots: English and Chinese pages with new wording", () => withRepo(({ needsNothing, passes }) => {
  const files = { "docs/guide/install.md": "new\n", "docs/guide/install.zh-CN.md": "new\n", "README.md": "new\n", [EN]: page(reworded), [ZH]: page(PROSE.replace("Old step.", "新的步骤。")) };
  needsNothing("both pages", { files });
  passes("screenshots all the same", { files, body: pictures });
}));

test("asks for no screenshots: no site file changed", () => withRepo(({ needsNothing }) => {
  needsNothing("README and guide Markdown", { files: { "README.md": "new\n", "docs/guide/install.md": "new\n" } });
}));

test("takes a name with a line break for one file", () => withRepo(({ base, commit, needsNothing }) => {
  needsNothing("note", { head: commit({ "notes/entry\nscripts/gen_site.py\nonly-notes.md": "new\n" }, base) });
}));

test("does not count what main changed after the branch left it", () => withRepo(({ base, commit, needsNothing, refuses }) => {
  const main = commit({ "docs/index.html": "new\n" }, base);
  const head = commit({ [EN]: page(reworded) }, base);
  needsNothing("main moved on", { from: main, head });
  refuses("the branch itself changed the landing page", { from: head, head: main }, /docs\/index\.html/);
}));

test("compares with the given base when the commits share no history", () => withRepo(({ git, needsNothing, refuses }) => {
  const from = git("commit-tree", "HEAD^{tree}", "-m", "unrelated");
  needsNothing("new wording", { from, files: { [EN]: page(reworded) } });
  refuses("landing page", { from, files: { "docs/index.html": "new\n" } }, /docs\/index\.html/);
}));

test("refuses to judge when a commit is missing or the pages cannot be compared", () => withRepo(({ base, root, refuses }) => {
  const missing = "0123456789012345678901234567890123456789";
  refuses("no such base", { files: { [EN]: page(reworded) }, from: missing }, /set BASE_SHA and HEAD_SHA to the two commits/);
  refuses("no such head", { head: missing, from: base }, /set BASE_SHA and HEAD_SHA to the two commits/);
  const bin = path.join(root, "bin");
  fs.mkdirSync(bin);
  const fake = `#!/bin/sh\ncase "$*" in *compare_guide_pages*) exit 1 ;; esac\nPATH='${process.env.PATH}' exec python3 "$@"\n`;
  fs.writeFileSync(path.join(bin, "python3"), fake, { mode: 0o755 });
  refuses("the comparison does not run", { files: { [EN]: page(reworded) }, path: `${bin}:${process.env.PATH}` }, /could not be compared[\s\S]*Changed visual files:[\s\S]*docs\/site-docs\/install\.html/);
}));

test("counts every guide page as visual when it has only file names", () => {
  const files = ["docs/guide/install.md", EN];
  for (const body of anyDescription) {
    const res = runCheck({ files, body });
    assert.equal(res.status, 1, res.stdout);
    assert.match(res.stderr, /cannot be compared without two commits.*Set BASE_SHA and HEAD_SHA[\s\S]*Changed visual files:\n {2}- docs\/site-docs\/install\.html/);
  }
  assert.equal(runCheck({ files, body: pictures }).status, 0);
});
