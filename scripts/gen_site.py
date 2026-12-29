#!/usr/bin/env python3
"""Generate Portico's bilingual home page and documentation."""

from __future__ import annotations

import posixpath
import re
import struct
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
# The same command as in README.md. The landing page takes it from here only.
RUN_DEMO: Final[str] = (
    "docker build -t portico https://github.com/caoergou/portico.git"
    " && docker run --rm -p 127.0.0.1:8080:8080 portico --demo"
)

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
        <a class="wide-nav" href="{home_href}#why-portico">{'能做什么' if zh else 'What it does'}</a>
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


def png_size(name: str) -> tuple[int, int]:
    """Width and height in CSS pixels. The pictures are taken at twice that size."""
    with (REPO / "docs/media" / name).open("rb") as file:
        width, height = struct.unpack(">II", file.read(24)[16:])
    return width // 2, height // 2


def render_landing(lang: Lang) -> str:
    zh = lang == "zh-CN"
    root = "../" if zh else ""
    alt = "../index.html" if zh else "zh/index.html"
    canonical = f"{SITE}{'zh/' if zh else ''}"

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

    title = tr("Portico｜开源自托管 AI 网关，按组织管理模型访问",
               "Portico · Open-source, self-hosted AI gateway for organization-wide model access")
    intro = tr("每家模型供应商只接一次，密钥留在你的网关上。同事和定时任务各用各的 Portico 密钥。谁能用哪些模型、最多花多少钱由你决定，出了问题按请求 ID 就能查到经过。",
               "Connect each model provider once and keep its key on your gateway. People and scheduled jobs get Portico keys of their own. You decide which models they can use and how much they can spend, and look up a request by its ID when something goes wrong.")
    run_anchor = tr("追踪一次任务运行", "trace-one-run-of-a-job")

    refusal = """HTTP/1.1 402 Payment Required
X-Portico-Request-Id: a92519093524120d

{"error": {
  "code": "budget_exhausted",
  "limit_source": "person.day",
  "resets_at": "2026-12-30T00:00:00Z",
  "request_id": "a92519093524120d", …}}"""
    refusal_note = tr("Carol 的客户端收到的回复（节选）", "What Carol's client receives, shortened")
    features = [
        (tr("每家供应商只接一次", "Connect each provider once"),
         [tr("粘贴密钥，选好对哪些分组开放，测试通过就能用。供应商密钥留在网关上，不用再发给任何人。",
             "Paste the key, choose the groups that may use it and run the test. The provider key stays on the gateway, so you stop handing it out."),
          tr("OpenAI、Anthropic、Gemini、DeepSeek、阿里云百炼、火山方舟等都有预设，也能接你自己的 OpenAI 兼容接口。",
             "OpenAI, Anthropic, Gemini, DeepSeek, Bedrock, Azure and others have presets. Your own endpoint works too if it speaks the OpenAI API."),
          tr("还可以给一个模型指定另一家供应商作备用。第一家限流或不接受请求时，Portico 会换到备用的那家。第一家可能已经受理的请求，不会再发一次。",
             "You can give a model a backup at another provider. When the first one is rate limited or turns the request down, Portico tries the backup. It never sends a request again that the first one may have accepted.")],
         "providers-and-clients.html", tr("支持的供应商", "Supported providers"),
         picture("landing-provider", tr("添加供应商：选择供应商、填写 API 密钥、选择对哪些分组开放", "Add provider: pick the provider, paste the API key, choose the groups it is open to"),
                 tr("添加供应商的表单", "The form that adds a provider"))),
        (tr("决定谁能用哪些模型", "Decide who can use which models"),
         [tr("按分组开放模型。每位同事用自己的密钥。定时任务或 Agent 用服务账号，并指定一位负责人。停掉一把密钥，不影响其他人。",
             "Open models to a group. Each person has a personal key. A scheduled job or an agent uses a service account with a named owner. You can turn off one key without touching anyone else's."),
          tr("图中 Data 组有两位同事和一个写周报的任务，三者这个月共用 $7.00，已经用掉 98%。",
             "In the picture, two colleagues and a weekly report job share $7.00 a month in the group Data. They have used 98% of it.")],
         "member-setup.html", tr("接入同事和服务账号", "Connect people and service accounts"),
         picture("landing-groups", tr("两个分组，各自能用的模型和花费上限，其中 Data 组已接近共用上限", "Two groups with their models and spending limits. Data is close to its shared limit"),
                 tr("分组、模型和上限。「GPT 2」指两个 GPT 模型。", 'Groups with their models and limits. "GPT 2" means two GPT models.'))),
        (tr("超出上限的请求，发出前就拦下", "Stop a request that would go over the limit"),
         [tr("可以给个人设上限，也可以让一个分组共用一份额度。请求发出前，Portico 先估算费用并预留。上限里剩下的钱不够预留，请求就停在网关。",
             "Set a limit for a person, or one limit that a whole group shares. Before sending a request, Portico sets aside its estimated cost. If the rest of the limit cannot cover it, the request stops at the gateway."),
          tr("图中 Carol 当天上限 $5.00，已花 $4.56，这次没有限定回答长度，要按最长回答预留 $1.28。请求没有发给任何供应商，也不计费。",
             "In the picture, Carol has spent $4.56 of a $5.00 daily limit and this request sets no maximum answer length, so Portico would set aside $1.28. No provider received it and it cost nothing.")],
         "limits-and-billing.html", tr("设置花费上限", "Set spending limits"),
         picture("landing-refused", tr("一条没有发给供应商的请求：当时上限 5 美元，已花 4.56 美元，本次需预留 1.28 美元", "A request that was not sent to a provider: limit $5.00, spent $4.56, this request needed $1.28"),
                 tr("管理员看到的拒绝记录", "The refusal as the administrator sees it"))),
        (tr("凭请求 ID 查清一次调用", "Find one request by its ID"),
         [tr("请求被拒绝时，客户端会收到错误码、重置时间和请求 ID。把 ID 发给管理员就够了，不用转发对话或密钥。",
             "A refused client receives an error code, the time the limit resets and a request ID. Sending that ID to the administrator is enough. There is no need to forward the conversation or a key."),
          tr("管理员在「请求记录」里搜这个 ID，就能看到谁发的、试过哪家供应商、为什么失败、花了多少钱。",
             "The administrator searches for it in Request records and sees who sent the request, which providers were tried, why it failed and what it cost.")],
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
  -H "Authorization: Bearer $PORTICO_API_KEY" \\
  -H "Content-Type: application/json" \\
  -d '{"query": "sqlite wal mode"}'"""
    call = """curl -i http://localhost:8080/v1/chat/completions \\
  -H "Authorization: Bearer $PORTICO_API_KEY" \\
  -H "Content-Type: application/json" \\
  -d '{"model": "portico/coding",
       "messages": [{"role": "user",
                     "content": "Hello [TRIGGER_429]"}]}'"""
    answer = """HTTP/1.1 200 OK
X-Portico-Request-Id: e1fb0408995714ab"""
    trade_offs = [
        (tr("超限的请求不发出去", "Refuse before sending"),
         tr("被拒绝的请求不花钱。", "A refused request costs nothing."),
         tr("预留金额是偏高的估算，可能是实际费用的很多倍，所以钱没花完也可能被拒绝。限定回答长度可以降低预留。",
            "The amount set aside is a high estimate and can be many times the real cost, so a request can be refused with money left. Limiting the answer length lowers it.")),
        (tr("查不清的费用标为未知", "Unknown is not zero"),
         tr("确认不了的费用显示为「未知」，不显示成免费。", "A cost that cannot be confirmed is shown as unknown, never as free."),
         tr("有些合计不完整，要对照供应商账单补齐。费用未知的请求最多占用上限一天，之后不再计入。",
            "Some totals are incomplete, so check the provider's invoice. A request with an unknown cost counts toward a limit for a day at most.")),
        (tr("不留对话内容", "Requests and replies are not stored"),
         tr("请求和回复不落盘，也不进日志。唯一的例外是供应商的报错回复：去掉其中你的原文后，留给管理员排查。",
            "They are not written to disk or to logs. One exception: a provider's error reply is kept for administrators after your own text is removed from it."),
         tr("排查时看不到当时问了什么、答了什么。", "You cannot read a conversation back to see what was asked or answered.")),
        (tr("只有一个版本", "One edition"),
         tr("登录、审计和上限都在同一份 Apache-2.0 源码里。", "Sign-in, audit and limits are all in the same Apache-2.0 source."),
         tr("由你自己运行，HTTPS、备份和升级也归你管。", "You run it yourself. HTTPS, backups and upgrades are your job.")),
        (tr("单机就能跑", "Small to run"),
         tr("一个程序加一个 SQLite 文件，不用另装数据库。", "One program and one SQLite file on a single host."),
         tr("要跑多个副本，得换成 PostgreSQL。", "Several replicas need PostgreSQL.")),
    ]
    trade_off_rows = "\n".join(
        f'<tr><th scope="row">{esc(choice)}</th><td data-label="{tr("好处", "What you get")}">{esc(gain)}</td>'
        f'<td data-label="{tr("代价", "What it costs you")}">{esc(price)}</td></tr>'
        for choice, gain, price in trade_offs
    )
    left_out = [
        (tr("不运行 Agent", "It does not run agents"),
         tr("Portico 只管经过网关的调用，不运行、不调度、也不监控 Agent。它不知道任务有没有做成，也停不掉任务进程。",
            "Portico manages the calls that pass through it. It does not run, schedule or monitor agents. It cannot tell whether a job succeeded or stop its process.")),
        (tr("没有聊天界面", "It has no chat interface"),
         tr("大家继续用自己的客户端。", "People keep the client they already use.")),
        (tr("不卖额度", "It does not sell credits"),
         tr("没有充值、预付额度和兑换码，也不处理收款。", "No top-ups, prepaid credits, redemption codes or payment processing.")),
    ]
    left_out_items = "\n".join(f"<section><h3>{esc(name)}</h3><p>{esc(text)}</p></section>" for name, text in left_out)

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
    <h1>{tr('自托管的 AI&nbsp;网关，给整个组织用', 'A self-hosted AI gateway for your organization')}</h1>
    <p>{esc(intro)}</p>
    <div class="actions">
      <a class="btn btn-primary" href="#quickstart">{tr('在本机跑演示', 'Run the demo locally')}</a>
      <a class="btn btn-secondary" href="#demo">{tr('先看在线演示', 'Try it online')}</a>
    </div>
    <p class="note">{tr('开源，Apache-2.0。早期版本，还没有安装包，从源码构建。', 'Open source, Apache-2.0. Early version: there is no packaged release yet, so you build it from source.')} <a href="site-docs/member-setup.html#{tr('在门户中操作', 'in-the-portal')}">{tr('同事邀请了你？看接入步骤', 'Invited by a colleague? See the setup steps')}</a></p>
    {picture("console-overview", tr("管理员概览：本月已确认花费、请求数、失败数、按模型的每日花费和成员花费", "Administrator overview: confirmed spend this month, requests, failures, daily spend by model and spend by member"),
             tr("管理员的概览页。本页截图都来自演示环境，人员是虚构的，供应商是模拟的。", "The administrator's overview. All pictures on this page show the demo, with invented people and simulated providers."),
             phone="landing-overview-phone", lazy=False)}
  </section>
  <section class="section-block" id="why-portico">
    <div class="section-head"><h2>{tr('能做什么', 'What it does')}</h2></div>
{feature_rows}
    <div class="pair">
      <section>
        <h3>{tr('原来用什么工具，现在还用什么', 'Keep the tools people already use')}</h3>
        <p>{tr('成员从网关的「命令行」页面安装 <code>portico</code> 并登录，之后一条命令就能配好 Claude Code、Codex CLI、OpenCode、Pi、Gemini CLI 和 DeepSeek Harness。Cursor、Cherry Studio 和各家 SDK 有现成配置可以复制。', 'Members install <code>portico</code> from the <strong>Command line</strong> page of your gateway and sign in. Then one command sets up Claude Code, Codex CLI, OpenCode, Pi, Gemini CLI or DeepSeek Harness. Cursor, Cherry Studio and the SDKs get a configuration to copy.')}</p>
        <pre><code>portico setup codex</code></pre>
        <a href="site-docs/providers-and-clients.html">{tr('支持的客户端', 'Supported clients')}</a>
      </section>
      <section>
        <h3>{tr('联网搜索用同一把密钥', 'Search the web with the same key')}</h3>
        <p>{tr('管理员配置搜索供应商并授权给分组后就能用，花费上限同样生效。远程 MCP 服务器还在实验阶段，默认关闭。', 'An administrator connects a search provider and grants search to a group. Spending limits apply here too. Remote MCP servers are experimental and off by default.')}</p>
        <pre><code>{esc(search)}</code></pre>
      </section>
    </div>
  </section>
  <section class="section-block" id="one-call">
    <div class="section-head"><h2>{tr('一次调用，两边各看到什么', 'One call, seen from both sides')}</h2>
    <p>{tr('Bob 用 curl 发出一条消息，第一家供应商返回 429，Portico 换到备用的那家，Bob 照常收到回答。', 'Bob sends a message with curl. The first provider answers 429, Portico tries the backup and Bob gets an answer.')}</p></div>
    <div class="pair">
      <section>
        <pre><code>{esc(call)}</code></pre>
      </section>
      <section>
        <pre><samp>{esc(answer)}</samp></pre>
        <p>{tr('在本地演示里可以照着做。[TRIGGER_429] 让模拟的第一家供应商返回 429。演示启动时会打印一条带 Bob 密钥的命令。', "You can repeat this in the local demo. [TRIGGER_429] makes its first provider answer 429. The demo prints a command with Bob's key when it starts.")}</p>
      </section>
    </div>
    <div class="pair views">
      <section>
        <h3>{tr('Bob 看到的', 'What Bob sees')}</h3>
        {picture("landing-member", tr("成员视角：请求成功，费用 0.000398 美元，网关共调用供应商 2 次，底部是请求 ID", "Member view: succeeded, cost $0.000398, the gateway called a provider 2 times, request ID at the bottom"),
                 tr("结果、费用、调用了几次供应商，以及可以发给管理员的请求 ID。", "The result, the cost, how many times a provider was called, and the ID to send to an administrator."))}
      </section>
      <section>
        <h3>{tr('管理员看到的，同一个请求 ID', 'What the administrator sees for the same ID')}</h3>
        {picture("landing-admin", tr("管理员视角：Demo Anthropic 返回 429，Demo OpenAI 返回 200，附供应商报错原文和费用构成", "Administrator view: Demo Anthropic answered 429, Demo OpenAI answered 200, with the provider's error reply and the cost breakdown"),
                 tr("两家供应商的名字、各自的返回结果和报错内容。完整记录里还有发送人、密钥和客户端。", "Both providers, what each one answered and the error reply. The full record also names the sender, the key and the client."))}
      </section>
    </div>
    <div class="pair">
      <section>
        <h3>{tr('换成 Claude Code 也一样', 'The same from Claude Code')}</h3>
        <p>{tr('第一条命令备份 Claude Code 的设置，再写入网关地址和密钥。之后照常使用，每次调用都走同一条路，也有自己的请求 ID。', 'The first command backs up the settings of Claude Code, then writes the gateway address and key. People work as before. Each call takes the same path and has its own request ID.')}</p>
      </section>
      <section>
        <pre><code>portico setup claude
claude -p "Hello"</code></pre>
      </section>
    </div>
  </section>
  <section class="section-block" id="trade-offs">
    <div class="section-head"><h2>{tr('设计取舍', 'Design trade-offs')}</h2></div>
    <table class="trade-offs">
      <thead><tr><th scope="col">{tr('我们的选择', 'The choice')}</th><th scope="col">{tr('好处', 'What you get')}</th><th scope="col">{tr('代价', 'What it costs you')}</th></tr></thead>
      <tbody>
{trade_off_rows}
      </tbody>
    </table>
    <h2 class="sub-head">{tr('Portico 不做什么', 'What Portico does not do')}</h2>
    <div class="left-out">{left_out_items}</div>
    <p class="note">{tr('还在比较几款网关？', 'Still comparing gateways?')} <a href="site-docs/comparison.html">{tr('怎么选网关', 'How to choose a gateway')}</a></p>
  </section>
  <section class="section-block" id="demo">
    <div class="section-head"><h2>{tr('在线演示', 'The hosted demo')}</h2>
    <p>{tr('一个虚构的团队，示例数据，模拟的供应商。免注册，不需要 API 密钥，也不花钱。', 'An invented team with sample data and simulated providers. No sign-up, no API key, nothing to pay.')}</p></div>
    <div class="demo">
      <ol>
        <li>{tr('登录页上选成员 <strong>Bob</strong>，不用密码。在「我的用量」里点开一条请求，复制请求 ID。', 'On the sign-in page choose <strong>Bob</strong>, a member. There is no password. In <strong>My usage</strong>, open a request and copy its ID.')}</li>
        <li>{tr('用隐私窗口再打开一次，选管理员 <strong>Alice</strong>。在「请求记录」里搜索这个 ID，看看管理员能多查到什么。', 'Open the demo again in a private window and choose <strong>Alice</strong>, the administrator. Search for the ID in <strong>Request records</strong> and compare the two views.')}</li>
        <li>{tr('打开「成员与预算」→「分组与上限」，看一个分组能用哪些模型、全组共用多少额度。', 'Open <strong>Members</strong> → <strong>Groups &amp; limits</strong> to see which models a group can use and how much its members can spend together.')}</li>
      </ol>
      <div class="demo-start">
        <p><strong>{tr('第一次打开可能报错。', 'The first visit may show an error.')}</strong> {tr('演示闲置时会休眠，唤醒最多要一分钟，这期间可能显示 502。等一会儿再刷新。一直不行，就<a href="#quickstart">在本机跑</a>。', 'The demo sleeps when nobody uses it and takes up to a minute to wake. Until then you may see a 502 page. Wait a moment, then reload. If it stays down, <a href="#quickstart">run it locally</a>.')}</p>
        <a class="btn btn-primary" href="{DEMO}">{tr('打开在线演示', 'Open the hosted demo')}</a>
        <p class="note">{tr('所有访客共用这份数据，每次唤醒后重新开始。请不要填写真实密钥。', 'All visitors share the same data. It starts fresh each time the demo wakes. Never enter a real key.')}</p>
      </div>
    </div>
  </section>
  <section class="section-block" id="quickstart">
    <div class="section-head"><h2>{tr('在自己电脑上跑演示', 'Run the demo on your computer')}</h2>
    <p>{tr('只需要 Docker。这条命令从源码构建同一个演示并启动，首次构建要几分钟，不需要 API 密钥。', 'You need Docker. This command builds the same demo from source and starts it. The first build takes a few minutes. No API key needed.')}</p></div>
    <pre><code>{esc(RUN_DEMO)}</code></pre>
    <p>{tr('然后打开', 'Then open')} <a href="http://localhost:8080/auth/login">localhost:8080</a>{tr('，照上面的步骤走一遍。不要把演示暴露到网络上。停止容器后数据会清空。', ' and follow the steps above. Do not expose the demo to a network. Stopping the container clears its data.')}</p>
    <h3>{tr('准备接入真实供应商？', 'Ready to connect a real provider?')}</h3>
    <p>{tr('可以先自己一个人用，以后再邀请同事。', 'You can start alone and invite colleagues later.')} <a href="site-docs/install.html">{tr('按单机安装指南部署', 'Follow the single-host installation guide')}</a>{tr(f'。首个正式版本将是 {RELEASE_TARGET}，在那之前从源码构建。', f'. The first release will be {RELEASE_TARGET}. Until then, you build from source.')}</p>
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
