import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, describe, expect, it, vi } from "vitest"
import { I18nProvider, translate, type Locale } from "@/i18n"
import * as portal from "@/lib/portal"
import Changes from "../changes"
import { LiveSessions } from "../sessions/control"
import { cleanSessionModel, shortSessionId } from "../sessions/data"
import { Sessions } from "../sessions/view"
import { AuditRecord, auditAction, auditActor, auditChangeText, auditKind, auditLines, auditTarget, buildConfigAuditPath, cleanAuditLabel, labelOptions,
  looksLikeInternalId, searchedLabels, validConfigAudit, type ConfigAuditEvent } from "./audit"

type T = Parameters<typeof auditAction>[0]
const t = (locale: Locale): T => (key, ...args) => translate(locale, key, ...args)
const zh = t("zh-CN")
const en = t("en")
const event = (over: Partial<ConfigAuditEvent>): ConfigAuditEvent =>
  ({ actor: "alice", action: "channel.update", target_kind: "channel", target_id: "dep_8f2c", created_at: "2026-12-16T06:00:00Z", ...over })

afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

describe("audit page", () => {
  it("names a route toggle by what happened and still shows the before/after status change", () => {
    const off = event({ label: "channel.disable", target_name: "Fast · Chat", changes: [{ field: "enabled", from: "true", to: "false" }] })
    expect(auditAction(zh, off)).toBe("停用线路")
    expect(auditAction(en, off)).toBe("Disabled a route")
    expect(auditLines(zh, off)).toEqual(["状态：启用 → 停用"])
    const on = event({ label: "channel.enable", target_name: "Fast · Chat", changes: [{ field: "enabled", from: "false", to: "true" }] })
    expect(auditAction(zh, on)).toBe("启用线路")
    expect(auditLines(zh, on)).toEqual(["状态：停用 → 启用"])
    const more = event({ changes: [{ field: "enabled", from: "true", to: "false" }, { field: "priority", from: "0", to: "1" }] })
    expect(auditAction(zh, more)).toBe("修改线路")
    expect(auditLines(zh, more)).toEqual(["状态：启用 → 停用", "设为主用线路"])
  })

  it("distinguishes billing/currency updates from spending limit updates", () => {
    const billing = event({ action: "quota.settings.update", label: "settings.billing.update", target_kind: "gateway", target_id: "gateway",
      changes: [{ field: "exchange_rates", from: "", to: "CNY 7.2" }, { field: "display_currency", from: "USD", to: "CNY" }] })
    expect(auditAction(zh, billing)).toBe("修改计费与币种设置")
    expect(auditAction(en, billing)).toBe("Updated billing & currency settings")
    const limits = event({ action: "quota.settings.update", target_kind: "group", target_id: "eng",
      changes: [{ field: "limit_monthly", from: "USD 5", to: "USD 7.5" }] })
    expect(auditAction(zh, limits)).toBe("修改额度设置")
    expect(auditAction(en, limits)).toBe("Changed limits")
  })

  it("formats route reordering diffs in human terms instead of raw priority numbers", () => {
    const rankSwap = event({ action: "model.order.update", target_kind: "model", target_id: "demo-sonnet-4-5",
      changes: [{ subject: "Demo Anthropic Primary", field: "route_rank", from: "1", to: "2" },
        { subject: "Demo OpenAI Secondary", field: "route_rank", from: "2", to: "1" }] })
    expect(auditLines(zh, rankSwap)).toEqual(["Demo Anthropic Primary · 设为备用线路（#1 → #2）", "Demo OpenAI Secondary · 设为主用线路（#2 → #1）"])
    expect(auditLines(en, rankSwap)).toEqual(["Demo Anthropic Primary · Set as backup route (#1 → #2)", "Demo OpenAI Secondary · Set as primary route (#2 → #1)"])
  })

  it("formats service account and proxy creation fields cleanly and omits raw opcodes or rev=1 dumps in the drawer", () => {
    const svc = event({ action: "service_account.create", target_kind: "service_account", target_id: "svc_123456", target_name: "CI Runner",
      changes: [{ field: "name", to: "CI Runner" }, { field: "owner", to: "alice" }, { field: "groups", to: "engineering" }] })
    expect(auditLines(zh, svc)).toEqual(["名称：CI Runner", "负责人：alice", "可用组：engineering"])
    const proxy = event({ action: "proxy.create", target_kind: "proxy", target_id: "proxy-998877", target_name: "Office Proxy",
      auth_method: "oidc_session", request_id: "req-audit-01",
      summary: "proxy.create proxy proxy-998877 (http://127.0.0.1:8888, has_auth=false, rev=1)",
      changes: [{ field: "name", to: "Office Proxy" }, { field: "address", to: "http://127.0.0.1:8888" }] })
    vi.stubGlobal("localStorage", { getItem: () => "zh-CN" })
    const html = renderToStaticMarkup(createElement(I18nProvider, {
      children: createElement(AuditRecord, { event: proxy, target: "代理 · Office Proxy" }),
    }))
    for (const want of ["名称：Office Proxy", "地址：http://127.0.0.1:8888", "代理 · Office Proxy", "req-audit-01"]) expect(html).toContain(want)
    for (const banned of ["操作代码", "对象 ID", "proxy.create", "proxy-998877", "has_auth=false", "rev=1"]) expect(html).not.toContain(banned)
  })

  it("shows both values in the reader's language and never a secret", () => {
    expect(auditChangeText(zh, { field: "limit_monthly", from: "USD 5", to: "USD 7.5" })).toBe("每月上限：USD 5 → USD 7.5")
    expect(auditChangeText(en, { field: "limit_monthly", to: "USD 5" })).toBe("Monthly limit: none → USD 5")
    expect(auditChangeText(zh, { field: "api_key", replaced: true })).toBe("供应商密钥：已更换")
    expect(auditChangeText(en, { field: "browser_session", from: "Chrome, Windows" })).toBe("Browser: Chrome, Windows → none")
    expect(auditChangeText(zh, { field: "browser_session", from: "unknown" })).toBe("浏览器：未知设备 → 无")
    expect(auditChangeText(en, { field: "system", to: "Ubuntu 24.04" })).toBe("System: Ubuntu 24.04")
    expect(auditChangeText(zh, { field: "connect_codes", to: "revoked" })).toBe("接入码：已作废")
    expect(auditChangeText(en, { field: "billing_mode", from: "subscription_quota", to: "paygo" })).toBe("Settlement mode: Subscription / Coding Plan (usage only) → Pay-as-you-go")
    expect(auditChangeText(zh, { field: "cost_factor_bps", from: "8000", to: "10000" })).toBe("合同折扣系数：0.8 → 1")
    expect(auditChangeText(en, { field: "cost_factor_bps", from: "10000", to: "0" })).toBe("Contract multiplier: 1 → 0")
    expect(auditChangeText(zh, { field: "preferred_currency", from: "CNY" })).toBe("优先目录币种：CNY → 自动（按供应商默认）")
    expect(auditChangeText(zh, { subject: "Fast · Chat", field: "enabled", from: "false", to: "true" })).toBe("Fast · Chat · 状态：停用 → 启用")
    expect(auditChangeText(zh, { field: "guardrail_action", from: "audit", to: "block" })).not.toMatch(/audit|block/)
    expect(auditChangeText(en, { subject: "STRIPE_KEY", field: "guardrail_kind", from: "true", to: "false" })).toBe("Stripe key: On → Off")
    expect(auditChangeText(en, { subject: "EMAIL", field: "guardrail_kind", from: "false", to: "true" })).toBe("Email address: Off → On")
    expect(auditChangeText(zh, { subject: "EMAIL", field: "guardrail_kind", from: "false", to: "true" })).toBe("邮箱：关 → 开")
    expect(auditChangeText(en, { field: "enable_pii", from: "unknown", to: "true" })).toBe("Personal data: unknown → On")
    expect(auditChangeText(zh, { field: "guardrail_action", from: "unknown", to: "block" })).toBe("处理方式：未知 → 拒绝请求")
    expect(auditChangeText(zh, { field: "min_score", from: "unknown", to: "0" })).toBe("算作命中的最低分数：未知 → 0")
    expect(auditChangeText(zh, { field: "members_added", to: "bob" })).toBe("加入：bob")
  })

  it("names every model that a group got or lost, however long the list", () => {
    const names = Array.from({ length: 200 }, (_, i) => `model-${i}`).join(", ")
    const event = { actor: "admin", action: "group.models.update", target_kind: "group", target_id: "design", created_at: "2026-12-24T08:00:00Z",
      changes: [{ field: "models_added", to: names }, { field: "models_removed", to: "old" }] }
    expect(auditLines(en, event)).toEqual([`Models added: ${names}`, "Models removed: old"])
    expect(auditAction(zh, event)).toBe("修改分组的可用模型")
    expect(auditTarget(event)).toBe("design")
  })

  it("formats exchange_rates diffs as 1 USD = X and shows only changed currencies", () => {
    expect(auditChangeText(zh, {
      field: "exchange_rates",
      from: "CNY 0.1388888888888889",
      to: "CNY 0.1388888888888889, EUR 1.0869565217391304",
    })).toBe("汇率：新增 EUR（1 USD = 0.92 EUR）")
    expect(auditChangeText(zh, {
      field: "exchange_rates",
      from: "CNY 0.1388888888888889",
      to: "CNY 0.125",
    })).toBe("汇率：CNY（1 USD = 7.2 → 8）")
    expect(auditChangeText(en, {
      field: "exchange_rates",
      from: "CNY 0.1388888888888889, EUR 1.0869565217391304",
      to: "CNY 0.1388888888888889",
    })).toBe("Exchange rates: Removed EUR")
  })

  it("labels oidc_session as web session rather than single sign-on", () => {
    const html = renderToStaticMarkup(createElement(I18nProvider, {
      children: createElement(AuditRecord, {
        event: event({ auth_method: "oidc_session", request_id: "7b55b06566e4c794" }),
        target: "Gateway",
      }),
    }))
    expect(html).toContain("Web session")
    expect(html).not.toContain("Single sign-on")
    expect(html).toContain("7b55b06566e4c794")
  })

  it("explains a failed sync and is plain about rows without field detail", () => {
    expect(auditLines(zh, event({ action: "connection.sync", failure: "provider_rate_limited" }))).toEqual(["失败：供应商限制了请求频率"])
    expect(auditLines(zh, event({ changed_fields: ["name", "enabled"], summary: "updated channel" }))).toEqual(["没有记录到字段变化"])
    expect(auditLines(zh, event({ action: "person.offboard" }))).toEqual(["状态：正常 → 已停用"])
  })

  it("keeps a name it does not know, and keeps generated IDs out of the list", () => {
    expect(auditAction(zh, event({ action: "future.thing" }))).toBe("future.thing")
    expect(auditChangeText(zh, { field: "future_field", from: "a", to: "b" })).toBe("future_field：a → b")
    expect(auditTarget(event({}))).toBe("")
    expect(auditTarget(event({ target_name: "East" }))).toBe("East")
    expect(auditTarget(event({ target_kind: "group", target_id: "eng" }))).toBe("eng")
    expect(auditTarget(event({ target_kind: "person", target_id: "bob", target_person: "Bob Lee" }))).toBe("Bob Lee")
    expect(auditActor(event({ actor_name: "Alice Admin" }))).toBe("Alice Admin")
    expect(auditActor(event({}))).toBe("alice")
  })

  it("shows a recorded name as it was recorded, even when it looks like an ID", () => {
    for (const name of ["code-review-bot", "cli-proxy", "key-rotation", "20251224", "managed/east", "deadbeefdeadbeef"]) {
      expect(auditTarget(event({ target_kind: "service_account", target_id: "svc_1", target_name: name }), en), name).toBe(name)
    }
    expect(auditChangeText(en, { field: "base_url", to: "https://ai.example/managed/v1" }, true)).toBe("Address: https://ai.example/managed/v1")
  })

  it("rejects malformed change detail", () => {
    expect(validConfigAudit({ events: [event({ changes: [{ field: "name", to: "x" }], more_changes: 2 })] })).toBe(true)
    expect(validConfigAudit({ events: [event({ changes: [{ to: "x" } as never] })] })).toBe(false)
    expect(validConfigAudit({ events: [event({ changes: [{ field: "name", to: 1 as never }] })] })).toBe(false)
  })
})

describe("issue #507: human names, non-empty changes, and paging", async () => {
  const texts = await import("@/i18n/audit")

  // An update without a recorded field says so. Every other action has a text of its own.
  const withoutText = (dictionary: Record<string, string>) => Object.keys(dictionary)
    .filter((k) => k.startsWith("audit.action."))
    .map((k) => k.slice("audit.action.".length))
    .filter((action) => !dictionary[`audit.summary.${action}`]?.trim())

  it("has a change text in both languages for every audited action", () => {
    expect(Object.keys(texts.en).filter((k) => k.startsWith("audit.action.")).length).toBeGreaterThan(40)
    expect(withoutText(texts.en)).toEqual([])
    expect(withoutText(texts.zhCN)).toEqual([])
    expect(withoutText({ ...texts.en, "audit.action.future.thing": "Did a future thing" })).toEqual(["future.thing"])
    expect(auditLines(en, event({ action: "connect_code.issue" }))).toEqual(["Issued setup code"])
    expect(auditLines(en, event({ action: "future.thing" }))).toEqual(["No field change was recorded"])
  })

  it("strips model:managed/ and hides raw numeric or UUID IDs in the list row", () => {
    expect(cleanAuditLabel("model:managed/gpt-5")).toBe("gpt-5")
    expect(looksLikeInternalId("431")).toBe(true)
    expect(looksLikeInternalId("550e8400-e29b-41d4-a716-446655440000")).toBe(true)
    expect(looksLikeInternalId("Alice")).toBe(false)

    expect(auditTarget(event({ target_kind: "grant", target_id: "431/model:managed/gpt-5", target_person: "Member A" }), en)).toBe("Member A · gpt-5")
    expect(auditTarget(event({ target_kind: "grant", target_id: "999/model:managed/gpt-5" }), en)).toBe("name not recorded · gpt-5")
    expect(auditTarget(event({ target_kind: "grant", target_id: "999/model:managed/gpt-5" }), zh)).toBe("未记录名称 · gpt-5")
    expect(auditTarget(event({ target_kind: "person", target_id: "999" }), en)).toBe("name not recorded")
    expect(auditTarget(event({ target_kind: "grant", target_name: "Alice · model:managed/claude-4" }), en)).toBe("Alice · claude-4")
  })

  it("formats key, member status, and grant changes clearly without leaking secrets", () => {
    expect(auditChangeText(en, { field: "key_created", to: "laptop (tla_1a2b…)" })).toBe("Key created: laptop (tla_1a2b…)")
    expect(auditChangeText(zh, { field: "key_revoked", to: "laptop (tla_1a2b…)" })).toBe("已撤销密钥：laptop (tla_1a2b…)")
    expect(auditChangeText(en, { field: "status", from: "active", to: "suspended" })).toBe("Status: active → suspended")
    expect(auditChangeText(zh, { field: "status", from: "suspended", to: "active" })).toBe("状态：已停用 → 正常")
    expect(auditChangeText(en, { field: "keys_revoked", to: "2" })).toBe("Keys revoked: 2")
    expect(auditChangeText(en, { field: "grant_revoked", to: "model:managed/gpt-5" })).toBe("Access revoked: gpt-5")
    // Defensive secret redaction
    const leaked = "tla_12345678abcdefghijklmnop"
    const rendered = auditChangeText(en, { field: "key_created", to: leaked })
    expect(rendered).not.toContain("abcdefghijklmnop")
    expect(rendered).toContain("tla_12345678…")
  })

  it("builds gateway-backed pagination and period filter query URLs", () => {
    const today = "2026-12-25"
    expect(buildConfigAuditPath({ page: 2, search: "bob-laptop", action: "grant.revoke", targetKind: "grant", period: "7d" }, today, "UTC"))
      .toBe("/admin/api/audit?kind=config&limit=50&offset=100&q=bob-laptop&label=grant.revoke&target_kind=grant&from=2026-12-19T00%3A00%3A00.000Z")
    expect(buildConfigAuditPath({ page: 0, period: "all" }, today, "UTC"))
      .toBe("/admin/api/audit?kind=config&limit=50&offset=0")
  })

  it("starts a period at midnight of the selected zone", () => {
    const from = (period: "today" | "7d" | "30d", zone: string) =>
      new URL(buildConfigAuditPath({ period }, "2026-12-25", zone), "http://x").searchParams.get("from")
    expect(from("today", "UTC")).toBe("2026-12-25T00:00:00.000Z")
    expect(from("today", "Asia/Shanghai")).toBe("2026-12-24T16:00:00.000Z")
    expect(from("7d", "Asia/Shanghai")).toBe("2026-12-18T16:00:00.000Z")
    expect(from("30d", "America/New_York")).toBe("2026-11-26T05:00:00.000Z")
  })

  it("sends the codes of the labels that contain the search, in either language", () => {
    expect(searchedLabels("撤销使用权限")).toEqual(["action.grant.revoke"])
    expect(searchedLabels("REVOKED ACCESS")).toEqual(["action.grant.revoke"])
    expect(searchedLabels("每月上限")).toEqual(["field.limit_monthly"])
    expect(searchedLabels("启用线路")).toContain("action.channel.enable")
    expect(searchedLabels("停用")).toEqual(expect.arrayContaining(["action.channel.disable", "disabled", "status.suspended"]))
    // Words of a value: the page writes them in place of a rank, a mode or a code.
    for (const [change, text, key] of [
      [{ field: "route_rank", from: "2", to: "1" }, "设为主用线路", "route.primary"],
      [{ field: "route_rank", to: "3" }, "备用线路", "route.backup"],
      [{ field: "priority", from: "9", to: "10" }, "主用", "route.primary"],
      [{ field: "billing_mode", from: "paygo", to: "free_pool" }, "赠金池", "billing.free_pool"],
      [{ field: "limit_monthly", to: "unlimited" }, "不限额", "unlimited"],
      [{ field: "guardrail_action", from: "unknown", to: "block" }, "未知", "unknown"],
      [{ field: "guardrail_action", from: "unknown", to: "block" }, "拒绝请求", "guardrail.block"],
      [{ field: "guardrail_kind", subject: "PRIVATE_KEY", from: "true", to: "false" }, zh("guardrail.rule.PRIVATE_KEY"), "rule.PRIVATE_KEY"],
      [{ field: "secret", replaced: true }, "已更换", "replaced"],
      [{ field: "browser_session", from: "unknown" }, "未知设备", "device.unknown"],
    ] as const) {
      expect(auditChangeText(zh, change)).toContain(text)
      expect(searchedLabels(text)).toContain(key)
    }
    expect(searchedLabels("PRIMARY")).toContain("route.primary")
    expect(searchedLabels("Alice Admin")).toEqual([])
    expect(searchedLabels("  ")).toEqual([])
    const path = new URL(buildConfigAuditPath({ search: " 撤销使用权限 " }, "2026-12-25", "UTC"), "http://x").searchParams
    expect([path.get("q"), path.get("q_labels")]).toEqual(["撤销使用权限", "action.grant.revoke"])
    // A proxy accepts 8 KB for the request line. The longest one has every filter set.
    const action = labelOptions(en, "action", "en").map((o) => o.value).sort((a, b) => b.length - a.length)[0]
    for (const search of "abcdefghijklmnopqrstuvwxyz") {
      const longest = buildConfigAuditPath({ search, action, targetKind: "service_account", period: "30d", page: 999 }, "2026-12-25", "UTC")
      expect(`GET ${longest} HTTP/1.1`.length, search).toBeLessThan(8192)
    }
  })

  it("only omits a matching summary if its own action already matches", () => {
    const labels = (search: string) => new URL(buildConfigAuditPath({ search }, "2026-12-25", "UTC"), "http://x")
      .searchParams.get("q_labels")?.split(" ")
    const both = labels("approved")
    expect(both).toContain("action.access_request.approve")
    expect(both).not.toContain("summary.access_request.approve")
    expect(labels("Approved access request")).toContain("summary.access_request.approve")
  })

  it("offers one option for each text, and the option selects every code with that text", () => {
    for (const [locale, translateTo] of [["en", en], ["zh-CN", zh]] as const) {
      for (const group of ["action", "kind"] as const) {
        const options = labelOptions(translateTo, group, locale)
        expect(new Set(options.map((o) => o.text)).size, `${locale} ${group}`).toBe(options.length)
        const codes = options.flatMap((o) => o.value.split(","))
        expect(codes.sort()).toEqual(Object.keys(texts.en).filter((k) => k.startsWith(`audit.${group}.`)).map((k) => k.slice(`audit.${group}.`.length)).sort())
      }
    }
    expect(labelOptions(zh, "kind", "zh-CN").find((o) => o.text === "成员")?.value).toBe("member,person")
    expect(labelOptions(zh, "kind", "zh-CN").find((o) => o.text === "账号")?.value).toBe("principal")
    expect(labelOptions(en, "kind", "en").find((o) => o.text === "Account")?.value).toBe("principal")
  })

  it("shows unassigned billing group and distinguishes service account, member, and legacy principal targets", () => {
    expect(auditChangeText(en, { field: "primary_billing_group_id", from: "", to: "eng" }))
      .toBe("Primary billing group: No billing group assigned → eng")
    expect(auditChangeText(en, { field: "primary_billing_group_id", from: "eng", to: "" }))
      .toBe("Primary billing group: eng → No billing group assigned")
    expect(auditChangeText(zh, { field: "primary_billing_group_id", from: "", to: "eng" }))
      .toBe("主要计费分组：未指定计费分组 → eng")
    expect(auditChangeText(zh, { field: "primary_billing_group_id", from: "eng", to: "" }))
      .toBe("主要计费分组：eng → 未指定计费分组")
    expect(searchedLabels("No billing group assigned")).toContain("billing_group.unassigned")
    expect(searchedLabels("未指定计费分组")).toContain("billing_group.unassigned")

    const svc = event({ action: "billing_group.update", target_kind: "service_account", target_id: "svc_123456", target_name: "Report Runner" })
    expect(auditKind(en, svc)).toBe("Service account")
    expect(auditKind(zh, svc)).toBe("服务账号")
    expect(auditTarget(svc, en)).toBe("Report Runner")

    const person = event({ action: "billing_group.update", target_kind: "person", target_id: "bob", target_person: "Bob Builder" })
    expect(auditKind(en, person)).toBe("Member")
    expect(auditKind(zh, person)).toBe("成员")

    const legacy = event({ action: "billing_group.update", target_kind: "principal", target_id: "svc_123456", target_person: "Report Runner" })
    expect(auditKind(en, legacy)).toBe("Account")
    expect(auditKind(zh, legacy)).toBe("账号")
  })
})

describe("session identity and single refresh (#317)", () => {
  it("strips managed/ prefixes, renders short session IDs and key context, and shows only one refresh button", () => {
    expect(cleanSessionModel("managed/demo-gpt-5-mini")).toBe("demo-gpt-5-mini")
    expect(shortSessionId("a1b2c3d4" + "0".repeat(56))).toBe("#a1b2c3d4")
    expect(shortSessionId("i-f0e1d2c3" + "0".repeat(56))).toBe("#f0e1d2c3")
    vi.stubGlobal("localStorage", { getItem: () => "zh-CN" })
    vi.spyOn(portal, "usePortal").mockReturnValueOnce({ loading: false, error: null, data: { sessions: [], total: 0 }, reload: vi.fn() })
    const emptyHtml = renderToStaticMarkup(createElement(I18nProvider, { children: createElement(Sessions, { scope: "portal" }) }))
    // The header of the page has the one button; the list adds none.
    expect(emptyHtml.match(/aria-label="刷新"|>刷新</g) ?? []).toHaveLength(0)

    const s1 = { id: "a1b2c3d4" + "0".repeat(56), source: "header" as const, model: "managed/demo-gpt-5-mini",
      client: "claude-code", key_name: "bob-laptop", user: "bob", requests: 4,
      started_at: "2026-12-18T01:00:00Z", last_at: "2026-12-18T01:05:00Z",
      cache_input_fraction: 0.5, cost_microdollars: { USD: 1200 }, pending_cost_rows: 0 }
    const s2 = { ...s1, id: "e9f8d7c6" + "1".repeat(56), client: "cursor", key_name: "bob-workstation" }
    vi.spyOn(portal, "usePortal").mockReturnValueOnce({ loading: false, error: null, data: { sessions: [s1, s2], total: 2 }, reload: vi.fn() })
    const listHtml = renderToStaticMarkup(createElement(I18nProvider, { children: createElement(Sessions, { scope: "portal" }) }))
    expect(listHtml).not.toContain("managed/")
    for (const want of ["demo-gpt-5-mini", "#a1b2c3d4", "#e9f8d7c6", "bob-laptop", "bob-workstation"]) expect(listHtml).toContain(want)
    expect(LiveSessions).toBeDefined()
  })
})

describe("changes empty state and header refresh (#362)", () => {
  it("renders centered empty state without borders and places Refresh inside the page header", () => {
    vi.stubGlobal("localStorage", { getItem: () => "en" })
    vi.spyOn(portal, "usePortal").mockImplementation((path) => ({
      data: path === "/admin/api/people" ? { people: [] } : { events: [] },
      error: null,
      loading: false,
      refreshing: false,
      reload: vi.fn(),
    }))
    const html = renderToStaticMarkup(createElement(I18nProvider, { children: createElement(Changes) }))
    const headerMatch = html.match(/<header[\s\S]*?<\/header>/)
    expect(headerMatch?.[0]).toContain('aria-label="Refresh"')
    expect(html.match(/aria-label="Refresh"/g) ?? []).toHaveLength(1)
    expect(html).toContain('data-testid="changes-empty"')
    expect(html).toContain('data-state="empty"')
    expect(html).toContain("flex-col items-center")
    expect(html).toContain("No administrative changes recorded yet")
    expect(html).toContain("Changes to providers, models, members, limits, guardrails and proxies will appear here.")
    expect(html).not.toMatch(/data-testid="changes-empty"[^>]*border-y/)
  })
})
