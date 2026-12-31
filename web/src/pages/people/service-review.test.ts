import { createElement as h, type ReactElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, expect, it, vi } from "vitest"

import { I18nProvider, type Locale } from "@/i18n"
import * as portal from "@/lib/portal"
import { TimeZoneProvider } from "@/lib/time-zone"
import InboxPage from "../inbox"
import { Services } from "./access"
import type { MemberLimit, Service, ServiceReview } from "./data"
import { ServiceReviewInfo } from "./service-review"

const perMember: MemberLimit = {
  layer: "group", group: "ops&risk", label: "Operations", period: "daily", currency: "USD",
  limit: 8_000_000, spent: 2_500_000, held: 0, used_percent: 31, state: "ok", unpriced_requests: 0,
}
const review: ServiceReview = {
  month_start: "2026-11-01T00:00:00Z", last_request_at: "2026-11-06T08:15:00Z",
  calls: 6, spent: { USD: 15 }, unknown_costs: 0, limit_state: "ok", billing_group: { id: "cost", name: "Finance" },
  limits: [perMember, { ...perMember, layer: "group_pool", period: "monthly", limit: 100_000_000 }],
}
const report: Service = {
  id: "svc&brief", name: "Daily sales brief", owner: "former", disabled: false, revision: 3,
  groups: ["ops&risk"], needs_owner: true, keys: [], review,
}
const digest: Service = {
  ...report, id: "svc-digest", name: "Weekly inventory digest",
  review: { ...review, limits: [], limit_state: "none", billing_group: undefined },
}

function render(element: ReactElement, locale: Locale = "en") {
  vi.stubGlobal("localStorage", { getItem: () => locale })
  return renderToStaticMarkup(h(I18nProvider, null, h(TimeZoneProvider, { local: "UTC", children: element })))
}

function mockReads(accounts: Service[]) {
  const data: Record<string, unknown> = {
    "/admin/api/service-accounts": { service_accounts: accounts },
    "/admin/api/people": { people: [{ user: "lisa", name: "Lisa", admin: true }] },
    // The overview can still show the previous owner after a decision.
    "/admin/api/overview": { service_accounts_needing_owner: [report, digest] },
  }
  vi.spyOn(portal, "usePortal").mockImplementation((path) => ({
    data: path ? data[path] : undefined, loading: false, error: null, reload: vi.fn(),
  }))
}

afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it("shows two unattended jobs with separate review and handover actions", () => {
  mockReads([report, digest])
  const html = render(h(InboxPage))
  expect(html).toContain("Daily sales brief")
  expect(html).toContain("Weekly inventory digest")
  expect(html).toContain('href="/people?services=svc%26brief&amp;from=%2Finbox"')
  expect(html).toContain('href="/people?services=svc-digest&amp;from=%2Finbox"')
  expect(html).toContain('data-testid="inbox-sa-assign-svc-digest"')
  expect(html).toContain("Select a new owner")
  expect(html).not.toContain("Lisa")
  expect(html).toContain("Requests this month: 6 · $15.00 · Includes recorded tool calls and refusals. Excludes administrator tests.")
  expect(html).toContain("Last request 2026-11-06 08:15 UTC")
  expect(html).toContain("No spending limit applies")
  expect(html).toContain("No billing group assigned")
  expect(html).toContain("Existing keys, access, history and billing group stay with the account")
})

it("says in the row which limit is close, what a limit refused, and that an account cannot call a model", () => {
  const shared: MemberLimit = { ...perMember, layer: "group_pool", period: "monthly", limit: 14_000_000, spent: 13_930_000, used_percent: 99, state: "near" }
  const row = (change: Partial<Service>, limits: MemberLimit[], extra: Partial<ServiceReview> = {}) => {
    const service: Service = { ...report, needs_owner: false, ...change, review: { ...review, limits, limit_state: limits[0]?.state ?? "none", ...extra } }
    vi.spyOn(portal, "usePortal").mockReturnValue({ data: { service_accounts: [service] }, loading: false, refreshing: false, error: null, reload: vi.fn() })
    return render(h(Services, { selfUser: "lisa", people: [] }))
  }
  const html = row({}, [shared], { last_refusal: { request_id: "r1", cause: "limit" } })
  expect(html).toMatch(/<a class="[^"]*z-10[^"]*" href="\/people\?groups&amp;budget=[^"]+&amp;mode=pool">Shared limit of Operations<\/a> · 99% Near limit/)
  expect(html).toMatch(/href="\/traces\?id=r1"[^>]*>Last request refused · Limit reached</)
  const uncertain = row({}, [shared], { last_refusal: { request_id: "r2", cause: "unknown" } })
  expect(uncertain).toContain('href="/traces?id=r2"')
  expect(uncertain).toContain("Last request · unclear if a limit refused it")
  expect(uncertain).not.toContain("Last request refused · Limit reached")
  expect(html).not.toContain("In no group")
  expect(row({}, [{ ...perMember, state: "reached", used_percent: 100 }])).toMatch(/> ?100% Limit reached/)
  const plain = row({}, [perMember])
  expect(plain).not.toMatch(/Near limit|Limit reached|Refused|Limit blocked last request|Last request refused/)
  expect(plain).toContain("Billing group: Finance · It only says where the cost is reported.")
  expect(row({ groups: [] }, [])).toContain("In no group, so no models")
  expect(row({ groups: [], disabled: true }, [])).not.toContain("In no group, so no models")
})

it("marks unknown owner eligibility without hiding the other job or its stop control", () => {
  mockReads([{ ...report, owner_unknown: true }, digest])
  expect(render(h(InboxPage))).toContain("Could not verify the owner&#x27;s access")
  const html = render(h(Services, {}))
  expect(html).toContain("Could not verify the owner&#x27;s access")
  expect(html).toContain('data-testid="sa-toggle-state-svc-digest"')
  expect(html).toContain("Needs a new owner")
})

it("keeps a newer overview warning actionable for the same owner", () => {
  mockReads([{ ...report, needs_owner: undefined }, digest])
  const html = render(h(InboxPage))
  expect(html).toContain("Daily sales brief")
  const button = html.match(/<button[^>]*data-testid="inbox-sa-assign-svc&amp;brief"[^>]*>/)?.[0]
  expect(button).toBeDefined()
  expect(button).toContain("disabled=")
  const picker = html.match(/<button[^>]*data-testid="inbox-sa-owner-svc&amp;brief"[^>]*>/)?.[0]
  expect(picker).toBeDefined()
  expect(picker).not.toContain("disabled=")
})

it("keeps the second warning until disabled and restores it if re-enabled without an owner", () => {
  const moved = { ...report, owner: "lisa", needs_owner: false }
  const accounts = [moved, digest]
  mockReads(accounts)
  expect(render(h(InboxPage))).not.toContain("Daily sales brief")
  expect(render(h(InboxPage))).toContain("Weekly inventory digest")
  accounts[1] = { ...digest, disabled: true, needs_owner: false }
  expect(render(h(InboxPage))).not.toContain('data-testid="inbox-owners"')
  expect(render(h(Services, {}))).toContain("Re-enabling restores access for all unrevoked keys.")
  accounts[1] = digest
  expect(render(h(InboxPage))).toContain("Weekly inventory digest")
})

it("opens the linked review with separate applicable limits, saved billing and scoped records", () => {
  mockReads([report, digest])
  const html = render(h(Services, { linked: report.id }), "zh-CN")
  expect(html.match(/<details open/g)).toHaveLength(1)
  expect(html).toContain("每人上限 · Operations")
  expect(html).toContain("组共用额度 · Operations")
  expect(html).toContain("$8.00")
  expect(html).toContain("$100.00")
  expect(html).toContain("计费分组：Finance")
  expect(html).toContain("全员默认上限不适用于服务账号。")
  expect(html).toContain("不计入上限的模型仍可能产生费用。")
  expect(html).toContain("剩余额度未知")
  expect(html).toContain("/people?groups&amp;budget=ops%26risk&amp;mode=limits")
  expect(html).toContain("/people?groups&amp;budget=ops%26risk&amp;mode=pool")
  expect(html).toContain("/traces?user=svc%26brief&amp;range=all")
  expect(html).toContain("/changes?target=service_account&amp;q=svc%26brief")
})

it("keeps activity and warnings in the list, with a single manage action per account", () => {
  mockReads([report, digest])
  const html = render(h(Services, {}))
  expect(html.match(/<div id="sa-details-[^"]+" hidden/g)).toHaveLength(2)
  expect(html).not.toContain("<details open")
  const summary = html.split('<div id="sa-details-')[0]
  expect(summary).toContain("Owner · former")
  expect(summary).toContain("Requests this month: 6 · $15.00 · Includes recorded tool calls and refusals. Excludes administrator tests.")
  expect(summary).toContain("Needs a new owner")
  expect(summary.match(/<button/g)).toHaveLength(2) // New service account, Manage
  expect(summary).toContain('aria-controls="sa-details-svc%26brief" aria-expanded="false"')
  expect(html).toContain("No spending limit applies")
  const linked = render(h(Services, { linked: report.id }))
  expect(linked.match(/<div id="sa-details-[^"]+" hidden/g)).toHaveLength(1)
  expect(linked).toContain('id="sa-details-svc-digest" hidden')
  expect(linked).toContain('aria-controls="sa-details-svc%26brief" aria-expanded="true"')
})

it("opens keys only for a link to a key on this account", () => {
  mockReads([{ ...report, keys: [{ id: "own", name: "Backup", prefix: "tla_a" }] }, digest])
  vi.stubGlobal("window", { location: { search: "?budget_key=own" } })
  const own = render(h(Services, { linked: report.id }))
  expect(own).toMatch(/<details open=""><summary data-testid="sa-keys-svc&amp;brief"/)
  expect(own.match(/aria-current="true"/g)).toHaveLength(2)
  const other = render(h(Services, { linked: digest.id }))
  expect(other).toMatch(/<details open=""><summary data-testid="sa-usage-svc-digest"/)
  expect(other.match(/aria-current="true"/g)).toHaveLength(1)
})

it("uses the reported remainder including zero and names a shared balance", () => {
  const limits: MemberLimit[] = [{ ...perMember, remaining: 0, state: "reached" }, { ...review.limits[1], remaining: 42_000_000 }]
  const account = { ...report, review: { ...review, limits } }
  const html = render(h(ServiceReviewInfo, { account, reload: vi.fn() }))
  expect(html).toContain("$0.00 left")
  expect(html).toContain("$42.00 left in the shared group limit")
  expect(html).not.toContain("Remaining amount unknown")
})

it("does not turn unavailable or malformed usage into a free, uncapped account", () => {
  for (const r of [undefined, { ...review, calls: -1 }, { ...review, spent: { USD: NaN } }]) {
    const html = render(h(ServiceReviewInfo, { account: { id: report.id, review: r }, reload: vi.fn() }))
    expect(html).toContain("Try again")
    expect(html).not.toContain("No spending limit applies")
    expect(html).not.toContain("$0.00")
    expect(html).toContain("Change history")
  }
})

it("keeps unknown costs and limits visible without inventing a zero or a billing group", () => {
  const r: ServiceReview = { ...review, spent: {}, unknown_costs: 6, limits: [], limit_state: "unknown", billing_group: undefined }
  const html = render(h(ServiceReviewInfo, { account: { ...report, review: r }, reload: vi.fn() }))
  expect(html).toContain("Requests with unknown cost: 6")
  expect(html).toContain("Limit could not be read")
  expect(html).toContain("No billing group assigned")
  expect(html).not.toContain("$0.00")
  expect(html).not.toContain("No spending limit applies")
})
