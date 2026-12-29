import { setDisplayCurrency } from "@/lib/currency"
import { createElement as h } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, describe, expect, it, vi } from "vitest"

import { I18nProvider } from "@/i18n"
import { validAudit, type Attempt, type Trace } from "./data"
import { formatServiceTier } from "./detail"
import { RequestView } from "./request"

afterEach(() => vi.unstubAllGlobals())

function render(row: Trace, locale = "zh-CN", names = new Map([["u1", "Erin"]])) {
  vi.stubGlobal("localStorage", { getItem: () => locale })
  expect(validAudit({ rows: [row], matched: 1 })).toBe(true)
  return renderToStaticMarkup(h(I18nProvider, null, h(RequestView, { row, names })))
}
const text = (html: string) => html.replace(/<[^>]+>/g, "|").replace(/\|+/g, "|").replaceAll("&quot;", '"').replaceAll("&lt;", "<")
const count = (html: string, part: string) => html.split(part).length - 1

const url = "POST https://api.example.com/v1/chat/completions"
const attempt: Attempt = { attempt_id: "a1", status: "error", account_name: "阿里云百炼", supplier_name: "channel-1", connection_id: "3302b863158b8e0f", deployment_id: "dep-9",
  plugin: "channel-1", protocol: "openai-chat", client_protocol: "anthropic", converted: true, stream: true, request_line: url, upstream_model: "MiniMax/MiniMax-M4",
  egress: "system", latency_ms: 400, http_status: 400, connected_ms: 60, sent_ms: 61, replied_ms: 390, provider_request_id: "req_91bd07" }
const base: Trace = { request_id: "b83f02ce6d914a70", time: "2026-12-22T14:20:15Z", user: "u1", capability: "model:managed/minimax", requested_model: "MiniMax-M4",
  client: "Claude Code", status: "error", latency_ms: 400, charge: "not_billed", cost_status: "not_billed", attempts: [attempt],
  observed: { kind: "http_error", account: "阿里云百炼", http_status: 400, after_ms: 400 } }
const dims = [{ dim: "input_tokens", quantity: 18204, currency: "CNY", cost: 0.09 }, { dim: "output_tokens", quantity: 612, currency: "CNY", cost: 0.02 }]
const reply = { start: "HTTP/1.1 400 Bad Request", headers: ["content-type: application/json", "x-request-id: req_91bd07"], bytes: 90,
  body: '{"error":{"message":"messages[3].content is not valid: ⟦member input removed⟧","code":"<img src=x onerror=1>"}}' }

describe("the record of one request", () => {
  it("leads with the status, the call and the original reply, all open", () => {
    const html = render({ ...base, exchanges: { a1: { reply } } })
    expect(html).not.toMatch(/<details|<select/)
    const order = ["阿里云百炼返回 |HTTP 400|", "MiniMax-M4|\u00a0· |2026-12-22", "400 毫秒", "|请求来源|成员|Erin|客户端|Claude Code|", "调用方式", "Anthropic Messages · 流式",
      "OpenAI Chat Completions（由网关转换）", url, "MiniMax/MiniMax-M4", "供应商返回的原文", "HTTP/1.1 400 Bad Request", "x-request-id: req_91bd07",
      "is not valid: |成员输入已隐去|", "其他信息", base.request_id, "req_91bd07", "供应商账号", "系统默认", "未计费"]
    let at = -1
    for (const part of order) {
      const next = text(html).indexOf(part, at + 1)
      expect(next, part).toBeGreaterThan(at)
      at = next
    }
    expect(html).not.toContain("<img")
    expect(text(html)).not.toMatch(/3302b863158b8e0f|dep-9|channel-1/)
    expect(html).not.toMatch(/dep-9|channel-1/)
    expect(html).toContain('href="/vendors/3302b863158b8e0f"')
    expect(text(html)).not.toMatch(/\|过程\||\|用量\||重试|请到|请检查/)
  })

  it("shows the request only for a test, with the key removed", () => {
    const test: Trace = { ...base, capability: "channel:probe/east", origin: "test", client: undefined, attempts: [{ ...attempt, client_protocol: undefined, converted: undefined, stream: undefined }],
      exchanges: { a1: { reply, request: { start: url, headers: ["authorization: Bearer ⟦key removed⟧"], body: '{\n  "max_completion_tokens": 64\n}', bytes: 40 } } } }
    const shown = text(render(test, "en"))
    expect(shown).toContain("阿里云百炼 returned |HTTP 400|")
    expect(shown).toContain("Administrator test")
    expect(shown).toContain("Request sent by the gateway")
    expect(shown).toContain("authorization: Bearer |Key removed|")
    expect(shown).not.toContain("Client protocol")
  })

  it("shows how long the client took to send the request", () => {
    expect(text(render({ ...base, upload: { bytes: 149504, ms: 17100 } }))).toContain("|客户端上传|17,100 毫秒 · 146 KB|")
    expect(text(render(base))).not.toContain("客户端上传")
    const cut = text(render({ ...base, attempts: [], cause: "upload", error: "the client stopped sending the request body", latency_ms: 0,
      observed: { kind: "not_sent" }, upload: { bytes: 800, ms: 60000 } }))
    expect(cut).toContain("请求没有完整传到")
    expect(cut).toContain("60,000 毫秒 · 800 B")
  })

  it("names the field that could not be converted", () => {
    expect(text(render({ ...base, attempts: [], cause: "format", error: "cannot translate tool.strict to OpenAI Responses", observed: { kind: "not_sent" } })))
      .toContain("|原始记录|cannot translate tool.strict to OpenAI Responses|")
  })

  it("shows the recorded text of a failed tool call, which has no attempts", () => {
    const tool: Trace = { ...base, type: "mcp", capability: "mcp:docs", tool_name: "Docs", attempts: [], cause: "tool_failed",
      error: "the tool server answered with an error: HTTP 400: out of memory", observed: { kind: "tool_failed" } }
    expect(text(render(tool, "en"))).toMatch(/^\|The tool reported an error\|/)
    expect(text(render(tool))).toContain("|原因|工具出错|原始记录|the tool server answered with an error: HTTP 400: out of memory|")
    const unreachable = text(render({ ...tool, cause: "unreachable", error: "could not connect to the tool server: refused", observed: { kind: "not_sent" } }))
    expect(text(render({ ...tool, error: "HTTP 400: no page ⟦member input removed⟧" }))).toContain("|原始记录|HTTP 400: no page |成员输入已隐去|")
    expect(unreachable).toContain("没有发给供应商")
    expect(unreachable).toContain("|原始记录|could not connect to the tool server: refused|")
  })

  it("says why a body is missing, empty or cut", () => {
    const body = (part: object) => text(render({ ...base, exchanges: { a1: { reply: { ...reply, body: undefined, ...part } } } }))
    expect(body({ omitted: "not_compared" })).toContain("未保存正文：无法与成员输入比对")
    expect(body({ omitted: "model_output" })).toContain("未保存正文：可能含有模型的回答")
    expect(body({ bytes: 0 })).toContain("正文为空")
    expect(body({ body: "x", cut: true, bytes: 204800 })).toContain("已截断，原文共 200 KB")
    expect(text(render(base))).toContain("没有记录原文。")
  })

  it("tells a client's cancellation, a provider's break and a timeout apart", () => {
    const ended = (kind: string, by: string, extra: Partial<Attempt> = {}) => render({ ...base, status: "unknown", cost_pending: true, charge: "pending", cost_status: "ended", latency_ms: 6000,
      attempts: [{ ...attempt, status: "unknown", http_status: undefined, provider_request_id: undefined, replied_ms: undefined, latency_ms: 6000, ended_by: by, ...extra }],
      observed: { kind, account: "阿里云百炼", after_ms: 6000 }, hold: { currency: "USD", amount: 360000, held_until: "2026-12-22T14:22:21Z" } })
    const client = ended("client_canceled", "client")
    expect(text(client)).toContain("客户端在 6,000 毫秒时取消了请求")
    expect(text(client)).toContain("|0 毫秒|开始连阿里云百炼|61 毫秒|已连上，请求已发出|6,000 毫秒|客户端断开，此前没有收到供应商的任何内容|")
    expect(text(client)).toContain("未收到响应，没有编号")
    expect(text(client)).toMatch(/占用额度\|\$0\.36，\d\d:\d2:21 UTC\S* 释放/)
    expect(client).not.toContain("text-destructive")
    expect(count(text(client), "未知")).toBe(0)
    expect(text(ended("provider_closed", "provider"))).toContain("阿里云百炼在 6,000 毫秒时断开，没有返回完整的响应")
    expect(text(ended("gateway_timeout", "gateway_timeout"))).toContain("网关等待阿里云百炼超时，在 6,000 毫秒时停止")
    const partial = text(ended("client_canceled", "client", { http_status: 200, replied_ms: 900, first_byte_ms: 1200 }))
    expect(partial).toContain("|900 毫秒|收到 HTTP 200|1,200 毫秒|收到首个内容|6,000 毫秒|客户端断开|")
    expect(partial).not.toContain("供应商返回的原文")
    const named = { ...base, observed: { ...base.observed!, account: "OpenAI" } }
    expect(text(render(named))).toMatch(/^\|OpenAI 返回 \|HTTP 400\|/)
    expect(text(render(named, "en"))).toMatch(/^\|OpenAI returned \|HTTP 400\|/)
  })

  it("lists providers in order only when there was more than one", () => {
    const switched: Trace = { ...base, status: "ok", charge: undefined, cost_status: undefined, dims, latency_ms: 2400, currency: "CNY", microdollars: 110000,
      attempts: [{ ...attempt, http_status: 429, latency_ms: 300, failure_class: "rate_limited" },
        { ...attempt, attempt_id: "a2", status: "ok", account_name: "MiniMax 开放平台", http_status: 200, latency_ms: 2100, first_byte_ms: 900, upstream_model: "MiniMax-M4", provider_request_id: "req_c02e71", dims }],
      exchanges: { a1: { reply: { ...reply, start: "HTTP/1.1 429 Too Many Requests" } } }, skipped_channels: [{ reason: "route_cooling_down", account_name: "备用账号", connection_id: "c3" }],
      skipped_causes: ["cooldown"], observed: { kind: "ok", account: "MiniMax 开放平台", http_status: 200 } }
    const shown = text(render(switched))
    expect(shown).toContain("|成功|，由 MiniMax 开放平台完成|")
    expect(shown).toContain("|阿里云百炼|HTTP 429| · 300 毫秒 · 供应商限流|")
    expect(shown).toContain("|MiniMax 开放平台|HTTP 200| · 2,100 毫秒，首字 900 毫秒|")
    expect(shown).toContain("|备用账号|没有尝试 · 线路冷却中|")
    expect(shown.split("首字")).toHaveLength(2)
    expect(shown.indexOf("HTTP 429")).toBeLessThan(shown.indexOf("|MiniMax 开放平台|HTTP 200"))
    expect(shown).toContain("阿里云百炼返回的原文")
    expect(shown).toContain("输入 18,204 · 输出 612")
    expect(shown).toContain("0.11 CNY")
    expect(shown).not.toContain("重试")
  })

  it("puts usage first and has no steps for a plain success", () => {
    const shown = text(render({ ...base, status: "ok", charge: undefined, cost_status: undefined, dims, currency: "CNY", microdollars: 110000,
      attempts: [{ ...attempt, status: "ok", http_status: 200, first_byte_ms: 700, dims }], observed: { kind: "ok", account: "阿里云百炼", http_status: 200 } }))
    expect(shown.indexOf("|用量|")).toBeLessThan(shown.indexOf("|调用方式|"))
    expect(shown).toContain("|首字|700 毫秒|")
    expect(shown).not.toMatch(/\|过程\||原文|由阿里云百炼完成/)
  })

  it("says why no other provider was tried", () => {
    expect(text(render({ ...base, attempts: [{ ...attempt, not_switched: "may_run" }] }))).toContain("|没有换供应商|供应商可能已接收请求|")
  })

  it("explains a request that was not sent without inventing a call", () => {
    const shown = text(render({ ...base, status: "denied", cause: "limit", attempts: [], observed: { kind: "not_sent" } }))
    expect(shown).toContain("没有发给供应商")
    expect(shown).toContain("|原因|额度用完|")
    expect(shown).toContain("|费用|未计费|")
    expect(shown).not.toMatch(/请求地址|供应商请求 ID|供应商账号/)
  })

  it("opens older records and says what was not recorded", () => {
    const old: Attempt = { status: "unknown", supplier_name: "channel-1", plugin: "channel-1", connection_id: "3302b863158b8e0f", protocol: "openai-chat", latency_ms: 6000 }
    const html = render({ ...base, status: "unknown", attempts: [old], cost_pending: true, charge: "pending", cost_status: "ended", observed: { kind: "not_recorded", after_ms: 6000 } })
    expect(text(html)).toContain("没有结果，未记录中断方")
    expect(text(html)).toContain("|当时未记录|请求地址、供应商请求 ID|")
    // The gateway has a verdict on the cost of every record, and the list shows it too.
    expect(text(html)).toContain("|费用|待确认|待确认的原因|中途结束|")
    expect(text(html)).toContain("|IP 地址|未记录|")
    expect(count(text(html), "未记录|")).toBe(2)
    expect(html).not.toMatch(/3302b863158b8e0f|channel-1/)
    const test = text(render({ ...base, capability: "channel:probe/east", origin: "test", attempts: [], details_unrecorded: true, observed: { kind: "not_recorded" } }))
    expect(test).toContain("测试失败，未记录调用细节")
    expect(test).not.toContain("没有发给供应商")
  })

  it("keeps guardrail and adjustment facts, and unknown tiers as they are", () => {
    const shown = text(render({ ...base, guardrail_action: "redact_restore", redacted_count: 3, guardrail_matches: { AI_KEY: 2, DATABASE_URL: 1 }, adjustments: [{ items: [{ kind: "unsupported_setting", effect: "answer", names: ["temperature"], codes: ["auto_stripped_disabled_param:temperature"] }] }] }))
    expect(shown).toMatch(/已脱敏 3 处.*发出前已替换为占位符.*AI 供应商密钥.*× .*2.*带密码的数据库地址.*× .*1/)
    expect(shown).toContain("temperature")
    expect(formatServiceTier("custom-tier", (key) => key)).toBe("custom-tier")
  })

  it("says when the guardrail found nothing, did not run or was not recorded", () => {
    const shown = (action?: string, count?: number) => text(render({ ...base, guardrail_action: action, redacted_count: count }))
    expect(shown("redact_restore")).toContain("已检查，没有找到已知格式的密钥")
    expect(shown("off")).toContain("没有检查，当时护栏已关闭")
    expect(shown("exempt")).toContain("没有检查，这是内网供应商")
    // Recording is not redaction.
    expect(shown("audit", 2)).toMatch(/找到 2 处.*只做了记录，内容已原样发出。/)
    expect(shown("audit", 2)).not.toContain("脱敏")
    expect(render({ ...base })).not.toContain("request-guardrail")
    // The kinds that were off then, from the record.
    expect(text(render({ ...base, guardrail_action: "redact_restore", guardrail_unchecked: ["STRIPE_KEY", "LATER_KIND"] }))).toMatch(/没有找到已知格式的密钥.*没有检查：Stripe 密钥、LATER_KIND/)
    expect(shown("redact_restore")).not.toContain("没有检查")
  })

  it("explains adjustments by their effect and keeps the codes behind a control", () => {
    const items = [{ kind: "cache_markers", effect: "cost", codes: ["stripped_unsupported_cache_control"] },
      { kind: "from_a_newer_gateway", effect: "new_effect", codes: ["brand_new_code"] }, { kind: "another_new_one", effect: "newer_effect", codes: ["newest_code"] },
      { kind: "beta_header", effect: "none", names: ["anthropic-beta"], codes: ["auto_stripped_vendor_param:anthropic-beta"] }]
    const html = render({ ...base, adjustments: [{ account: "East", items }] }), shown = text(html)
    expect(shown).toContain("|为适配该供应商做的调整|共 4 项，请求照常发出。|可能影响费用|已去掉缓存标记|")
    expect(shown).toContain("|影响未知|其他调整|")
    expect(count(shown, "影响未知")).toBe(1)
    expect(shown).toContain("|预计没有影响|已去掉测试功能请求头|anthropic-beta|")
    expect(html.slice(0, html.indexOf("<details"))).not.toMatch(/stripped_|brand_new_code|from_a_newer/)
    expect(html.slice(html.indexOf("<details"))).toContain("stripped_unsupported_cache_control\nbrand_new_code\nnewest_code\nauto_stripped_vendor_param:anthropic-beta")
    expect(html).not.toContain("<details open")
    // After a switch, each provider has its own changes.
    const switched = text(render({ ...base, attempts: [attempt, attempt], adjustments: [{ account: "East", items: items.slice(0, 1) }] }))
    expect(switched).toContain("|为适配「East」做的调整|")
    expect(switched).not.toContain("为适配该供应商")
    expect(render(base)).not.toMatch(/为适配该供应商|<details/)
  })

  it("labels where a request came from, also when the client is not known", () => {
    const from = (row: Partial<Trace>) => text(render({ ...base, ...row }))
    expect(from({ client: "claude-code", key: "laptop", key_id: "k1" })).toContain("|请求来源|成员|Erin|密钥|laptop|客户端|Claude Code|")
    expect(from({ client: undefined, key: "k1", key_id: "k1" })).toContain("|请求来源|成员|Erin|客户端|未记录|")
    expect(from({ capability: "channel:probe/east", origin: "test", client: undefined })).not.toContain("|客户端|")
    expect(from({ capability: "channel:probe/east", origin: "test", client: undefined })).toContain("|管理员测试 · 由 Erin 发起|")
  })

  it("shows a small cost as precisely as the parts it is made of", () => {
    const parts = [{ dim: "input_tokens", quantity: 388, unit_price: 0.12e-6, currency: "USD", cost: 0.0000466 }, { dim: "output_tokens", quantity: 19, unit_price: 0.4e-6, currency: "USD", cost: 0.0000076 },
      { dim: "cache_read_tokens", quantity: 0, unit_price: 0, currency: "USD", cost: 0 }]
    const shown = text(render({ ...base, status: "ok", charge: undefined, cost_status: undefined, dims: parts, price_source: "catalog", currency: "USD", microdollars: 54, cache_saved: { USD: 0.5 }, attempts: [{ ...attempt, status: "ok", http_status: 200, dims: parts }], observed: { kind: "ok", http_status: 200 } }))
    expect(shown).toContain("|输出|19|$0.40|$0.0000076|合计|$0.0000542|与输入单价相比，缓存省下 $0.50。|")
    expect(shown).not.toMatch(/< \$0\.01|缓存读取\||\$0\.000054\|/)
    // The total and the quantities are said once.
    expect(shown.split("$0.0000542")).toHaveLength(2)
    const long = [...parts, { dim: "cache_write_5m_tokens", quantity: 7, unit_price: 1e-6, currency: "USD", cost: 0.000007 }]
    expect(text(render({ ...base, status: "ok", charge: undefined, cost_status: undefined, dims: long, observed: { kind: "ok" } }))).not.toContain("cache write 5m")
    const free = text(render({ ...base, dims: parts }))
    expect(free).toContain("输入 388 · 输出 19")
    expect(free).not.toContain("费用怎么算")
  })

  it("distinguishes plan billing, metered value, outstanding charges and real spending", () => {
    const funding = { mode: "subscription_quota", label: "Studio", subscription_id: "sub_12345678", metered_equivalent: { USD: 0.25 } }
    const dims = [{ dim: "input_tokens", quantity: 31, unit_price: 0, cost: 0, currency: "USD" }]
    const row: Trace = { ...base, status: "ok", charge: undefined, cost_status: undefined, microdollars: 0, currency: "USD",
      price_source: "rate_card", funding, dims, observed: { kind: "ok" }, attempts: [{ ...attempt, status: "ok", http_status: 200, dims, funding }] }
    const plan = text(render(row))
    expect(plan).toContain("订阅结算")
    expect(plan).toContain("Studio · 12345678")
    expect(plan).toContain("按量等值 $0.25")
    expect(plan).not.toContain("$0.00")
    expect(plan).toContain("输入 31")
    expect(text(render({ ...row, microdollars: 500000, dims: [] }))).toContain("$0.50")
    expect(text(render({ ...row, charge: "pending", cost_pending: true }))).not.toContain("订阅结算")
    const api = text(render({ ...row, funding: { mode: "paygo" } }))
    expect(api).toContain("按量 API")
    expect(api).not.toContain("按量等值")
  })

  it.each([["en", /Search fee not included/g, "Web search"], ["zh-CN", /未计入搜索费/g, "联网搜索"]])("names what a search counts, never a search nobody counted (%s)", (locale, missing, name) => {
    const fee = { dim: "unpriced_search_fee", quantity: 1, price_status: "unknown" }
    const shown = text(render({ ...base, status: "error", charge: "unpriced_search_fee", cost_status: "unpriced_search_fee", dims: [fee, { dim: "web_search_requests", quantity: 3 }] }, locale))
    expect(shown).not.toMatch(/unpriced.search.fee|web.search.requests|\|(Search fee|搜索费)\|/)
    expect(shown.match(missing)).toHaveLength(1)
    expect(shown).toContain("|" + name + "|3|")
  })

  it("rejects a record whose details have the wrong shape", () => {
    expect(validAudit({ matched: 1, rows: [{ ...base, exchanges: { a1: { reply: { start: 1 } } } } as unknown as Trace] })).toBe(false)
    expect(validAudit({ matched: 1, rows: [{ ...base, observed: {} } as unknown as Trace] })).toBe(false)
    expect(validAudit({ matched: 1, rows: [{ ...base, client_ip_location: { country: "nowhere" } }] })).toBe(false)
  })
})

describe("where a request came from", () => {
  const facts = (change: Partial<Trace>, locale = "en") => text(render({ ...base, ...change }, locale))

  it("shows the address, the client and its version", () => {
    expect(facts({ client: "claude-code", client_version: "2.1", client_ip: "203.0.113.7" })).toContain("|Client|Claude Code 2.1|IP address|203.0.113.7|")
  })

  it("shows where the address is below it, and leaves the address alone to be copied", () => {
    const html = render({ ...base, client_ip: "8.8.8.8", client_ip_location: { country: "US", area: "Mountain View, California", operator: "Google LLC" } }, "en")
    expect(text(html)).toContain("|8.8.8.8|United States · Mountain View, California · Google LLC (approximate)|Estimated from the IP address.")
    expect(html).toMatch(/<span class="[^"]*select-all">8\.8\.8\.8<\/span>/)
    expect(html).not.toMatch(/<dd class="[^"]*select-all[^"]*"><span/)
    expect(facts({ client_ip: "10.0.3.18", client_ip_location: { internal: true } })).toContain("|10.0.3.18|Internal address|")
    expect(facts({ client_ip: "2001:db8::9", client_ip_location: {} }, "zh-CN")).toContain("|2001:db8::9|没有位置信息|")
    expect(render({ ...base })).not.toContain("data-ip-place")
  })

  it("names a service account, and links to that one while it exists", () => {
    const row = { ...base, user: "svc_1", service_account: { name: "Report job" } }
    const names = new Map([["u1", "Report job"]])
    const html = render(row, "en", names)
    expect(text(html)).toContain("|Member|Report job| |Service account|")
    expect(html).toMatch(/<a href="\/people\?services=svc_1"[^>]*>Report job<\/a>/)
    expect(text(render(base, "en", names))).toContain("|Member|Report job|Client|")
    const deleted = render({ ...row, service_account: { deleted: true } }, "zh-CN", names)
    expect(text(deleted)).toContain("|成员|已删除的服务账号| |svc_1|")
    const unread = render({ ...row, service_account: {} }, "en", names)
    expect(text(unread)).toContain("|Member|Service account| |svc_1|")
    for (const html of [deleted, unread]) expect(html).not.toContain("/people?services")
  })

  it("tells an unknown client, a missing name and an old record apart", () => {
    expect(facts({ client: "other", client_ip: "::1" })).toContain("|Client|Other client|")
    expect(facts({ client: "none", client_ip: "::1" })).toContain("|Client|Not provided|")
    expect(facts({ client: undefined })).toContain("|Client|Not recorded|IP address|Not recorded|")
    expect(facts({ client: "other" }, "zh-CN")).toContain("|客户端|其他客户端|IP 地址|未记录|")
    expect(facts({ client: "none" }, "zh-CN")).toContain("|客户端|未提供|")
  })

  it("names no key and no unknown client for a request of the console", () => {
    for (const origin of ["test", "trial"]) {
      const shown = facts({ origin, key: "portal", client: "other", client_ip: "203.0.113.7" })
      expect(shown).toContain("|IP address|203.0.113.7|")
      expect(shown).not.toMatch(/portal|\|Client\|/)
      expect(facts({ origin, client: "codex" })).toContain("|Client|Codex|")
    }
    expect(facts({ origin: "client", key: "laptop", client: "other" })).toMatch(/\|laptop\|Client\|Other client\|/)
  })

  it("keeps markup in recorded values as text", () => {
    const html = render({ ...base, client: "<img src=x>", client_version: "<b>1</b>", client_ip: "<i>1</i>" })
    expect(html).not.toMatch(/<img|<b>|<i>/)
  })
})

describe("format refusals", () => {
  const refused: Trace = { ...base, requested_model: "public-model", attempts: [], observed: { kind: "not_sent" },
    error: "cannot translate tool.strict to OpenAI Responses", cause: "format" }

  it.each(["en", "zh-CN"])("shows the gateway's advice before technical details in %s", (locale) => {
    const advice = { managed_model: "public-model", client_protocol: "anthropic", native_protocols: ["openai-responses", "openai-chat"],
      omit_field: "tool.strict", suggested_model: "next/<img>" }
    const html = render({ ...refused, format_guidance: advice }, locale)
    expect(html).toContain('href="/models/public-model"')
    expect(html).toContain('href="/people/u1"')
    expect(html).toContain('href="/models/next%2F%3Cimg%3E"')
    expect(html).toContain("next/&lt;img&gt;")
    expect(html).not.toMatch(/<details|<img/)
    const copy = text(html)
    const technical = locale === "en" ? "Technical details" : "技术详情"
    expect(copy).toMatch(/Anthropic Messages.*OpenAI Responses.*OpenAI Chat Completions/)
    expect(copy).toContain(technical)
    expect(copy.indexOf("tool.strict")).toBeLessThan(copy.indexOf(technical))
    expect(copy.indexOf(technical)).toBeLessThan(copy.indexOf(refused.error!))
    expect(copy).toContain(locale === "en" ? "Leave out tool.strict" : "去掉 tool.strict")
    const limited = { ...advice, suggested_model: undefined }
    const restricted = render({ ...refused, format_guidance: limited }, locale)
    expect(restricted).not.toContain("next/")
    expect(restricted).toContain("tool.strict")
  })

  it("does not infer missing facts from the original message or client", () => {
    const html = render({ ...refused, client: "claude-code", format_guidance: {} }, "en")
    expect(count(html, "Not recorded at the time")).toBe(2)
    expect(html).not.toMatch(/Anthropic Messages|Leave out|href="\/models\//)
    expect(html).toContain(refused.error)
    for (const format_guidance of [null, { native_protocols: [null] }, { suggested_model: {} }]) {
      expect(validAudit({ rows: [{ ...refused, format_guidance } as unknown as Trace], matched: 1 })).toBe(false)
    }
  })
})

describe("entity deep links and contextual jump links", () => {
  it("links managed model, active member, and provider account without format_guidance", () => {
    const html = render(base, "en")
    expect(html).toContain('href="/models/minimax"')
    expect(html).toContain('href="/people/u1"')
    expect(html).toContain('href="/vendors/3302b863158b8e0f"')
    expect(render({ ...base, capability: "mcp:docs" }, "en")).not.toContain('href="/models/')
    expect(render({ ...base, user: "u-former" }, "en")).not.toContain('href="/people/')
    expect(render({ ...base, attempts: [{ ...attempt, connection_id: undefined }] }, "en")).not.toContain('href="/vendors/')
  })

  it("adds terse contextual jump links for unpriced models, missing prices, missing rates, and active holds", () => {
    const unpricedInUsage = render({ ...base, status: "ok", charge: "unpriced", cost_status: "unpriced", dims, observed: { kind: "ok" } }, "zh-CN")
    expect(unpricedInUsage).toContain('href="/models/minimax"')
    expect(text(unpricedInUsage)).toContain("设置价格")
    expect(count(unpricedInUsage, "设置价格")).toBe(1)
    expect(text(unpricedInUsage)).not.toMatch(/请到|请检查/)

    const unpricedInOther = render({ ...base, charge: "unpriced", cost_status: "unpriced", dims: undefined }, "en")
    expect(unpricedInOther).toContain('href="/models/minimax"')
    expect(text(unpricedInOther)).toContain("Set price")
    expect(count(unpricedInOther, "Set price")).toBe(1)

    const priceRefusal = render({ ...base, status: "denied", cause: "price", charge: "not_billed", cost_status: "not_billed", attempts: [], observed: { kind: "not_sent" } }, "zh-CN")
    expect(priceRefusal).toContain('href="/models/minimax"')
    expect(text(priceRefusal)).toContain("|没有价格 |设置价格|")
    expect(count(priceRefusal, "设置价格")).toBe(1)
    expect(text(priceRefusal)).not.toMatch(/请到|请检查/)

    const unpricedNoModel = render({ ...base, capability: "mcp:search", charge: "unpriced", cost_status: "unpriced", dims: undefined }, "en")
    expect(unpricedNoModel).not.toContain("Set price")

    const rateRefusal = render({ ...base, status: "denied", cause: "rate", charge: "not_billed", cost_status: "not_billed", attempts: [], observed: { kind: "not_sent" } }, "zh-CN")
    expect(rateRefusal).toContain('href="/settings"')
    expect(text(rateRefusal)).toContain("|没有汇率 |设置汇率|")
    expect(text(rateRefusal)).not.toMatch(/请到|请检查/)

    const hold = { currency: "USD", amount: 360000, held_until: "2026-12-22T14:22:21Z" }
    const memberHold = render({ ...base, hold }, "zh-CN")
    expect(memberHold).toContain('href="/people/u1"')
    expect(text(memberHold)).toContain("管理占用")
    expect(text(memberHold)).not.toMatch(/请到|请检查/)

    expect(render({ ...base, hold, user: "svc_1", service_account: { name: "Night job" } }, "en")).not.toContain("Manage holds")
    expect(render({ ...base, hold, user: "u-gone" }, "en")).not.toContain("Manage holds")
  })
})

it("shows the estimated amount once as the plan settlement and keeps actual charges separate", () => {
  const funding = { mode: "subscription_quota", label: "Studio", subscription_id: "sub_12345678", metered_equivalent: { USD: 0.000284 } }
  const row: Trace = { ...base, status: "ok", charge: undefined, cost_status: undefined, microdollars: 0, currency: "USD",
    price_source: "rate_card", funding, subscription_estimate: { USD: 0.000284 }, observed: { kind: "ok" },
    attempts: [{ ...attempt, status: "ok", http_status: 200, funding }] }
  const plan = text(render(row))
  expect(plan).toContain("订阅结算")
  expect(plan).toContain("预估 $0.000284")
  expect(count(plan, "$0.000284")).toBe(1)
  expect(plan).toContain("不含套餐费，不扣减预算")
  expect(plan).not.toContain("$0.00|")
  expect(text(render({ ...row, subscription_estimate: undefined, funding: { ...funding, metered_equivalent: undefined } }))).toContain("无法估算")
  expect(text(render({ ...row, microdollars: 500000 }))).toContain("$0.50")
  expect(text(render({ ...row, charge: "pending", cost_pending: true }))).not.toContain("预估 $0.000284")
})

describe("the currency recorded on a request", () => {
  const row = {
    request_id: "foreign", time: base.time, user: "u1", capability: base.capability, status: "ok",
    currency: "USD", microdollars: 361, native_currency: "CNY", native_cost_micros: 2582, fx_rate_bps: 1400,
    dims: [{ dim: "input_tokens", quantity: 199, currency: "USD", unit_price: 0.0000018144, cost: 0.0003610656 }],
  }
  afterEach(() => setDisplayCurrency(undefined))

  it("keeps the supplier charge, conversion and breakdown together when today's display rate differs", () => {
    setDisplayCurrency({ display: "EUR", rates: { CNY: 0.28, EUR: 1.25 } })
    const shown = text(render(row, "en"))
    expect(shown).toContain("Original charge|0.002582 CNY")
    expect(shown).toContain("Converted to USD|0.000361 USD")
    expect(shown).toContain("1 CNY ≈ 0.1400 USD")
    expect(shown).toContain("Current display rate|1 USD ≈ 0.8 EUR")
    expect(shown).toContain("1.45 EUR")
    expect(shown).toContain("Before rounding|0.000289 EUR")
    const usd = text(render({ ...row, native_currency: "USD", native_cost_micros: 361, fx_rate_bps: 10000 }, "en"))
    expect(usd).toContain("Original charge|0.000361 USD")
    expect(usd).toContain("1.45 EUR")
    expect(shown).not.toContain("0.2800")
    const zh = text(render({ ...row, dims: undefined }))
    expect(zh).toContain("原币费用|0.002582 CNY")
    expect(zh).toContain("折算为美元|0.000361 USD")
    expect(zh).toContain("1 CNY ≈ 0.1400 USD")
  })

  it("distinguishes current display rates from missing settlement rates and pending usage", () => {
    setDisplayCurrency({ display: "USD", rates: { CNY: 0.28 } })
    const missing = text(render({ ...row, fx_rate_bps: undefined }, "en"))
    expect(missing).toContain("Rate not recorded")
    expect(missing).not.toContain("0.2800")
    const native = text(render({ ...row, currency: "CNY", microdollars: 2582, fx_rate_bps: 10000,
      dims: [{ dim: "input_tokens", quantity: 199, currency: "CNY", unit_price: 0.00001296, cost: 0.002582 }] }, "en"))
    expect(native).toContain("0.002582 CNY")
    expect(native).toContain("Current display rate|1 CNY ≈ 0.28 USD")
    expect(native).not.toContain("Converted to USD")
    for (const change of [{ charge: "pending" as const }, { charge: "not_billed" as const },
      { native_cost_micros: undefined }, { native_cost_micros: -1 }, { native_currency: "?" }]) {
      const shown = text(render({ ...row, ...change }, "en"))
      expect(shown).not.toContain("Original charge")
      expect(shown).not.toContain("Converted to USD")
    }
  })

  it("separates a rounded settlement from the parts and retains a missing fee", () => {
    const tiny = { ...row, native_cost_micros: 10, microdollars: 1,
      dims: [{ dim: "input_tokens", quantity: 1, currency: "USD", unit_price: 0.0000014, cost: 0.0000014 }] }
    const shown = text(render(tiny, "en"))
    expect(shown).toContain("Converted to USD|0.000001 USD")
    expect(shown).toContain("Before rounding|$0.0000014")
    const native = text(render({ ...tiny, currency: "CNY", native_cost_micros: 1, fx_rate_bps: 10000,
      dims: [{ ...tiny.dims[0], currency: "CNY" }] }, "en"))
    expect(native).toContain("Original charge|0.000001 CNY")
    expect(native).toContain("Before rounding|0.0000014 CNY")
    const partial = text(render({ ...tiny, charge: "unpriced_search_fee",
      dims: [...tiny.dims, { dim: "unpriced_search_fee", quantity: 1, price_status: "unknown" }] }, "en"))
    expect(partial).toContain("Priced portion|0.000010 CNY")
    expect(partial).toContain("Search fee not included")
    expect(partial).not.toContain("Original charge")
  })
})
