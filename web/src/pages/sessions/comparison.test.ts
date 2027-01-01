import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { expect, it, onTestFinished, vi } from "vitest"
import { I18nProvider } from "@/i18n"
import type { Charge } from "@/lib/charge"
import { setDisplayCurrency } from "@/lib/currency"
import { TimeZoneProvider } from "@/lib/time-zone"
import { CompareRuns } from "./compare-runs"
import { compareRuns, difference, earlier } from "./comparison"
import { validDetail, type Detail, type Step } from "./data"

const exact = (micros: number) => ({ micros, atLeast: false })
const atLeast = (micros: number) => ({ micros, atLeast: true })

function report(day: number, summaryCost: number): Detail {
  const at = "2026-12-" + day + "T09:00:00Z"
  const steps = Array.from({ length: 12 }, (_, i): Step => ({
    at, request_id: "report-" + day + "-" + i, model: ["preparation", "summaries", "writing"][Math.floor(i / 4)],
    status: i === 4 ? "error" : "ok", attempt_count: i === 5 ? 2 : 1, retries: i === 5 ? 1 : 0, failovers: 0,
    input_tokens: 100, cache_read_tokens: 30, output_tokens: 20, latency_ms: 100,
    currency: "USD", microdollars: [300000, summaryCost / 4, 225000][Math.floor(i / 4)], cost_pending: false,
  }))
  return { steps, total: 12, session: {
    id: "run-" + day, user: "weekly", principal_kind: "service", source: "header", model: steps[0].model,
    started_at: at, last_at: at, requests: 12, retries: 1, errors: 1, denied: 0, failovers: 0, latency_ms: 1200,
    cost_microdollars: { USD: 2100000 + summaryCost }, most_expensive_request_id: null, ttft_p50_ms: null,
    pending_cost_rows: 0, unpriced_rows: 0, cache_input_reports: 12, cache_reports: 12,
    cache_input_fraction: 0.3, cache_savings_microdollars: null, cache_savings_pending: 0,
  } }
}

function render(previous: Detail, current: Detail) {
  return renderToStaticMarkup(createElement(I18nProvider, {
    children: createElement(TimeZoneProvider, { local: "UTC",
      children: createElement(CompareRuns, { previous, current, hidden: false, open: vi.fn() }) }),
  }))
}

it("explains the entire increase with four summaries, counting the failed request and the retry once", () => {
  const old = report(17, 300000), now = report(24, 2700000)
  const comparison = compareRuns(old, now)!
  expect(comparison.rank("USD").map(r => [r.name, r.change])).toEqual([
    ["summaries", exact(2400000)], ["preparation", exact(0)], ["writing", exact(0)],
  ])
  const html = render(old, now)
  for (const word of [">13<", "$0.30", "$2.70", "$4.80", "+$2.40", "56.25%", "report-17-4", "report-24-5"]) {
    expect(html).toContain(word)
  }
  expect(html).toContain("56.25% of this run")
  expect(html).not.toContain("At least")
  expect(html.match(/data-compare-request=/g)).toHaveLength(24)
  expect(compareRuns(now, old)!.rank("USD")[0].change).toEqual(exact(-2400000))
})

it("distinguishes estimates in a comparison without changing the difference or combining currencies", () => {
  const old = report(17, 300000), now = report(24, 2700000)
  now.steps[4].cost_estimated = true
  now.steps[5].cost_estimated = true
  now.steps[5].currency = "EUR"
  now.session.estimated_requests = 2
  now.session.cost_microdollars = { USD: 4125000, EUR: 675000 }
  const html = render(old, now)
  expect(html).toContain("Includes 1 estimated charge")
  expect(html).not.toContain("Includes 2 estimated charges")
  expect(html).toContain("$0.675 · Estimated")
  expect(compareRuns(old, now)!.rank("USD")[0].change).toEqual(exact(1725000))
})

it("keeps incomplete charges visible, currencies separate and supplied labels distinct from models", () => {
  const old = report(17, 300000), now = report(24, 2700000)
  now.steps[0] = { ...now.steps[0], microdollars: null, cost_pending: true, charge: "unpriced",
    output_tokens: undefined }
  now.steps[1] = { ...now.steps[1], currency: "EUR", model: "<img src=x onerror=1>",
    rates: [{ currency: "EUR", unit_price: 0, dim: "input_tokens" }] }
  now.session.cost_microdollars = { USD: 4250000, EUR: 300000 }
  now.session.pending_cost_rows = 1
  expect(validDetail(now, now.session)).toBe(true)
  const result = compareRuns(old, now, new Map([[now.steps[0].request_id, "summaries"]]))!
  expect(result.rank("USD").filter(row => row.name === "summaries").map(r => r.change)).toEqual([exact(2400000), undefined])
  expect(difference(result.before, result.now, "USD")).toEqual(atLeast(1850000))
  expect(difference(result.before, result.now, "EUR")).toEqual(atLeast(300000))
  const html = render(old, now)
  expect(html).toContain("1 cost unknown")
  expect(html).toContain("220*")
  expect(html).toContain("&lt;img")
  expect(html).not.toContain("<img")
  now.steps[2].model = ""
  expect(compareRuns(old, now)!.rank("USD").find(r => !r.name)?.change).toBeUndefined()
  now.steps[1].attempt_count = -1
  expect(validDetail(now, now.session)).toBe(false)
})

it("rejects ambiguous ownership, inferred or overlapping sessions, repeated IDs and partial pages", () => {
  const old = report(17, 300000), now = report(24, 2700000)
  expect(earlier(old.session, now.session)).toBe(true)
  expect(earlier({ ...old.session, last_at: "2026-12-24T09:00:00.123000001Z" },
    { ...now.session, started_at: "2026-12-24T09:00:00.123999999Z" })).toBe(true)
  for (const patch of [{ user: "other" }, { principal_kind: "human" }, { source: "inferred" as const }, { last_at: now.session.started_at }]) {
    expect(earlier({ ...old.session, ...patch }, now.session)).toBe(false)
  }
  now.session.cost_microdollars = {}
  expect(compareRuns(old, now)).toBeUndefined()
  const changed = report(24, 2700000)
  changed.steps[0].request_id = old.steps[2].request_id
  expect(compareRuns(old, changed)).toBeUndefined()
  expect(compareRuns(old, { ...report(24, 2700000), total: 13 })).toBeUndefined()
})

it("lets a reviewer separate phases of one model without changing the recorded model", () => {
  const old = report(17, 300000), now = report(24, 2700000)
  const labels = new Map<string, string>()
  for (const step of [...old.steps, ...now.steps]) {
    labels.set(step.request_id, step.model)
    step.model = "shared-model"
  }
  expect(compareRuns(old, now, labels)!.rank("USD")[0]).toMatchObject({ name: "summaries", change: exact(2400000) })
  expect(compareRuns(old, now)!.rank("USD").map(r => r.name)).toEqual(["shared-model"])
})

it("counts the known part of a request whose other part is missing", () => {
  const old = report(17, 300000), now = report(24, 2700000)
  now.steps[4] = { ...now.steps[4], charge: "search_fee_missing" as Charge }
  now.session.pending_cost_rows = 1
  const comparison = compareRuns(old, now)!
  expect(comparison.now.pending).toBe(1)
  expect(comparison.rank("USD")[0]).toMatchObject({ name: "summaries", change: atLeast(2400000), now: { amounts: { USD: 2700000 }, pending: 1 } })
})

it("does not attribute fractional partial charges to a different model when the request order changes", () => {
  const old = report(17, 300000), now = report(24, 300000)
  for (const run of [old, now]) {
    for (const i of [0, 4]) {
      run.steps[i] = { ...run.steps[i], microdollars: null, cost_pending: true, charge: "unpriced" }
    }
    // Two known parts of 0.4 microdollars round together to one.
    run.session.cost_microdollars = { USD: 2025001 }
    run.session.pending_cost_rows = 2
  }
  now.steps.reverse()
  const result = compareRuns(old, now)!
  expect(result.now.amounts.USD).toBe(2025001)
  expect(result.rank("USD").map(r => [r.name, r.change])).toEqual([
    ["writing", exact(0)], ["preparation", undefined], ["summaries", undefined],
  ])
})

function run(day: number, costs: Record<string, (number | "unknown" | "free")[]>, currency = "USD") {
  const detail = report(day, 0)
  const base = detail.steps[0]
  const amounts: Record<string, number> = {}
  detail.steps = Object.entries(costs).flatMap(([model, values]) => values.map((v, i): Step => {
    const step = { ...base, model, request_id: [day, model, i].join("-"), currency }
    if (typeof v === "number") {
      amounts[currency] = (amounts[currency] ?? 0) + v
      return { ...step, microdollars: v }
    }
    return { ...step, currency: undefined, microdollars: null, cost_pending: v === "unknown", charge: v === "unknown" ? "pending" : "not_billed" }
  }))
  detail.total = detail.session.requests = detail.steps.length
  detail.session.cost_microdollars = amounts
  detail.session.pending_cost_rows = detail.steps.filter(s => s.cost_pending).length
  return detail
}

it.each(["USD", "EUR"])("shows only proven changes in %s at the top and in the model row", code => {
  const unit = (n: string) => code === "USD" ? "$" + n : n + " EUR"
  for (const known of [200000, 1000000, 1300000]) {
    const proven = known === 1300000
    for (const reverse of [false, true]) {
      const complete = run(reverse ? 24 : 17, { model: [1000000] }, code)
      const partial = run(reverse ? 17 : 24, { model: [known, "unknown"] }, code)
      const first = reverse ? partial : complete, second = reverse ? complete : partial
      const result = compareRuns(first, second)!
      const expected = proven ? atLeast(reverse ? -300000 : 300000) : undefined
      expect(difference(result.before, result.now, code)).toEqual(expected)
      expect(result.rank(code)[0].change).toEqual(expected)
      const html = render(first, second)
      const text = proven ? "At least " + (reverse ? "−" : "+") + unit("0.30") : "Costs incomplete"
      expect(html.split(text)).toHaveLength(3)
      expect(html.split("1 cost unknown")).toHaveLength(3)
      expect(html).not.toContain(unit("0.80"))
      expect(html.split("Cost change")[1].split("</p>")[0].includes("text-primary")).toBe(proven)
    }
  }
})

it.each(["USD", "EUR"])("counts unknown costs on each side and keeps an unaffected model exact in %s", code => {
  const old = run(17, { mixed: [900000, "unknown"], other: [200000] }, code)
  const now = run(24, { mixed: [100000, "unknown", "unknown"], other: [300000] }, code)
  const html = render(old, now)
  expect(html.split("Costs incomplete")).toHaveLength(3)
  expect(html).toContain("Earlier run: 1 cost unknown")
  expect(html).toContain("This run: 2 costs unknown")
  expect(html).toContain("75% of known costs")
  expect(html).not.toContain("of this run")
  expect(html).toContain(code === "USD" ? "+$0.10" : "+0.10 EUR")
  expect(compareRuns(old, now)!.rank(code).map(r => r.change)).toEqual([exact(100000), undefined])
})

it("ranks proven decreases first, then uncertain rows by known spend now", () => {
  const old = run(17, { small: [100000, "unknown"], large: [200000, "unknown"], down: [2000000, "unknown"], gone: [400000] })
  const now = run(24, { small: [200000], large: [300000], down: [100000], added: [500000] })
  expect(compareRuns(old, now)!.rank("USD").map(r => [r.name, r.change])).toEqual([
    ["down", atLeast(-1900000)], ["gone", exact(-400000)], ["added", exact(500000)],
    ["large", undefined], ["small", undefined],
  ])
})

it("distinguishes an unknown-only model from an absent model, a free request and a recorded zero", () => {
  const old = run(17, { missing: [1000000], zero: [0], refused: [500000] })
  const now = run(24, { missing: ["unknown"], zero: ["free"], refused: ["free"], added: [300000, "unknown"] })
  const result = compareRuns(old, now)!
  expect(result.now.pending).toBe(2)
  expect(result.rank("USD").map(r => [r.name, r.change])).toEqual([
    ["refused", exact(-500000)], ["added", atLeast(300000)], ["zero", exact(0)], ["missing", undefined],
  ])
  const unknown = run(24, { missing: ["unknown"] })
  expect(render(old, unknown).split("Costs incomplete")).toHaveLength(3)
  expect(render(run(17, { missing: ["unknown"] }), unknown).split("Costs incomplete")).toHaveLength(3)
})

it.each([[1299999, "0.29"], [1290000, "0.29"], [1009999, "0.009999"]])("does not round a minimum change up to the next cent", (now, shown) => {
  const html = render(run(17, { model: [1000000] }), run(24, { model: [now, "unknown"] }))
  expect(html.split("At least +$" + shown + "<")).toHaveLength(3)
})

// 0.57 has no exact binary form: a whole amount must not lose a cent either.
it.each([["EUR", "USD", 1.08, 9259, "+$0.009999"], ["EUR", "USD", 1.08, -185185, "−$0.19"], ["EUR", "USD", 1.08, 9, "+$0.000009"],
  ["EUR", "USD", 0.57, 1000000, "+$0.57"], ["USD", "EUR", 1.08, 21600, "+0.02 EUR"]] as const)(
  "does not round a minimum up when it is converted from %s to %s at %f", (code, display, rate, change, shown) => {
    onTestFinished(() => setDisplayCurrency(undefined))
    setDisplayCurrency({ display, rates: { EUR: rate } })
    const high = Math.abs(change) + 1000000
    const html = change > 0 ? render(run(17, { model: [1000000] }, code), run(24, { model: [high, "unknown"] }, code))
      : render(run(17, { model: [high, "unknown"] }, code), run(24, { model: [1000000] }, code))
    expect(html.split("At least " + shown + "<")).toHaveLength(3)
  })

it("keeps unnamed amounts without comparing them or adding a leading divider", () => {
  const before = run(25, { "": [400000], other: [400000] })
  const now = run(26, { "": [500000], other: [400000, "unknown"] })
  const html = render(before, now)
  const row = html.split("data-contributor=").find(part => part.split("</summary>")[0].includes("No model recorded</span>"))!.split("</summary>")[0]
  expect(row).toContain("$0.40")
  expect(row).toContain("$0.50")
  expect.soft(row).toContain("Not compared")
  expect.soft(row).not.toContain("No amount recorded")
  expect(row).toContain("55.56% of known costs")
  expect.soft(row).not.toContain("border-l")
  expect(render(run(25, { "": [0] }), now)).toContain("Not compared")
  const free = run(25, { "": ["free"], other: [400000] })
  expect(render(free, run(26, { other: [500000] }))).toContain("No amount recorded")
})

it("counts search steps and keeps known amounts beside missing fees", () => {
  const old = report(17, 300000), now = report(24, 2700000)
  now.steps[0].model = "Web search"
  now.steps[1].charge = "unpriced_search_fee"
  now.session.pending_cost_rows = 1
  const result = compareRuns(old, now)!
  const rows = result.rank("USD")
  expect(rows.find(row => row.name === "Web search")?.now.amounts.USD).toBe(300000)
  expect(rows.find(row => row.name === "preparation")?.now).toMatchObject({ amounts: { USD: 900000 }, pending: 1 })
})
