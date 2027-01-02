#!/usr/bin/env python3
"""Generate Tollarch's bilingual home page and documentation."""

from __future__ import annotations

import json
import posixpath
import re
import struct
import sys
import xml.etree.ElementTree as ET
from dataclasses import dataclass
from html import escape as esc
from pathlib import Path
from typing import Final, Literal
from urllib.parse import quote, urljoin

import markdown
from markdown.extensions.toc import slugify_unicode

Lang = Literal["en", "zh-CN"]

REPO: Final[Path] = Path(sys.argv[1]) if len(sys.argv) > 1 else Path(__file__).resolve().parents[1]
GITHUB: Final[str] = "https://github.com/caoergou/tollarch"
SITE: Final[str] = "https://tollarch.itseric.dev/"
DEMO: Final[str] = "https://tollarch-demo.onrender.com"
SOURCE: Final[str] = f"{GITHUB}/blob/main"
LOCAL_VERSION: Final[str] = "v0.1.0-rc.1"
# The same command as in README.md. The landing page takes it from here only.
RUN_DEMO: Final[str] = "docker run --rm --pull=always -p 127.0.0.1:8080:8080 ghcr.io/caoergou/tollarch:edge --demo"

RUN_LOCAL: Final[str] = (
    "docker run -d --name tollarch --restart unless-stopped -p 127.0.0.1:8080:8080 "
    f"-v tollarch-data:/var/lib/tollarch -v tollarch-keys:/keys ghcr.io/caoergou/tollarch:{LOCAL_VERSION} "
    "&& docker exec tollarch tollarch-server setup-token"
)


BRAND_SVG: Final[str] = "data:image/svg+xml," + quote(
    (REPO / "web/public/tollarch.svg").read_text(encoding="utf-8").strip(),
    safe="",
)


@dataclass(frozen=True)
class DocEntry:
    slug: str
    section_en: str
    section_zh: str
    title_en: str
    title_zh: str
    desc_en: str
    desc_zh: str
    src_en: str
    src_zh: str  # Falls back to src_en when a reference doc is English-canonical


DOCS_CATALOG: Final[tuple[DocEntry, ...]] = (
    DocEntry(
        slug="install",
        section_en="Get started",
        section_zh="快速上手",
        title_en="Install Tollarch",
        title_zh="安装与登录",
        desc_en="Install on one host, configure sign-in, and set up HTTPS.",
        desc_zh="在单机上安装，配置登录方式与 HTTPS。",
        src_en="docs/guide/install.md",
        src_zh="docs/guide/install.zh-CN.md",
    ),
    DocEntry(
        slug="connect-provider",
        section_en="Get started",
        section_zh="快速上手",
        title_en="Connect a provider",
        title_zh="接入供应商",
        desc_en="Import a configuration, check subscription pricing, and grant model access.",
        desc_zh="导入已有配置，核对套餐与价格，按组开放模型。",
        src_en="docs/guide/connect-provider.md",
        src_zh="docs/guide/connect-provider.zh-CN.md",
    ),
    DocEntry(
        slug="member-setup",
        section_en="Get started",
        section_zh="快速上手",
        title_en="Connect people and service accounts",
        title_zh="接入同事和服务账号",
        desc_en="Set up Cursor or a CLI, request a service account and check usage.",
        desc_zh="配置 Cursor 或命令行工具，申请服务账号，核对用量。",
        src_en="docs/guide/member-setup.md",
        src_zh="docs/guide/member-setup.zh-CN.md",
    ),
    DocEntry(
        slug="shared-budget",
        section_en="Get started",
        section_zh="快速上手",
        title_en="Check a shared budget",
        title_zh="核对共用额度和账单",
        desc_en="Look up a refused request by ID and check its billing status in the CSV.",
        desc_zh="用请求 ID 查明拒绝原因，核对当时的可用额度和 CSV 中的计费状态。",
        src_en="docs/guide/shared-budget.md",
        src_zh="docs/guide/shared-budget.zh-CN.md",
    ),
    DocEntry(
        slug="limits-and-billing",
        section_en="Operations",
        section_zh="日常管理",
        title_en="Spending limits and costs",
        title_zh="花费上限与费用",
        desc_en="Set a shared group limit for a teammate and an agent. Check the bill.",
        desc_zh="为同事和 Agent 设置组共用额度，核对账单。",
        src_en="docs/guide/limits-and-billing.md",
        src_zh="docs/guide/limits-and-billing.zh-CN.md",
    ),
    DocEntry(
        slug="coding-budget",
        section_en="Operations",
        section_zh="日常管理",
        title_en="Claude Code and Codex budgets",
        title_zh="Claude Code 和 Codex 预算",
        desc_en="Share one limit across coding clients and verify the bill.",
        desc_zh="让编程客户端共用额度并核对账单。",
        src_en="docs/guide/coding-budget.md",
        src_zh="docs/guide/coding-budget.zh-CN.md",
    ),
    DocEntry(
        slug="agent-budget",
        section_en="Operations",
        section_zh="日常管理",
        title_en="Stop repeated charges",
        title_zh="排查 Agent 持续扣费",
        desc_en="Contain repeated calls and resume only unfinished work.",
        desc_zh="拦截重复调用，只恢复未完成的步骤。",
        src_en="docs/guide/agent-budget.md",
        src_zh="docs/guide/agent-budget.zh-CN.md",
    ),
    DocEntry(
        slug="inspect-request",
        section_en="Operations",
        section_zh="日常管理",
        title_en="Investigate a request",
        title_zh="排查请求",
        desc_en="Check when to retry a 402 or look up a request ID and its cost.",
        desc_zh="遇到 402 能重试吗？按请求 ID 查原因和费用。",
        src_en="docs/guide/inspect-request.md",
        src_zh="docs/guide/inspect-request.zh-CN.md",
    ),
    DocEntry(
        slug="upgrade-and-backup",
        section_en="Operations",
        section_zh="日常管理",
        title_en="Upgrade and backup",
        title_zh="升级与备份",
        desc_en="Back up your database and sealing key before upgrading.",
        desc_zh="升级前备份数据库和凭证封存密钥，了解如何恢复。",
        src_en="docs/guide/upgrade-and-backup.md",
        src_zh="docs/guide/upgrade-and-backup.zh-CN.md",
    ),
    DocEntry(
        slug="multi-replica",
        section_en="Operations",
        section_zh="日常管理",
        title_en="Multiple replicas on PostgreSQL",
        title_zh="PostgreSQL 多副本部署",
        desc_en="Review the 3-replica acceptance bounds, limits and Helm values.",
        desc_zh="查看三副本验收边界、限制与 Helm 部署配置。",
        src_en="docs/guide/multi-replica.md",
        src_zh="docs/guide/multi-replica.zh-CN.md",
    ),
    DocEntry(
        slug="providers-and-clients",
        section_en="Evaluate",
        section_zh="选型与版本",
        title_en="Providers and clients",
        title_zh="供应商与客户端",
        desc_en="Check provider presets, client setup options, and API formats.",
        desc_zh="查看供应商预设、客户端配置方式和接口兼容性。",
        src_en="docs/providers-and-clients.md",
        src_zh="docs/providers-and-clients.zh-CN.md",
    ),
    DocEntry(
        slug="facts",
        section_en="Evaluate",
        section_zh="选型与版本",
        title_en="Tollarch at a glance",
        title_zh="产品概览",
        desc_en="Check license, sign-in, storage and spending controls.",
        desc_zh="核对许可、登录、存储和费用控制。",
        src_en="docs/facts.md",
        src_zh="docs/facts.zh-CN.md",
    ),
    DocEntry(
        slug="faq",
        section_en="Evaluate",
        section_zh="选型与版本",
        title_en="Frequently asked questions",
        title_zh="常见问题",
        desc_en="Understand shared balances, refusals and charges.",
        desc_zh="了解组余额、请求被拒与计费。",
        src_en="docs/faq.md",
        src_zh="docs/faq.zh-CN.md",
    ),
    DocEntry(
        slug="comparison",
        section_en="Evaluate",
        section_zh="选型与版本",
        title_en="Choosing a gateway",
        title_zh="网关选型",
        desc_en="Try the same onboarding and cost checks across gateways.",
        desc_zh="用同一组接入和费用问题评估不同网关。",
        src_en="docs/comparison.md",
        src_zh="docs/comparison.zh-CN.md",
    ),
    DocEntry(
        slug="litellm-alternative",
        section_en="Evaluate",
        section_zh="选型与版本",
        title_en="A LiteLLM migration trial",
        title_zh="试用 LiteLLM 替代方案",
        desc_en="Test key ownership, shared spending and rollback before changing clients.",
        desc_zh="迁移前检查密钥归属、组共用额度和恢复步骤。",
        src_en="docs/litellm-alternative.md",
        src_zh="docs/litellm-alternative.zh-CN.md",
    ),
    DocEntry(
        slug="gateway-trial",
        section_en="Evaluate",
        section_zh="选型与版本",
        title_en="Compare four gateways",
        title_zh="四款网关试用指南",
        desc_en="Plan a trial with New API, Portkey, Bifrost or Tollarch.",
        desc_zh="为 New API、Portkey、Bifrost 或 Tollarch 设计一次小组试用。",
        src_en="docs/gateway-trial.md",
        src_zh="docs/gateway-trial.zh-CN.md",
    ),
    DocEntry(
        slug="roadmap",
        section_en="Evaluate",
        section_zh="选型与版本",
        title_en="Roadmap",
        title_zh="路线图",
        desc_en="Check what you can try, what needs verification and what comes next.",
        desc_zh="区分当前源码、首发验收和后续计划。",
        src_en="docs/roadmap.md",
        src_zh="docs/roadmap.zh-CN.md",
    ),
    DocEntry(
        slug="known-limitations",
        section_en="Evaluate",
        section_zh="选型与版本",
        title_en="Known limitations",
        title_zh="已知限制",
        desc_en="Review deployment, billing, and privacy considerations.",
        desc_zh="部署前核对多副本、费用计算与隐私限制。",
        src_en="docs/known-limitations.md",
        src_zh="docs/known-limitations.zh-CN.md",
    ),
    DocEntry(
        slug="api",
        section_en="Reference",
        section_zh="技术参考",
        title_en="HTTP API reference",
        title_zh="HTTP 接口参考（英文）",
        desc_en="Model requests, management APIs, and diagnostics.",
        desc_zh="查看模型调用、管理接口与故障诊断方法。",
        src_en="docs/api.md",
        src_zh="docs/api.md",
    ),
    DocEntry(
        slug="architecture",
        section_en="Reference",
        section_zh="技术参考",
        title_en="Architecture",
        title_zh="系统架构（英文）",
        desc_en="Request handling, process roles, and storage.",
        desc_zh="了解请求处理、进程职责和存储方式。",
        src_en="docs/architecture.md",
        src_zh="docs/architecture.md",
    ),
    DocEntry(
        slug="invariants",
        section_en="Reference",
        section_zh="技术参考",
        title_en="Engineering invariants",
        title_zh="工程约束（英文）",
        desc_en="Safety and accounting rules tested in the codebase.",
        desc_zh="了解安全与费用计算的测试约束。",
        src_en="docs/invariants.md",
        src_zh="docs/invariants.md",
    ),
)

# Resolve links against the source file, including language switches and repository files.
DOC_LINKS = {src: (entry.slug, lang) for entry in DOCS_CATALOG
             for src, lang in ((entry.src_zh, "zh-CN"), (entry.src_en, "en"))}


def doc_groups(lang: Lang) -> dict[str, list[DocEntry]]:
    groups: dict[str, list[DocEntry]] = {}
    for entry in DOCS_CATALOG:
        section = entry.section_zh if lang == "zh-CN" else entry.section_en
        groups.setdefault(section, []).append(entry)
    return groups


def page_urls(entry: DocEntry | None = None) -> dict[Lang, str]:
    """Canonical pages for a guide or the home page, one per source language."""
    path = f"site-docs/{entry.slug}.html" if entry else ""
    urls: dict[Lang, str] = {"en": SITE + path}
    # The Chinese navigation also wraps some English-only reference pages.
    if entry is None or entry.src_zh != entry.src_en:
        urls["zh-CN"] = SITE + "zh/" + path
    return urls


def discovery_links(urls: dict[Lang, str], lang: Lang) -> str:
    links = [
        f'<link rel="canonical" href="{esc(urls.get(lang, urls["en"]))}">',
        f'<link rel="sitemap" type="application/xml" href="{SITE}sitemap.xml">',
    ]
    if len(urls) > 1:
        links.extend(f'<link rel="alternate" hreflang="{code}" href="{esc(url)}">'
                     for code, url in urls.items())
    return "\n  ".join(links)


def render_sitemap() -> str:
    root = ET.Element("urlset", xmlns="http://www.sitemaps.org/schemas/sitemap/0.9")
    for entry in (None, *DOCS_CATALOG):
        for url in page_urls(entry).values():
            ET.SubElement(ET.SubElement(root, "url"), "loc").text = url
    ET.indent(root)
    return ET.tostring(root, encoding="unicode", xml_declaration=True) + "\n"


def published_markdown(src: str) -> str:
    # Only docs/ is published, so every source has to be in that tree.
    return src.removeprefix("docs/")


def render_full_guides(lang: Lang) -> str:
    """Keep every guide attributable and its relative Markdown links usable in a bundle."""
    parts = ["# Tollarch"]
    for entry in DOCS_CATALOG:
        src = entry.src_zh if lang == "zh-CN" else entry.src_en
        url = SITE + published_markdown(src)
        body = (REPO / src).read_text(encoding="utf-8").strip()
        # The raw Markdown served by Pages has no element IDs. Link to rendered
        # sections while keeping whole-document references in Markdown.
        urls = page_urls(entry)
        page_lang = lang if lang in urls else "en"

        def link(match: re.Match[str]) -> str:
            href = match[1]
            if "#" in href:
                target = urljoin(urls[page_lang], rendered_href(href, src, page_lang))
            else:
                target = urljoin(url, href)
            return f"]({target})"

        body = re.sub(r"\]\(([^)\s]+)\)", link, body)
        parts.append(f"---\n\nSource: {url}\n\n{body}")
    return "\n\n".join(parts) + "\n"


def render_llms_txt(lang: Lang) -> str:
    zh = lang == "zh-CN"
    intro = (
        "Tollarch 是团队共用的自托管 AI 网关，按 Apache-2.0 开源。一个 Go 可执行文件即可运行，默认使用 SQLite，也支持 PostgreSQL。"
        "内置 OIDC 单点登录，无需另购许可。发给供应商前，网关按预计费用预留预算，余额不足时拦截请求。"
        "收到用量后按实际费用结算，可凭响应头 X-Tollarch-Request-Id 逐笔核账。" if zh else
        "Tollarch is a self-hosted AI gateway for teams, licensed under Apache-2.0. A single Go binary runs with SQLite by default or PostgreSQL. "
        "Built-in OIDC sign-in requires no extra license. The gateway reserves estimated spend before dispatch and refuses requests "
        "that exceed the available budget. It settles reported usage and returns X-Tollarch-Request-Id for per-request reconciliation."
    )
    full = SITE + ("zh/" if zh else "") + "llms-full.txt"
    label = "下载全部指南" if zh else "All guides in one file"
    lines = ["# Tollarch", "", f"> {intro}", "", f"[{label}]({full})"]
    for section, entries in doc_groups(lang).items():
        lines.extend(["", f"## {section}", ""])
        for entry in entries:
            title = entry.title_zh if zh else entry.title_en
            desc = entry.desc_zh if zh else entry.desc_en
            path = published_markdown(entry.src_zh if zh else entry.src_en)
            lines.append(f"- [{title}]({SITE}{path}) — {desc}")
    lines.extend(["", "## 其他语言" if zh else "## Other languages", "",
                  f"- [English]({SITE}llms.txt)" if zh else f"- [简体中文]({SITE}zh/llms.txt)"])
    return "\n".join(lines) + "\n"


# Select a translation only at the project root. Explicit index.html links
# keep the language switch usable even if the browser blocks storage.
LANGUAGE_SCRIPT: Final[str] = """<script id="site-language">
(() => {
  const key = 'tollarch.site.language';
  const directory = location.pathname.endsWith('/');
  if (directory && document.documentElement.lang === 'en') {
    let choice;
    try {
      choice = localStorage.getItem(key);
    } catch { /* Storage is optional. */ }
    const languages = navigator.languages?.length ? navigator.languages : [navigator.language];
    if (choice !== 'en' && choice !== 'zh-CN') {
      choice = languages.find(tag => /^(en|zh)(-|$)/i.test(tag));
    }
    if (/^zh(-|$)/i.test(choice)) {
      location.replace('zh/' + location.search + location.hash);
      return;
    }
  }

  document.addEventListener('DOMContentLoaded', () => {
    const link = document.querySelector('a.lang-pill');
    // Guides can link to their translation in the article as well as the header.
    for (const anchor of document.links) {
      if (anchor.href !== link.href) continue;
      anchor.addEventListener('click', () => {
        try {
          localStorage.setItem(key, link.getAttribute('hreflang'));
        } catch { /* The explicit link still works. */ }
      });
    }
    // Homepage sections share IDs across languages. Guide headings can differ.
    if (directory || location.pathname.endsWith('/index.html')) {
      const target = new URL(link.href);
      const sync = () => {
        target.search = location.search;
        target.hash = location.hash;
        link.href = target.href;
      };
      sync();
      window.addEventListener('hashchange', sync);
    }
  });
})();
</script>"""


# Check an application asset, not an opaque cross-origin response that also succeeds on a 502.
DEMO_SCRIPT: Final[str] = r"""<script id="demo-launch">
(() => {
  const link = document.getElementById('try');
  const status = document.getElementById('demo-status');
  const options = document.getElementById('demo-options');
  document.getElementById('demo-direct').href = link.href;
  const label = link.textContent;
  const zh = document.documentElement.lang === 'zh-CN';
  let active;
  function stop(message = '') {
    if (active) clearTimeout(active.timer);
    active = null;
    link.textContent = label;
    status.textContent = message;
    options.hidden = !message;
  }
  function start() {
    const run = {};
    active = run;
    link.textContent = zh ? '取消等待' : 'Cancel';
    status.textContent = zh ? '正在启动演示，准备好后自动打开。' : 'Starting the demo. It will open when ready.';
    options.hidden = false;
    function probe(attempt) {
      const icon = new Image();
      const current = () => active === run && run.icon === icon;
      run.icon = icon;
      function retry() {
        if (!current()) return;
        clearTimeout(run.timer);
        run.icon = null;
        if (attempt === 10) {
          stop(zh ? '暂时无法连接。可重试或查看接入演示。' : 'The demo is unreachable. Try again or preview setup.');
          return;
        }
        run.timer = setTimeout(() => probe(attempt + 1), Math.min(8000, attempt * 3000));
      }
      icon.onload = () => {
        if (!current()) return;
        if (document.hidden) {
          stop(zh ? '演示已就绪，可直接打开控制台。' : 'The demo is ready. Open it directly.');
          return;
        }
        stop();
        location.assign(link.href);
      };
      icon.onerror = retry;
      run.timer = setTimeout(retry, 5000);
      icon.referrerPolicy = 'no-referrer';
      icon.src = link.href.replace(/\/$/, '') + '/favicon.png?launch=' + Date.now();
    }
    probe(1);
  }
  link.addEventListener('click', event => {
    if (event.button || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    if (active) stop();
    else start();
  });
  // Choosing another action, even an already selected fragment, cancels the redirect.
  document.addEventListener('click', event => {
    if (active && !link.contains(event.target) && event.target.closest('a, button, summary, label, input')) stop();
  }, true);
  window.addEventListener('pagehide', () => stop());
  window.addEventListener('hashchange', () => {
    stop();
    if (location.hash === '#live') start();
  });
  if (location.hash === '#live') start();
})();
</script>"""


INTERACTIVE_SCRIPT: Final[str] = """<script>
document.querySelectorAll('pre > code').forEach(code => {
  const btn = document.createElement('button');
  const zh = document.documentElement.lang === 'zh-CN';
  const label = zh ? '复制' : 'Copy';
  btn.className = 'copy-btn';
  btn.type = 'button';
  btn.textContent = label;
  btn.addEventListener('click', async () => {
    try {
      await navigator.clipboard.writeText(code.textContent.trim());
      btn.textContent = zh ? '已复制' : 'Copied';
    } catch {
      btn.textContent = zh ? '请手动复制' : 'Copy manually';
    }
    setTimeout(() => { btn.textContent = label; }, 1800);
  });
  code.parentElement.appendChild(btn);
});
</script>"""


def preprocess_list_fences(md_text: str) -> str:
    """Convert indented fenced code blocks inside list items into standard 4-space-indented HTML <pre><code> blocks so Python-Markdown never collapses them into inline `sh ...` spans."""
    lines = md_text.splitlines()
    out: list[str] = []
    i = 0
    fence_re = re.compile(r"^([ \t]+)`{3,}([A-Za-z0-9_+-]*)\s*$")
    while i < len(lines):
        m = fence_re.match(lines[i])
        if m:
            indent, lang_tag = m.group(1), m.group(2)
            close_re = re.compile(r"^" + re.escape(indent) + r"`{3,}\s*$")
            block: list[str] = []
            j = i + 1
            while j < len(lines) and not close_re.match(lines[j]):
                line = lines[j]
                block.append(line[len(indent):] if line.startswith(indent) else line.lstrip())
                j += 1
            if j < len(lines):
                cls = f' class="language-{esc(lang_tag)}"' if lang_tag else ""
                code_html = "\n".join(esc(b) for b in block)
                # Single-line HTML block indented under the list item preserves list numbering!
                encoded = code_html.replace("\n", "&#10;")
                out.append("")
                out.append(f"{indent}<pre><code{cls}>{encoded}</code></pre>")
                out.append("")
                i = j + 1
                continue
        out.append(lines[i])
        i += 1
    return "\n".join(out)


def rendered_href(href: str, src: str, lang: Lang) -> str:
    """Resolve a source link relative to the rendered guide."""
    if href.startswith("#"):
        # GitHub keeps the two hyphens around an ampersand. Python-Markdown collapses them.
        return re.sub("-{2,}", "-", href)
    if href.startswith(("http://", "https://", "mailto:")):
        return href
    path_part, sep, frag = href.partition("#")
    path = posixpath.normpath(posixpath.join(posixpath.dirname(src), path_part))
    if path in DOC_LINKS:
        slug, language = DOC_LINKS[path]
        prefix = ""
        if language != lang and (path.endswith(".zh-CN.md") or path.replace(".md", ".zh-CN.md") in DOC_LINKS):
            prefix = "../../site-docs/" if language == "en" else "../zh/site-docs/"
        target = f"{prefix}{slug}.html"
    else:
        target = f"{SOURCE}/{path}"
    return f"{target}{sep}{frag}"


def rewrite_md_links(html_body: str, src: str, lang: Lang) -> str:
    def repl(match: re.Match[str]) -> str:
        return f'href="{rendered_href(match[1], src, lang)}"'

    return re.sub(r'href="([^"]+)"', repl, html_body)


def header_html(lang: Lang, *, root_prefix: str, alt_href: str, is_landing: bool, active_docs: bool = False) -> str:
    zh = lang == "zh-CN"
    docs_href = "#docs" if is_landing else f"{root_prefix}{'zh/' if zh else ''}index.html#docs"
    home_href = f"{root_prefix}{'zh/' if zh else ''}index.html"
    start_href = "#docker" if is_landing else f"{home_href}#quickstart"
    features_href = "#why-tollarch" if is_landing else f"{home_href}#why-tollarch"
    alt_label = "English" if zh else "中文"
    alt_lang = "en" if zh else "zh-CN"
    bar_cls = "bar bar-landing" if is_landing else "bar"
    return f"""  <header class="site-header">
    <div class="{bar_cls}">
      <a class="mark" href="{home_href}"><img src="{BRAND_SVG}" alt="">Tollarch</a>
      <nav>
        <a class="wide-nav" href="{start_href}">{'快速开始' if zh else 'Quick Start'}</a>
        <a class="wide-nav" href="{features_href}">{'主要功能' if zh else 'What it does'}</a>
        <a href="{docs_href}"{' class="active"' if active_docs else ''}>{'文档' if zh else 'Docs'}</a>
        <a href="{GITHUB}">GitHub</a>
        <a class="lang-pill" href="{alt_href}" hreflang="{alt_lang}" lang="{alt_lang}">{alt_label}</a>
      </nav>
    </div>
  </header>"""


def footer_html(lang: Lang, *, root_prefix: str, is_landing: bool) -> str:
    zh = lang == "zh-CN"
    docs_href = "#docs" if is_landing else f"{root_prefix}{'zh/' if zh else ''}index.html#docs"
    inv_href = f"{root_prefix}{'zh/' if zh else ''}site-docs/invariants.html"
    lim_href = f"{root_prefix}{'zh/' if zh else ''}site-docs/known-limitations.html"
    cls = "site-footer site-footer-landing" if is_landing else "site-footer"
    return f"""  <footer class="{cls}">
    <div>Tollarch · {'团队共用的自托管 AI 网关' if zh else 'A self-hosted AI gateway for your organization'}</div>
    <div class="footer-links">
      <a href="{docs_href}">{'文档' if zh else 'Docs'}</a>
      <a href="{inv_href}">{'工程约束' if zh else 'Invariants'}</a>
      <a href="{lim_href}">{'已知限制' if zh else 'Known Limitations'}</a>
      <a href="{root_prefix}sitemap.xml">{'网站地图' if zh else 'Sitemap'}</a>
      <a href="{GITHUB}/releases">{'发布记录' if zh else 'Releases'}</a>
      <a href="{SOURCE}/SECURITY.md">{'安全政策' if zh else 'Security'}</a>
      <a href="{SOURCE}/LICENSE">Apache-2.0</a>
    </div>
  </footer>"""


def png_size(name: str) -> tuple[int, int]:
    """Width and height in CSS pixels. The pictures are taken at twice that size."""
    with (REPO / "docs/media" / name).open("rb") as file:
        width, height = struct.unpack(">II", file.read(24)[16:])
    return width // 2, height // 2


def render_landing(lang: Lang) -> str:
    zh = lang == "zh-CN"
    root = "../" if zh else ""
    alt = "../index.html" if zh else "zh/index.html"
    urls = page_urls()

    def tr(cn: str, en: str) -> str:
        return cn if zh else en

    def picture(name: str, text: str, caption: str, *, phone: str = "", lazy: bool = True) -> str:
        """A console screenshot in the language of the page. `phone` replaces it on a narrow screen."""
        suffix = tr("zh", "en")
        file = f"{name}-{suffix}.png"
        width, height = png_size(file)
        source = ""
        if phone:
            small = f"{phone}-{suffix}.png"
            small_width, small_height = png_size(small)
            source = (f'<source media="(max-width: 760px)" srcset="{root}media/{small}" '
                      f'width="{small_width}" height="{small_height}">')
        loading = ' loading="lazy"' if lazy else ""
        return (f'<figure class="shot"><a href="{root}media/{file}"><picture>{source}<img src="{root}media/{file}" width="{width}" height="{height}"'
                f'{loading} alt="{esc(text)}"></picture></a>'
                f'<figcaption>{esc(caption)} · {tr("点图查看原图", "Open full image")}</figcaption></figure>')

    title = tr("Tollarch｜团队共用的开源自托管 AI 网关",
               "Tollarch · Open-source, self-hosted AI gateway for teams")
    intro = tr("一行命令启动，接入模型，按组分给团队。成员用自己的密钥，继续使用 Claude Code、Codex 等工具。",
               "Start with one command, connect a provider and share models by group. Members use their own keys in Claude Code, Codex and other tools.")
    run_anchor = tr("追踪一次任务运行", "trace-one-run-of-a-job")

    features = [
        ("providers", tr("接入", "Models"), tr("供应商密钥留在网关", "Keep provider keys on the gateway"),
         tr("选定供应商，填入密钥，核对地址后读取模型。成员用自己的网关密钥，继续使用 Claude Code、Codex 等客户端。",
            "Choose a provider, check the destination and fetch models. People keep their tools, including Claude Code and Codex, and use their own gateway keys."),
         "providers-and-clients.html", tr("供应商与客户端", "Providers and clients"),
         picture("landing-provider", tr("添加供应商并选择模型", "Adding a provider and choosing models"),
                 tr("添加供应商", "Add provider"))),
        ("access", tr("权限", "Access"), tr("按组分配模型", "Share models by group"),
         tr("Data 组可以用 3 个模型，Engineering 组可以用 9 个。成员和服务账号各用自己的密钥，可以单独撤销。",
            "Data has access to 3 models and Engineering has access to 9. People and services use separate keys that you can revoke individually."),
         "member-setup.html", tr("为同事和服务账号授权", "Set up access"),
         picture("landing-groups", tr("Data 组与 Engineering 组的可用模型和额度", "Models and spending limits for Data and Engineering"),
                 tr("分组与上限", "Groups and limits"))),
        ("limits", tr("预算", "Limits"), tr("设置团队预算", "Set team budgets"),
         tr("给成员或组设置花费上限。额度不足时，网关会在转发前拒绝请求，成员可以查看原因。",
            "Set spending limits for members or groups. When a request would exceed a limit, the gateway stops it before forwarding it and shows the member why."),
         "limits-and-billing.html", tr("设置花费上限", "Set spending limits"),
         picture("landing-refused", tr("Carol 的请求因超出每日上限被拦下，未计费", "Carol's request was blocked before sending and was not billed"),
                 tr("拒绝原因与计费状态", "Refusal and billing status"))),
        ("usage", tr("用量", "Usage"), tr("查看团队用量", "Review team usage"),
         tr("按天查看模型花费、请求量和失败率。无法确认的费用会单独标注，核对账单时可以追到具体请求。",
            "See daily spend by model alongside request volume and failures. Unknown costs stay separate so you can investigate them by request ID."),
         "inspect-request.html", tr("排查一条请求", "Investigate a request"),
         picture("console-overview", tr("管理员概览中的本月花费和各模型每日花费", "Monthly spend and daily cost by model in Overview"),
                 tr("管理员概览", "Administrator overview"), phone="landing-overview-phone")),
    ]
    # Native radios provide a single Tab stop and arrow-key selection, even without JS.
    feature_rows = "\n".join(
        f'      <input type="radio" name="tour" id="show-{key}"{" checked" if i == 0 else ""}>'
        f'<label for="show-{key}">{esc(tab)}</label>\n'
        f'      <div class="feature"><div><h3>{esc(name)}</h3><p>{esc(text)}</p>'
        f'<a href="site-docs/{target}">{esc(label)}</a></div>{media}</div>'
        for i, (key, tab, name, text, target, label, media) in enumerate(features)
    )
    search = """curl https://ai.example.com/v1/search \\
  -H "Authorization: Bearer $TOLLARCH_API_KEY" \\
  -H "Content-Type: application/json" \\
  -d '{"query": "sqlite wal mode"}'"""
    call = """curl -i http://localhost:8080/v1/chat/completions \\
  -H "Authorization: Bearer $TOLLARCH_API_KEY" \\
  -H "Content-Type: application/json" \\
  -H "X-Tollarch-Run-Id: demo-terminal" \\
  -d '{"model": "tollarch/coding", "max_tokens": 256,
       "messages": [{"role": "user",
                     "content": "Hello [TRIGGER_429]"}]}'"""
    answer = """HTTP/1.1 200 OK
X-Tollarch-Request-Id: 8f72723272d184bb"""
    trade_offs = [
        (tr("发送前检查额度", "Refuse before sending"),
         tr("额度不足时，Tollarch 会在发送前拦下本次尝试。这次尝试不收费，先前的尝试仍可能产生费用。",
            "When the limit blocks an attempt before Tollarch sends it, that attempt costs nothing. Earlier attempts may still cost money."),
         tr("预留金额可能是实际费用的好几倍。即使还有额度，请求也可能被拒绝。限制回答长度可减少预留。",
            "The amount set aside is a high estimate and can be many times the real cost, so a request can be refused with money left. Limiting the answer length lowers it.")),
        (tr("费用未知时单独标注", "Unknown is not zero"),
         tr("无法确认的费用标为「未知」，不会显示为免费。", "A cost that cannot be confirmed is shown as unknown, never as free."),
         tr("汇总金额可能不完整，请核对供应商账单。费用未知时，预留金额会暂时占用额度。成员页列出了每笔预留的释放时间。",
            "Some totals are incomplete, so check the provider's invoice. A request with an unknown cost also holds part of the limit for a while. The member's page shows when each hold is released.")),
        (tr("不保存成员的对话", "No archive of member conversations"),
         tr("Tollarch 不保存成员的对话历史，日志里也不记录对话内容。管理员可查看自己的测试请求，以及脱敏后最多 64 KiB 的供应商报错回复。若无法与请求原文比对，Tollarch 就不保存报错正文。",
            "Tollarch neither archives member conversations nor logs their content. Administrators can review their own test requests and up to 64 KiB of a provider's error reply after redaction. If Tollarch cannot check the reply against the request, it discards the reply body."),
         tr("排查时无法回看对话。报错回复的脱敏可能有遗漏，范围见排查指南的「隐私边界」。",
            "You cannot read a conversation back to see what was asked or answered. Redaction of an error reply can miss text: see \"Privacy boundary\" in the guide to investigating a request.")),
        (tr("只有一个版本", "One edition"),
         tr("登录、审计和花费上限功能都按 Apache-2.0 开源。", "Sign-in, audit and limits are all in the same Apache-2.0 source."),
         tr("网关由你维护。你需要配置 HTTPS，负责备份和升级。", "You run it yourself. HTTPS, backups and upgrades are your job.")),
        (tr("支持单机运行", "Small to run"),
         tr("只需一个程序和一个 SQLite 文件，无需另装数据库。", "One program and one SQLite file on a single host."),
         tr("运行多个副本需要 PostgreSQL。", "Several replicas need PostgreSQL.")),
    ]
    trade_off_rows = "\n".join(
        f'<tr><th scope="row">{esc(choice)}</th><td data-label="{tr("好处", "What you get")}">{esc(gain)}</td>'
        f'<td data-label="{tr("代价", "What it costs you")}">{esc(price)}</td></tr>'
        for choice, gain, price in trade_offs
    )
    left_out = [
        (tr("不运行 Agent", "It does not run agents"),
         tr("Tollarch 只管理经过网关的调用，不调度或监控 Agent。它无法判断任务是否成功，也无法终止任务进程。",
            "Tollarch manages the calls that pass through it. It does not run, schedule or monitor agents. It cannot tell whether a job succeeded or stop its process.")),
        (tr("没有聊天界面", "It has no chat interface"),
         tr("成员继续使用自己的客户端。", "People keep the client they already use.")),
        (tr("不卖额度", "It does not sell credits"),
         tr("不支持充值、预付额度或兑换码，也不处理收款。", "No top-ups, prepaid credits, redemption codes or payment processing.")),
    ]
    left_out_items = "\n".join(f"<section><h3>{esc(name)}</h3><p>{esc(text)}</p></section>" for name, text in left_out)

    featured = ("inspect-request", "limits-and-billing", "member-setup", "install", "connect-provider")
    by_slug = {d.slug: d for d in DOCS_CATALOG}
    tasks = [
        (f"{d.slug}.html", tr(d.title_zh, d.title_en), tr(d.desc_zh, d.desc_en))
        for d in (by_slug[slug] for slug in featured)
    ]
    tasks.insert(3, (f"inspect-request.html#{run_anchor}", tr("按任务 ID 对比费用", "Run IDs and costs"),
                     tr("给同一次运行的请求加上同一个任务 ID，再对比两次运行的费用。",
                        "Tag every request in a job and compare two runs.")))
    cards = "\n".join(
        f'<a class="doc-link-card" href="site-docs/{target}">'
        f'<strong>{esc(label)}</strong><span>{esc(description)}</span></a>'
        for target, label, description in tasks
    )
    more = "\n".join(
        f'<a href="site-docs/{d.slug}.html">{esc(d.title_zh if zh else d.title_en)}</a>'
        for d in DOCS_CATALOG if d.slug not in featured
    )
    application = json.dumps({
        "@context": "https://schema.org", "@type": "SoftwareApplication",
        "name": "Tollarch", "applicationCategory": "DeveloperApplication",
        "operatingSystem": "Linux, macOS, Windows, Docker, Kubernetes",
        "license": "https://www.apache.org/licenses/LICENSE-2.0",
        "url": urls[lang], "sameAs": GITHUB, "inLanguage": lang, "description": intro,
    }, ensure_ascii=False).replace("<", r"\u003c")
    return f"""<!doctype html>
<html lang="{lang}">
<head>
  <meta charset="utf-8">
  {LANGUAGE_SCRIPT}
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>{esc(title)}</title>
  <meta name="description" content="{esc(intro)}">
  <meta property="og:title" content="{esc(title)}">
  <meta property="og:description" content="{esc(intro)}">
  <meta property="og:url" content="{urls[lang]}">
  <meta property="og:image" content="{SITE}media/og-card{tr('-zh', '')}.png">
  <meta property="og:image:width" content="1280">
  <meta property="og:image:height" content="640">
  <meta property="og:image:alt" content="{esc(title)}">
  <meta name="twitter:card" content="summary_large_image">
  <script type="application/ld+json">{application}</script>
  {discovery_links(urls, lang)}
  <link rel="describedby" href="llms.txt">
  <link rel="icon" type="image/svg+xml" href="{BRAND_SVG}">
  <link rel="stylesheet" href="{root}assets/landing.css">
  <link rel="preload" href="{root}assets/arch.webp" as="image">
</head>
<body class="home">
{header_html(lang, root_prefix=root, alt_href=alt, is_landing=True)}
<main class="landing-main">
  <section class="hero">
    <div class="pitch" id="live">
      <div class="hero-copy">
        <a class="release" href="{GITHUB}/releases/tag/{LOCAL_VERSION}">{LOCAL_VERSION} · {tr('候选版', 'Release candidate')}</a>
        <h1>{tr('团队共用的<br><span>自托管 AI 网关</span>', 'One AI gateway<br><span>for your team.</span>')}</h1>
        <p>{esc(intro)}</p>
        <div class="demo-start">
          <a class="btn btn-primary" id="try" href="{DEMO}">{tr('在线体验', 'Try online')}</a>
          <a class="btn btn-secondary tour-link" href="#why-tollarch">{tr('控制台预览', 'Explore features')}</a>
          <a class="btn btn-secondary install-link" href="#docker">{tr('本机部署', 'Run locally')}</a>
          <p>{tr('共享演示，请勿输入真实密钥。', 'Shared demo. Never enter real keys.')} <a href="#demo">{tr('体验指引', 'Demo guide')}</a>
            <noscript>{tr('若遇 502，请稍后重试。', 'On a 502, try again shortly.')}</noscript>
            <span id="demo-status" role="status"></span>
            <span id="demo-options" hidden><a href="#why-tollarch">{tr('先看接入演示', 'Preview setup')}</a> · <a id="demo-direct">{tr('直接打开控制台', 'Open directly')}</a></span>
          </p>
        </div>
      </div>
      <div class="arch" aria-hidden="true"></div>
    </div>
    <details id="install-guide">
      <summary>{tr('在电脑上部署，保留数据', 'Install on a computer and keep your data')}</summary>
      <div id="docker">
        <div class="terminal-head">
          <h2>{tr('一行命令启动', 'One command')}</h2>
          <span>Docker Engine 28+</span>
        </div>
        <p>{tr('仅限本机全新安装。Windows 用 cmd 或 PowerShell 7+。已有数据或需要单点登录？请先看', 'New installs only. On Windows use cmd or PowerShell 7+. For upgrades or SSO, see the ')}<a href="site-docs/install.html">{tr('安装指南', 'install guide')}</a></p>
        <pre><code>{esc(RUN_LOCAL)}</code></pre>
        <p>{tr('打开', 'Open')} <a href="http://localhost:8080/setup">localhost:8080/setup</a>{tr('，输入初始化口令。', ' and enter the private code on the last line.')}</p>
        <details id="first-request">
          <summary>{tr('接下来，发出第一条请求', 'Next, send your first request')}</summary>
          <ol>
            <li>{tr('创建管理员，立即下载仅提供一次的密钥备份，安全保存在另一台设备上。', 'Create an admin and save the one-time key backup securely off this computer.')}</li>
            <li>{tr('在「供应商 → 添加供应商 → API 接入」填入 API 密钥，核对地址，点「读取模型」或手填模型 ID。核对价格和权限，再点「保存并测试」。测试和调用都可能收费。', 'In <strong>Providers → Add provider → API access</strong>, enter your API key and check the destination. Choose <strong>Fetch models</strong> or enter a model ID. Check pricing and access before <strong>Save and test</strong>. Tests and requests may cost money.')}</li>
            <li>{tr('在「模型与额度」打开模型，点「试用模型 → 发送」。收到回复后，到「我的用量」核对请求 ID 和费用。', 'Open the model in <strong>Models &amp; limits</strong> and choose <strong>Try model → Send</strong>. Check the request ID and cost in <strong>My usage</strong>.')}</li>
          </ol>
          <p id="ai-deploy"><a href="site-docs/connect-provider.html#{tr('手动录入与模型授权', 'enter-a-key-manually-and-grant-access')}">{tr('接入供应商', 'Connect a provider')}</a> · <a href="site-docs/install.html#{tr('可选的-ai-部署提示词', 'optional-ai-deployment-prompt')}">{tr('用 AI 助手部署', 'Deploy with an AI assistant')}</a> · <a href="site-docs/install.html#{tr('高级安装', 'advanced-installation')}">{tr('高级安装', 'Advanced installation')}</a></p>
        </details>
      </div>
    </details>
  </section>
  <section class="section-block" id="why-tollarch">
    <div class="section-head">
      <h2>{tr('接入模型，分给团队', 'Connect and share models')}</h2>
      <p>{tr('以下截图来自共享演示，成员和供应商均为模拟。', 'Screenshots use fictional people and simulated providers.')}</p>
    </div>
    <div class="tour" role="group" aria-label="{tr('选择功能', 'Choose a feature')}">
{feature_rows}
    </div>
  </section>
  <section class="section-block guides">
    <div class="section-head"><h2>{tr('动手试试', 'Try it yourself')}</h2></div>
    <details id="demo">
      <summary>{tr('体验管理员和成员视角', 'Try the admin and member views')}</summary>
      <p>{tr('点击<a href="#try">页首的「在线体验」</a>，无需注册或密钥。所有人都能看到修改，数据会定期重置。', 'Choose <a href="#try">Try online at the top</a>. No account or key required. Visitors share changes and the data resets regularly.')}</p>
      <ol>
        <li>{tr('选择管理员 <strong>Alice</strong>，在「供应商」查看已接入的模型，在「成员」查看各组的使用权限。', 'Choose <strong>Alice</strong>, the administrator. Review the connected models in <strong>Providers</strong> and group access in <strong>Members</strong>.')}</li>
        <li>{tr('切换到成员 <strong>Bob</strong>，在「模型与额度」选择可用模型，发送一条测试请求。', 'Switch to <strong>Bob</strong>, a member. In <strong>Models &amp; limits</strong>, select an available model and send a trial request.')}</li>
      </ol>
      <a href="#one-call">{tr('对比两人的截图', 'Compare the screenshots')}</a>
    </details>
    <details id="quickstart">
      <summary>{tr('如何运行用完即清空的临时演示？', 'How do I run a temporary local demo?')}</summary>
      <p>{tr('使用 Docker Engine 28+，先腾出 8080 端口。只用虚构数据，不需要 API 密钥。', 'Use Docker Engine 28+ and free port 8080 first. Fictional data only. No API key required.')}</p>
      <pre><code>{esc(RUN_DEMO)}</code></pre>
      <p>{tr('打开', 'Open')} <a href="http://localhost:8080/auth/login">localhost:8080</a>{tr('，按<a href="#demo">体验指引</a>操作。仅限本机访问，停止容器后演示数据清空。', ' and follow the <a href="#demo">demo guide</a>. Keep it local. Stopping the container clears the data.')}</p>
    </details>
    <details id="one-call">
      <summary>{tr('供应商限流时，网关如何切换？', 'What happens if a provider rate-limits a request?')}</summary>
    <p>{tr('Bob 用 curl 发了一条消息。首选供应商返回 429 后，Tollarch 切换到了备用供应商。Bob 正常收到了回答。', 'Bob sends a message with curl. The first provider answers 429, Tollarch tries the backup and Bob gets an answer.')}</p>
    <div class="pair">
      <section>
        <pre><code>{esc(call)}</code></pre>
      </section>
      <section>
        <pre><samp>{esc(answer)}</samp></pre>
        <p>{tr('<code>$TOLLARCH_API_KEY</code> 代表 Bob 的密钥。复制本地演示启动时打印的 curl 命令，其中已包含密钥。在消息 <code>Hello</code> 后加上 <code>[TRIGGER_429]</code>，让模拟的首选供应商返回 429。在 curl 后加 <code>-i</code> 再运行，就能看到响应头。', "<code>$TOLLARCH_API_KEY</code> stands for Bob's key. To repeat this in the local demo, take the curl command that the demo prints when it starts: it carries that key. Add <code>[TRIGGER_429]</code> to its message and run it with <code>-i</code> to see the headers. <code>[TRIGGER_429]</code> makes the simulated first provider answer 429.")}</p>
      </section>
    </div>
    <div class="pair views">
      <section>
        <h3>{tr('Bob 看到的结果', 'What Bob sees')}</h3>
        {picture("landing-member", tr("Bob 的请求成功，费用为 0.000398 美元。网关共调用供应商 2 次，底部显示请求 ID", "Member view: succeeded, cost $0.000398, the gateway called a provider 2 times, request ID at the bottom"),
                 tr("Bob 能看到请求结果、费用和供应商调用次数。他可以把请求 ID 发给管理员。", "The result, the cost, how many times a provider was called, and the ID to send to an administrator."))}
      </section>
      <section>
        <h3>{tr('管理员查到的详情', 'What the administrator sees for the same ID')}</h3>
        {picture("landing-admin", tr("Demo Anthropic 返回 429，Demo OpenAI 返回 200。记录中还有报错原文和费用明细", "Administrator view: Demo Anthropic answered 429, Demo OpenAI answered 200, with the provider's error reply and the cost breakdown"),
                 tr("用同一个请求 ID，管理员能查到两家供应商的名称、响应状态和报错原文。完整记录里还有发送人、密钥名称和客户端。", "Both providers, what each one answered and the error reply. The full record also names the sender, the name of the key and the client."))}
      </section>
    </div>
    <div class="pair">
      <section>
        <h3>{tr('用 Claude Code 发请求', 'The same from Claude Code')}</h3>
        <p>{tr('第一条命令先备份 Claude Code 的设置，再写入网关地址和密钥。之后照常使用。每次调用都经过网关，有独立的请求 ID。', 'The first command backs up the settings of Claude Code, then writes the gateway address and key. People work as before. Each call takes the same path and has its own request ID.')}</p>
      </section>
      <section>
        <pre><code>tollarch setup claude
claude -p "Hello"</code></pre>
      </section>
    </div>
    </details>
    <details id="clients">
      <summary>{tr('如何配置客户端和联网搜索？', 'How do I connect a client or use web search?')}</summary>
    <div class="pair">
      <section>
        <h3>{tr('继续用现有客户端', 'Keep the tools people already use')}</h3>
        <p>{tr('网关提供下载时，可从「命令行工具」安装 <code>tollarch</code> 并登录。一条命令可配置 Claude Code、Codex CLI、OpenCode、Pi、Gemini CLI 或 DeepSeek Harness。Cursor、Cherry Studio 和 SDK 都有配置示例可复制。', 'If your gateway offers CLI downloads, install <code>tollarch</code> from the <strong>Command line</strong> page and sign in. Then one command sets up Claude Code, Codex CLI, OpenCode, Pi, Gemini CLI or DeepSeek Harness. Cursor, Cherry Studio and the SDKs get a configuration to copy.')}</p>
        <pre><code>tollarch setup codex</code></pre>
        <a href="site-docs/providers-and-clients.html">{tr('支持的客户端', 'Supported clients')}</a>
      </section>
      <section>
        <h3>{tr('用同一把密钥联网搜索', 'Search the web with the same key')}</h3>
        <p>{tr('管理员先配置搜索供应商，再给分组授权。搜索也受花费上限约束。远程 MCP 服务器仍处于实验阶段，默认关闭。', 'An administrator connects a search provider and grants search to a group. Spending limits apply here too. Remote MCP servers are experimental and off by default.')}</p>
        <pre><code>{esc(search)}</code></pre>
      </section>
    </div>
    </details>
    <details id="trade-offs">
      <summary>{tr('自托管需要考虑哪些取舍？', 'What should I know before self-hosting?')}</summary>
    <table class="trade-offs">
      <thead><tr><th scope="col">{tr('做法', 'The choice')}</th><th scope="col">{tr('好处', 'What you get')}</th><th scope="col">{tr('代价', 'What it costs you')}</th></tr></thead>
      <tbody>
{trade_off_rows}
      </tbody>
    </table>
    <h2 class="sub-head">{tr('Tollarch 不做什么', 'What Tollarch does not do')}</h2>
    <div class="left-out">{left_out_items}</div>
    <p class="note">{tr('还在比较几款网关？', 'Still comparing gateways?')} <a href="site-docs/comparison.html">{tr('怎么选网关', 'How to choose a gateway')}</a></p>
    </details>
  </section>
  <section id="docs" class="section-block">
    <div class="section-head"><h2>{tr('常用文档', 'Guides')}</h2>
      <p><a href="site-docs/member-setup.html#{tr('在门户中操作', 'in-the-portal')}">{tr('收到同事邀请？配置你的客户端', 'Joining a team? Set up your client')}</a></p>
    </div>
    <div class="docs-cards">{cards}</div>
    <details class="more-guides"><summary>{tr('更多文档', 'More guides')}</summary>
    <nav class="more-docs" aria-label="{tr('更多文档', 'More guides')}">{more}</nav>
    </details>
  </section>
</main>
{footer_html(lang, root_prefix=root, is_landing=True)}
{INTERACTIVE_SCRIPT}
{DEMO_SCRIPT}
<script>
// Keep one copy of the command. On phones the console comes before setup.
const install = document.getElementById('install-guide');
const phone = window.matchMedia('(max-width: 760px)');
function placeInstall() {{
  if (phone.matches) {{
    document.getElementById('quickstart').before(install);
    install.open = !!install.querySelector(':target') || install.matches(':target');
  }} else {{
    document.querySelector('.hero').append(install);
    install.open = true;
  }}
}}
placeInstall();
phone.addEventListener('change', placeInstall);

function revealGuide() {{
  // A direct visit has a hash before the browser resolves :target.
  let id;
  try {{ id = decodeURIComponent(location.hash.slice(1)); }} catch {{ return; }}
  const target = document.getElementById(id);
  if (!target) return;
  let opened = false;
  for (let node = target; node; node = node.parentElement) {{
    if (node.tagName === 'DETAILS' && !node.open) {{
      node.open = true;
      opened = true;
    }}
  }}
  if (opened) target.scrollIntoView();
}}
revealGuide();
window.addEventListener('hashchange', revealGuide);
document.querySelectorAll('.home a[href^="#"]').forEach(link => {{
  link.addEventListener('click', () => {{
    if (link.hash === location.hash) revealGuide();
  }});
}});
</script>
</body>
</html>
"""


def render_doc_page(lang: Lang, idx: int) -> str:
    zh = lang == "zh-CN"
    entry = DOCS_CATALOG[idx]
    src_rel = entry.src_zh if zh else entry.src_en
    md_text = (REPO / src_rel).read_text(encoding="utf-8")

    extensions = ["tables", "fenced_code", "toc", "sane_lists"]
    toc_depth = "2-3"
    task_guide = '<details markdown="1">' in md_text
    if task_guide:
        # Render Markdown in disclosures. Their individual steps stay out of the page outline.
        extensions.append("md_in_html")
        toc_depth = "2-2"
    md = markdown.Markdown(
        extensions=extensions,
        extension_configs={
            "toc": {"permalink": False, "toc_depth": toc_depth, "slugify": slugify_unicode},
            # Keep column alignment in the markup without adding inline styles.
            "tables": {"use_align_attribute": True},
        },
    )
    body_html = rewrite_md_links(md.convert(preprocess_list_fences(md_text)), src_rel, lang)
    toc_html = getattr(md, "toc", "")

    root_prefix = "../../" if zh else "../"
    alt_href = f"../../site-docs/{entry.slug}.html" if zh else f"../zh/site-docs/{entry.slug}.html"
    source = published_markdown(src_rel)
    alternate = f'\n  <link rel="alternate" type="text/markdown" href="{root_prefix}{source}">'

    # Build grouped left sidebar
    sidebar_parts = []
    for gname, items in doc_groups(lang).items():
        link_rows = []
        for it in items:
            act = ' class="active"' if it.slug == entry.slug else ""
            lbl = esc(it.title_zh if zh else it.title_en)
            link_rows.append(f'          <li><a href="{it.slug}.html"{act}>{lbl}</a></li>')
        links = "\n".join(link_rows)
        sidebar_parts.append(
            f'      <div class="nav-group">\n'
            f'        <p class="nav-group-title">{esc(gname)}</p>\n'
            f'        <ul class="nav-list">\n{links}\n        </ul>\n'
            f'      </div>'
        )
    sidebar_html = "\n".join(sidebar_parts)

    # Prev / Next pagination
    pager_parts = []
    if idx > 0:
        prev_e = DOCS_CATALOG[idx - 1]
        pager_parts.append(
            f'<a class="pager-link" href="{prev_e.slug}.html">'
            f"<small>{'上一篇' if zh else 'Previous'}</small>"
            f"<strong>← {esc(prev_e.title_zh if zh else prev_e.title_en)}</strong></a>"
        )
    else:
        pager_parts.append("<span></span>")
    if idx + 1 < len(DOCS_CATALOG):
        next_e = DOCS_CATALOG[idx + 1]
        pager_parts.append(
            f'<a class="pager-link pager-next" href="{next_e.slug}.html">'
            f"<small>{'下一篇' if zh else 'Next'}</small>"
            f"<strong>{esc(next_e.title_zh if zh else next_e.title_en)} →</strong></a>"
        )
    pager_html = "\n      ".join(pager_parts)

    page_title = entry.title_zh if zh else entry.title_en
    sec_title = entry.section_zh if zh else entry.section_en
    en_notice = ""
    if zh and entry.src_zh == entry.src_en:
        en_notice = (
            '<blockquote><strong>说明：</strong>此页提供英文原文。'
            f'源码位于 <a href="{SOURCE}/{entry.src_en}"><code>{esc(entry.src_en)}</code></a>。</blockquote>\n'
        )

    return f"""<!doctype html>
<html lang="{lang}">
<head>
  <meta charset="utf-8">
  {LANGUAGE_SCRIPT}
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <meta name="description" content="{esc(entry.desc_zh if zh else entry.desc_en)}">
  <title>{esc(page_title)} — Tollarch {'文档' if zh else 'Docs'}</title>
  {discovery_links(page_urls(entry), lang)}
  <link rel="describedby" href="../llms.txt">{alternate}
  <link rel="icon" type="image/svg+xml" href="{BRAND_SVG}">
  <link rel="stylesheet" href="{root_prefix}assets/landing.css">
</head>
<body>
{header_html(lang, root_prefix=root_prefix, alt_href=alt_href, is_landing=False, active_docs=True)}
  <div class="docs-shell">
    <a class="mobile-index" href="#guide-index">{'浏览文档目录' if zh else 'Browse all guides'}</a>
    <aside id="guide-index" tabindex="-1" class="docs-sidebar" aria-label="{'文档导航' if zh else 'Documentation navigation'}">
{sidebar_html}
    </aside>
    <article class="docs-article{' task-guide' if task_guide else ''}">
      <div class="docs-breadcrumb">{esc(sec_title)} · <a href="{SOURCE}/{src_rel}">{'Markdown' if task_guide else esc(src_rel)}</a></div>
      {en_notice}{body_html}
      <nav class="docs-pager" aria-label="{'文章导航' if zh else 'Page navigation'}">
      {pager_html}
      </nav>
    </article>
    <aside class="docs-toc" aria-label="{'本页目录' if zh else 'Table of contents'}">
      <p class="docs-toc-title">{'本页目录' if zh else 'On this page'}</p>
      {toc_html}
    </aside>
  </div>
{footer_html(lang, root_prefix=root_prefix, is_landing=False)}
{INTERACTIVE_SCRIPT}
</body>
</html>
"""


def main(repo: Path = REPO) -> None:
    (repo / "docs/index.html").write_text(render_landing("en"), encoding="utf-8")
    (repo / "docs/zh").mkdir(parents=True, exist_ok=True)
    (repo / "docs/zh/index.html").write_text(render_landing("zh-CN"), encoding="utf-8")
    (repo / "docs/llms.txt").write_text(render_llms_txt("en"), encoding="utf-8")
    (repo / "docs/zh/llms.txt").write_text(render_llms_txt("zh-CN"), encoding="utf-8")

    (repo / "docs/llms-full.txt").write_text(render_full_guides("en"), encoding="utf-8")
    (repo / "docs/zh/llms-full.txt").write_text(render_full_guides("zh-CN"), encoding="utf-8")
    (repo / "docs/sitemap.xml").write_text(render_sitemap(), encoding="utf-8")

    en_docs_dir = repo / "docs/site-docs"
    zh_docs_dir = repo / "docs/zh/site-docs"
    en_docs_dir.mkdir(parents=True, exist_ok=True)
    zh_docs_dir.mkdir(parents=True, exist_ok=True)

    for idx, entry in enumerate(DOCS_CATALOG):
        (en_docs_dir / f"{entry.slug}.html").write_text(render_doc_page("en", idx), encoding="utf-8")
        (zh_docs_dir / f"{entry.slug}.html").write_text(render_doc_page("zh-CN", idx), encoding="utf-8")


if __name__ == "__main__":
    main()
