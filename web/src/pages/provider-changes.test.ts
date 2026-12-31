import { createElement as h, type ReactNode } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { expect, it } from "vitest"
import { I18nProvider } from "@/i18n"
import { setDisplayCurrency } from "@/lib/currency"
import { nextStep, ProviderChanges, ProviderNotice, ReviewDetails, ReviewPanel, useReviewInbox } from "./provider-changes"
import type { Price } from "./models/data"
import type { Item } from "./provider-prices"

const quote = (input: number, output: number, currency = "USD") => ({
  currency, input_microdollars_per_1m: input * 1e6, output_microdollars_per_1m: output * 1e6,
})
const item: Item = {
  id: "opaque", account: "Example", model: "large", kind: "price", source: "list",
  observed: "2026-12-01T00:00:00Z", deferred: false, before: quote(1.25, 10), after: quote(1.5, 12),
  groups: ["Engineering"], fixed: ["coding"],
  callers: [{ name: "Builder", service: true, requests: 100 }],
  estimate: { currency: "USD", before: 480e6, after: 528e6, difference: 48e6 },
  effective: { large: { currency: "USD", source: "rate_card", input: 1, output: 2 } },
}
const read = (i: Item) => ({ data: { items: [i], unchecked: [] }, error: null, loading: false, reload() {} })
const view = (children: ReactNode) => renderToStaticMarkup(h(I18nProvider, { children }))
function Rows({ entry, watch }: { entry: Item; watch: boolean }) {
  const inbox = useReviewInbox(read(entry), () => {})
  return h(ProviderChanges, { inbox, watch })
}
const row = (entry: Item, watch = false) => view(h(Rows, { entry, watch }))

it("keeps the reach and decision in the row, with grants, usage and cost in details", () => {
  const html = row(item)
  for (const text of ["Price up 20%", "$1.25 → $1.50", "$10.00 → $12.00", "1 caller", "1 group", "$1.00 / $2.00",
    "$1.00 / $2.00 · Custom · ", "may already charge", "Change the price", "Close notice", "Custom", "Remind me in 24 hours", 'aria-haspopup="dialog"']) expect(html).toContain(text)
  for (const text of ["opaque", "Builder", "Engineering", "Accept", "<table"]) expect(html).not.toContain(text)
  const details = view(h(ReviewDetails, { item }))
  for (const text of ["Engineering", "coding", "Builder", "Service account", "100", "$480.00", "$528.00", "$48.00", "Provider before", "Provider now", "Tollarch", "Cost at the new price", "$48.00 more"]) expect(details).toContain(text)
  expect(row(item, true)).toBe("")
  expect(row({ ...item, effective: { ...item.effective, other: null, third: null } })).toContain("+2")
})

const tier = (above_tokens: number, input: number) => ({
  above_tokens, input_microdollars_per_1m: input * 1e6, output_microdollars_per_1m: 8e6,
})
const base = quote(1, 4)
const tierChange = {
  ...item,
  before: { ...base, tiers: [tier(64_000, 2), tier(32_000, 1.75)] },
  after: { ...base, tiers: [tier(32_000, 1.75), tier(64_000, 2.5)] },
}

it("shows the changed tier rather than two identical base prices in the inbox", () => {
  const html = row(tierChange)
  expect(html).toContain("Above 64,000 tokens")
  expect(html).toContain("Input $2.00 → $2.50")
  for (const text of ["$1.00 → $1.00", "$4.00 → $4.00", "$8.00 → $8.00", "32,000", "Price up"]) expect(html).not.toContain(text)
  expect(html).toContain("per 1M tokens")
  expect(html).toContain("Tollarch still uses $1.00 / $2.00")
})

it("reads each tier in its own provider quote currency in details", () => {
  const details = view(h(ReviewDetails, { item: { ...tierChange, after: { ...tierChange.after, currency: "EUR" } } }))
  const upper = details.split(/Above 64,?000 tokens/)[1]
  expect(upper).toContain("$2.00")
  expect(upper).toContain("2.50 EUR")
  expect(upper).not.toContain("$2.50")
})

it("names added and removed thresholds without substituting a base rate", () => {
  const html = row({ ...tierChange, after: { ...base, tiers: [tier(128_000, 2.5), tier(32_000, 1.75)] } })
  expect(html).toContain("Tier removed above 64,000 tokens")
  expect(html).toContain("Tier added above 128,000 tokens")
  expect(html).not.toContain(" → ")
  expect(row({ ...item, before: base, after: tierChange.after })).toContain("Tier added above 32,000 tokens")
  expect(row({ ...item, before: tierChange.before, after: base })).toContain("Tier removed above 32,000 tokens")
})

it("keeps a zero cache rate and avoids a false equal arrow for a rounded tier price", () => {
  const before = { ...base, tiers: [{ ...tier(8_000, 1.001), cache_read_microdollars_per_1m: 200_000 }] }
  const after = { ...base, tiers: [{ ...tier(8_000, 1.002), cache_read_microdollars_per_1m: 0 }] }
  const html = row({ ...item, before, after })
  expect(html).toContain("Above 8,000 tokens")
  expect(html).toContain("Cache read $0.20 → $0.00")
  expect(html).not.toContain("$1.00 → $1.00")
  expect(html).toContain("Input price changed")
})

it("quotes a new tier and identifies the old rate on removal", () => {
  const rates = { ...base, tiers: [tier(64_000, 2.5)] }
  for (const html of [row({ ...item, before: base, after: rates }), row({ ...item, before: rates, after: base })]) {
    expect(html).toContain("Input $2.50 · Output $8.00 per 1M tokens")
    expect(html).toContain("Base rates")
    expect(html).not.toContain("$1.00 → $1.00")
  }
})

it("keeps the saved price column on the base table only", () => {
  const tables = view(h(ReviewDetails, { item: tierChange })).match(/<table\b.*?<\/table>/g) ?? []
  expect(tables).toHaveLength(3)
  expect(tables[0]).toContain(">Tollarch<")
  for (const table of tables.slice(1)) {
    expect(table).not.toContain(">Tollarch<")
    expect(table.match(/<th\b/g)).toHaveLength(3)
    expect(table.match(/<td\b/g)).toHaveLength(6)
    expect(table).toContain("Provider before")
    expect(table).toContain("Provider now")
  }
})

it("reports a percentage only for matching, comparable changes", () => {
  expect(row({ ...item, after: quote(1, 8) })).toContain("Price down 20%")
  for (const after of [quote(1, 10), quote(1.5, 12, "EUR"), quote(1.5, 11.999999)]) {
    expect(row({ ...item, after })).toContain("Price changed")
  }
  expect(row({ ...item, before: quote(0, 0) })).toContain("Price changed")
  const applied = row({ ...item, applies: true })
  expect(applied).toContain("already uses the new price")
  expect(applied).toContain("Check the price")
})

it("shows cache prices, omitted requests, identity and date evidence without guessing", () => {
  const price = { ...item, source: "catalog", cache_unknown: true, estimate: undefined, excluded: 1,
    callers: [{ id: "b42", name: "Bob", service: false, requests: 2 }],
    after: { currency: "USD", cache_write_1h_microdollars_per_1m: 12e6, explicit_cache_read_microdollars_per_1m: 3e6 } }
  const details = view(h(ReviewDetails, { item: price }))
  for (const text of ["Model catalog", "Bob (b42)", "1-hour cache write", "$12.00", "Explicit cache read", "$3.00",
    "Records do not separate", "Excluded one request with unknown cost"]) expect(details).toContain(text)
  const retirement: Item = { ...item, kind: "retirement", date: "2027-02-01" }
  expect(row(retirement)).toContain("Retires 2027-02-01")
  expect(view(h(ReviewDetails, { item: retirement }))).toContain("Provider model list")
  expect(view(h(ReviewDetails, { item: { ...price, cache_unknown: false, estimate_reason: "usage" } }))).toContain("No estimate. Usage")
})

it("names the account's contract multiplier and price source beside the current price", () => {
  const source = (extra: Partial<Price> = {}): Price => ({
    currency: "USD", source: "provider", cost_factor_bps: 8000, input: 1, output: 2, ...extra,
  })
  const factor: Item = { ...item, effective: { large: source() } }
  expect(view(h(ReviewDetails, { item: factor }))).toContain("Price in Tollarch · From the provider · contract multiplier 0.8 applied")
  expect(row(factor)).toContain("From the provider · contract multiplier 0.8 applied")
  const shared: Item = { ...item, effective: { alpha: source(), beta: source() } }
  expect(row(shared)).toContain("From the provider · contract multiplier 0.8 applied")
  const mixed: Item = {
    ...item,
    effective: { alpha: source(), beta: source({ source: "catalog", cost_factor_bps: undefined, read_at: "2026-12-20T00:00:00Z" }) },
  }
  expect(row(mixed)).not.toContain("contract multiplier 0.8 applied")
  setDisplayCurrency({ display: "USD", rates: { CNY: 0.14 } })
  try {
    const official: Price = {
      currency: "CNY", source: "official", cost_factor_bps: 8000, input: 10, output: 20,
      list: { id: "openai", name: "OpenAI", official: true },
      official_pricing: { currency: "CNY", rate_micros: 1_000_000, from: "CNY", list_price: { input: 12.5, output: 25 } },
    }
    const details = view(h(ReviewDetails, { item: { ...item, effective: { large: official } } }))
    expect(details).toContain("Official price of OpenAI")
    expect(details).toContain("= 10.00 / 20.00 CNY · Displayed in USD")
  } finally {
    setDisplayCurrency(undefined)
  }
})

it("says the callers list sums every model name of one provider model", () => {
  const price = (input: number) => ({ currency: "USD", source: "rate_card", input, output: 2 })
  const shared: Item = { ...item, effective: { alpha: price(1), beta: price(1) } }
  expect(view(h(ReviewDetails, { item: shared })))
    .toContain("The list adds up requests to every model name for this provider model: alpha and beta")
  expect(view(h(ReviewDetails, { item }))).not.toContain("every model name")
  expect(view(h(ReviewDetails, { item: { ...shared, callers: [] } }))).toContain("every model name")
})

it("keeps deferred changes on the affected supplier and in the watch group only", () => {
  const entry = { ...item, deferred: true, later: item.observed }
  expect(row(entry)).toBe("")
  expect(row(entry, true)).toContain("Reminder set for")
  expect(row(entry, true)).not.toContain("Remind me in")
  const notice = (account: string) => view(h(ProviderNotice, { read: read(entry), account, upstream: "large", model: "large" }))
  expect(notice("Example")).toContain("Price up 20%")
  expect(notice("Example")).toContain("/inbox?providerChange=opaque")
  expect(notice("Elsewhere")).toBe("")
})

it("links to the provider route, fixed name or filtered catalog", () => {
  const accounts = [{ id: "a", name: "Example", deployments: [{ id: "r", public_model: "large", upstream_model: "large", enabled: true }] }]
  expect(nextStep(item, accounts)).toBe("/models/large?channel=r")
  expect(nextStep({ ...item, kind: "retirement" })).toBe("/models?tab=aliases&slot=coding")
  expect(nextStep({ ...item, kind: "addition" }, accounts)).toBe("/vendors/a?candidate=large")
  expect(nextStep(item, [...accounts, ...accounts])).toBe("/models/large")
})

it("links every affected fixed name back to its own review from a retirement", () => {
  const entry = { ...item, kind: "retirement" as const, fixed: ["coding", "tollarch/coding"] }
  const html = view(h(ReviewDetails, { item: entry }))
  expect(row(entry)).toContain("Review coding")
  for (const name of entry.fixed) expect(html).toContain("/models?tab=aliases&amp;slot=" + encodeURIComponent(name) + "&amp;from=%2Finbox")
})

it("leads to the model that still needs the new price", () => {
  const price = (input: number) => ({ currency: "USD", source: "rate_card", input, output: 2 })
  const mixed: Item = { ...item, applies: false, behind: ["beta"], effective: { alpha: price(1.5), beta: price(1) } }
  expect(nextStep(mixed)).toBe("/models/beta")
  expect(row(mixed)).toContain("Tollarch still uses another price for beta")
  expect(row(mixed)).toContain("Change the price")
  const both = row({ ...mixed, applies: true, behind: undefined })
  expect(both).toContain("already uses the new price")
  expect(both).not.toContain("still uses")
  const notice = (model: string) => view(h(ProviderNotice, { read: read(mixed), account: "Example", upstream: "large", model }))
  expect(notice("beta")).toContain("Price up 20%, not applied here yet")
  expect(notice("alpha")).not.toContain("not applied")
})

it("names the model with another cache price, and marks only the rows that take the changed price", () => {
  const price = (cache_read: number) => ({ currency: "USD", source: "base_model", base_model: "large", input: 1.5, output: 2, cache_read })
  const cache: Item = { ...item, applies: false, behind: ["beta"], effective: { alpha: price(0.1), beta: price(0.2) } }
  expect(row(cache)).toContain("Tollarch still uses another price for beta")
  // Another price for long requests does not show in these four.
  expect(row({ ...cache, effective: { alpha: price(0.1), beta: price(0.1) } })).toContain("Tollarch still uses another price for beta")
  expect(row({ ...cache, behind: ["alpha", "beta"] })).toContain("Tollarch still uses another price for alpha, beta")
  const notice = (upstream: string, own?: Price) => view(h(ProviderNotice, { read: read(cache), account: "Example", upstream, model: "beta", prices: [undefined, own] }))
  expect(notice("custom", price(0.2))).toContain("Price up 20%")
  expect(notice("unrelated", { ...price(0.2), base_model: "small" })).toBe("")
  expect(notice("unrelated", { ...price(0.2), source: "official" })).toBe("")
  expect(notice("unrelated")).toBe("")
})

it("offers no step for a model that has no route any more", () => {
  for (const kind of ["price", "retirement"] as const) {
    const gone: Item = { ...item, kind, date: "2027-02-01", effective: {}, fixed: [] }
    const html = row(gone)
    expect(html).toContain("Tollarch has no route for this model any more")
    expect(html).toContain("Close notice")
    for (const text of ["Change the price", "Check the price", "Choose another model", "may already charge"]) expect(html).not.toContain(text)
    expect(view(h(ReviewDetails, { item: gone }))).toContain("no route for this model")
  }
})

it("keeps stale, failed and incomplete reads visible even without rows", () => {
  function Status() {
    const inbox = useReviewInbox({ ...read(item), data: { items: [], unchecked: ["Example"] } }, () => {})
    return h(ReviewPanel, { inbox: { ...inbox, stale: true, failure: new Error() } })
  }
  const html = view(h(Status))
  for (const text of ["Nothing was saved", 'data-state="error"', "Could not check every model for Example"]) expect(html).toContain(text)
})

it("gives the specific reason and only known candidate facts", () => {
  for (const [reason, text] of [["currency", "currencies differ"], ["write", "no price for cache writes"], ["tier", "different service tier"]] as const) {
    expect(view(h(ReviewDetails, { item: { ...item, estimate: undefined, estimate_reason: reason } }))).toContain(text)
  }
  const addition = { ...item, kind: "addition" as const, effective: {} }
  const candidate = row({ ...addition, inputs: ["image"], context: 128000 })
  for (const fact of ["128,000 tokens", "Reads Images", "$1.50", "$12.00"]) expect(candidate).toContain(fact)
  expect(row({ ...addition, after: undefined })).not.toContain("Context")
})
