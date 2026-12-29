const test = require("node:test");
const assert = require("node:assert/strict");
const { spawnSync } = require("node:child_process");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");

const scriptPath = path.join(__dirname, "check_pr_visual_evidence.sh");

function runCheck({ files, body, author = "contributor" }) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "portico-vis-test-"));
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
      "![After overview](https://github.com/caoergou/portico/blob/assets/ux-pr-screenshots/pr-500/after.png?raw=true)",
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
        "| Models 1440x900 light zh | ![Before](https://github.com/caoergou/portico/blob/assets/ux-pr-screenshots/pr-500/before-models.png?raw=true) | ![After](https://github.com/caoergou/portico/blob/assets/ux-pr-screenshots/pr-500/after-models.png?raw=true) |",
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
    "![Before](https://github.com/caoergou/portico/blob/assets/ux-pr-screenshots/pr-500/before.png?raw=true)",
    "![After](https://github.com/caoergou/portico/blob/assets/ux-pr-screenshots/pr-500/after.png?raw=true)",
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
      "![Before](https://github.com/caoergou/portico/blob/assets/ux-pr-screenshots/pr-500/before.png?raw=true)",
      "![After](https://github.com/caoergou/portico/blob/assets/ux-pr-screenshots/pr-500/after.png?raw=true)",
    ].join("\n"),
  });
  assert.notEqual(res.status, 0);
  assert.match(res.stderr, /assets\/ux-pr-screenshots/);
});

const section = (...lines) => ["## What changed for the user", "Reworded a step.", "", "## Visual Evidence (Before & After)", ...lines, "", "## Docs synced"].join("\n");
const picture = (name) => `![${name}](https://github.com/caoergou/portico/blob/assets/ux-pr-screenshots/pr-500/${name}.png?raw=true)`;
const notNeeded = section("N/A — only the text of a guide changed");
const pictures = section(picture("Before"), picture("After"));
const guide = ["docs/guide/install.md", "docs/guide/install.zh-CN.md", "docs/site-docs/install.html", "docs/zh/site-docs/install.html"];

// `passes` and `refuses` hold descriptions for the same changed files.
const evidenceCases = [
  { name: "guide text and its generated pages", files: guide,
    passes: [notNeeded, section("`N/A` — reworded one sentence"), section("**N/A**: 只改了安装指南的文字"), pictures],
    refuses: ["", "## Docs synced\n", section(), section("N/A"), section("N/A —"), section("<!-- N/A — only the text of a guide changed -->"), section("| View | Before | After |", "| --- | --- | --- |")],
    error: /N\/A|Visual Evidence|empty/ },
  { name: "a reference page outside docs/guide", files: ["docs/api.md", "docs/site-docs/api.html", "docs/zh/site-docs/api.html"],
    passes: [notNeeded], refuses: [section("N/A")], error: /N\/A — <reason>/ },
  { name: "guide text and the generator", files: [...guide, "scripts/gen_site.py"],
    passes: [pictures], refuses: [notNeeded], error: /scripts\/gen_site\.py/ },
  { name: "guide text and the stylesheet", files: [...guide, "docs/assets/landing.css"],
    passes: [pictures], refuses: [notNeeded], error: /docs\/assets\/landing\.css/ },
  { name: "guide text and a picture file", files: [...guide, "docs/media/console-overview-en.png"],
    passes: [pictures], refuses: [notNeeded], error: /docs\/media\/console-overview-en\.png/ },
  { name: "guide text and portal delivery", files: [...guide, "internal/gateway/portal.go"],
    passes: [pictures], refuses: [notNeeded], error: /portal\.go/ },
  { name: "the English landing page", files: ["docs/index.html"],
    passes: [pictures], refuses: [notNeeded], error: /docs\/index\.html/ },
  { name: "guide text and the Chinese landing page", files: [...guide, "docs/zh/index.html"],
    passes: [pictures], refuses: [notNeeded], error: /docs\/zh\/index\.html/ },
  { name: "guide text and a console page", files: [...guide, "web/src/pages/models/index.tsx"],
    passes: [`${pictures}\n## Design check\n- New or moved controls: none\n- Cold read: a reader who saw only the pictures named every control`],
    refuses: [notNeeded, pictures], error: /web\/src\/pages\/models\/index\.tsx/ },
  { name: "a README alone", files: ["README.md", "README.zh-CN.md"],
    passes: [notNeeded, section("N/A"), ""], refuses: [] },
  { name: "a README and a generated page", files: ["README.md", "docs/site-docs/install.html"],
    passes: [pictures], refuses: [notNeeded], error: /install\.html \(its Markdown source did not change\)/ },
  { name: "guide Markdown without generated pages", files: ["docs/guide/install.md"], passes: [notNeeded, ""], refuses: [] },
  { name: "generated pages without any Markdown", files: ["docs/site-docs/install.html", "docs/zh/site-docs/install.html"],
    passes: [pictures], refuses: [notNeeded], error: /install\.html \(its Markdown source did not change\)/ },
  { name: "a generated page beside the Markdown of another page", files: [...guide, "README.md", "docs/site-docs/roadmap.html"],
    passes: [pictures], refuses: [notNeeded], error: /roadmap\.html \(its Markdown source did not change\)/ },
  { name: "an English page beside the Chinese source only", files: ["docs/guide/install.zh-CN.md", "docs/site-docs/install.html"],
    passes: [pictures], refuses: [notNeeded], error: /install\.html \(its Markdown source did not change\)/ },
];

for (const { name, files, passes, refuses, error } of evidenceCases) {
  test(`asks for the right evidence: ${name}`, () => {
    for (const body of passes) {
      const res = runCheck({ files, body });
      assert.equal(res.status, 0, `${body}\n${res.stderr}`);
    }
    for (const body of refuses) {
      const res = runCheck({ files, body });
      assert.equal(res.status, 1, `accepted: ${body}\n${res.stdout}`);
      assert.match(res.stderr, error);
    }
  });
}

test("finds pictures and layout changes that guide Markdown brings in", () => {
  const page = (body, layout = "docs-article") => `<article class="${layout}">\n${body}\n</article>\n`;
  const old = page('<p>Old step.</p>\n<p><img alt="Old" src="../media/old.png"></p>');
  const cases = [
    { name: "text", html: old.replace("Old step", "New step"), status: 0 },
    { name: "code that mentions a tag", html: old.replace("Old step.", "<code>&lt;img src=x&gt;</code>"), status: 0 },
    { name: "new picture", html: old.replace("Old step.", '<img alt="New" src="../media/old.png">'), status: 1 },
    { name: "removed picture", html: page("<p>Old step.</p>"), status: 1 },
    { name: "inline style", html: old.replace("<p>Old", '<p style="color:red">Old'), status: 1 },
    { name: "folded steps", html: old.replace("docs-article", "docs-article task-guide"), status: 1 },
  ];
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "portico-vis-git-"));
  const env = { PATH: process.env.PATH, HOME: dir, GIT_CONFIG_NOSYSTEM: "1" };
  const git = (...args) => {
    const res = spawnSync("git", ["-C", dir, "-c", "user.name=test", "-c", "user.email=test@example.com", ...args], { encoding: "utf8", env });
    assert.equal(res.status, 0, res.stderr);
    return res.stdout.trim();
  };
  const commit = (markdown, html) => {
    fs.writeFileSync(path.join(dir, "docs/guide/install.md"), markdown);
    fs.writeFileSync(path.join(dir, "docs/site-docs/install.html"), html);
    git("add", ".");
    git("commit", "-q", "-m", "change");
    return git("rev-parse", "HEAD");
  };
  try {
    fs.mkdirSync(path.join(dir, "docs/guide"), { recursive: true });
    fs.mkdirSync(path.join(dir, "docs/site-docs"));
    git("init", "-q");
    const base = commit("old", old);
    for (const { name, html, status } of cases) {
      const head = commit(name, html);
      const check = (body) => spawnSync("sh", [scriptPath], { cwd: dir, encoding: "utf8", env: { ...env, BASE_SHA: base, HEAD_SHA: head, PR_BODY: body } });
      const res = check(notNeeded);
      assert.equal(res.status, status, `${name}\n${res.stdout}${res.stderr}`);
      if (status) assert.match(res.stderr, /a picture, a style or the page layout/);
      assert.equal(check(pictures).status, 0, name);
    }
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test("knows the Markdown source of every generated guide page", () => {
  const generator = fs.readFileSync(path.join(__dirname, "gen_site.py"), "utf8");
  const entries = [...generator.matchAll(/slug="([^"]+)"[\s\S]*?src_en="([^"]+)"[\s\S]*?src_zh="([^"]+)"/g)];
  assert.ok(entries.length > 10, "DOCS_CATALOG was not read");
  for (const [, slug, en, zh] of entries) {
    for (const files of [[en, `docs/site-docs/${slug}.html`], [zh, `docs/zh/site-docs/${slug}.html`]]) {
      const res = runCheck({ files, body: notNeeded });
      assert.equal(res.status, 0, `${files.join(" ")}\n${res.stderr}`);
    }
  }
});
