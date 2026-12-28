#!/usr/bin/env python3
"""Generate Portico's bilingual home page and documentation."""

from __future__ import annotations

import posixpath
import re
import sys
from dataclasses import dataclass
from html import escape as esc
from pathlib import Path
from typing import Final, Literal
from urllib.parse import quote

import markdown
from markdown.extensions.toc import slugify_unicode

Lang = Literal["en", "zh-CN"]

REPO: Final[Path] = Path(sys.argv[1]) if len(sys.argv) > 1 else Path(__file__).resolve().parents[1]
GITHUB: Final[str] = "https://github.com/caoergou/portico"
SITE: Final[str] = "https://caoergou.github.io/portico/"
DEMO: Final[str] = "https://portico-demo-1jbz.onrender.com"
SOURCE: Final[str] = f"{GITHUB}/blob/main"
RELEASE_TARGET: Final[str] = "v0.1.0"

BRAND_SVG: Final[str] = "data:image/svg+xml," + quote(
    (REPO / "web/public/portico.svg").read_text(encoding="utf-8").strip(),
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
        title_en="Install Portico",
        title_zh="安装与登录",
        desc_en="Choose a release or source build, configure sign-in, and set up HTTPS.",
        desc_zh="选择安装版本，配置登录方式与 HTTPS。",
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
    DocEntry(
        slug="changelog",
        section_en="Reference",
        section_zh="技术参考",
        title_en="Changelog",
        title_zh="更新记录（英文）",
        desc_en="Release notes and changes on the development branch.",
        desc_zh="了解已发布版本与开发分支的变化。",
        src_en="CHANGELOG.md",
        src_zh="CHANGELOG.md",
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


def published_markdown(src: str) -> str | None:
    # Only docs/ is published. The repository's CHANGELOG.md is outside that tree.
    return src.removeprefix("docs/") if src.startswith("docs/") else None


def render_llms_txt(lang: Lang) -> str:
    zh = lang == "zh-CN"
    intro = ("Portico 是自托管的 AI 网关，供团队管理模型访问、花费上限和请求记录。" if zh else
             "Portico is a self-hosted AI gateway for managing model access, spending limits and request records.")
    lines = ["# Portico", "", f"> {intro}"]
    for section, entries in doc_groups(lang).items():
        lines.extend(["", f"## {section}", ""])
        for entry in entries:
            title = entry.title_zh if zh else entry.title_en
            desc = entry.desc_zh if zh else entry.desc_en
            path = published_markdown(entry.src_zh if zh else entry.src_en)
            if path is None:
                path = f"{'zh/' if zh else ''}site-docs/{entry.slug}.html"
                title += " · HTML"
            lines.append(f"- [{title}]({SITE}{path}) — {desc}")
    lines.extend(["", "## 其他语言" if zh else "## Other languages", "",
                  f"- [English]({SITE}llms.txt)" if zh else f"- [简体中文]({SITE}zh/llms.txt)"])
    return "\n".join(lines) + "\n"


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
const views = document.querySelectorAll('.switcher button');
views.forEach(button => button.addEventListener('click', () => {
  views.forEach(view => {
    view.setAttribute('aria-pressed', String(view === button));
    document.getElementById(view.getAttribute('aria-controls')).hidden = view !== button;
  });
}));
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


def rewrite_md_links(html_body: str, src: str, lang: Lang) -> str:
    """Rewrite relative .md links inside compiled documentation HTML to rendered .html slugs."""

    def repl(match: re.Match[str]) -> str:
        href = match.group(1)
        if href.startswith("#"):
            # GitHub keeps the two hyphens around an ampersand. Python-Markdown collapses them.
            return f'href="{re.sub("-{2,}", "-", href)}"'
        if href.startswith(("http://", "https://", "mailto:")):
            return match.group(0)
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
        return f'href="{target}{sep}{frag}"'

    return re.sub(r'href="([^"]+)"', repl, html_body)


def header_html(lang: Lang, *, root_prefix: str, alt_href: str, is_landing: bool, active_docs: bool = False) -> str:
    zh = lang == "zh-CN"
    docs_href = "#docs" if is_landing else f"{root_prefix}{'zh/' if zh else ''}index.html#docs"
    home_href = f"{root_prefix}{'zh/' if zh else ''}index.html"
    changelog_href = f"{root_prefix}{'zh/' if zh else ''}site-docs/changelog.html"
    alt_label = "English" if zh else "中文"
    alt_lang = "en" if zh else "zh-CN"
    bar_cls = "bar bar-landing" if is_landing else "bar"
    return f"""  <header class="site-header">
    <div class="{bar_cls}">
      <a class="mark" href="{home_href}"><img src="{BRAND_SVG}" alt="">Portico</a>
      <nav>
        <a class="wide-nav" href="{home_href}#quickstart">{'开始使用' if zh else 'Quick Start'}</a>
        <a class="wide-nav" href="{home_href}#why-portico">{'使用场景' if zh else 'Why Portico'}</a>
        <a href="{docs_href}"{' class="active"' if active_docs else ''}>{'文档' if zh else 'Docs'}</a>
        <a class="wide-nav" href="{changelog_href}">{'更新记录' if zh else 'Changelog'}</a>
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
    <div>Portico · {'组织自托管的 AI 网关' if zh else 'A self-hosted AI gateway for your organization'}</div>
    <div class="footer-links">
      <a href="{docs_href}">{'文档' if zh else 'Docs'}</a>
      <a href="{inv_href}">{'不变量' if zh else 'Invariants'}</a>
      <a href="{lim_href}">{'已知限制' if zh else 'Known Limitations'}</a>
      <a href="{GITHUB}/releases">Releases</a>
      <a href="{SOURCE}/SECURITY.md">Security</a>
      <a href="{SOURCE}/LICENSE">Apache-2.0</a>
    </div>
  </footer>"""


def render_landing(lang: Lang) -> str:
    zh = lang == "zh-CN"
    root = "../" if zh else ""
    alt = "../index.html" if zh else "zh/index.html"
    canonical = f"{SITE}{'zh/' if zh else ''}"

    def tr(cn: str, en: str) -> str:
        return cn if zh else en

    title = tr("Portico｜开源自托管 AI 网关，按组织管理模型访问",
               "Portico · Open-source, self-hosted AI gateway for organization-wide model access")
    intro = tr("供应商密钥留在网关。同事用个人密钥，定时任务用有负责人的服务账号。请求出站前先过花费上限，出了问题凭请求 ID 一起排查。",
               "Keep provider keys on your gateway. People use personal keys and unattended jobs use owned service accounts. Spending limits apply before a request leaves, and a request ID lets both sides investigate the same call.")
    run_anchor = tr("追踪一次任务运行", "trace-one-run-of-a-job")
    scenarios = [
        (tr("怎么接入新同事或 Agent？", "How do I onboard a teammate or agent?"),
         tr("邀请同事用个人密钥接入。定时任务或 Agent 用服务账号，管理员审批后由负责人签发密钥。",
            "Invite a teammate to use a personal key. For an agent, an admin approves the service account and its owner issues the key."),
         "member-setup.html", tr("邀请同事或申请服务账号", "Invite a teammate or request an account")),
        (tr("怎样让同事和 Agent 共用预算？", "How can a teammate and an agent share a budget?"),
         tr("把同事和服务账号加入同一组。每月共用 100 元，已花 90 元，在途预留 8 元，还能用 2 元。",
            "Put both accounts in one group. With a $100 monthly limit, $90 spent and $8 reserved, they have $2 left."),
         "limits-and-billing.html", tr("设置组共用额度", "Set a shared group limit")),
        (tr("哪次调用最贵？", "Which call cost the most?"),
         tr("客户端给同一次运行的每笔请求带上相同的任务 ID。按任务查看调用明细，找出花费最高的一步。",
            "A client can send the same run ID with every request in a job. Open the run to see which step cost the most."),
         f"inspect-request.html#{run_anchor}", tr("查看任务 ID 和费用对比", "See run IDs and compare costs")),
    ]
    steps = "\n".join(
        f'<section class="use-case"><span class="step">0{i}</span><h3>{esc(question)}</h3>'
        f'<p>{esc(answer)}</p><a href="site-docs/{target}">{esc(label)}</a></section>'
        for i, (question, answer, target, label) in enumerate(scenarios, 1)
    )
    featured = ("inspect-request", "limits-and-billing", "member-setup", "install", "connect-provider")
    by_slug = {d.slug: d for d in DOCS_CATALOG}
    tasks = [
        (f"{d.slug}.html", tr(d.title_zh, d.title_en), tr(d.desc_zh, d.desc_en))
        for d in (by_slug[slug] for slug in featured)
    ]
    tasks.insert(3, (f"inspect-request.html#{run_anchor}", tr("任务 ID 和费用对比", "Run IDs and costs"),
                     tr("给同一次任务的请求加标记，对比两次运行的费用。",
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
    return f"""<!doctype html>
<html lang="{lang}">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>{esc(title)}</title>
  <meta name="description" content="{esc(intro)}">
  <meta property="og:title" content="{esc(title)}">
  <meta property="og:description" content="{esc(intro)}">
  <meta property="og:url" content="{canonical}">
  <meta property="og:image" content="{SITE}media/og-card{tr('-zh', '')}.png">
  <meta property="og:image:alt" content="{esc(title)}">
  <meta name="twitter:card" content="summary_large_image">
  <link rel="canonical" href="{canonical}">
  <link rel="describedby" href="llms.txt">
  <link rel="alternate" hreflang="en" href="{SITE}">
  <link rel="alternate" hreflang="zh-CN" href="{SITE}zh/">
  <link rel="icon" type="image/svg+xml" href="{BRAND_SVG}">
  <link rel="stylesheet" href="{root}assets/landing.css">
</head>
<body>
{header_html(lang, root_prefix=root, alt_href=alt, is_landing=True)}
<main class="landing-main">
  <section class="hero">
    <div class="pitch">
      <div class="eyebrow">{tr('开源自托管 AI 网关 · Apache 2.0', 'Open-source · Self-hosted · Apache 2.0')}</div>
      <h1>{tr('模型接一次', 'Connect models once')}<br><span>{tr('同事和 Agent 都能用', 'for teammates and agents.')}</span></h1>
      <p>{esc(intro)}</p>
      <div class="actions">
        <a class="btn btn-primary" href="#quickstart">{tr('本地体验', 'Try locally')}</a>
        <a class="btn btn-secondary" href="site-docs/member-setup.html#{tr('在门户中操作', 'in-the-portal')}">{tr('收到邀请？查看接入步骤', 'Invited? See setup steps')}</a>
      </div>
      <p class="release-note"><a href="{DEMO}">{tr('打开演示', 'Open the demo')}</a> · {tr('免注册。唤醒约 1 分钟，超时请刷新。', 'Sample data. No sign-up. Allow a minute to wake up. Reload on timeout.')} <a href="site-docs/inspect-request.html">{tr('请求失败？查错误码', 'Request failed? Check the error')}</a></p>
    </div>
    <div class="example">
      <div class="switcher">
        <button type="button" aria-pressed="true" aria-controls="member">{tr('成员视角', 'Member view')}</button>
        <button type="button" aria-pressed="false" aria-controls="admin">{tr('管理员视角', 'Admin view')}</button>
        <span>{tr('示例数据', 'Example data')}</span>
      </div>
      <div class="trace">
        <div class="trace-head"><strong>{tr('代码评审', 'Code review')}</strong><code>portico/coding</code></div>
        <div class="request-id">14:32:08 · req_demo_cancel</div>
        <section id="member">
          <h2>{tr('我取消了请求，还会扣费吗？', 'I canceled the request. Will I be charged?')}</h2>
          <dl>
            <div><dt>{tr('请求状态', 'Status')}</dt><dd>{tr('客户端已取消', 'Canceled by client')}</dd></div>
            <div><dt>{tr('本次费用', 'Cost')}</dt><dd class="pending">{tr('待确认', 'Pending')}</dd></div>
          </dl>
          <p>{tr('把请求 ID 发给管理员就能一起排查，无需转发对话或密钥。', 'Share the request ID with an admin to investigate together. Keep conversations and keys private.')}</p>
        </section>
        <section id="admin" hidden>
          <h2>{tr('取消前，请求已经发出', 'The gateway sent the request')}</h2>
          <dl>
            <div><dt>{tr('首选线路', 'Primary route')}</dt><dd>429 · {tr('限流，未受理', 'Rate limited')}</dd></div>
            <div><dt>{tr('备用线路', 'Backup route')}</dt><dd class="pending">{tr('已发出，未返回用量', 'Sent, no usage reported')}</dd></div>
          </dl>
          <p>{tr('供应商尚未报告用量，费用无法确认。即使预留额度已释放，也要核对供应商账单。', 'The provider did not report usage. Check its invoice for a charge even if the reservation has expired.')}</p>
        </section>
      </div>
    </div>
  </section>
  <section class="section-block" id="why-portico">
    <div class="section-head"><h2>{tr('管理员常用操作', 'Common admin tasks')}</h2></div>
    <div class="cases">{steps}</div>
  </section>
  <section class="section-block" id="quickstart">
    <div class="section-head"><h2>{tr('开始使用 Portico', 'Get started with Portico')}</h2>
    <p>{tr('下面两种方式都使用本机 8080 端口，任选一种即可。', 'Choose one option. Both use port 8080 on your machine.')}</p></div>
    <div class="installs">
      <section>
        <h3>{tr('从源码运行演示', 'Run the demo from source')}</h3>
        <p>{tr('在仓库根目录构建镜像。首次构建需联网，演示使用模拟供应商，无需真实密钥。', 'Build at the repository root. The build downloads dependencies. The demo uses simulated providers and needs no API key.')}</p>
        <pre><code>docker build -t portico:local .
docker run --rm -p 127.0.0.1:8080:8080 portico:local --demo</code></pre>
        <p>{tr('打开', 'Open')} <a href="http://localhost:8080/auth/login">{tr('演示登录页', 'the demo sign-in page')}</a>{tr('，用成员 Bob 和管理员 Alice 分别查看同一请求。本地演示可写，请勿暴露到公网。', ' and compare the same request as Bob and Alice. Keep this writable sandbox on loopback.')}</p>
        <div><a href="{DEMO}">{tr('打开在线演示', 'Open the hosted demo')}</a> · {tr('唤醒约需 1 分钟，超时后请刷新。', 'Allow a minute to wake up. Reload on timeout.')}</div>
      </section>
      <section>
        <h3>{tr('新建自己的实例', 'Start your own instance')}</h3>
        <p>{tr('首次公开版目标为', 'First public release target is')} {RELEASE_TARGET}{tr('，发布前请按源码指南构建本地镜像。一个人可以先自己用起来，以后再邀请同事。', '. Until then, build a local image with the source guide. One person can start alone and invite colleagues later.')}</p>
        <p>{tr('使用 Compose v2，先选择本地账号或 OIDC，再启动。备份凭证封存密钥，邀请远程成员前配置 HTTPS。', 'Use Compose v2. Choose local accounts or OIDC before first boot, back up the sealing key and configure HTTPS before inviting remote users.')}</p>
        <a href="site-docs/install.html">{tr('查看单机部署步骤', 'Follow the single-host guide')}</a>
      </section>
    </div>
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
        extension_configs={"toc": {"permalink": False, "toc_depth": toc_depth, "slugify": slugify_unicode}},
    )
    body_html = rewrite_md_links(md.convert(preprocess_list_fences(md_text)), src_rel, lang)
    toc_html = getattr(md, "toc", "")

    root_prefix = "../../" if zh else "../"
    alt_href = f"../../site-docs/{entry.slug}.html" if zh else f"../zh/site-docs/{entry.slug}.html"
    canonical = f"{SITE}{'zh/' if zh else ''}site-docs/{entry.slug}.html"
    source = published_markdown(src_rel)
    alternate = f'\n  <link rel="alternate" type="text/markdown" href="{root_prefix}{source}">' if source else ""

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
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <meta name="description" content="{esc(entry.desc_zh if zh else entry.desc_en)}">
  <title>{esc(page_title)} — Portico {'文档' if zh else 'Docs'}</title>
  <link rel="canonical" href="{canonical}">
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

    en_docs_dir = repo / "docs/site-docs"
    zh_docs_dir = repo / "docs/zh/site-docs"
    en_docs_dir.mkdir(parents=True, exist_ok=True)
    zh_docs_dir.mkdir(parents=True, exist_ok=True)

    for idx, entry in enumerate(DOCS_CATALOG):
        (en_docs_dir / f"{entry.slug}.html").write_text(render_doc_page("en", idx), encoding="utf-8")
        (zh_docs_dir / f"{entry.slug}.html").write_text(render_doc_page("zh-CN", idx), encoding="utf-8")


if __name__ == "__main__":
    main()
