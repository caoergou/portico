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
