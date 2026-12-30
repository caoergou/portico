import { createElement as h, type ReactElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, expect, it, vi } from "vitest"
import { I18nProvider } from "@/i18n"
import { ApprovalRouting, ApprovalScope, Audience, difference, ScopeCounts, validRouting } from "./subscription-review"
import { SubscriptionUsage, UsageSummary, type Usage } from "./subscription-usage"

function render(children: ReactElement, language = "en") {
  vi.stubGlobal("localStorage", { getItem: (name: string) => name === "tollarch-lang" ? language : null })
  return renderToStaticMarkup(h(I18nProvider, { children }))
}
afterEach(() => vi.unstubAllGlobals())

it("shows removed model access even when the same person keeps another model", () => {
  const person = { id: "abc", name: "<Alice>", service: false, models: ["a", "b"] }
  const service = { ...person, service: true, models: ["c"] }
  const removed = difference([person, service], [{ ...person, models: ["a", "d"] }])
  expect(removed).toEqual([{ ...person, models: ["b"] }, service])
  const html = render(h(Audience, { rows: removed, title: "Removed" }))
  expect(html).toContain("&lt;Alice&gt;")
  expect(html).toContain("Service account")
  expect(html).not.toContain("<Alice>")
})

it("separates usable resets from unexpired grants and keeps unknown availability unknown", () => {
  const usage: Usage = { state: "ok", resets: [], reset_count: 3, available_resets: 2 }
  const view = (value: Usage) => render(h(SubscriptionUsage, { usage: value }))
  expect(view(usage)).toContain("Usable resets · 2")
  expect(view(usage)).toContain("Unexpired · 3")
  expect(view({ ...usage, available_resets: null })).toContain("Usable resets · Unknown")
  expect(view({ ...usage, available_resets: 0 })).toContain("Usable resets · 0")
  expect(view({ ...usage, state: "stale" })).not.toContain("Usable resets")
})

it("compares consumption with elapsed time only when both are reported", () => {
  const fixed = { id: "daily", kind: "fixed" as const, unit: "requests" as const, used: 72, total: 100,
    remaining: 28, expired: false, blocked: false, pace_points: 22, per_hour: null }
  const usage: Usage = { state: "ok", resets: [], reset_count: 0, available_resets: 0, windows: [fixed] }
  const view = (value: Usage) => render(h(SubscriptionUsage, { usage: value }))
  expect(view(usage)).toContain('width="72%"')
  const html = view(usage)
  expect(html).toContain('x1="50%"')
  expect(html).not.toContain('width="50%"')
  expect(html).toContain("Even pace 50%")
  expect(html).toContain("22 pp ahead of time elapsed")
  const withWindow = (override: Partial<NonNullable<Usage["windows"]>[number]>) =>
    view({ ...usage, windows: [{ ...fixed, ...override }] })
  expect(withWindow({ pace_points: -8 })).toContain('x1="80%"')
  expect(withWindow({ pace_points: 0 })).toContain('x1="72%"')
  expect(withWindow({ pace_points: 72 })).toContain('x1="0%"')
  expect(withWindow({ pace_points: -28 })).toContain('x1="100%"')
  expect(withWindow({ used: 125, pace_points: 50 })).toContain('x1="75%"')
  expect(withWindow({ used: 125, pace_points: 50 })).toContain("125%")
  for (const value of [withWindow({ kind: "rolling" }), withWindow({ kind: "bonus" }),
    withWindow({ expired: true }), withWindow({ pace_points: null }), withWindow({ total: 0 })]) {
    expect(value).not.toContain("Even pace")
    expect(value).not.toContain("pp ahead")
  }
  const partial = view({ ...usage, windows: [{ ...fixed, kind: "usage", total: null, remaining: null, pace_points: null }] })
  expect(partial).toContain("Limit unknown")
  expect(partial).not.toContain('width="72%"')
  expect(view({ ...usage, state: "stale" })).not.toContain('width="72%"')
})

it("keeps member and service counts distinct and counts each public model once", () => {
  const rows = [
    { id: "a", name: "A", service: false, models: ["small", "large"] },
    { id: "b", name: "B", service: false, models: ["small"] },
    { id: "a", name: "A", service: true, models: ["large", "extra"] },
  ]
  const summary = render(h(ScopeCounts, { rows })).replace(/<[^>]*>/g, "")
  expect(summary).toBe("Members2Services1Models3")
})

it("distinguishes account aliases from the models a recipient will be able to use", () => {
  const eligible = [{ id: "a", name: "Alice", service: false, models: ["m1"] }]
  const preview = { eligible, current: [], excluded: [], can_approve: true, slots: ["team/m2"] }
  const html = render(h(ApprovalScope, { preview }))
  expect(html.slice(0, html.indexOf("Alice"))).not.toContain("team/m2")
  expect(html).toContain("Fixed names configured on this account")
  expect(html).toContain("team/m2")
  expect(html).toContain("Other access and limits still apply.")
  expect(render(h(ApprovalScope, { preview }), "zh-CN")).toContain("此账号配置的固定名称")
})

it("surfaces changes hidden by matching model names and identifies partial service coverage", () => {
  const job = { id: "nightly", name: "Daily", owner: "admin", service: true, models: ["small"] }
  const preview = { eligible: [job], current: [job], slots: ["team/fast"], models: ["small", "large"],
    changed_slots: ["team/fast"], changed_targets: ["small"], can_approve: true, excluded: [] }
  const html = render(h(ApprovalScope, { preview }))
  expect(html).toContain("Owner · admin")
  expect(html).toContain("New or changed fixed names")
  expect(html).toContain("New or changed model targets")
  expect(html).toContain("Models outside this approval")
  expect(html).toContain("large")
  expect(html).not.toContain("Gaining access")
})

it("shows both a comfortable short window and a nearly spent week without adding them", async () => {
  const { UsageSummary } = await import("./subscription-usage")
  const short = { id: "short", kind: "fixed" as const, unit: "percent" as const, used: 20, total: 100, remaining: 80,
    expired: false, blocked: false, per_hour: null, pace_points: null }
  const usage: Usage = { state: "ok", resets: null, reset_count: null, windows: [short, { ...short, id: "weekly", used: 99, remaining: 1 }] }
  const text = render(h(UsageSummary, { usage })).replace(/<[^>]+>/g, "")
  expect(text).toContain("short")
  expect(text).toContain("80%")
  expect(text).toContain("1%")
  expect(text).not.toContain("81%")
})

it("keeps resets, expiries, input tokens and images apart without inventing an even-use marker", async () => {
  const { UsageSummary } = await import("./subscription-usage")
  const counter = { id: "daily", kind: "resetting" as const, unit: "input-tokens" as const,
    used: 30, total: 100, remaining: 70, expired: false, blocked: false,
    end: "2026-12-29T00:00:00Z", pace_points: null, per_hour: null }
  const usage: Usage = { state: "ok", resets: null, reset_count: null, windows: [
    counter, { ...counter, id: "weekly" }, { ...counter, id: "daily-images", unit: "images" },
  ] }
  const credits: Usage = { ...usage, windows: [{ ...counter, kind: "expiring", id: "subscription", unit: "credits" }] }
  for (const Component of [UsageSummary, SubscriptionUsage]) {
    const show = (value: Usage) => render(h(Component, { usage: value }), "zh-CN").replace(/<[^>]+>/g, "")
    const counters = show(usage)
    expect(counters).toContain("输入 Token")
    expect(counters).toContain("图片")
    expect(counters).toContain("每周")
    expect(counters).toContain("重置")
    expect(counters).not.toContain("到期")
    expect(counters).not.toContain("匀速")
    expect(counters).not.toContain("daily-images")
    expect(show(credits)).toContain("到期")
    expect(show(credits)).not.toContain("重置 2026")
    expect(show(credits)).not.toContain("赠送")
  }
})

it("keeps a positive balance smaller than display precision distinct from zero", async () => {
  const { UsageSummary } = await import("./subscription-usage")
  for (const remaining of [0.0004, 500 - 499.9995, 500 - 499.999, 0.001, 0]) {
    const usage: Usage = { state: "ok", resets: null, reset_count: null, windows: [
      { kind: "expiring", unit: "credits", id: "credit", used: 500 - remaining, total: 500, remaining,
        expired: false, blocked: remaining === 0, pace_points: null, per_hour: null },
    ] }
    for (const Component of [UsageSummary, SubscriptionUsage]) {
      const html = render(h(Component, { usage }))
      if (remaining > 0 && remaining <= 0.0005) expect(html).toContain("&lt;0.001")
      else expect(html).not.toContain("&lt;0.001")
    }
  }
})

it("keeps a usage-only report on the supplier day without inventing quota, reset or overage", () => {
  const usage: Usage = { state: "ok", origin: "import", resets: null, reset_count: null, observed_at: "2026-12-01T00:00:00Z",
    windows: [{ id: "daily", kind: "usage", unit: "credits", used: 14, total: null, remaining: null,
      expired: false, blocked: false, per_hour: null, pace_points: null, start: "2026-11-30T00:00:00Z", end: "2026-12-01T00:00:00Z" }] }
  const html = render(h(SubscriptionUsage, { usage }))
  expect(html).toContain("Imported report")
  expect(html).toContain("2026-11-30")
  expect(html).toContain("14 credits")
  expect(html).not.toMatch(/Unknown|2026-12-01|Remaining|Resets|Overage/)
})

it("shows the weekly constraint, a short-only grant and the actual billing interval", () => {
  const limit = { blocked: true, unknown: false, primary: "weekly", recheck: "2026-12-07T00:00:00Z", covering_resets: 0 }
  const counter = { kind: "fixed" as const, unit: "credits" as const, used: 20, total: 100, remaining: 80,
    expired: false, blocked: false, pace_points: 0, per_hour: null }
  const usage: Usage = { state: "ok", limit, origin: "provider_api", debit_order: ["included", "bonus", "stop"],
    resets: [{ id: "gift", count: 1, available: true, automatic: true, restarts_period: false, covers: ["short"] }],
    reset_count: 1, available_resets: 1,
    windows: [{ ...counter, id: "short" }, { ...counter, id: "weekly", blocked: true, used: 100, remaining: 0,
      start: "2026-11-30T00:00:00Z", end: limit.recheck, timezone: "Asia/Shanghai", schedule: "calendar" }] }
  const models = [{ model: "studio", enabled: 18, available: 0, total: 20, limit }]
  const html = render(h(SubscriptionUsage, { usage, models, subscriptions: ["sub_12abc3456789"] }))
  expect(html).toContain("Available 0 / 20")
  expect(html).toContain("18 enabled")
  expect(html).toContain("Week · Limit reached")
  expect(html).toContain("Check again")
  expect(html).toContain("Resets do not cover all limits")
  expect(html).toContain("Automatic use On")
  expect(html).toContain("Restarts period Off")
  expect(html).toContain("Plan → Bonus → Stop")
  expect(html).toContain("Calendar · Asia/Shanghai")
  expect(html).toContain("subscription=sub_12abc3456789&amp;from=2026-11-30")
  expect(html).toContain("&amp;to=2026-12-07")
  const text = render(h(SubscriptionUsage, { usage, models }), "zh-CN")
  expect(text).toContain("可用 0 / 20")
  expect(text).toContain("已启用 18 个")
  expect(text).toContain("重置无法解除全部限制")
  expect(text).toContain("1 次仅适用于「short」")
  expect(html).toContain("1 usable for short only")
  const rolling: Usage = { ...usage, debit_order: ["included", "stop"],
    windows: [{ ...counter, id: "interval", kind: "rolling", rolling_seconds: 18000 }, ...usage.windows!.slice(1)],
    resets: [{ ...usage.resets![0], covers: ["interval"] }] }
  const phone = render(h(SubscriptionUsage, { usage: rolling, models }), "zh-CN")
  expect(phone).toContain("「滚动 5 小时」可重置 1 次，无法恢复本周额度")
  expect(phone).toContain("额度用尽后停止调用")
  expect(render(h(UsageSummary, { usage: rolling, models }))).toContain("18 enabled")
})

it("does not invent a report origin or reuse a window ID from a different source", () => {
  const usage: Usage = { state: "ok", resets: null, reset_count: null,
    windows: [{ id: "short", kind: "fixed", unit: "requests", used: 5, total: 10, remaining: 5,
      expired: false, blocked: false, per_hour: null, pace_points: null }] }
  const limit = { primary: "short", blocked: true, unknown: false, binding_source: "week-west" }
  const models = [{ model: "studio", enabled: 2, available: 0, total: 2, limit }]
  const detail = render(h(SubscriptionUsage, { usage, models }))
  expect(detail).toContain("Source unknown")
  expect(detail).not.toContain("Imported report")
  for (const html of [detail, render(h(UsageSummary, { usage, models }))]) {
    expect(html).toContain("week-west · Limit reached")
    expect(html).not.toContain("short · Limit reached")
  }
  const unknown = [{ ...models[0], available: null, limit: { blocked: false, unknown: true } }]
  expect(render(h(UsageSummary, { usage, models: unknown }), "zh-CN")).toContain("可用数未知")
})

it("separates a second available account from a second allowance in the review", () => {
  const change = { model: "studio", before: 1, after: 2, limits_before: 1, limits_after: 1 }
  expect(validRouting({ models: ["studio"], routing: [change] })).toBe(true)
  expect(validRouting({ models: ["other"], routing: [change] })).toBe(false)
  expect(validRouting({ models: ["studio"], routing: [{ ...change, after: -1 }] })).toBe(false)
  const html = render(h(ApprovalRouting, { rows: [change] }))
  expect(html).toContain("Available accounts · 1 → 2")
  expect(html).toContain("Distinct allowances · 1 → 1")
  const paused = render(h(ApprovalRouting, { rows: [{ model: "studio", before: 0, after: 0, paused: true }] }), "zh-CN")
  expect(paused).toContain("独立额度数量未知")
  expect(paused).toContain("批准后仍保持暂停")
})
