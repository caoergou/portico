import { createElement as h, type ReactNode } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { expect, it, vi } from "vitest"

import { I18nProvider, translate, type Locale } from "@/i18n"
import type { MessageKey } from "@/i18n/en"
import { MonthUse } from "@/pages/keys"
import type { Step, Summary } from "@/pages/sessions/data"
import { memberStep } from "@/pages/sessions/entry"
import { indexSteps } from "@/pages/sessions/steps"
import { Timeline } from "@/pages/sessions/timeline"
import { EventList } from "@/pages/status"
import type { RequestEvent } from "@/pages/status/data"
import type { Trace } from "@/pages/traces/data"
import { RequestView } from "@/pages/traces/request"
import { Results } from "@/pages/traces/results"
import { costNotes, knownTotal, publicNames, record, sumBills, type Recent } from "@/pages/usage/data"
import { Requests } from "@/pages/usage/requests"

// One request as every page gets it from the gateway. The gateway's
// TestOneChargeOnEveryPage holds the charge equal in all of these answers.
const id = "0123456789abcdef", time = "2026-12-26T08:00:00Z"
type Case = { status: string; reason?: string; cause?: string; charge?: Recent["charge"]; cost_status?: string; dims?: Recent["dims"]; cost_pending?: boolean; cost_estimated?: boolean; cost?: Recent["cost"] }
const cases: Record<string, Case> = {
  canceled: { status: "error", reason: "canceled", cause: "canceled", charge: "pending", cost_status: "ended" },
  refused: { status: "denied", reason: "budget_exceeded", cause: "limit", charge: "not_billed", cost_status: "not_billed" },
  unpriced: { status: "ok", charge: "unpriced", cost_status: "unpriced", dims: [{ dim: "input_tokens", quantity: 5, price_status: "unknown" }] },
  running: { status: "pending", charge: "pending", cost_status: "running" },
}
const session: Summary = {
  id: "task-1", model: "m", source: "header", started_at: time, last_at: time, latency_ms: 0, requests: 1, retries: 0, failovers: 0, errors: 0, denied: 0,
  cache_reports: 0, cache_input_reports: 0, cache_input_fraction: null, ttft_p50_ms: null, cache_savings_microdollars: null, cache_savings_pending: 0,
  cost_microdollars: null, most_expensive_request_id: null, pending_cost_rows: 0, unpriced_rows: 0,
}

function pages(locale: Locale, c: Case) {
  vi.stubGlobal("localStorage", { getItem: (key: string) => key.includes("locale") || key.includes("lang") ? locale : null, setItem() {} })
  const t = (key: MessageKey) => translate(locale, key)
  const text = (node: ReactNode) => renderToStaticMarkup(h(I18nProvider, { children: node })).replace(/<[^>]+>/g, "|").replace(/\|+/g, "|")
  const pending = c.cost_pending || c.charge === "pending" || c.charge === "unpriced"
  const step: Step = { request_id: id, at: time, model: "m", status: c.status, reason: c.reason, latency_ms: 10, retries: 0, failovers: 0,
    microdollars: c.cost?.USD == null ? null : c.cost.USD * 1e6, currency: c.cost ? "USD" : undefined,
    cost_pending: pending, cost_estimated: c.cost_estimated, charge: c.charge }
  const usage = record({ request_id: id, time, capability: "model:m", latency_ms: 10, cost_pending: pending, ...c }, publicNames())
  const trace: Trace = { request_id: id, time, user: "u", capability: "model:m", latency_ms: 10, cost_pending: true, microdollars: step.microdollars ?? undefined, currency: step.currency, ...c }
  const event: RequestEvent = { request_id: id, time, model: "m", kind: "failure", status: c.status === "pending" ? "unknown" : c.status as RequestEvent["status"],
    cost: {}, pending, unbilled: c.charge === "not_billed", charge: c.charge, attempts: [] }
  return {
    "System health": text(h(EventList, { events: [event] })),
    "My usage": text(h(Requests, { rows: [usage] })),
    "request records": text(h(Results, { rows: [trace], names: new Map(), open() {} })),
    "request record": text(h(RequestView, { row: trace, names: new Map() })),
    "task session": text(h(Timeline, { data: { session, steps: [step], total: 1 }, start: 0, open() {} })),
    "step of a task session": `|${memberStep(step, undefined, t).cost}|`,
  }
}

const words: Record<Locale, Record<string, string>> = {
  en: { canceled: "Pending", refused: "Not billed", unpriced: "Unpriced", running: "Pending", unknown: "Unknown" },
  "zh-CN": { canceled: "待确认", refused: "未计费", unpriced: "未计价", running: "待确认", unknown: "未知" },
}

for (const locale of ["en", "zh-CN"] as const) {
  it(`shows one word for one cost on every page (${locale})`, () => {
    const all = [...new Set(["canceled", "refused", "unpriced"].map((name) => words[locale][name]))]
    for (const [name, c] of Object.entries(cases)) for (const [page, text] of Object.entries(pages(locale, c))) {
      // The record of a running request has no line for its cost yet.
      if (name === "running" && page === "request record") continue
      const shown = all.filter((word) => text.includes(`|${word}|`))
      expect(shown, `${page}, ${name}: ${text}`).toEqual([words[locale][name]])
    }
  })

  it(`distinguishes an estimated charge from the same reported amount on an interrupted request (${locale})`, () => {
    const sample = { status: "error", cost: { USD: 1.25 }, cost_pending: false }
    const estimated = pages(locale, { ...sample, cost_estimated: true, cost_status: "estimated" })
    const reported = pages(locale, sample)
    const word = locale === "en" ? "Estimated" : "估算"
    for (const page of ["My usage", "request records", "request record", "task session", "step of a task session"] as const) {
      expect(estimated[page], page).toContain(`$1.25 · ${word}`)
      expect(reported[page], page).toContain("$1.25")
      expect(reported[page], page).not.toContain(word)
    }
  })

  it(`reads a missing verdict as not known, never as free (${locale})`, () => {
    for (const [page, text] of Object.entries(pages(locale, { status: "denied" }))) {
      expect(text, page).not.toContain(words[locale].refused)
      expect(text, page).not.toMatch(/\b0\.00\b/)
      expect(text, page).toContain(`|${words[locale].unknown}|`)
    }
  })
}

it("keeps the end of a request and the state of its cost apart in the record", () => {
  const text = pages("en", { ...cases.canceled, dims: [{ dim: "input_tokens", quantity: 5 }] })["request record"]
  expect(text).toContain("|Cost|Pending|Why it is pending|Ended early|")
  for (const name of ["refused", "unpriced"]) expect(pages("en", cases[name])["request record"]).not.toContain("Why it is pending")
})

it("does not rank a step without a known cost as one that cost nothing", () => {
  const step: Step = { request_id: id, at: time, model: "m", status: "denied", latency_ms: 0, retries: 0, failovers: 0, microdollars: 0, cost_pending: false }
  expect(indexSteps([step, { ...step, charge: "not_billed" }]).map((s) => s.cost)).toEqual([undefined, 0])
})

it("keeps estimated charges in the total and names them separately from missing costs", () => {
  const sample = { request_id: id, time, capability: "model:m", latency_ms: 0, status: "error", cost: { USD: 1.25 } }
  const rows: Recent[] = [
    { ...sample, request_id: "known", status: "ok" }, { ...sample, cost_estimated: true },
    { ...sample, request_id: "limit", status: "denied", cost: undefined, charge: "not_billed" },
    { ...sample, request_id: "lost", cost: undefined, charge: "pending" },
  ]
  const bill = sumBills(rows.map(row => record(row, publicNames())))
  expect(bill).toMatchObject({ calls: 4, estimated_requests: 1, pending_cost_rows: 1, cost: { USD: 2.5 } })
  expect(knownTotal(bill)).toBe("$2.50")
  expect(costNotes(bill, (key, ...args) => translate("en", key, ...args), "en")).toEqual(["Includes 1 estimated charge", "1 not settled yet"])
  expect(costNotes(bill, (key, ...args) => translate("zh-CN", key, ...args), "zh-CN")).toEqual(["含 1 笔估算费用", "1 笔金额待确认"])
  vi.stubGlobal("localStorage", { getItem: () => "en" })
  const steps = rows.map((r): Step => ({
    request_id: r.request_id, at: time, model: "m", status: r.status, latency_ms: 0, retries: 0, failovers: 0,
    charge: r.charge, cost_pending: r.charge === "pending", cost_estimated: r.cost_estimated,
    microdollars: r.cost ? 1_250_000 : null, currency: r.cost ? "USD" : undefined,
  }))
  const html = renderToStaticMarkup(h(I18nProvider, null, h(Timeline, { data: { session: { ...session, requests: 4,
    cost_microdollars: { USD: 2_500_000 }, pending_cost_rows: 1, estimated_requests: 1 }, steps, total: 4 }, start: 0, open() {} })))
  expect(html).toContain("Includes 1 estimated charge")
  expect(html.match(/data-step-id="[^"]+"/g)).toEqual(rows.map(r => `data-step-id="${r.request_id}"`))
})

it("counts the pending requests of a key apart from the unpriced ones", () => {
  vi.stubGlobal("localStorage", { getItem: () => null, setItem() {} })
  const month = (counts: { pending_cost_rows: number; unpriced_rows?: number }) => renderToStaticMarkup(h(I18nProvider, {
    children: h(MonthUse, { month: { calls: 5, cost: { USD: 1 }, ...counts } }) }))
  expect(month({ pending_cost_rows: 2, unpriced_rows: 1 })).toContain("$1.00 + 1 unpriced + 2 pending")
  expect(month({ pending_cost_rows: 2 })).toContain("$1.00 + 2 pending<")
  expect(month({ pending_cost_rows: 0 })).not.toMatch(/pending|unpriced/)
})

it("counts an incomplete cost without a verdict as not known, also in a sum", () => {
  // An older gateway: the input is free, the output has no price, and no verdict.
  const row: Recent = { request_id: id, time, capability: "model:m", status: "ok", latency_ms: 10, cost_pending: true,
    dims: [{ dim: "input_tokens", quantity: 5, unit_price: 0, currency: "USD", cost: 0, price_status: "known" }, { dim: "output_tokens", quantity: 2, price_status: "unknown" }] }
  const entry = record(row, publicNames())
  const total = sumBills([entry, { calls: 1, cost: {}, pending_cost_rows: 0 }])
  expect(total).toMatchObject({ calls: 2, pending_cost_rows: 1 })
  expect(knownTotal(sumBills([record({ ...row, dims: [] }, publicNames())]))).toBe("—")
  const text = pages("en", { status: "ok", dims: row.dims, cost_pending: true })
  for (const page of ["My usage", "request records", "request record"]) {
    expect(text[page as keyof typeof text], page).toContain("|$0.00 + Unknown|")
    // The record also lists the free input on its own.
    if (page !== "request record") expect(text[page as keyof typeof text], page).not.toContain("|$0.00|")
  }
  for (const page of ["System health", "task session"]) expect(text[page as keyof typeof text], page).toContain("|Unknown|")
})
