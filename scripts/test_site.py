"""Run after make site. Verify the files published under the project subpath."""
from html import unescape
from html.parser import HTMLParser
from pathlib import Path
import json
import re
import subprocess
import unittest
from urllib.parse import unquote, urljoin, urlsplit

DOCS = Path(__file__).resolve().parents[1] / "docs"


class Page(HTMLParser):
    def __init__(self, path):
        super().__init__()
        self.links = []
        self.ids = []
        self.disclosures = []
        self.in_breadcrumb = False
        self.source_link = None
        self.headings = []
        self.feed(path.read_text(encoding="utf-8"))

    def handle_starttag(self, tag, attrs):
        attrs = dict(attrs)
        if "id" in attrs:
            self.ids.append(attrs["id"])
        if tag == "div":
            self.in_breadcrumb = attrs.get("class") == "docs-breadcrumb"
        if tag == "a" and self.in_breadcrumb:
            self.source_link = attrs["href"]
            self.in_breadcrumb = False
        if tag == "link":
            self.links.append(attrs)
        if tag == "details":
            self.disclosures.append(attrs)
        if tag in ("h3", "h4"):
            self.headings.append(tag)

    def urls(self, rel):
        return [a["href"] for a in self.links if a.get("rel") == rel]


class PublishedDocs(unittest.TestCase):
    def test_discovery(self):
        for language in ("", "zh/"):
            with self.subTest(language=language):
                directory = DOCS / language
                landing = Page(directory / "index.html")
                root, = landing.urls("canonical")
                html = (directory / "index.html").read_text(encoding="utf-8")
                payload, = re.findall(r'<script type="application/ld\+json">(.+?)</script>', html)
                app = json.loads(payload)
                self.assertEqual(app["@type"], "SoftwareApplication")
                self.assertEqual(app["name"], "Tollarch")
                self.assertEqual(app["url"], root)
                self.assertEqual(app["inLanguage"], "zh-CN" if language else "en")
                self.assertEqual(app["license"], "https://www.apache.org/licenses/LICENSE-2.0")
                for fact in ("Apache-2.0", "OIDC", "PostgreSQL", "SQLite", "X-Tollarch-Request-Id"):
                    self.assertIn(fact, (directory / "llms.txt").read_text().splitlines()[2])
                index, = landing.urls("describedby")
                index_url = urljoin(root, index)
                text = (directory / index).read_text(encoding="utf-8")
                links = re.findall(r"^- \[[^\]]+\]\(([^)]+)\)", text, re.M)
                other = "llms.txt" if language else "zh/llms.txt"
                site = Page(DOCS / "index.html").urls("canonical")[0]
                self.assertEqual(urljoin(site, language + "llms.txt"), index_url)
                self.assertIn(urljoin(site, other), links)
                targets = [urljoin(site, other)]
                for file in (directory / "site-docs").glob("*.html"):
                    page = Page(file)
                    # Relative links resolve against the served page, even on
                    # a Chinese navigation page with an English canonical.
                    url = urljoin(site, file.relative_to(DOCS).as_posix())
                    self.assertEqual(len(page.urls("canonical")), 1, file)
                    described, = page.urls("describedby")
                    self.assertEqual(urljoin(url, described), index_url, file)
                    sources = [a["href"] for a in page.links
                               if a.get("rel") == "alternate" and a.get("type") == "text/markdown"]
                    source, = sources
                    path = (file.parent / unquote(source)).resolve()
                    self.assertTrue(path.is_relative_to(DOCS) and path.is_file(), file)
                    self.assertEqual(path.suffix, ".md")
                    repo_path = path.relative_to(DOCS.parent).as_posix()
                    self.assertTrue(page.source_link and page.source_link.endswith("/" + repo_path), file)
                    targets.append(urljoin(url, source))
                    # These files are served directly. The HTML link rewriter never runs.
                    for link in re.findall(r"\]\(([^)\s]+)\)", path.read_text(encoding="utf-8")):
                        ref = urlsplit(link)
                        if ref.scheme or not ref.path:
                            continue
                        local = (path.parent / unquote(ref.path)).resolve()
                        self.assertTrue(local.is_relative_to(DOCS) and local.is_file(), (file, link))
                self.assertCountEqual(targets, links)

    def test_guide_bundles(self):
        site = Page(DOCS / "index.html").urls("canonical")[0]
        for folder in ("", "zh/"):
            directory = DOCS / folder
            index = (directory / "llms.txt").read_text(encoding="utf-8")
            self.assertIn(f"({site}{folder}llms-full.txt)", index)
            bundle = (directory / "llms-full.txt").read_text(encoding="utf-8")
            guides = re.findall(r"^- \[[^\]]+\]\(([^)]+\.md)\)", index, re.M)
            self.assertEqual(re.findall(r"^Source: (.+)$", bundle, re.M), guides)
            suffix = ".zh-CN" if folder else ""
            self.assertIn(f"({site}guide/limits-and-billing{suffix}.md)", bundle)
            for name in ("facts", "faq", "gateway-trial", "litellm-alternative", "guide/coding-budget", "guide/agent-budget"):
                self.assertIn(f"{site}{name}{suffix}.md", guides)
            for fact in ("Apache-2.0", "OIDC", "SQLite", "PostgreSQL", "X-Tollarch-Request-Id"):
                self.assertIn(fact, (DOCS / f"facts{suffix}.md").read_text(encoding="utf-8"))
            self.assertIn("402 budget_exhausted", (DOCS / f"faq{suffix}.md").read_text(encoding="utf-8"))

    def test_bundle_section_links(self):
        site = Page(DOCS / "index.html").urls("canonical")[0]
        ids = {}
        for folder, section in (("", "optional-oidc-sign-in"), ("zh/", "可选-oidc-登录")):
            bundle = (DOCS / folder / "llms-full.txt").read_text(encoding="utf-8")
            links = set(re.findall(r"\]\(([^)\s]+#[^)\s]+)\)", bundle))
            self.assertIn(f"{site}{folder}site-docs/install.html#{section}", links)
            self.assertIn("https://github.com/caoergou/tollarch/blob/main/docs/demo.md#public-demo", links)
            for link in links:
                if not link.startswith(site):
                    continue
                ref = urlsplit(link.removeprefix(site))
                page = DOCS / unquote(ref.path)
                if page.is_dir():
                    page /= "index.html"
                self.assertEqual(page.suffix, ".html", link)
                if page not in ids:
                    ids[page] = Page(page).ids
                self.assertIn(unquote(ref.fragment), ids[page], link)

    def test_home_language(self):
        # Run the inline program with each published page's own language switch.
        pages = {}
        for path in DOCS.rglob("*.html"):
            name = path.relative_to(DOCS).as_posix()
            html = path.read_text(encoding="utf-8")
            scripts = re.findall(r'<script id="site-language">(.*?)</script>', html.split("</head>")[0], re.S)
            self.assertEqual(len(scripts), 1, name)
            lang, = re.findall(r'<html [^>]*lang="([^"]+)"', html)
            pill, = re.findall(r'<a [^>]*class="lang-pill"[^>]*>', html)
            pages[name] = [scripts[0], lang, dict(re.findall(r'(\w+)="([^"]*)"', pill))]

        runner = r"""
const assert = require('node:assert/strict');
const vm = require('node:vm');
const pages = JSON.parse(require('node:fs').readFileSync(0, 'utf8'));
const root = 'https://example.test/tollarch/', suffix = '?from=docs%2Fintro#ai-deploy';
const key = 'tollarch.site.language';
function visit(path, languages, {language = languages?.[0], saved, blocked, redirect} = {}) {
    const file = !path || path.endsWith('/') ? path + 'index.html' : path;
    const [script, lang, attrs] = pages[file];
    const context = JSON.stringify({path, languages, language, saved, blocked});
    const location = new URL(root + path + suffix);
    const redirects = [], events = {}, storage = new Map([[key, saved]]);
    location.replace = target => redirects.push(new URL(target, location).href);
    const listen = (event, fn) => { events[event] = fn; };
    const link = {href: new URL(attrs.href, location).href, getAttribute: k => attrs[k], addEventListener: listen};
    // Some guides link to their translation in both the header and the article.
    const article = {href: link.href, addEventListener: (_, f) => { events.article = f; }};
    const browser = {
        URL, location, navigator: {languages, language}, addEventListener: listen,
        document: {documentElement: {lang}, addEventListener: listen, links: [link, article],
                   querySelector: s => s === 'a.lang-pill' ? link : null},
        get localStorage() {
            if (blocked) throw Error('storage disabled');
            return {getItem: k => storage.get(k) ?? null, setItem: (k, v) => storage.set(k, v)};
        }
    };
    browser.window = browser;
    vm.runInNewContext(script, browser, {filename: file});
    events.DOMContentLoaded?.();
    assert.deepEqual(redirects, redirect ? [root + 'zh/' + suffix] : [], context);
    if (redirect) return;

    const zh = file.startsWith('zh/');
    const target = root + (zh ? file.slice(3) : 'zh/' + file);
    if (file.endsWith('index.html')) {
        assert.equal(new URL(link.href, location).href, target + suffix, context);
        location.hash = '#docs';
        events.hashchange?.();
        assert.equal(new URL(link.href, location).href, target + location.search + '#docs', context);
    } else {
        assert.equal(new URL(link.href, location).pathname, new URL(target).pathname, context);
    }
    if (!file.endsWith('index.html')) {
        events.article();
        assert.equal(storage.get(key), zh ? 'en' : 'zh-CN', context);
        storage.delete(key);
    }
    events.click?.();
    if (!blocked) assert.equal(storage.get(key), zh ? 'en' : 'zh-CN', context);
}
visit('', ['fr', 'zh-CN', 'en'], {redirect: true});
visit('', ['de', 'en-GB', 'zh-CN']);
visit('', ['fr', 'de']);
visit('', undefined, {language: 'zh-CN', redirect: true});
visit('', ['zh-CN'], {saved: 'en'});
visit('', ['en'], {saved: 'zh-CN', redirect: true});
visit('', ['zh-CN'], {blocked: true, redirect: true});
visit('', ['en'], {blocked: true});
visit('zh/', ['en'], {saved: 'en'});
for (const file of Object.keys(pages)) visit(file, [file.startsWith('zh/') ? 'en' : 'zh-CN']);
"""
        result = subprocess.run(["node", "-e", runner], input=json.dumps(pages), text=True, capture_output=True)
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_no_weekly_report_walkthrough(self):
        files = list(DOCS.parent.glob("README*.md"))
        files.extend(p for p in DOCS.rglob("*") if p.suffix in {".md", ".html", ".txt", ".xml"})
        for path in files:
            self.assertIsNone(re.search(r"weekly report|周报|report-42|req_week_|tollarch-cinetic",
                                        path.read_text(encoding="utf-8"), re.I), path)
        self.assertFalse(list((DOCS / "media").glob("tollarch-cinetic-*")))

    def test_shared_budget_walkthrough(self):
        for language, suffix in (("", ""), ("zh/", ".zh-CN")):
            with self.subTest(language=language):
                base = DOCS / language
                target = "site-docs/shared-budget.html"
                path = base / target
                page = Page(path)
                self.assertTrue(page.source_link and page.source_link.endswith(f"/guide/shared-budget{suffix}.md"))
                article = path.read_text(encoding="utf-8").split("<article", 1)[1].split("</article>", 1)[0]
                self.assertIn("x_tollarch_request_id", article)
                self.assertIn("x_tollarch_charge", article)
                self.assertIn("Bob", article)
                self.assertIn("Alice", article)
                self.assertIn("not_billed", article)
                self.assertIn('href="limits-and-billing.html"', article)
                self.assertIn('href="inspect-request.html"', article)
                root, = Page(base / "index.html").urls("canonical")
                for section in ("demo", "quickstart"):
                    self.assertIn(f'href="{root}#{section}"', article)
                demo = (base / "index.html").read_text(encoding="utf-8").split('id="demo"', 1)[1].split("</section>", 1)[0]
                self.assertNotIn(f'href="{target}"', demo)

    def test_operator_commands_copy_one_action(self):
        # Compare the whole clipboard payload without running a command from the guide.
        prefix = "kubectl -n tollarch exec deploy/tollarch -- tollarch-server "
        member = '-user "${member_id:?}"'
        actions = [
            "keys list " + member,
            "keys create " + member + " -expires 2h -models deepseek-v4.1-flash -budget 1",
            "keys revoke " + member + ' -id "${key_id:?}"',
            "requests " + member + " -since 2h",
            "requests -key laptop -status error -limit 200",
            'requests -id "${request_id:?}" -json',
        ]
        for language in ("", "zh/"):
            with self.subTest(language=language):
                page = (DOCS / language / "site-docs/install.html").read_text(encoding="utf-8")
                blocks = re.findall(r'<pre><code[^>]*>(.*?)</code></pre>', page, re.S)
                commands = [unescape(block).strip() for block in blocks
                            if "tollarch-server keys" in block or "tollarch-server requests" in block]
                self.assertEqual(commands, [prefix + action for action in actions])

    def test_preview_image_and_first_instance(self):
        tag = "v0.1.0-rc.1"
        image = f"ghcr.io/caoergou/tollarch:{tag}"
        demo = "docker run --rm --pull=always -p 127.0.0.1:8080:8080 ghcr.io/caoergou/tollarch:edge --demo"
        run = ("docker run -d --name tollarch --restart unless-stopped -p 127.0.0.1:8080:8080 "
               f"-v tollarch-data:/var/lib/tollarch -v tollarch-keys:/keys {image} "
               "&& docker exec tollarch tollarch-server setup-token")
        for lang, suffix in (("", ""), ("zh/", ".zh-CN")):
            readme = (DOCS.parent / f"README{suffix}.md").read_text(encoding="utf-8")
            home = (DOCS / lang / "index.html").read_text(encoding="utf-8")
            guide = (DOCS / "guide" / f"install{suffix}.md").read_text(encoding="utf-8")
            hero = home.split("</section>", 1)[0].split('<section class="hero">')[1]
            self.assertIn('href="#demo"', hero)
            self.assertNotIn('.zip', hero)
            self.assertNotIn('docker build', hero)
            self.assertNotIn('docker tag', hero)
            self.assertIn('href="http://localhost:8080/setup"', hero)
            self.assertEqual([unescape(command) for command in
                              re.findall(r"<pre><code>(.*?)</code></pre>", hero, re.S)], [run])
            self.assertIn(demo, readme)
            self.assertIn(f"<code>{demo}</code>", home)
            self.assertEqual(unescape(home).count(f"<code>{run}</code>"), 1)
            for source in (readme.split("![", 1)[0], guide.split("### ", 1)[0]):
                self.assertNotIn(".zip", source)
                self.assertIn(f"\n{run}\n", source)
                self.assertNotIn("docker tag", source)
                self.assertNotIn("docker build", source)
                self.assertEqual(source.count("docker run "), 1)
            self.assertLess(guide.index(f"docker pull {image} && docker tag {image} tollarch"),
                            guide.index("docker run -d --pull=never --name tollarch"))

    def test_local_image_commands_do_not_pull(self):
        # Missing the local build must not fetch an unrelated image of the same name.
        for path in (DOCS.parent / 'README.md', DOCS.parent / 'README.zh-CN.md',
                     DOCS / 'guide/install.md', DOCS / 'guide/install.zh-CN.md', DOCS / 'api.md'):
            source = path.read_text(encoding='utf-8').replace('\\\n', ' ')
            commands = re.findall(r'docker run [^\n`]+ (?:tollarch|<image>)(?=`|$)', source, re.M)
            if path.name.startswith("README"):
                self.assertEqual(commands, [], path)
                self.assertEqual(source.count('docker run '), 2)
            else:
                self.assertTrue(commands, path)
            for command in commands:
                with self.subTest(path=path, command=command):
                    self.assertIn('--pull=never', command.split()[:-1])

    def test_ai_deployment_prompt(self):
        for lang, suffix in (("", ""), ("zh/", ".zh-CN")):
            with self.subTest(lang=lang):
                home = (DOCS / lang / "index.html").read_text(encoding="utf-8")
                self.assertNotIn('href="#ai-deploy"', home.split('</section>', 1)[0])
                guide = (DOCS / "guide" / f"install{suffix}.md").read_text(encoding="utf-8")
                prompt = guide.split('```text\n', 1)[1].split('\n```', 1)[0]
                page = (DOCS / lang / "site-docs/install.html").read_text(encoding="utf-8")
                self.assertIn(prompt, unescape(page))
                self.assertNotIn("tollarch:latest", prompt)
                self.assertNotIn("docker build", prompt)
                for part in ('ghcr.io/caoergou/tollarch:v0.1.0-rc.1', '127.0.0.1:8080:8080',
                             'tollarch-data:/var/lib/tollarch', 'tollarch-keys:/keys',
                             'http://localhost:8080/readyz', 'http://localhost:8080/setup',
                             'docker exec tollarch tollarch-server setup-token',
                             '只展示，不执行' if lang else 'without running it'):
                    self.assertIn(part, prompt)

    def test_first_personal_requests(self):
        for filename, title, steps in (
            ("README.md", "Make your first real call",
             ("Try model", "Send", "My usage", "cost", "Client setup", "Command line",
              "Install command", "Allow", "Setup command", "Verify setup", "My usage", "cost")),
            ("README.zh-CN.md", "发出第一次真实请求",
             ("试用模型", "发送", "我的用量", "费用", "客户端接入", "命令行工具",
              "安装命令", "允许登录", "配置命令", "验证接入", "我的用量", "费用")),
        ):
            with self.subTest(filename=filename):
                readme = (DOCS.parent / filename).read_text(encoding="utf-8")
                section = readme.split(f"## {title}\n", 1)[1].split("\n## ", 1)[0]
                for step in steps:
                    _, found, section = section.partition(step)
                    self.assertTrue(found, f"Missing or out of order: {step}")

    def test_overview_points_to_the_refused_request(self):
        for locale in ("", "zh/"):
            with self.subTest(locale=locale):
                page = (DOCS / locale / "site-docs/facts.html").read_text(encoding="utf-8")
                paragraph = next(line for line in page.split("<article", 1)[1].splitlines() if 'href="shared-budget.html"' in line)
                self.assertIn("被拒绝的请求" if locale else "refused request", paragraph)
                self.assertIn("CSV", paragraph)

    def test_direct_guide_links_before_fragment_navigation(self):
        # While the HTML parser is running, location.hash is set but :target
        # can still be absent. A cold navigation need not send hashchange.
        runner = r"""
const assert = require('node:assert/strict');
const program = require('node:fs').readFileSync(0, 'utf8');
for (const hash of ['#demo', '#quickstart', '#first-request', '#ai-deploy', '#clients', '#one-call', '#trade-offs']) {
  const details = parentElement => ({
    tagName: 'DETAILS', parentElement, open: false, querySelector: () => null,
    matches: () => false, before() {}, scrollIntoView() {}
  });
  const install = details(null);
  const first = details(install);
  const nodes = { 'install-guide': install, 'first-request': first, 'ai-deploy': {parentElement: first, scrollIntoView() {}},
    demo: details(null), quickstart: details(null), clients: details(null), 'one-call': details(null), 'trade-offs': details(null) };
  const document = { getElementById: id => nodes[id], querySelector: () => null, querySelectorAll: () => [] };
  const window = { matchMedia: () => ({ matches: true, addEventListener() {} }), addEventListener() {} };
  require('node:vm').runInNewContext(program, {window, document, location: {hash}});
  for (let n = nodes[hash.slice(1)]; n; n = n.parentElement) {
    if (n.tagName === 'DETAILS') assert.ok(n.open, hash);
  }
  assert.equal(install.open, ['#ai-deploy', '#first-request'].includes(hash));
}
"""
        for locale in ("", "zh/"):
            with self.subTest(locale=locale):
                page = (DOCS / locale / "index.html").read_text(encoding="utf-8")
                script, = [s for s in re.findall(r"<script>(.*?)</script>", page, re.S) if "revealGuide" in s]
                result = subprocess.run(["node", "-e", runner], input=script, text=True, capture_output=True)
                self.assertEqual(result.returncode, 0, result.stderr)

    def test_demo_waits_for_the_console_and_leaves_the_preview_available(self):
        runner = r"""
const assert = require('node:assert/strict');
const source = require('node:fs').readFileSync(0, 'utf8');
function visit(hash = '') {
  const events = {}, timers = new Map(), images = [], visits = [];
  let timer = 0;
  const link = { href: 'https://example.test', textContent: 'Open', contains: target => link === target,
    addEventListener: (key, fn) => { events[key] = fn; } };
  const status = {};
  const browser = {
    document: { documentElement: { lang: 'en' }, hidden: false,
      addEventListener: (key, fn) => { events['document-' + key] = fn; },
      getElementById: id => id === 'try' ? link : id === 'demo-status' ? status : {} },
    location: { hash, assign: value => visits.push(value) },
    window: { addEventListener: (key, fn) => { events[key] = fn; } },
    Image: class { constructor() { images.push(this); } },
    setTimeout: fn => { timers.set(++timer, fn); return timer; }, clearTimeout: id => timers.delete(id),
  };
  require('node:vm').runInNewContext(source, browser);
  return {events, timers, images, visits, link, status, browser,
    click: () => events.click({button: 0, preventDefault() {}}),
    tick() { const [id, fn] = timers.entries().next().value; timers.delete(id); fn(); }};
}
const v = visit();
assert.equal(v.images.length, 0);
v.events.click({button: 0, ctrlKey: true, preventDefault() { assert.fail(); }});
assert.equal(v.images.length, 0);
v.click();
assert.match(v.images[0].src, /^https:\/\/example\.test\/favicon\.png\?/);
v.images[0].onerror();
assert.equal(v.visits.length, 0);
v.tick();
v.images[1].onload();
assert.deepEqual(v.visits, [v.link.href]);
assert.equal(v.timers.size, 0);
const hidden = visit('#live');
hidden.browser.document.hidden = true;
hidden.images[0].onload();
assert.equal(hidden.visits.length, 0);
assert.match(hidden.status.textContent, /ready/);
const reading = visit('#live');
reading.events['document-click']({target: { closest: () => null }});
reading.images[0].onload();
assert.equal(reading.visits.length, 1);
const stalled = visit('#live');
const late = stalled.images[0].onload;
for (let n = 0; n < 40 && stalled.timers.size; n++) stalled.tick();
assert.equal(stalled.timers.size, 0);
assert.ok(stalled.images.length > 1 && stalled.images.length <= 10);
assert.ok(stalled.status.textContent);
late();
assert.equal(stalled.visits.length, 0);
stalled.click();
stalled.images.at(-1).onload();
assert.equal(stalled.visits.length, 1);
for (const action of ['pagehide', 'hashchange', 'click', 'document-click']) {
  const a = visit('#live');
  const arrive = a.images[0].onload;
  if (action === 'click') a.click();
  else { a.browser.location.hash = '#why-tollarch'; a.events[action]({ target: { closest: () => true } }); }
  arrive();
  assert.equal(a.visits.length, 0);
  assert.equal(a.timers.size, 0);
}
"""
        for locale in ("", "zh/"):
            with self.subTest(locale=locale):
                page = (DOCS / locale / "index.html").read_text(encoding="utf-8")
                self.assertIn('id="live"', page)
                self.assertIn('id="demo-status"', page)
                self.assertLess(page.index('id="show-providers"'), page.index('id="show-access"'))
                code, = re.findall(r'<script id="demo-launch">(.*?)</script>', page, re.S)
                result = subprocess.run(["node", "-e", runner], input=code, text=True, capture_output=True)
                self.assertEqual(result.returncode, 0, result.stderr)

    def test_mobile_start_order(self):
        for locale in ("", "zh/"):
            with self.subTest(locale=locale):
                home = (DOCS / locale / "index.html").read_text(encoding="utf-8")
                hero = home.split('<section class="hero">')[1].split("</section>", 1)[0]
                self.assertIn('href="https://tollarch-demo.onrender.com"', hero)
                self.assertIn("502", hero)
                self.assertIn('class="btn btn-secondary tour-link" href="#why-tollarch"', hero)
                self.assertIn('<details id="install-guide">', hero)
                self.assertNotIn('<details id="install-guide" open', hero)
                self.assertLess(hero.index("onrender.com"), hero.index('id="docker"'))
                self.assertLess(hero.index("setup-token"), hero.index('href="http://localhost:8080/setup"'))
                self.assertLess(home.index('id="first-request"'), home.index('id="why-tollarch"'))
                for target in ('one-call', 'trade-offs', 'demo', 'quickstart'):
                    self.assertIn(f'<details id="{target}">', home)
                page = Page(DOCS / locale / "index.html")
                self.assertEqual(len(page.ids), len(set(page.ids)))
                for link in re.findall(r'href="#([^"]+)"', home):
                    self.assertIn(link, page.ids)
                self.assertIn('assets/arch.webp', home)
                self.assertLess((DOCS / "assets/arch.webp").stat().st_size, 240_000)

    def test_landing_pictures_and_demo_warning(self):
        for language, suffix in (("", "en"), ("zh/", "zh")):
            with self.subTest(language=language):
                home = DOCS / language / "index.html"
                landing = home.read_text(encoding="utf-8")
                pictures = re.findall(r'(?:<img src|srcset)="([^"]*media/[^"]+)"', landing)
                self.assertNotIn("<video", landing)
                self.assertNotIn("story-caption", landing)
                names = ("console-overview", "landing-overview-phone", "landing-provider", "landing-groups",
                         "landing-refused", "landing-member", "landing-admin")
                self.assertCountEqual(pictures, [f"{'../' if language else ''}media/{name}-{suffix}.png" for name in names])
                for picture in pictures:
                    file = (home.parent / picture).resolve()
                    self.assertTrue(file.is_file(), picture)
                    self.assertLess(file.stat().st_size, 300_000, picture)
                tags = re.findall(r"<(?:img|source) [^>]*media/[^>]+>", landing)
                self.assertEqual(len(tags), len(names))
                for tag in tags:
                    self.assertRegex(tag, r' width="\d+"')
                    self.assertRegex(tag, r' height="\d+"')
                    if tag.startswith("<img"):
                        self.assertRegex(tag, r' alt="[^"]+"')
                # A sleeping demo can answer 502, so its only link stands in the box with the warning.
                box = landing.split('<div class="demo-start">')[1].split("</div>")[0]
                self.assertEqual(landing.count("onrender.com"), 1)
                self.assertRegex(box, r'<a [^>]*href="https://[^"]*onrender\.com[^"]*"')
                self.assertIn("502", box)

    def test_no_changelog(self):
        # Pull request titles become the release notes. The page is gone, so a link to it is dead.
        files = [f for pattern in ("*.html", "llms.txt") for f in DOCS.rglob(pattern)]
        self.assertGreater(len(files), 4)
        for file in files:
            with self.subTest(file=file.relative_to(DOCS).as_posix()):
                self.assertNotEqual(file.name, "changelog.html")
                self.assertNotIn("changelog.html", file.read_text(encoding="utf-8"))

    def test_task_entry_points(self):
        for language in ("", "zh/"):
            with self.subTest(language=language):
                home = DOCS / language / "index.html"
                landing = home.read_text(encoding="utf-8")
                self.assertIn('href="#docs"', landing)
                self.assertIn("docs", Page(home).ids)
                self.assertIn('href="site-docs/inspect-request.html"', landing.split('<section id="docs"')[0])
                cards = re.findall(r'class="doc-link-card" href="(.*?)"', landing)
                for slug in ("inspect-request", "limits-and-billing", "member-setup"):
                    target = f"site-docs/{slug}.html"
                    self.assertIn(target, cards)
                    path = home.parent / target
                    article = path.read_text(encoding="utf-8")
                    back_links = re.findall(r'href="([^"]+#docs)"', article)
                    self.assertIn(home.as_uri() + "#docs",
                                  [urljoin(path.as_uri(), href) for href in back_links])
                    page = Page(path)
                    self.assertTrue(page.disclosures)
                    self.assertEqual(len(page.ids), len(set(page.ids)))
                    self.assertNotIn('markdown="', article)
                    if slug == "member-setup":
                        self.assertIn('href="#cursor"', article)
                        self.assertIn("cursor", page.ids)
                        if language == "zh/":
                            self.assertIn('href="#让同事和-agent-共用组额度"', article)
                            self.assertNotIn('href="#让同事和-agent-共用部门预算"', article)
                            self.assertIn("让同事和-agent-共用组额度", page.ids)
                            self.assertIn("让同事和-agent-共用部门预算", page.ids)
                    if slug == "limits-and-billing":
                        self.assertIn('href="#verify-in-console"', article)
                        self.assertIn("verify-in-console", page.ids)
                    if slug == "inspect-request":
                        run, = [link for link in cards if link.startswith(target + "#")]
                        self.assertIn(unquote(urlsplit(run).fragment), page.ids)

    def test_setup_actions(self):
        for language, suffix in (("", ""), ("zh/", ".zh-CN")):
            with self.subTest(language=language):
                path = DOCS / language / "site-docs/member-setup.html"
                page = Page(path)
                source = (DOCS / f"guide/member-setup{suffix}.md").read_text(encoding="utf-8")
                headings = re.findall(r"^#{3,4} ", source, re.M)
                self.assertTrue(headings)
                self.assertEqual(len(headings), len(page.headings))
                self.assertEqual(len(headings), len(page.disclosures))
                self.assertFalse(any("open" in d for d in page.disclosures))
                self.assertEqual(len(set(page.ids)), len(page.ids))
                landing = (DOCS / language / "index.html").read_text(encoding="utf-8")
                target, = re.findall(r'href="site-docs/member-setup.html#([^"]+)"', landing)
                self.assertIn(unquote(target), page.ids)


if __name__ == "__main__":
    unittest.main()
