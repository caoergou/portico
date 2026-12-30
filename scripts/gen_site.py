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
SITE: Final[str] = "https://eric.run.place/tollarch/"
DEMO: Final[str] = "https://tollarch-demo.onrender.com"
SOURCE: Final[str] = f"{GITHUB}/blob/main"
RELEASE_TARGET: Final[str] = "v0.1.0"
# The same command as in README.md. The landing page takes it from here only.
RUN_DEMO: Final[str] = (
    "docker build -t tollarch https://github.com/caoergou/tollarch.git"
    " && docker run --rm -p 127.0.0.1:8080:8080 tollarch --demo"
)

# Keep the copyable text identical to the corresponding README section.
AI_DEPLOY: Final[dict[str, str]] = {
    "en": """Deploy a new Tollarch instance on this computer with local accounts.
Use a local Docker engine. Stop if Docker is unavailable or remote,
port 8080 is busy, or the image tag, container or either volume exists.
Do not change existing resources, open public ports or create tunnels.

Build tollarch:latest from https://github.com/caoergou/tollarch.git
Run it detached as tollarch with --pull=never and without --demo.
Publish only 127.0.0.1:8080:8080 and use two new named volumes.
Mount tollarch-data:/var/lib/tollarch and tollarch-keys:/keys.

Wait up to 90 seconds for http://localhost:8080/readyz to return
200 with ready and /setup to return 200. Report any failure.
On success give me http://localhost:8080/setup and show me the command
docker exec tollarch tollarch-server setup-token without running it.
I will create the admin and back up the sealing key myself.
Never read or print secrets or call a provider. Show how to stop and
restart the container while keeping both volumes.""",
    "zh-CN": """请在这台电脑上新部署一个使用本地账号的 Tollarch 实例。
先确认 Docker 引擎在本机运行。若不可用、连接的是远程引擎、
8080 端口被占用，或下列镜像标签、容器名、任一卷名已存在，就停下说明原因。
不要改动已有资源、对外开放端口或配置隧道。

从 https://github.com/caoergou/tollarch.git 构建镜像 tollarch:latest。
用这个镜像后台启动名为 tollarch 的容器，加 --pull=never，不加 --demo。
只映射 127.0.0.1:8080:8080，
挂载两个新卷 tollarch-data:/var/lib/tollarch 和 tollarch-keys:/keys。

最多等 90 秒，确认 http://localhost:8080/readyz 返回 200 和 ready，
且 /setup 返回 200。失败时说明原因。成功后给我 http://localhost:8080/setup
和这条命令 docker exec tollarch tollarch-server setup-token，只展示，不执行。
我会自行创建管理员并备份凭证封存密钥。不要读取或输出任何密钥、初始化口令，
也不要调用供应商。告诉我如何保留两个卷并停止、重新启动容器。""",
}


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
        title_zh="核对共用额度下的周报费用",
        desc_en="Follow a weekly report through eight charges and one refusal on a team budget.",
        desc_zh="同事和周报任务共用月度额度。核对八笔费用，看看第九次请求为什么被拦下。",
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
    alt_label = "English" if zh else "中文"
    alt_lang = "en" if zh else "zh-CN"
    bar_cls = "bar bar-landing" if is_landing else "bar"
    return f"""  <header class="site-header">
    <div class="{bar_cls}">
      <a class="mark" href="{home_href}"><img src="{BRAND_SVG}" alt="">Tollarch</a>
      <nav>
        <a class="wide-nav" href="{home_href}#quickstart">{'快速开始' if zh else 'Quick Start'}</a>
        <a class="wide-nav" href="{home_href}#why-tollarch">{'主要功能' if zh else 'What it does'}</a>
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
        return (f'<figure class="shot"><picture>{source}<img src="{root}media/{file}" width="{width}" height="{height}"'
                f'{loading} alt="{esc(text)}"></picture><figcaption>{esc(caption)}</figcaption></figure>')

    title = tr("Tollarch｜管理团队模型权限的开源自托管 AI 网关",
               "Tollarch · Open-source, self-hosted AI gateway for organization-wide model access")
    intro = tr("每家供应商只需接入一次，密钥保存在网关里。同事和定时任务各用自己的 Tollarch 密钥。你可以按组开放模型，设置花费上限。遇到问题，用请求 ID 查记录。",
               "Connect each model provider once and keep its key on your gateway. People and scheduled jobs get Tollarch keys of their own. You decide which models they can use and how much they can spend, and look up a request by its ID when something goes wrong.")
    run_anchor = tr("追踪一次任务运行", "trace-one-run-of-a-job")

    refusal = """HTTP/1.1 402 Payment Required
X-Tollarch-Request-Id: efc631a5216cc4b4

{"error": {
  "code": "budget_exhausted",
  "limit_source": "person.day",
  "resets_at": "2026-12-16T00:00:00Z",
  "request_id": "efc631a5216cc4b4", …}}"""
    refusal_note = tr("Carol 收到的错误响应（节选）", "What Carol's client receives, shortened")
    features = [
        (tr("每家供应商只需接入一次", "Connect each provider once"),
         [tr("粘贴 API 密钥，选择向哪些分组开放模型，再运行测试。供应商密钥留在网关里，无需分发。",
             "Paste the key, choose the groups that may use it and run the test. The provider key stays on the gateway, so you stop handing it out."),
          tr("OpenAI、Anthropic、Gemini、DeepSeek、阿里云百炼和火山方舟等都有预设。你也可以接入自己的 OpenAI 兼容接口。",
             "OpenAI, Anthropic, Gemini, DeepSeek, Bedrock, Azure and others have presets. Your own endpoint works too if it speaks the OpenAI API."),
          tr("同一个模型可以再配一家备用供应商。下例中，首选供应商返回 429，Tollarch 切换到了备用供应商。",
             "You can give a model a backup at another provider. In the example below, the first provider answers 429 and Tollarch tries the backup.")],
         "providers-and-clients.html", tr("支持的供应商", "Supported providers"),
         picture("landing-provider", tr("添加供应商时可填写 API 密钥，选择向哪些分组开放模型", "Add provider: pick the provider, paste the API key, choose the groups it is open to"),
                 tr("「添加供应商」表单", "The form that adds a provider"))),
        (tr("按分组开放模型", "Decide who can use which models"),
         [tr("同事用个人密钥。定时任务或 Agent 用服务账号，每个账号都要指定负责人。撤销一把密钥不影响其他人。",
             "Open models to a group. Each person has a personal key. A scheduled job or an agent uses a service account with a named owner. You can turn off one key without touching anyone else's."),
          tr("截图里，Data 组有三位同事和一个写周报的服务账号。全组每月共用 $7.00，本月已用 98%。",
             "In the picture, the group Data has three colleagues and a service account that writes a weekly report. The four share $7.00 a month and have used 98% of it.")],
         "member-setup.html", tr("为同事和服务账号授权", "Connect people and service accounts"),
         picture("landing-groups", tr("两个分组的可用模型和花费上限。Data 组的共用额度即将用完", "Two groups with their models and spending limits. Data is close to its shared limit"),
                 tr("各组的可用模型和花费上限。「GPT 2」表示可用两个 GPT 模型。", 'Groups with their models and limits. "GPT 2" means two GPT models.'))),
        (tr("发送请求前先检查额度", "Stop a request that would go over the limit"),
         [tr("可以给个人设花费上限，也可以让全组共用额度。Tollarch 先估算费用并预留额度。剩余额度不够预留时，网关会拦下请求。",
             "Set a limit for a person, or one limit that a whole group shares. Before sending a request, Tollarch sets aside its estimated cost. If the rest of the limit cannot cover it, the request stops at the gateway."),
          tr("Carol 每天的上限是 $5.00，当天已花 $4.56。这次请求需预留 $2.08。这条请求未发给供应商，没有产生费用。",
             "In the picture, Carol has spent $4.56 of a $5.00 daily limit and this request needs a further $2.08. No provider received it and it cost nothing.")],
         "limits-and-billing.html", tr("设置花费上限", "Set spending limits"),
         picture("landing-refused", tr("Carol 当天的上限为 5 美元，已花 4.56 美元。本次需预留 2.08 美元，请求未发给供应商", "A request that was not sent to a provider: limit $5.00, spent $4.56, this request needed $2.08"),
                 tr("管理员看到的请求记录", "The refusal as the administrator sees it"))),
        (tr("用请求 ID 查拒绝原因", "Find one request by its ID"),
         [tr("这次请求被拒绝后，Carol 的客户端收到了错误码、上限重置时间和请求 ID。她只需把 ID 发给管理员，无需转发对话或密钥。",
             "When Carol's request above was refused, her client received an error code, the time her limit resets and a request ID. Sending that ID to the administrator is enough. There is no need to forward the conversation or a key."),
          tr("管理员在「请求记录」里搜索这个 ID，就能查到发送人、密钥名称和客户端。记录还列出当时的上限、已花金额和本次需预留的金额。",
             "The administrator searches for it in Request records and opens a record like the one pictured above: who sent the request, with which key and client, the limit at the time, the amount spent and the amount this request needed.")],
         "inspect-request.html", tr("排查一条请求", "Investigate a request"),
         f'<figure class="shot-code"><pre><samp>{esc(refusal)}</samp></pre>'
         f"<figcaption>{esc(refusal_note)}</figcaption></figure>"),
    ]
    feature_rows = "\n".join(
        f'<section class="feature"><div><h3>{esc(name)}</h3>'
        + "".join(f"<p>{esc(text)}</p>" for text in texts)
        + f'<a href="site-docs/{target}">{esc(label)}</a></div>{media}</section>'
        for name, texts, target, label, media in features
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
  <meta property="og:image:alt" content="{esc(title)}">
  <meta name="twitter:card" content="summary_large_image">
  <script type="application/ld+json">{application}</script>
  {discovery_links(urls, lang)}
  <link rel="describedby" href="llms.txt">
  <link rel="icon" type="image/svg+xml" href="{BRAND_SVG}">
  <link rel="stylesheet" href="{root}assets/landing.css">
</head>
<body>
{header_html(lang, root_prefix=root, alt_href=alt, is_landing=True)}
<main class="landing-main">
  <section class="hero">
    <h1>{tr('团队共用的自托管 AI&nbsp;网关', 'A self-hosted AI gateway for your organization')}</h1>
    <p>{esc(intro)}</p>
    <div class="actions">
      <a class="btn btn-primary" href="#quickstart">{tr('在本机运行演示', 'Run the demo locally')}</a>
      <a class="btn btn-secondary" href="#demo">{tr('体验在线演示', 'Try it online')}</a>
      <a class="btn btn-secondary" href="#ai-deploy">{tr('用 AI 部署', 'Deploy with AI')}</a>
    </div>
    <p class="note">{tr('按 Apache-2.0 开源。目前是早期版本，还没有安装包，需要从源码构建。', 'Open source, Apache-2.0. Early version: there is no packaged release yet, so you build it from source.')} <a href="site-docs/member-setup.html#{tr('在门户中操作', 'in-the-portal')}">{tr('收到同事邀请？查看接入步骤', 'Invited by a colleague? See the setup steps')}</a></p>
    <figure class="shot story">
      <video controls playsinline preload="metadata" width="1920" height="1080" poster="{root}media/tollarch-cinetic-poster{tr('-zh', '')}.png"
        src="{root}media/tollarch-cinetic-intro{tr('-zh', '')}.mp4" aria-labelledby="story-caption"></video>
      <figcaption id="story-caption">{tr('周报的第九笔请求为什么被拦下？这笔收费吗？31 秒无声演示，使用模拟数据。', 'Why did the weekly report stop at request nine? Did it cost anything? A 31-second silent demo with simulated data.')} <a href="site-docs/shared-budget.html">{tr('核对周报的九笔请求', 'Check the weekly report’s nine requests')}</a></figcaption>
    </figure>
    {picture("console-overview", tr("管理员概览：本月已确认花费、请求数、失败数、活跃成员数和各模型每日花费", "Administrator overview: confirmed spend this month, requests, failures, active members and daily spend by model"),
             tr("管理员的「概览」页。本页截图均来自演示环境，成员是虚构的，供应商由程序模拟。", "The administrator's overview. All pictures on this page show the demo, with invented people and simulated providers."),
             phone="landing-overview-phone", lazy=False)}
  </section>
  <section class="section-block" id="why-tollarch">
    <div class="section-head"><h2>{tr('主要功能', 'What it does')}</h2></div>
{feature_rows}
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
  </section>
  <section class="section-block" id="one-call">
    <div class="section-head"><h2>{tr('Bob 和管理员各能看到什么？', 'One call, seen from both sides')}</h2>
    <p>{tr('Bob 用 curl 发了一条消息。首选供应商返回 429 后，Tollarch 切换到了备用供应商。Bob 正常收到了回答。', 'Bob sends a message with curl. The first provider answers 429, Tollarch tries the backup and Bob gets an answer.')}</p></div>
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
  </section>
  <section class="section-block" id="trade-offs">
    <div class="section-head"><h2>{tr('设计取舍', 'Design trade-offs')}</h2></div>
    <table class="trade-offs">
      <thead><tr><th scope="col">{tr('做法', 'The choice')}</th><th scope="col">{tr('好处', 'What you get')}</th><th scope="col">{tr('代价', 'What it costs you')}</th></tr></thead>
      <tbody>
{trade_off_rows}
      </tbody>
    </table>
    <h2 class="sub-head">{tr('Tollarch 不做什么', 'What Tollarch does not do')}</h2>
    <div class="left-out">{left_out_items}</div>
    <p class="note">{tr('还在比较几款网关？', 'Still comparing gateways?')} <a href="site-docs/comparison.html">{tr('怎么选网关', 'How to choose a gateway')}</a></p>
  </section>
  <section class="section-block" id="demo">
    <div class="section-head"><h2>{tr('在线演示', 'The hosted demo')}</h2>
    <p>{tr('演示使用示例数据，团队成员是虚构的，供应商由程序模拟。无需注册或提供 API 密钥，也不收费。', 'An invented team with sample data and simulated providers. No sign-up, no API key, nothing to pay.')}</p></div>
    <p class="note"><a href="site-docs/shared-budget.html">{tr('周报在第九步被拦下，前八步还收费吗？', 'What does a job cost if step nine is refused?')}</a> {tr('不用登录也能核对这笔模拟账单。', 'Check the sample bill without signing in.')}</p>
    <div class="demo">
      <ol>
        <li>{tr('在登录页选择成员 <strong>Bob</strong>，无需密码。打开「我的用量」，点开一条请求，复制请求 ID。', 'On the sign-in page choose <strong>Bob</strong>, a member. There is no password. In <strong>My usage</strong>, open a request and copy its ID.')}</li>
        <li>{tr('用隐私窗口打开演示，选择管理员 <strong>Alice</strong>。在「请求记录」里搜索刚才的 ID，对比两人看到的内容。', 'Open the demo again in a private window and choose <strong>Alice</strong>, the administrator. Search for the ID in <strong>Request records</strong> and compare the two views.')}</li>
        <li>{tr('打开「成员与预算」→「分组与上限」，查看各组可用的模型和共用额度。', 'Open <strong>Members</strong> → <strong>Groups &amp; limits</strong> to see which models a group can use and how much its members can spend together.')}</li>
      </ol>
      <div class="demo-start">
        <p><strong>{tr('首次打开可能报错。', 'The first visit may show an error.')}</strong> {tr('演示闲置后会休眠，唤醒可能需要一分钟。如果看到 502，请稍后刷新。仍无法打开时，可<a href="#quickstart">在本机运行演示</a>。', 'The demo sleeps when nobody uses it and may take a minute to wake. Until then you may see a 502 page. Wait a moment, then reload. If it stays down, <a href="#quickstart">run it locally</a>.')}</p>
        <a class="btn btn-primary" href="{DEMO}">{tr('打开在线演示', 'Open the hosted demo')}</a>
        <p class="note">{tr('所有访客共用演示数据。每次唤醒后，数据都会重置。请勿输入真实密钥。', 'All visitors share the same data. It starts fresh each time the demo wakes. Never enter a real key.')}</p>
      </div>
    </div>
  </section>
  <section class="section-block" id="quickstart">
    <div class="section-head"><h2>{tr('在本机运行演示', 'Run the demo on your computer')}</h2>
    <p>{tr('只需 Docker，无需 API 密钥。以下命令从源码构建并启动同一个演示。首次构建需要几分钟。', 'You need Docker. This command builds the same demo from source and starts it. The first build takes a few minutes. No API key needed.')}</p></div>
    <pre><code>{esc(RUN_DEMO)}</code></pre>
    <p>{tr('启动后打开', 'Then open')} <a href="http://localhost:8080/auth/login">localhost:8080</a>{tr('，按在线演示的步骤操作。请只允许本机访问。停止容器后，演示数据会清空。', ' and follow the steps above. Do not expose the demo to a network. Stopping the container clears its data.')}</p>
    <h3>{tr('准备接入真实供应商？', 'Ready to connect a real provider?')}</h3>
    <p>{tr('可以先自己用，再邀请同事。', 'You can start alone and invite colleagues later.')} <a href="site-docs/install.html">{tr('按单机安装指南部署', 'Follow the single-host installation guide')}</a>{tr(f'。首个公开版本暂定为 {RELEASE_TARGET}。目前尚未发布，需从源码构建。', f'. The first public release target is {RELEASE_TARGET}. Nothing is released yet, so you build from source.')}</p>
  </section>
  <section class="section-block" id="ai-deploy">
    <div class="section-head"><h2>{tr('用 AI 部署', 'Deploy with AI')}</h2>
    <p>{tr('把这段提示词复制给能在本机执行终端命令的 AI 编程助手。它会启动一个使用本地账号、保留数据的实例。', 'Copy this prompt into a coding assistant with terminal access on this computer. It starts a persistent instance with local accounts.')}</p></div>
    <p class="note">{tr('已有演示镜像、需要公司单点登录（OIDC）或多人共用服务器？', 'Already built the demo image, need company sign-in (OIDC) or sharing a server?')} <a href="site-docs/install.html">{tr('请按安装指南操作', 'Use the installation guide')}</a></p>
    <pre><code>{esc(AI_DEPLOY[lang])}</code></pre>
    <p>{tr('请在自己的终端里获取初始化口令，别把口令发到对话里。创建管理员并备份凭证封存密钥后，就可以', 'Run the setup command yourself in a private terminal. Keep the code out of chat. After creating the administrator and backing up the sealing key, ')}<a href="site-docs/connect-provider.html">{tr('接入供应商', 'connect a provider')}</a>{tr('。', '.')}</p>
  </section>
  <section id="docs" class="section-block">
    <div class="section-head"><h2>{tr('你要做什么？', 'What do you need to do?')}</h2></div>
    <div class="docs-cards">{cards}</div>
    <nav class="more-docs" aria-label="{tr('更多文档', 'More guides')}">{more}</nav>
  </section>
</main>
{footer_html(lang, root_prefix=root, is_landing=True)}
{INTERACTIVE_SCRIPT}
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
