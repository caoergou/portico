import { createElement, type ReactElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, describe, expect, it, vi } from "vitest"

import { BillingGroupField } from "@/components/billing-group-field"
import { TooltipProvider } from "@/components/ui/tooltip"
import { I18nProvider } from "@/i18n"
import * as portal from "@/lib/portal"
import { PortalError } from "@/lib/portal"
import { TimeZoneProvider } from "@/lib/time-zone"
import { BillingView } from "./billing"
import {
  billingQueryPath,
  formatExactMicros,
  formatFxRate,
  isAssignableBillingGroup,
  validBillingReport,
  type BillingEntry,
  type BillingReport,
} from "./billing-data"

afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

const defaultBounds = { from: "2026-12-01T00:00:00.000Z", to: "2027-01-01T00:00:00.000Z" }
const FULL_RUN_HASH = "a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90"

const row = (
  request_id: string,
  billing_group_id: string,
  state: string,
  extra: Partial<BillingEntry> = {},
): BillingEntry => ({
  request_id,
  billing_group_id,
  user_id: "bob",
  principal_kind: "human",
  state,
  started_at: "2026-12-10T10:00:00Z",
  admin_test: false,
  quota_exempt: false,
  ...extra,
})

const sampleReport: BillingReport = {
  totals: {
    settled_micros: { USD: 90_000_000, EUR: 3_250_000 },
    requests: { settled: 3, zero: 2, not_billed: 1, unpriced: 1, pending: 1, running: 1 },
  },
  by_group: {
    // Deliberately give zebra/eng larger spend than design to prove alphabetical order, not spend sum.
    eng: { settled_micros: { USD: 84_200_000 }, requests: { settled: 1 } },
    design: { settled_micros: { USD: 4_800_000 }, requests: { settled: 1, zero: 1 } },
    "": {
      settled_micros: { USD: 1_000_000, EUR: 3_250_000 },
      requests: { settled: 1, zero: 1, not_billed: 1, unpriced: 1, pending: 1, running: 1 },
    },
  },
  requests: [
    row("req-eng-1", "eng", "settled", {
      run_id: FULL_RUN_HASH, user_id: "svc_runner", principal_kind: "service",
      cost_micros: 84_200_000, currency: "USD", native_cost_micros: 673_600_000, native_currency: "CNY", fx_rate_bps: 1250,
    }),
    row("req-design-1", "design", "settled", {
      run_id: FULL_RUN_HASH, user_id: "svc_runner", principal_kind: "service", started_at: "2026-12-10T10:05:00Z",
      cost_micros: 4_800_000, currency: "USD", native_cost_micros: 4_800_000, native_currency: "USD", fx_rate_bps: 10000,
    }),
    row("req-unalloc-eur", "", "settled", {
      started_at: "2026-12-10T10:06:00Z", quota_exempt: true,
      cost_micros: 3_250_000, currency: "EUR", native_cost_micros: 3_250_000, native_currency: "EUR", fx_rate_bps: 10000,
    }),
    row("req-zero", "design", "zero", {
      started_at: "2026-12-10T10:07:00Z", quota_exempt: true,
      cost_micros: 0, currency: "USD", native_cost_micros: 0, native_currency: "USD", fx_rate_bps: 10000,
    }),
    row("req-not-billed", "", "not_billed", {
      started_at: "2026-12-10T10:08:00Z",
      cost_micros: 0, currency: "USD", native_cost_micros: 0, native_currency: "USD", fx_rate_bps: 10000,
    }),
    row("req-unpriced", "", "unpriced", { user_id: "alice", started_at: "2026-12-10T10:09:00Z", admin_test: true }),
    row("req-pending", "", "pending", { started_at: "2026-12-10T10:10:00Z" }),
    row("req-running", "", "running", { started_at: "2026-12-10T10:11:00Z" }),
  ],
  count: 9,
}

const sampleEntitlements = {
  groups: [
    { name: "eng", admin: false, members: ["bob"], allow: [] },
    { name: "design", admin: false, members: ["alice"], allow: [] },
    { name: "team-*", admin: false, members: [], allow: [] },
  ],
  grants: [],
}

function renderWith(locale: "en" | "zh-CN", el: ReactElement) {
  vi.stubGlobal("localStorage", { getItem: () => locale })
  return renderToStaticMarkup(
    createElement(
      I18nProvider,
      null,
      createElement(
        TimeZoneProvider,
        { local: "UTC", children: createElement(TooltipProvider, { delayDuration: 0, children: el }) },
      ),
    ),
  )
}

function mockPortal(answers: Record<string, { data?: unknown; loading?: boolean; error?: unknown }>) {
  const seen: string[] = []
  vi.spyOn(portal, "usePortal").mockImplementation((path) => {
    if (path) seen.push(path)
    const match = Object.entries(answers).find(([prefix]) => path?.startsWith(prefix))?.[1]
    return {
      data: match?.data as never,
      loading: match?.loading ?? false,
      refreshing: false,
      error: (match?.error as Error | null) ?? null,
      reload: () => {},
    }
  })
  return seen
}

const renderBilling = (
  locale: "en" | "zh-CN",
  query = new URLSearchParams({ view: "billing" }),
  services: { id: string; name: string }[] = [{ id: "svc_runner", name: "Runner" }],
) =>
  renderWith(
    locale,
    createElement(BillingView, {
      query,
      page: 0,
      names: new Map([["bob", "Bob Builder"], ["alice", "Alice Admin"]]),
      services,
      defaultBounds,
      refresh: 0,
      write: () => {},
      open: () => {},
    }),
  )

describe("billing reconciliation view", () => {
  it("renders totals per group alphabetically with Unallocated last, neutral No charge and amber Not in this total with row state words", () => {
    mockPortal({
      "/admin/api/usage/billing": { data: sampleReport },
      "/admin/api/entitlements": { data: sampleEntitlements },
    })
    const copy = {
      en: {
        unallocated: "Unallocated",
        noCharge: "No charge: 1 not billed · 2 known zero",
        notInTotal: "Not in this total: 1 unpriced · 1 not settled yet · 1 in progress",
        unallocBreakdown: "1 not billed · 1 known zero · 1 unpriced · 1 not settled yet · 1 in progress",
        test: "Administrator test",
        exempt: "Quota exempt",
        notBilled: "Not billed",
        unpriced: "Unpriced",
        groupLabels: ["Settled (billing currency)", "Requests", "No charge, or not fully settled"],
        requestLabels: ["Billing group", "Task", "Billing state", "Settled amount"],
      },
      "zh-CN": {
        unallocated: "未分配",
        noCharge: "无费用：1 笔未计费 · 2 笔已知零费用",
        notInTotal: "未计入合计：1 笔未计价 · 1 笔待确认 · 1 笔进行中",
        unallocBreakdown: "1 笔未计费 · 1 笔已知零费用 · 1 笔未计价 · 1 笔待确认 · 1 笔进行中",
        test: "管理员测试",
        exempt: "豁免额度",
        notBilled: "未计费",
        unpriced: "未计价",
        groupLabels: ["已结算（计费币种）", "请求数", "无费用或未完整结算"],
        requestLabels: ["计费分组", "任务", "计费状态", "已结算金额"],
      },
    } as const
    for (const locale of ["en", "zh-CN"] as const) {
      const want = copy[locale]
      const html = renderBilling(locale)
      expect(html).toContain("90.000000 USD")
      expect(html).toContain("3.250000 EUR")
      expect(html).not.toContain("93.25")
      expect(html).not.toContain("Refused")
      expect(html).not.toContain("已拒绝")
      expect(html).not.toContain("cost unknown")
      expect(html).not.toContain("费用未知")
      expect(html.replace(/<\/?button\b[^>]*>/g, "")).toMatch(new RegExp(`<p class="[^"]*text-muted-foreground[^"]*" data-testid="billing-no-charge">${want.noCharge}</p>`))
      expect(html.replace(/<\/?button\b[^>]*>/g, "")).toMatch(new RegExp(`<p class="[^"]*text-warning[^"]*" data-testid="billing-not-in-total">${want.notInTotal}</p>`))
      for (const state of ["not_billed", "zero", "unpriced", "pending", "running"]) {
        expect(html).toContain(`data-billing-state="${state}" aria-pressed="false"`)
      }
      expect(html).toContain("673.600000 CNY")
      expect(html).toContain("0.1250")
      expect(html).toContain(want.test)
      expect(html).toContain(want.exempt)

      // Alphabetical order: design before eng, Unallocated last.
      const groupTable = html.slice(html.indexOf('data-testid="billing-groups-table"'), html.indexOf('data-testid="billing-requests-section"'))
      expect(groupTable.indexOf('data-billing-group="design"')).toBeLessThan(groupTable.indexOf('data-billing-group="eng"'))
      expect(groupTable.indexOf('data-billing-group="eng"')).toBeLessThan(groupTable.indexOf('data-billing-group="__unallocated__"'))
      expect(groupTable).toContain(want.unallocBreakdown.split(" · ").map((p) => `<span class="whitespace-nowrap">${p}</span>`).join(" · "))
      // The container of a table scrolls sideways and cuts what is outside, such as a focus ring at the edge.
      expect(html.split('class="@container *:overflow-visible"><div data-slot="table-container"').length - 1).toBe(2)
      // Group filter rows do not use data-row-main; request rows do.
      expect(groupTable).not.toContain("data-row-main")
      // On a phone the headings are out of sight, so every value has its label in the row.
      const part = (from: string, to: string) => html.slice(html.indexOf(from), html.indexOf(to))
      const designRow = part('data-billing-group="design"', 'data-billing-group="eng"')
      for (const label of want.groupLabels) expect(designRow).toContain(`>${label}</span>`)
      const taskRow = part('data-billing-request="req-eng-1"', 'data-billing-request="req-design-1"')
      for (const label of want.requestLabels) expect(taskRow).toContain(`>${label}</span>`)

      // Request without settled amount mentions its state once (amount cell shows —).
      const unpricedRow = html.slice(html.indexOf('data-billing-request="req-unpriced"'), html.indexOf('data-billing-request="req-pending"'))
      expect(unpricedRow.split(want.unpriced).length - 1).toBe(1)
      expect(unpricedRow).toContain("—")

      const notBilledRow = part('data-billing-request="req-not-billed"', 'data-billing-request="req-unpriced"')
      expect(notBilledRow.split(want.notBilled).length - 1).toBe(1)
      expect(notBilledRow).toContain("0.000000 USD")

      // Without a chosen task there is no control for one.
      expect(html).not.toContain('data-filter="run_id"')
    }
  })

  it("shows only the neutral No charge line and no amber line when a period has only refusals and known zeros", () => {
    const refusalsOnly: BillingReport = {
      totals: { settled_micros: {}, requests: { not_billed: 5, zero: 1 } },
      by_group: { "": { settled_micros: {}, requests: { not_billed: 5, zero: 1 } } },
      requests: [
        row("req-refused-1", "", "not_billed", { cost_micros: 0, currency: "USD", native_cost_micros: 0, native_currency: "USD", fx_rate_bps: 10000 }),
      ],
      count: 6,
    }
    mockPortal({
      "/admin/api/usage/billing": { data: refusalsOnly },
      "/admin/api/entitlements": { data: sampleEntitlements },
    })
    const copy = {
      en: "No charge: 5 not billed · 1 known zero",
      "zh-CN": "无费用：5 笔未计费 · 1 笔已知零费用",
    } as const
    for (const locale of ["en", "zh-CN"] as const) {
      const html = renderBilling(locale)
      expect(html.replace(/<\/?button\b[^>]*>/g, "")).toMatch(new RegExp(`<p class="[^"]*text-muted-foreground[^"]*" data-testid="billing-no-charge">${copy[locale]}</p>`))
      expect(html).not.toContain('data-testid="billing-not-in-total"')
      expect(html).not.toContain("text-warning")
    }
  })

  it("omits both No charge and Not in this total lines when all requests are settled, and renders a removable task chip with full hash in title", () => {
    const settledOnly: BillingReport = {
      totals: { settled_micros: { USD: 5_000_000 }, requests: { settled: 1 } },
      by_group: { eng: { settled_micros: { USD: 5_000_000 }, requests: { settled: 1 } } },
      requests: [row("req-1", "eng", "settled", { run_id: FULL_RUN_HASH, cost_micros: 5_000_000, currency: "USD" })],
      count: 1,
    }
    mockPortal({
      "/admin/api/usage/billing": { data: settledOnly },
      "/admin/api/entitlements": { data: sampleEntitlements },
    })
    const html = renderBilling("en", new URLSearchParams({ view: "billing", run_id: FULL_RUN_HASH }))
    expect(html).not.toContain('data-testid="billing-no-charge"')
    expect(html).not.toContain('data-testid="billing-not-in-total"')
    expect(html).toContain(`data-filter="run_id"`)
    expect(html).toMatch(new RegExp(`data-filter="run_id"[^>]* title="${FULL_RUN_HASH}"`))
    expect(html).toContain(`data-remove="run_id"`)
  })

  it("includes estimated charges in settled totals, with a separate state for filtering", () => {
    const totals = { settled_micros: { USD: 2_500_000 }, requests: { settled: 1, estimated: 1, pending: 1, not_billed: 1 } }
    const report = { totals, by_group: { eng: totals }, count: 4, requests: [
      row("known", "eng", "settled", { currency: "USD", cost_micros: 1_250_000 }),
      row("0123456789abcdef", "eng", "estimated", { currency: "USD", cost_micros: 1_250_000 }),
      row("limit", "eng", "not_billed"), row("lost", "eng", "pending"),
    ] }
    expect(validBillingReport(report)).toBe(true)
    expect(validBillingReport({ ...report, requests: [row("bad", "eng", "estimated")] })).toBe(false)
    mockPortal({ "/admin/api/usage/billing": { data: report }, "/admin/api/entitlements": { data: sampleEntitlements } })
    for (const locale of ["en", "zh-CN"] as const) {
      const label = locale === "en" ? "Estimated" : "估算"
      const count = locale === "en" ? "Includes 1 estimated charge" : "含 1 笔估算费用"
      const html = renderBilling(locale, new URLSearchParams("view=billing&billing_state=estimated"))
      expect(html).toContain('data-billing-state="estimated" aria-pressed="true"')
      expect(html.split('data-billing-request="0123456789abcdef"')[1].split("</tr>")[0]).toContain(`>${label}<`)
      expect(html.split('data-billing-request="known"')[1].split("</tr>")[0]).not.toContain(label)
      expect(html.split('data-testid="billing-stat-settled"')[1]).toContain("2.500000 USD")
      expect(html.split('data-billing-group="eng"')[1].split("</tr>")[0]).toContain(count)
      expect(html.split('data-testid="billing-groups-section"')[0]).toContain(count)
      expect(html.split('data-testid="billing-not-in-total"')[1].split("</p>")[0]).not.toContain(count)
    }
  })

  it("names a request whose search fee is not in its settled amount, in the row, the summary and the group", () => {
    const report = (n: number): BillingReport => ({
      totals: { settled_micros: { USD: 101 * n }, requests: { unpriced_search_fee: n } },
      by_group: { eng: { settled_micros: { USD: 101 * n }, requests: { unpriced_search_fee: n } } },
      requests: [row("req-search", "eng", "unpriced_search_fee", { cost_micros: 101, currency: "USD" })],
      count: n,
    })
    const copy = {
      en: {
        state: "Search fee not included",
        one: "1 request is in this total without its search fee.",
        two: "2 requests are in this total without their search fee.",
        group: "2 search fee not included",
        unknown: "Unknown",
      },
      "zh-CN": {
        state: "未计入搜索费",
        one: "有 1 笔请求只计入了 token 金额，搜索费未计入。",
        two: "有 2 笔请求只计入了 token 金额，搜索费未计入。",
        group: "2 笔未计入搜索费",
        unknown: "未知",
      },
    } as const
    for (const locale of ["en", "zh-CN"] as const) {
      const want = copy[locale]
      mockPortal({
        "/admin/api/usage/billing": { data: report(2) },
        "/admin/api/entitlements": { data: sampleEntitlements },
      })
      const html = renderBilling(locale)
      const requestRow = html.slice(html.indexOf('data-billing-request="req-search"'))
      expect(requestRow).toContain(`<div class="text-warning">${want.state}</div>`)
      expect(requestRow).toContain("0.000101 USD")
      expect(html).not.toContain(want.unknown)
      // The token amount is in the total, so the request is not among those that the total leaves out.
      expect(html).toMatch(new RegExp(`<p class="[^"]*text-warning[^"]*" data-testid="billing-search-fee"><button[^>]*data-billing-state="unpriced_search_fee" aria-pressed="false"[^>]*>${want.two}</button></p>`))
      expect(html).not.toContain('data-testid="billing-not-in-total"')
      const groupRow = html.slice(html.indexOf('data-billing-group="eng"'), html.indexOf('data-testid="billing-requests-section"'))
      expect(groupRow).toContain(`>${want.group}</span>`)

      mockPortal({
        "/admin/api/usage/billing": { data: report(1) },
        "/admin/api/entitlements": { data: sampleEntitlements },
      })
      expect(renderBilling(locale)).toContain(`>${want.one}</button></p>`)

      mockPortal({
        "/admin/api/usage/billing": { data: sampleReport },
        "/admin/api/entitlements": { data: sampleEntitlements },
      })
      expect(renderBilling(locale)).not.toContain('data-testid="billing-search-fee"')
    }
  })

  it("shows a service account without a name by its ID and never as deleted", () => {
    mockPortal({
      "/admin/api/usage/billing": { data: sampleReport },
      "/admin/api/entitlements": { data: sampleEntitlements },
    })
    const text = { en: "Service account · svc_runner", "zh-CN": "服务账号 · svc_runner" } as const
    for (const locale of ["en", "zh-CN"] as const) {
      const html = renderBilling(locale, new URLSearchParams({ view: "billing" }), [])
      expect(html).toContain(text[locale])
      expect(html).not.toMatch(/Deleted|已删除/)
    }
  })

  it("builds the exact same query string for the JSON report and FOCUS CSV", () => {
    const query = new URLSearchParams({
      view: "billing",
      from: "2026-12-01T00:00:00Z",
      to: "2027-01-01T00:00:00Z",
      billing_group_id: "eng",
      run_id: FULL_RUN_HASH,
      tests: "exclude",
    })
    const jsonURL = billingQueryPath(query, { defaultBounds })
    const csvURL = billingQueryPath(query, { defaultBounds, csv: true })
    expect(jsonURL).toBe(
      `/admin/api/usage/billing?from=2026-12-01T00%3A00%3A00Z&to=2027-01-01T00%3A00%3A00Z&billing_group_id=eng&run_id=${FULL_RUN_HASH}&tests=exclude`,
    )
    expect(csvURL).toBe(
      `/admin/api/usage/export.csv?from=2026-12-01T00%3A00%3A00Z&to=2027-01-01T00%3A00%3A00Z&billing_group_id=eng&run_id=${FULL_RUN_HASH}&tests=exclude`,
    )
    expect(jsonURL!.split("?")[1]).toBe(csvURL!.split("?")[1])
    // No control of the page shows a request ID, so one in the address does not narrow the bill.
    query.set("request_id", "req-1")
    expect(billingQueryPath(query, { defaultBounds })).toBe(jsonURL)
  })

  it("renders empty period and failed read states in both languages", () => {
    const emptyReport: BillingReport = { totals: { settled_micros: {}, requests: {} }, by_group: {}, requests: [], count: 0 }
    mockPortal({
      "/admin/api/usage/billing": { data: emptyReport },
      "/admin/api/entitlements": { data: sampleEntitlements },
    })
    const emptyCopy = { en: "No requests in this billing period.", "zh-CN": "该时段内没有请求记录。" } as const
    for (const locale of ["en", "zh-CN"] as const) {
      expect(renderBilling(locale)).toContain(emptyCopy[locale])
    }

    mockPortal({
      "/admin/api/usage/billing": { error: new PortalError(503, "req-bill-fail") },
      "/admin/api/entitlements": { data: sampleEntitlements },
    })
    const retryCopy = { en: "Try again", "zh-CN": "重试" } as const
    for (const locale of ["en", "zh-CN"] as const) {
      const errHTML = renderBilling(locale)
      expect(errHTML).toContain('role="alert"')
      expect(errHTML).toContain("req-bill-fail")
      expect(errHTML).toContain(retryCopy[locale])
    }
  })

  it("validates exact formatting, assignable group IDs, and rejects malformed billing payloads", () => {
    expect(formatExactMicros(90_000_000, "USD")).toBe("90.000000 USD")
    expect(formatExactMicros(20, "USD")).toBe("0.000020 USD")
    expect(formatExactMicros(1_234_567_890, "CNY")).toBe("1,234.567890 CNY")
    expect(formatFxRate(1250)).toBe("0.1250")
    expect(formatFxRate(10000)).toBe("1.0000")
    expect(isAssignableBillingGroup("eng")).toBe(true)
    expect(isAssignableBillingGroup("*")).toBe(false)
    expect(isAssignableBillingGroup("team-*")).toBe(false)
    expect(isAssignableBillingGroup("a?b")).toBe(false)
    expect(isAssignableBillingGroup("[a]")).toBe(false)
    expect(isAssignableBillingGroup(" eng")).toBe(false)

    expect(validBillingReport(sampleReport)).toBe(true)
    expect(validBillingReport({ ...sampleReport, count: -1 })).toBe(false)
    // Lowercase currency rejected.
    expect(validBillingReport({
      ...sampleReport,
      totals: { settled_micros: { usd: 1_000_000 }, requests: { settled: 1 } },
    })).toBe(false)
    // Fractional micro-unit amount rejected.
    expect(validBillingReport({
      ...sampleReport,
      totals: { settled_micros: { USD: 1.5 }, requests: { settled: 1 } },
    })).toBe(false)
    // Missing by_group rejected.
    expect(validBillingReport({
      totals: sampleReport.totals,
      requests: sampleReport.requests,
      count: sampleReport.count,
    } as unknown as BillingReport)).toBe(false)
  })
})

describe("billing group assignment field", () => {
  it("uses the exact help text, filters wildcard groups, and labels a missing saved group in both languages", () => {
    mockPortal({
      "/admin/api/billing-groups/bob": { data: { primary_billing_group_id: "retired-team", revision: "rev-1" } },
    })
    const fieldCopy = {
      en: {
        unallocated: "Unallocated",
        hint: "This caller&#x27;s spending is recorded under this group. It changes no model access and no limit, and applies to later requests only.",
        missing: "retired-team (no longer exists)",
      },
      "zh-CN": {
        unallocated: "未分配",
        hint: "此调用方的花费记到这个分组。不改变可用模型和额度，只对之后的请求生效。",
        missing: "retired-team（已不存在）",
      },
    } as const
    for (const locale of ["en", "zh-CN"] as const) {
      const html = renderWith(
        locale,
        createElement(BillingGroupField, {
          callerId: "bob",
          groups: sampleEntitlements.groups,
          groupName: (id) => (id === "eng" ? "Engineering" : id === "design" ? "Design" : id),
        }),
      )
      expect(html).toContain(fieldCopy[locale].unallocated)
      expect(html).toContain("Engineering")
      expect(html).toContain("Design")
      expect(html).not.toContain("team-*")
      expect(html).toContain(fieldCopy[locale].missing)
      expect(html).toContain(fieldCopy[locale].hint)
    }
  })

  it("does not say that a group no longer exists while the groups are not read", () => {
    mockPortal({
      "/admin/api/billing-groups/bob": { data: { primary_billing_group_id: "design", revision: "rev-1" } },
    })
    const html = renderWith("en", createElement(BillingGroupField, { callerId: "bob", groups: undefined, groupName: () => "Design" }))
    expect(html).toContain("Design")
    expect(html).not.toContain("no longer exists")
    expect(html).toMatch(/<select[^>]*disabled/)
  })
})

it("keeps subscription estimates beside the billed amount on the summary, group and request", () => {
  const totals = { settled_micros: { USD: 398 }, requests: { settled: 1, zero: 1 },
    subscription_zero_requests: 1, subscription_estimate_micros: { USD: 284 } }
  const report = { count: 2, totals, by_group: { eng: totals }, requests: [
    { ...row("plan", "eng", "zero", { cost_micros: 0, currency: "USD" }),
      funding: { mode: "subscription_quota", label: "Studio 17", subscription_id: "sub_12345678" },
      subscription_estimate_micros: { USD: 284 } },
    row("api", "eng", "settled", { cost_micros: 398, currency: "USD" }),
  ] }
  mockPortal({ "/admin/api/usage/billing": { data: report }, "/admin/api/entitlements": { data: sampleEntitlements } })
  for (const locale of ["zh-CN", "en"] as const) {
    const html = renderBilling(locale)
    expect(html).toContain("Studio 17")
    expect(html).toContain(locale === "zh-CN" ? "预估 / 已结算" : "Estimate / settled")
    expect(html.match(/0\.000284 USD/g)).toHaveLength(3)
    expect(html.match(/0\.000398 USD/g)).toHaveLength(3)
    expect(html).toContain(locale === "zh-CN" ? "订阅预估" : "Subscription estimate")
    expect(html).not.toContain(locale === "zh-CN" ? "已知零费用" : "known zero")
    expect(html).not.toContain("0.000682")
  }
  expect(validBillingReport({ ...report, totals: { ...totals, subscription_estimate_micros: { USD: -7 } } })).toBe(false)
})

it("subtracts subscription zero requests from known zero while keeping non-subscription zeros and refusals on No charge", () => {
  const totals = {
    settled_micros: { USD: 398 },
    requests: { settled: 1, zero: 2, not_billed: 1, pending: 1 },
    subscription_zero_requests: 1,
    subscription_estimate_micros: { USD: 284 },
  }
  const report = {
    count: 5,
    totals,
    by_group: { eng: totals },
    requests: [
      { ...row("plan", "eng", "zero", { cost_micros: 0, currency: "USD" }),
        funding: { mode: "subscription_quota", label: "Studio 17", subscription_id: "sub_12345678" },
        subscription_estimate_micros: { USD: 284 } },
      row("free-tier", "eng", "zero", { cost_micros: 0, currency: "USD" }),
      { ...row("sub-429", "eng", "not_billed", { cost_micros: 0, currency: "USD" }),
        funding: { mode: "subscription_quota", label: "Studio 17", subscription_id: "sub_12345678" } },
      row("api", "eng", "settled", { cost_micros: 398, currency: "USD" }),
      row("cut-stream", "eng", "pending"),
    ],
  }
  mockPortal({ "/admin/api/usage/billing": { data: report }, "/admin/api/entitlements": { data: sampleEntitlements } })
  const enHtml = renderBilling("en")
  const enText = enHtml.replace(/<[^>]+>/g, "")
  expect(enText).toContain("No charge: 1 not billed · 1 known zero")
  expect(enText).toContain("Not in this total: 1 not settled yet")
  expect(enHtml).toContain('data-billing-state="not_billed" aria-pressed="false"')
  expect(enHtml).toContain('data-billing-state="zero" aria-pressed="false"')
  expect(enHtml).toContain('data-billing-state="pending" aria-pressed="false"')
  const zhHtml = renderBilling("zh-CN")
  const zhText = zhHtml.replace(/<[^>]+>/g, "")
  expect(zhText).toContain("无费用：1 笔未计费 · 1 笔已知零费用")
  expect(zhText).toContain("未计入合计：1 笔待确认")
})

it("keeps the mobile Chinese breakdown label and each count phrase unsplit (#789)", () => {
  const totals = {
    settled_micros: { CNY: 1_200_000 },
    requests: { settled: 1, not_billed: 2, unpriced: 1, pending: 1 },
  }
  const report = {
    count: 5,
    totals,
    by_group: { eng: totals },
    requests: [row("r1", "eng", "settled", { cost_micros: 1_200_000, currency: "CNY" })],
  }
  mockPortal({ "/admin/api/usage/billing": { data: report }, "/admin/api/entitlements": { data: sampleEntitlements } })
  const zhHtml = renderBilling("zh-CN")
  const groupRow = zhHtml.slice(zhHtml.indexOf('data-billing-group="eng"'), zhHtml.indexOf('data-testid="billing-requests-section"'))
  expect(groupRow).toContain('shrink-0 text-muted-foreground @4xl:hidden">无费用或未完整结算</span>')
  for (const phrase of ["2 笔未计费", "1 笔未计价", "1 笔待确认"]) {
    expect(groupRow).toContain(`<span class="whitespace-nowrap">${phrase}</span>`)
  }
})

it("forwards billing_state identically to report and CSV and marks active summary toggle buttons with aria-pressed and aria-label", () => {
  const query = new URLSearchParams({
    view: "billing",
    from: "2026-12-01T00:00:00Z",
    to: "2027-01-01T00:00:00Z",
    billing_state: "unpriced",
  })
  const jsonURL = billingQueryPath(query, { defaultBounds })
  const csvURL = billingQueryPath(query, { defaultBounds, csv: true })
  expect(jsonURL).toBe("/admin/api/usage/billing?from=2026-12-01T00%3A00%3A00Z&to=2027-01-01T00%3A00%3A00Z&billing_state=unpriced")
  expect(csvURL).toBe("/admin/api/usage/export.csv?from=2026-12-01T00%3A00%3A00Z&to=2027-01-01T00%3A00%3A00Z&billing_state=unpriced")

  mockPortal({
    "/admin/api/usage/billing": { data: sampleReport },
    "/admin/api/entitlements": { data: sampleEntitlements },
  })
  const copy = {
    en: {
      unpriced: "Filter by billing state · 1 unpriced",
      notBilled: "Filter by billing state · 1 not billed",
    },
    "zh-CN": {
      unpriced: "按计费状态筛选请求，1 笔未计价",
      notBilled: "按计费状态筛选请求，1 笔未计费",
    },
  } as const
  for (const locale of ["en", "zh-CN"] as const) {
    const html = renderBilling(locale, query)
    expect(html).toContain(`data-billing-state="unpriced" aria-pressed="true" aria-label="${copy[locale].unpriced}"`)
    expect(html).toContain(`data-billing-state="not_billed" aria-pressed="false" aria-label="${copy[locale].notBilled}"`)
  }
})

it("keeps the selected scope on later pages and exports all matches, including only the displayed known zeros", () => {
  for (const state of ["settled", "estimated", "zero", "not_billed", "unpriced", "unpriced_search_fee", "pending", "running"]) {
    const query = new URLSearchParams({ range: "all", user: "bob", billing_group_id: "eng", tests: "exclude", billing_state: state })
    const report = new URL(billingQueryPath(query, { defaultBounds, page: 2 })!, "https://portal.invalid")
    const csv = new URL(billingQueryPath(query, { defaultBounds, csv: true, page: 2 })!, "https://portal.invalid")
    expect(report.searchParams.get("offset")).toBe("200")
    report.searchParams.delete("offset")
    expect(csv.search).toBe(report.search)
    expect(Object.fromEntries(csv.searchParams)).toEqual({
      ...Object.fromEntries(query), ...(state === "zero" && { subscription_zeros: "exclude" }),
    })
  }
})
