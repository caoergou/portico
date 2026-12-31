import { createElement as h } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, expect, it, vi } from "vitest"
import { I18nProvider } from "@/i18n"
import { recordsPath } from "../overview/overview-data"
import { auditPath, type FundingTotal } from "./data"
import { fundingPath, FundingEvidence, FundingSummary } from "./funding"

const one: FundingTotal = {
  mode: "subscription_quota", label: "Studio", subscription_id: "sub_12345678abcdef",
  calls: 7, quantities: { input_tokens: 12, cache_read_tokens: 15, cache_write_tokens: 3, output_tokens: 5 }, cost: { USD: 0 }, pending_cost_rows: 1,
}

function render(items: FundingTotal[], selected = "", locale = "zh-CN", matched?: number) {
  vi.stubGlobal("localStorage", { getItem: () => locale })
  const children = h(FundingSummary, { items, matched, selected, select: vi.fn() })
  return renderToStaticMarkup(h(I18nProvider, { children }))
}
afterEach(() => vi.unstubAllGlobals())

it("keeps one zero-cost subscription visible and distinguishes identical labels", () => {
  const single = render([one])
  expect(single).not.toContain("stroke-dasharray")
  expect(single).toContain("订阅")
  expect(single).toContain("Studio · 12345678")
  expect(single).toContain("输入 30 · 输出 5")
  expect(single).toContain("1 笔待结算")
  expect(single).toContain("7 次请求")
  const both = render([one, { ...one, calls: 1, subscription_id: "sub_87654321abcdef" }], one.subscription_id, "en")
  expect(both).toContain("Subscription")
  expect(both).toContain("Studio · 87654321")
  expect(both).toContain("1 request")
  expect(both).toContain('aria-pressed="true"')
})

it("names subscription and metered calls even at the same price and keeps unsent calls separate", () => {
  const calls = { calls: 1, cost: { USD: 0 }, pending_cost_rows: 0 }
  const html = render([one, { mode: "paygo", ...calls }, { mode: "unsent", ...calls }, { mode: "mixed", ...calls }])
  expect(html).toContain("订阅")
  expect(html).toContain("按量 API")
  expect(html).not.toContain("未发出")
  expect(html).toContain("77.8%")
  expect(html).toContain("计入 9 笔")
  expect(html).toContain("结算 $0.00")
  expect(html).toContain("多个来源")
  expect(html.split("Studio · 12345678")).toHaveLength(2)
})

it("compares eight sent requests and never bills the reference price", () => {
  const html = render([{ ...one, pending_cost_rows: 0, metered_equivalent: { USD: 1.5 } },
    { ...one, subscription_id: "sub_87654321", calls: 1, pending_cost_rows: 0 }, { mode: "unsent", calls: 2, pending_cost_rows: 0 }])
  expect(html).toContain("87.5%")
  expect(html).toContain("计入 8 笔")
  expect(html).toContain('pathLength="8" stroke-dasharray="7 1" stroke-dashoffset="0"')
  expect(html).toContain('pathLength="8" stroke-dasharray="1 7" stroke-dashoffset="-7"')
  expect(html).toContain("12.5%")
  expect(html).toContain("按量等值 $1.50")
  expect(html).not.toContain("$0.00")
  expect(render([{ mode: "unsent", calls: 2, pending_cost_rows: 0 }])).toBe("")
})

it("names the exclusion when the request count differs and separates the reference from settlement", () => {
  const items = [{ ...one, metered_equivalent: { USD: 1.5 } }, { mode: "paygo", calls: 1, pending_cost_rows: 0, cost: { USD: 0.25 } }]
  const html = render(items, "", "zh-CN", 10)
  expect(html).toContain("不含本地拒绝")
  expect(html).toContain("按量等值 $1.50（仅供参考）")
  expect(html).toContain("结算 $0.25")
  expect(render(items, "", "zh-CN", 8)).not.toContain("不含本地拒绝")
  expect(render(items, "", "en", 10)).toContain("Excludes local refusals")
})

it("groups the tail once and keeps every source available by name", () => {
  const rows = [9, 7, 5, 3, 2, 1].map((calls, i) => ({
    ...one, calls, subscription_id: "sub_" + i, label: "Plan " + i,
  }))
  const html = render(rows, "", "en")
  expect(html.match(/stroke-dasharray=/g)).toHaveLength(5)
  expect(html).toContain('pathLength="27" stroke-dasharray="3 24" stroke-dashoffset="-24"')
  expect(html).toContain("2 other sources")
  expect(html).toContain("Plan 5")
  expect(html).toContain("3.7%")
  expect(render(rows.slice(0, 5))).not.toContain("<details")
})

it("preserves a tiny source and the exact count when the center uses compact notation", () => {
  const html = render([{ ...one, calls: 9999 }, { mode: "paygo", calls: 1, pending_cost_rows: 0 }])
  expect(html).toContain("计入 10,000 笔")
  expect(html).toContain("stroke-dasharray=\"1 9999\"")
  expect(html).toContain("&lt;0.1%")
  expect(html).toContain("&gt;99.9%")
})

it("keeps an empty source selection removable and metered-only usage compact", () => {
  expect(render([], one.subscription_id)).toContain("全部来源")
  expect(render([{ mode: "paygo", calls: 1, pending_cost_rows: 0 }])).toBe("")
})

it("keeps settlement precision readable by touch after filtering to one metered source", () => {
  const html = render([{ mode: "paygo", calls: 1, pending_cost_rows: 0, cost: { USD: 0.000072 } }], "paygo")
  expect(html).toContain("结算 $0.000072")
  expect(html).toContain(">先将每笔费用四舍五入到小数点后六位")
  expect(html).not.toContain("用量与费用")
})

it("carries the overview caller and date range through the request list and CSV", () => {
  const f = { user: "svc/研发", from: "2026-12-01", to: "2026-12-03" }
  const detail = new URL(recordsPath(f), "https://example.invalid")
  detail.searchParams.set("id", "request-id")
  const query = new URL(fundingPath(f.user, one.subscription_id!, detail.search), detail).searchParams
  expect(query.has("id")).toBe(false)
  expect(query.get("from")).toBe(f.from)
  expect(query.get("to")).toBe(f.to)
  expect(query.get("subscription")).toBe(one.subscription_id)
  const session = new URL(fundingPath("bob", one.subscription_id!, "?view=sessions&q=request-123&page=3"), detail)
  expect(Object.fromEntries(session.searchParams)).toEqual({ user: "bob", subscription: one.subscription_id, range: "all" })
  for (const csv of [true, false]) {
    const url = new URL(auditPath(query, csv, 2)!, "https://example.invalid")
    for (const [key, value] of query) expect(url.searchParams.get(key)).toBe(value)
    expect(url.searchParams.has("offset")).toBe(!csv)
  }
})

it("shows the estimate for all filtered subscriptions separately from settled API money", () => {
  vi.stubGlobal("localStorage", { getItem: () => "zh-CN" })
  const items = [
    { ...one, pending_cost_rows: 0, metered_equivalent: { USD: 0.001988 }, subscription_estimate: { USD: 0.001988 } },
    { ...one, calls: 1, subscription_id: "sub_88888888", pending_cost_rows: 0, subscription_estimate: { USD: 0.000284 } },
    { mode: "paygo", calls: 1, pending_cost_rows: 0, cost: { USD: 0.000398 } },
  ]
  const children = h(FundingSummary, { items, matched: 11, subscriptionEstimate: { USD: 0.002272 }, selected: "", select: vi.fn() })
  const html = renderToStaticMarkup(h(I18nProvider, { children }))
  expect(html).toContain("订阅预估 $0.002272")
  expect(html).toContain("预估 $0.001988")
  expect(html).toContain("结算 $0.000398")
  expect(html).not.toContain("结算 $0.002272")
  expect(html).toContain("77.8%")
})

it("keeps unknown dispatch visible even if there are no other sources", () => {
  const html = render([{ mode: "unknown", calls: 2, pending_cost_rows: 0 }], "", "en")
  expect(html).toContain("2 requests")
  expect(html.toLowerCase()).toContain("unknown")
})

it("keeps the public model while leaving the request drawer of a legacy model link", () => {
  const path = fundingPath("bob", "sub_demo", "?id=123&range=all&capability=model:managed/studio")
  expect(Object.fromEntries(new URL(path, "https://example.invalid").searchParams)).toEqual({
    user: "bob", subscription: "sub_demo", model: "studio", range: "all",
  })
})

it("explains routing without claiming cache hits or displaying unknown identifiers", () => {
  vi.stubGlobal("localStorage", { getItem: () => "zh-CN" })
  function evidence(reason?: string) {
    const source = { ...one, approval_revision: 4, route_reason: reason, account_ref: "acct_a" }
    const children = h(FundingEvidence, { source })
    return renderToStaticMarkup(h(I18nProvider, { children }))
  }
  expect(evidence("reused")).toContain("沿用上次账号")
  expect(evidence("reused")).toContain("账号编号")
  expect(evidence("reused")).not.toContain("未记录供应商名")
  expect(evidence("released_missing")).toContain("上次账号不在可选范围")
  expect(evidence("reused")).not.toContain("缓存命中")
  expect(evidence("private-session-id")).not.toContain("private-session-id")
  expect(evidence()).not.toContain("选择原因")
})
