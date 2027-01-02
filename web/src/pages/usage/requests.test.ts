import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { expect, it } from "vitest"
import { I18nProvider, translate } from "@/i18n"
import { setDisplayCurrency } from "@/lib/currency"
import { setPortalKey } from "@/lib/portal"
import { incompleteCosts, knownTotal, publicNames, record, requestCost, sumBills, type Recent } from "./data"
import { Details, Requests } from "./requests"

it("shows the gateway's charge verdict and escaped model names", () => {
  const row = { time: "2026-12-10T10:00:00Z", capability: "model:private/a", status: "denied",
    requested_model: "<svg onload=bad>", latency_ms: 0, reason: "unpriced_model", charge: "not_billed" as const }
  const rows = [
    record({ ...row, request_id: "r1" }, publicNames()),
    record({ ...row, request_id: "r2", status: "error", cost_pending: true, charge: "pending" }, publicNames()),
    record({ ...row, request_id: "r3", status: "error", reason: "unsupported_format" }, publicNames()),
  ]
  const html = renderToStaticMarkup(createElement(I18nProvider, { children: createElement(Requests, { rows }) }))
  const [, denied, failed, unsent] = html.split('data-request-id=')
  expect(denied).toContain("Refused")
  expect(denied).toContain("No price")
  expect(denied).toContain("Not billed")
  expect(denied).not.toContain("Pending")
  expect(failed).toContain("Pending")
  expect(unsent).toContain("Not billed")
  expect(unsent).not.toContain("Pending")
  expect(html).toContain("&lt;svg")
  expect(html).not.toContain("private")
})

const raw = { request_id: "r1", time: "2026-12-10T10:00:00Z", capability: "model:m", requested_model: "m", status: "ok", latency_ms: 2400, client: "codex", key: "laptop" }
const input = { dim: "input_tokens", quantity: 388, unit_price: 0.856e-6, currency: "CNY", cost: 0.000332 }
const output = { dim: "output_tokens", quantity: 19, unit_price: 2.88e-6, currency: "CNY", cost: 0.0000548 }
const details = (row: Partial<Recent>, admin = false) => {
  const entry = record({ ...raw, ...row }, publicNames())
  return renderToStaticMarkup(createElement(I18nProvider, { children: createElement(Details, { row: entry, cost: requestCost(entry, key => translate("en", key)), admin, embedded: true }) }))
}
const cells = (html: string) => [...html.matchAll(/<td[^>]*>(.*?)<\/td>/g)].map(([, text]) => text)

it("counts the known cost when only the cache read lacks a price", () => {
  const row = { ...raw, charge: "unpriced" as const, cost_pending: true, dims: [
    { dim: "input_tokens", quantity: 100000, currency: "USD", unit_price: 0.000001, cost: 0.1 },
    { dim: "cache_read_tokens", quantity: 1000, price_status: "unknown" },
    { dim: "output_tokens", quantity: 4000, currency: "USD", unit_price: 0.00001, cost: 0.04 },
  ] }
  const html = details(row)
  expect(cells(html)).toEqual(["Input (not cached)", "100,000", "$1.00", "$0.10",
    "Cache read", "1,000", "—", "Unpriced", "Output", "4,000", "$10.00", "$0.04", "Total", "$0.14 + Unpriced"])
  expect(html).toContain("The total includes only known costs.")
  const summary = sumBills([record(row, publicNames())])
  expect(knownTotal(summary)).toBe("$0.14")
  expect(incompleteCosts(summary, (k, ...args) => translate("en", k, ...args), "en")).toBe("1 with unpriced usage")
  expect(incompleteCosts(summary, (k, ...args) => translate("zh-CN", k, ...args), "zh-CN")).toBe("1 笔未完全计价")
  expect(translate("zh-CN", "usage.charge_unpriced")).toContain("合计只包含已计价的部分")
})

it("does not infer why usage could not be priced or who needs to fix it", () => {
  const damaged = { charge: "unpriced" as const, cost_pending: true,
    dims: [{ dim: "input_tokens", quantity: 8, price_status: "unknown" }, { dim: "output_tokens", quantity: 100, price_status: "unknown" }] }
  const note = translate("en", "usage.charge_unpriced")
  expect(note).toContain("Some usage could not be priced.")
  expect(note).not.toMatch(/price is missing|model has no price|ask an administrator/i)
  for (const admin of [false, true]) {
    expect(details(damaged, admin)).toContain(note)
  }
  expect(translate("zh-CN", "usage.charge_unpriced")).not.toMatch(/缺少|没有价格|管理员/)
})

it("says once that a search fee is missing", () => {
  const html = details({ charge: "unpriced_search_fee", cost: { USD: 0.14 } })
  expect(html).toContain("$0.14 + Search fee not included")
  expect(html.split("Search fee not included")).toHaveLength(2)
})

it("shows a total as precise as its parts and no cache rows without a cache", () => {
  const html = details({ dims: [input, output, { dim: "cache_read_tokens", quantity: 0, unit_price: 0, currency: "CNY", cost: 0 }], first_token_ms: 412, output_tps: 9.56, stream: true })
  expect(cells(html)).toEqual(["Input", "388", "0.856 CNY", "0.000332 CNY", "Output", "19", "2.88 CNY", "0.0000548 CNY", "Total", "0.000387 CNY"])
  expect(html).not.toMatch(/&lt; 0\.01|Cache/)
  expect(html).toContain("Price per 1M")
  expect(html).toContain("<p>First token 412 ms</p><p>9.6 tokens/s</p>")
})

it("counts the same input in the list and the details, and names the uncached part", () => {
  const dims = [{ ...input, quantity: 100 }, { ...input, dim: "cache_read_tokens", quantity: 900 }, { ...input, dim: "cache_write_1h_tokens", quantity: 50 }, output]
  const html = details({ dims, cache_saved: { CNY: 0.0027 } })
  expect(html).toContain("1,050 / 19")
  expect(html).toContain("Input (not cached)")
  expect(html).toContain("The cache saved 0.0027 CNY")
  const list = renderToStaticMarkup(createElement(I18nProvider, { children: createElement(Requests, { rows: [record({ ...raw, dims }, publicNames())] }) }))
  expect(list).toContain(">1,050<")
})

it("leaves out what was not measured", () => {
  const html = details({ dims: [input, output], tries: 2, stream: false })
  expect(html).not.toMatch(/First token|tokens\/s|saved/)
  expect(html).toContain("not streaming")
  expect(html).toContain("The gateway called a provider 2 times")
})

it("converts the parts and the total to the display currency", () => {
  setDisplayCurrency({ display: "CNY", rates: { CNY: 0.125 } })
  try {
    const usd = (d: typeof input) => ({ ...d, currency: "USD" })
    const html = details({ dims: [usd(input), usd(output)], cache_saved: { USD: 0.01 } })
    expect(cells(html).filter(text => /\d/.test(text))).toEqual(["388", "6.85 CNY", "0.00266 CNY", "19", "23.04 CNY", "0.000438 CNY", "0.00309 CNY"])
    expect(html).toContain("The cache saved 0.08 CNY")
  } finally { setDisplayCurrency(undefined) }
})

it("says unpriced only when the price is unknown", () => {
  const bare = [{ dim: "input_tokens", quantity: 5 }]
  expect(cells(details({ dims: bare, cost: { USD: 0.04 } }))).toEqual(["Input", "5", "—", "—", "Total", "$0.04"])
  expect(cells(details({ dims: bare, charge: "pending" }))).toEqual(["Input", "5", "—", "—", "Total", "Pending"])
  expect(cells(details({ dims: [{ ...bare[0], price_status: "unknown" }], charge: "unpriced" }))).toEqual(["Input", "5", "—", "Unpriced", "Total", "Unpriced"])
})

it("does not say a request was never sent when a provider refused it", () => {
  const refused = { status: "error", reason: "content_refused", charge: "not_billed" as const }
  expect(details({ ...refused, sent: true })).not.toContain("never sent")
  expect(details({ ...refused, reason: "unsupported_input", sent: false })).toContain("never sent")
  // A step of a session has no answer to that until its receipt is read.
  const unsaid = details(refused)
  expect(unsaid).toContain("Nothing was charged for this request.")
  expect(unsaid).not.toMatch(/never sent|zero billable/)
})

it("asks to come back for a cost only while the request runs", () => {
  expect(details({ status: "pending", charge: "pending" })).toContain("Refresh later to see its cost.")
  for (const row of [{ status: "error", reason: "canceled" }, { status: "ok" }]) {
    const html = details({ ...row, charge: "pending" })
    expect(html).toContain("It may never be confirmed.")
    expect(html).not.toContain("Refresh later")
  }
})

it("says what is wrong with a clip", () => {
  const reasons = { video_input_disabled: "turned off", video_link_unsupported: "public web link", video_type_unsupported: "video/mp4", video_too_large: "larger than 8 MiB" }
  for (const [reason, text] of Object.entries(reasons)) {
    expect(details({ status: "error", reason, charge: "not_billed", sent: false }), reason).toContain(text)
  }
})

it("offers a key-only sign-in nothing it cannot open", () => {
  setPortalKey("tla_example")
  try {
    const html = details({ status: "denied", reason: "not_entitled" })
    expect(html).toContain("Ask an administrator")
    expect(html).not.toMatch(/Request access|href="\/keys/)
  } finally { setPortalKey("") }
})

it("gives each reason one main next step", () => {
  const main = (reason: string | undefined, status = "error", admin = false) => {
    const html = details({ status, reason, charge: "not_billed" }, admin)
    const part = html.slice(html.indexOf("request-reason"), html.indexOf("<dl"))
    return [...part.matchAll(/<(?:a|button) ([^>]*data-variant="(\w+)"[^>]*)>([^<]*)</g)]
      .map(([, attributes, variant, label]) => [variant, attributes.match(/href="([^"]*)"/)?.[1] ?? "", label].join("|"))
  }
  const other = "default|/connect|Choose another model", ask = "default||Ask an administrator", askToo = "outline||Ask an administrator"
  expect(main("budget_exceeded", "denied")).toEqual([ask, "outline|/connect|See your limits"])
  expect(main("spending_paused", "denied")).toEqual([ask])
  expect(main("key_budget_exceeded", "denied")).toEqual(["default|/keys|Manage personal keys"])
  const named = details({ reason: "key_budget_exceeded", status: "denied", key: "laptop", key_id: "key-exhausted-1" })
  expect(named).toContain('href="/keys?key=key-exhausted-1"')
  expect(named).not.toContain("tla_")
  expect(main("not_entitled", "denied")).toEqual(["default|/connect?model=m|Request access"])
  expect(main("unpriced_model", "denied")).toEqual([ask])
  expect(main("provider_failed")).toEqual([other, askToo])
  expect(main("video_input_disabled")).toEqual([other])
  for (const wrongClip of ["video_link_unsupported", "video_type_unsupported", "video_too_large"]) expect(main(wrongClip)).toEqual([])
  expect(main("request_refused")).toEqual([other, askToo])
  expect(main("content_refused")).toEqual([other])
  expect(main("route_cooling_down")).toEqual([other, askToo])
  expect(main("canceled")).toEqual([])
  expect(main(undefined)).toEqual([ask])
  expect(main("provider_failed", "error", true)).toEqual([other, "outline|/traces?id=r1|Open full record"])
})

it("offers the full record to administrators only", () => {
  expect(details({}, true)).toContain('href="/traces?id=r1"')
  expect(details({})).not.toContain("/traces")
  expect(details({})).toContain("Ask an administrator")
})

it("keeps dates and shows duration beside narrow results in every sort order", () => {
  const list = (sort: "time" | "cost" | "duration", ...more: Partial<Recent>[]) => renderToStaticMarkup(createElement(I18nProvider, {
    children: createElement(Requests, { rows: [...more, {}].map((o) => record({ ...raw, ...o }, publicNames())), sort, onSort: () => {} }),
  }))
  const time = (html: string) => html.match(/<time[^>]*>([^<]*)</)?.[1]
  expect(time(list("time"))).toMatch(/^\d\d:\d\d:\d\d$/)
  for (const sort of ["cost", "duration"] as const) expect(time(list(sort))).toMatch(/^2026-12-1\d \d\d:\d\d:\d\d$/)
  // Below 900 px the column with the durations is hidden. Its order is in the first header.
  const [, first] = list("duration").split("<th ")
  expect(first).toMatch(/<button[^>]*lg:hidden[^>]*>Duration</)
  // Beside a date there is no room for the client and the key: in a narrow table they have a line of their own.
  for (const sort of ["cost", "duration"] as const) expect(list(sort)).toMatch(/class="truncate @max-4xl:hidden">· Codex · laptop</)
  for (const sort of ["cost", "duration"] as const) expect(list(sort)).toMatch(/@4xl:hidden">Codex · laptop</)
  // The duration stands beside the result, where its column is hidden.
  const beside = (html: string) => html.match(/<span class="flex max-w-full flex-wrap gap-x-2 text-xs lg:hidden">(.*?)<\/td>/)?.[1].replace(/<[^>]*>/g, " ").trim().split(/\s{2,}/)
  for (const sort of ["time", "cost", "duration"] as const) {
    expect(beside(list(sort))).toEqual(["Succeeded", "2.4 s"])
    expect(beside(list(sort, { request_id: "zero", latency_ms: 0 }))).toEqual(["Succeeded", "0 ms"])
  }
  // A short one keeps its own unit beside one that took minutes.
  const mixed = list("duration", { request_id: "short", latency_ms: 349, first_token_ms: 4 }, { request_id: "long", latency_ms: 61_000 })
  expect(beside(mixed)).toEqual(["Succeeded", "349 ms"])
  expect(mixed).toContain("First token 4 ms<")
  expect(mixed).toContain("1 min 1 s")
  expect(mixed).not.toMatch(/\b0 min|\b0\.0 s/)
  expect(list("time")).toMatch(/class="truncate">· Codex · laptop</)
  expect(list("time")).not.toContain("4xl:hidden")
})

it("loads rows as wide as the table", () => {
  const html = renderToStaticMarkup(createElement(I18nProvider, { children: createElement(Requests, { rows: [record(raw, publicNames())], pending: 2 }) }))
  const widths = (row = "") => [...row.matchAll(/<td[^>]*colSpan="(\d)"[^>]*class="([^"]*)"|<td[^>]*class="([^"]*)"[^>]*colSpan="(\d)"/g)]
    .map(([, a, b, c, d]) => [a ?? d, (b ?? c).split(" ").filter(name => /hidden|table-cell/.test(name)).join(" ")])
  const rows = html.split("<tr").slice(2), day = rows.findIndex(r => r.includes("data-day"))
  expect(day).toBe(2)
  expect(widths(rows[day])).toEqual([["2", "md:hidden"], ["3", "hidden md:table-cell lg:hidden"], ["7", "hidden lg:table-cell"]])
  for (const row of rows.slice(0, 2)) expect(widths(row)).toEqual(widths(rows[day]))
})

it("renders sortable headers for time, duration, and cost with aria-sort", () => {
  const html = renderToStaticMarkup(createElement(I18nProvider, {
    children: createElement(Requests, {
      rows: [record(raw, publicNames())],
      sort: "cost",
      dir: "desc",
      onSort: () => {},
    }),
  }))
  expect(html).toContain('data-testid="sort-time"')
  expect(html).toContain('data-testid="sort-duration"')
  expect(html).toContain('data-testid="sort-cost"')
  expect(html).toContain('aria-sort="descending"')
  expect(html).toContain('aria-sort="none"')
})
