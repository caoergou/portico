import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { describe, expect, it, vi } from "vitest"
import { setDisplayCurrency } from "@/lib/currency"
import { bars, completeSteps, indexSteps, peak, ranked } from "./steps"
import { I18nProvider, translate } from "@/i18n"
import type { MessageKey } from "@/i18n/en"
import { Timeline } from "./timeline"
import { memberStep } from "./entry"
import { amount, charge, sessionPath, validDetail, validList, type Step, type Summary } from "./data"

const step: Step = {
  request_id: "a+b/2", model: "model", client: "codex", at: "2026-12-13T00:00:00Z",
  status: "ok", latency_ms: 0, retries: 1, failovers: 1, microdollars: 7, currency: "USD", cost_pending: false,
}
const t = (key: MessageKey) => translate("en", key)
const session: Summary = {
  id: "task-1", model: "model", source: "header", started_at: step.at, last_at: step.at,
  latency_ms: 0, requests: 1, retries: 1, failovers: 1, errors: 0, denied: 0,
  cache_reports: 1, cache_input_reports: 0, cache_input_fraction: null, ttft_p50_ms: null,
  cache_savings_microdollars: null, cache_savings_pending: 1, cost_microdollars: { USD: 7 },
  most_expensive_request_id: { USD: step.request_id }, pending_cost_rows: 0, unpriced_rows: 0,
}

describe("task session queries", () => {
  it("keeps owner filters off the wire, and uses the same dates and opt-in for every page", () => {
    const filter = { from: "2026-12-01", to: "2026-12-13", infer: false, user: "other" }
    expect(sessionPath("portal", filter, 0, "UTC")).toBe("/portal/api/sessions?from=2026-12-01T00%3A00%3A00Z&to=2026-12-14T00%3A00%3A00Z&limit=50&offset=0")
    // The days are those of the reader, sent as exact times.
    expect(sessionPath("portal", filter, 0, "Asia/Kolkata")).toContain("?from=2026-11-30T18%3A30%3A00Z&to=2026-12-13T18%3A30%3A00Z&")
    expect(sessionPath("admin", { ...filter, infer: true }, 2, "UTC", "task-1"))
      .toBe("/admin/api/sessions/task-1?from=2026-12-01T00%3A00%3A00Z&to=2026-12-14T00%3A00%3A00Z&limit=50&offset=100&infer=1")
    for (const from of ["", "2026-02-29", "2026-12-14"]) expect(sessionPath("portal", { ...filter, from }, 0, "UTC")).toBeNull()
  })

  it("rejects inferred tasks without opt-in and mismatched details", () => {
    const inferred = { ...session, source: "inferred" as const }
    expect(validList({ sessions: [session, inferred], total: 2 }, false)).toBe(false)
    expect(validList({ sessions: [session, inferred], total: 2 }, true)).toBe(true)
    const detail = { session, total: 1, steps: [step] }
    expect(validDetail(detail, session)).toBe(true)
    expect(validDetail(detail, inferred)).toBe(false)
    expect(validDetail(detail, { ...session, id: "other" })).toBe(false)
    expect(validList({ sessions: [], total: 0 }, false)).toBe(true)
  })

  it("accepts missing samples but rejects malformed evidence and imprecise charges", () => {
    const list = (changes: Partial<Summary>) => validList({ sessions: [{ ...session, ...changes }], total: 1 }, false)
    expect(list({ cost_microdollars: null, most_expensive_request_id: null })).toBe(true)
    for (const patch of [{ id: ".." }, { cache_input_fraction: 2 }, { cache_savings_pending: -1 },
      { cost_microdollars: { USD: 2 ** 53 } }, { cache_savings_microdollars: { EUR: -1 } }]) expect(list(patch)).toBe(false)
    const invalid: Partial<Step>[] = [{ request_id: "" }, { at: "?" }, { microdollars: 0.1 }, { cost_pending: undefined }]
    for (const patch of invalid) {
      expect(validDetail({ session, total: 1, steps: [{ ...step, ...patch }] }, session)).toBe(false)
    }
  })

  it("preserves every digit, currency, unknowns, unbilled refusals and pending charges", () => {
    expect(amount(7, "USD")).toBe("$0.000007")
    expect(amount(0, "EUR")).toBe("0.00 EUR")
    expect(amount(Number.MAX_SAFE_INTEGER, "USD")).toBe("$9,007,199,254.740991")
    const price = (patch: Partial<Step>) => charge({ ...step, ...patch }, t)
    expect(price({ cost_pending: true, microdollars: null, charge: "pending" })).toBe("Pending")
    expect(price({ cost_pending: true, microdollars: null, charge: "unpriced" })).toBe("Unpriced")
    // Without a verdict, as from an older gateway, a cost is not known and never free.
    for (const patch of [{ microdollars: null }, { cost_pending: true }, { cost_pending: true, microdollars: null }] as const) expect(price(patch)).toBe("Unknown")
    for (const microdollars of [0, null]) expect(price({ status: "denied", microdollars, currency: undefined })).toBe("Unknown")
    expect(price({ status: "error", microdollars: 0 })).toBe("$0.00")
    expect(price({ status: "error", microdollars: null, charge: "not_billed" })).toBe("Not billed")
  })
})

describe("session timeline", () => {
  const render = (summary: Summary, steps: Step[]) => renderToStaticMarkup(createElement(I18nProvider, {
    children: createElement(Timeline, { data: { session: summary, steps, total: steps.length }, start: 0, open: vi.fn() }),
  }))

  it("shows individual small costs while calculating shares before rounding", () => {
    const steps = [13851, 13149].map((microdollars, i) => ({ ...step, request_id: String(i), microdollars }))
    const html = render({ ...session, requests: 2, cost_microdollars: { USD: 27000 } }, steps)
    expect(html).toContain('title="$0.027">$0.03<')
    expect(html).toContain("Step 1 · $0.0139 · 51.3% of the total before rounding")
    expect(html).toContain('aria-label="Step 2 · $0.0131 · Succeeded"')
    expect(html).toContain(">$0.0131<")
  })

  it.each([
    [0.006, 1, "$0.000000006"],
    [0.00401, 50000, "$0.000201"],
    [0.006, 249, "$0.00000149"],
    [0.006, 16666, "$0.0001"],
    [0.00715, 70, "$0.000000501"],
    [1e-15, 1, "$1.00e-21"],
  ] as const)("keeps a tiny cost and its total consistent at a rate of %s", (rate, microdollars, price) => {
    setDisplayCurrency({ display: "USD", rates: { JPY: rate } })
    try {
      const html = render({ ...session, requests: 2, cost_microdollars: { JPY: microdollars } },
        [{ ...step, currency: "JPY", microdollars }, { ...step, request_id: "free", microdollars: 0 }])
      expect(html).toContain(`title="${price}">&lt; $0.01<`)
      expect(html).toContain(`aria-label="Step 1 · ${price} · Succeeded"`)
      expect(html).toContain(`Step 1 · ${price} · 100% of the total before rounding`)
      expect(html).toContain(`>${price}<`)
      expect(html).toContain(">$0.00<")
    } finally {
      setDisplayCurrency(undefined)
    }
  })

  it("distinguishes a positive cost from zero even if conversion to whole units underflows", () => {
    setDisplayCurrency({ display: "USD", rates: { JPY: 4.94066e-319 } })
    try {
      const html = render({ ...session, requests: 2, cost_microdollars: { JPY: 5 } },
        [{ ...step, currency: "JPY", microdollars: 5 }, { ...step, request_id: "free", microdollars: 0 }])
      expect(html).toContain("Step 1 · &lt; $0.01 · 100% of the total before rounding")
      expect(html).toContain('aria-label="Step 2 · $0.00 · Succeeded"')
      expect(html).toContain(">&lt; $0.01</div>")
    } finally {
      setDisplayCurrency(undefined)
    }
  })

  it("uses the same converted value for tied steps at a rounding boundary", () => {
    setDisplayCurrency({ display: "JPY", rates: { JPY: 0.006 } })
    try {
      const html = render({ ...session, requests: 3, cost_microdollars: { USD: 1218, JPY: 101500 } },
        [{ ...step, microdollars: 609 }, { ...step, request_id: "yen", currency: "JPY", microdollars: 101500 },
          { ...step, request_id: "partial", microdollars: 609, charge: "unpriced_search_fee" }])
      expect(html).toContain('aria-label="Step 1 · 0.102 JPY · Succeeded"')
      expect(html).toContain('aria-label="Step 2 · 0.102 JPY · Succeeded"')
      expect(html).toContain('aria-label="Step 3 · 0.102 JPY + Search fee not included · Succeeded"')
      expect(html).not.toContain('data-highest="true"')
    } finally {
      setDisplayCurrency(undefined)
    }
  })

  it("normalizes converted micro-units before shifting the decimal point", () => {
    setDisplayCurrency({ display: "USD", rates: { JPY: 0.1074999999999995 } })
    try {
      const html = render({ ...session, requests: 2, cost_microdollars: { JPY: 1000000, USD: 107500 } },
        [{ ...step, microdollars: 1000000, currency: "JPY" }, { ...step, request_id: "usd", microdollars: 107500 }])
      expect(html).toContain("Step 1 · $0.108 · Succeeded")
      expect(html).toContain("Step 2 · $0.108 · Succeeded")
      expect(html).not.toContain('data-highest="true"')
    } finally {
      setDisplayCurrency(undefined)
    }
  })

  it("preserves cents for large converted charges with or without a search fee", () => {
    setDisplayCurrency({ display: "VND", rates: { JPY: 0.00671234, VND: 0.0000398211 } })
    try {
      const yen = { ...step, currency: "JPY", microdollars: 6274877045 }
      const html = render({ ...session, requests: 2, cost_microdollars: { JPY: 2 * yen.microdollars } },
        [yen, { ...yen, request_id: "partial", charge: "unpriced_search_fee" }])
      expect(html).toContain("Step 1 · 1,057,708.30 VND · Succeeded")
      expect(html).toContain("Step 2 · 1,057,708.30 VND + Search fee not included")
    } finally {
      setDisplayCurrency(undefined)
    }
  })

  it("keeps the step label when conversion exceeds the safe integer range", () => {
    setDisplayCurrency({ display: "CNY", rates: { CNY: 1e308, JPY: 1e308 } })
    try {
      const html = render({ ...session, cost_microdollars: { JPY: 2 } }, [{ ...step, currency: "JPY", microdollars: 2 }])
      expect(html).toContain('aria-label="Step 1 · 0.000002 CNY · Succeeded"')
      setDisplayCurrency({ display: "VND", rates: { VND: 0.00004 } })
      const microdollars = 400000000000002
      const large = render({ ...session, cost_microdollars: { USD: microdollars } }, [{ ...step, microdollars }])
      expect(large).toContain('aria-label="Step 1 · 10,000,000,000,000.05 VND · Succeeded"')
    } finally {
      setDisplayCurrency(undefined)
    }
  })

  it("compares known steps only in display currency, with no ID or settlement labels", () => {
    setDisplayCurrency({ display: "CNY", rates: { CNY: 0.125 } })
    try {
      const steps = [{ ...step, microdollars: 100000, status: "error", reason: "budget_exceeded", model: "<img src=x onerror=1>" },
        { ...step, request_id: "other-page", microdollars: 200000, currency: "CNY" },
        { ...step, request_id: "missing", microdollars: 5000000, currency: "EUR" },
        { ...step, request_id: "pending", microdollars: null, cost_pending: true }]
      const html = render({
        // A known partial charge of CNY 0.10 is excluded along with the pending row.
        ...session, requests: 4, cost_microdollars: { EUR: 5000000, USD: 100000, CNY: 300000 }, pending_cost_rows: 1, errors: 1,
        cache_savings_microdollars: { USD: 13 }, cache_input_fraction: 0.375, cache_input_reports: 1,
        most_expensive_request_id: { USD: step.request_id, CNY: "other-page" },
      }, steps)
      for (const value of ["1.10 CNY", "0.80 CNY", "5.00 EUR", "1 cost unknown", "37.5%",
        "Step 1 · 0.80 CNY · 80% of comparable cost before rounding", "2 excluded from the ranking: unpriced, not settled yet or without an exchange rate.", 'data-highest="true"', 'data-failed="true"', 'data-failover="true"',
        "Failed", "Limit reached", "Backup switches", "&lt;img src=x onerror=1&gt;"]) expect(html).toContain(value)
      expect(html).not.toMatch(/<img|Highest cost ·|USD|>other-page</)
    } finally {
      setDisplayCurrency(undefined)
    }
  })

  it("compares the steps of one currency without an exchange rate, and not those of two", () => {
    const yuan = [1, 50, 5].map((amount, i) => ({ ...step, request_id: String(i), microdollars: amount * 1e6, currency: "CNY" }))
    const free = { ...step, request_id: "free", microdollars: 0 }
    const html = render(session, [...yuan, free])
    expect(html).toContain("Step 2 · 50.00 CNY · 89.3% of the total")
    expect(html).not.toContain("excluded")
    expect(ranked(indexSteps([...yuan, free]), "cost", false).map(r => r.number)).toEqual([2, 3, 1, 4])
    const mixed = indexSteps([...yuan, { ...step, request_id: "dollar", microdollars: 1e6 }])
    expect(mixed.map(r => r.cost)).toEqual([undefined, undefined, undefined, 1e6])
  })

  it("keeps cross-currency ties stable and tiny comparable costs positive", () => {
    setDisplayCurrency({ display: "CNY", rates: { CNY: 0.14, JPY: 0.006 } })
    try {
      const tied = indexSteps([{ ...step, microdollars: 1400000 },
        { ...step, request_id: "yuan", microdollars: 10000000, currency: "CNY" }])
      expect(peak(tied, "cost").step).toBeUndefined()
      expect(ranked(tied, "cost", false).map(r => r.number)).toEqual([1, 2])
      expect(bars(tied, "cost", 1)[0].target.number).toBe(1)
      const tiny = indexSteps([{ ...step, microdollars: 0 },
        { ...step, request_id: "yen", microdollars: 1, currency: "JPY" }])
      expect(peak(tiny, "cost").step?.number).toBe(2)
      expect(tiny[1].cost).toBeGreaterThan(0)
    } finally {
      setDisplayCurrency(undefined)
    }
  })

  it("names failures in a chart group separately from the step it opens", () => {
    const denied = { ...step, status: "denied", reason: "budget_exceeded", microdollars: 0, currency: undefined, charge: "not_billed" as const }
    const rows = Array.from({ length: 73 }, (_, i) => ({
      ...(i < 3 ? denied : { ...step, microdollars: 1000000 }), request_id: String(i),
    }))
    expect(render({ ...session, requests: rows.length }, rows))
      .toContain('aria-label="Steps 1–4 · Failed 3 · Step 4 · $1.00 · Succeeded"')
    expect(render(session, [denied])).toMatch(/aria-label="Step 1 · [^"]+ · Refused"/)
  })

  it("locates the peak and all failures across 500 steps while keeping original numbers", () => {
    const rows = Array.from({ length: 500 }, (_, i) => ({ ...step, request_id: String(i), microdollars: i,
      status: i > 495 ? "error" : "ok", reason: i > 495 ? "budget_exceeded" : undefined, latency_ms: 500 - i }))
    const indexed = indexSteps(rows)
    expect(ranked(indexed, "cost", false)[0].number).toBe(500)
    expect(ranked(indexed, "time", false)[0].number).toBe(1)
    expect(ranked(indexed, "order", true).map(r => r.number)).toEqual([497, 498, 499, 500])
    expect(bars(indexed, "cost", 20).at(-1)?.target.number).toBe(500)
    expect(bars(indexed, "time", 20)[0].target.number).toBe(1)
    const tied = rows.slice(0, 2).map(r => ({ ...r, microdollars: 8 }))
    for (const sample of [tied, tied.slice(0, 1)]) expect(render(session, sample)).not.toContain('data-highest="true"')
  })

  it("distinguishes task duration and request time, groups denials and names reported usage", () => {
    const denied = { ...step, status: "denied", reason: "budget_exceeded" }
    const steps = [denied, { ...denied, request_id: "two" },
      { ...step, request_id: "three", input_tokens: 400, cache_read_tokens: 100, output_tokens: 48, latency_ms: 7200 }]
    const html = render({ ...session, requests: 3, denied: 2, last_at: "2026-12-13T00:02:25.593Z", latency_ms: 145593 }, steps)
    for (const value of ["1–2", "Limit reached", "2 min 26 s", "7.2 s", "400 in", "25%", "48 out"]) expect(html).toContain(value)
    expect(html).not.toMatch(/145593 ms|7200 ms/)
    expect(validDetail({ session, steps: [{ ...steps[2], cache_read_tokens: -1 }], total: 1 }, session)).toBe(false)
  })

  it("reads a request that the client canceled as in the request records, and not as a failure", () => {
    const html = render(session, [{ ...step, status: "error", reason: "canceled" }]).split("<ol")[1]
    expect(html).toContain("Canceled by the client")
    expect(html).toContain('data-failed="false"')
    expect(html).not.toMatch(/Failed|[" ](bg|text)-destructive"/)
  })

  it("names the zone once for all steps", () => {
    const html = render(session, [step, { ...step, request_id: "b" }, { ...step, request_id: "c" }])
    expect(html.match(/<time/g)).toHaveLength(3)
    expect(html.match(/Times and days in UTC/g)).toHaveLength(1)
    expect(html.split("<ol")[1]).not.toContain("UTC")
  })

  it("never replaces a missing cache sample or an unknown charge with zero", () => {
    const row = { ...session, cost_microdollars: null, most_expensive_request_id: null }
    const html = render(row, [{ ...step, microdollars: null, cost_pending: true, charge: "pending" }])
    expect(html).toContain("0 of 1 cache reports")
    expect(html).toContain("Pending")
    expect(html).not.toMatch(/0%|\$0|Highest cost/)
    const known = { ...row, cache_input_reports: 1, cache_input_fraction: 0, cache_savings_microdollars: { USD: 0 } }
    expect(render(known, [])).toContain("0%")
    expect(render(known, [])).toContain("$0.00")
  })
})

describe("request details from the timeline", () => {
  const read = { dim: "cache_read_tokens", quantity: 7, currency: "USD", cost: 2 }
  const input = { dim: "input_tokens", quantity: 3 }
  const current = { ...step, retries: 0, failovers: 0 }
  const recent = { ...step, capability: "model:other", time: step.at, dims: [read] }
  const detail = (dims: typeof input[], row: Step = current) => memberStep(row, [{ ...recent, dims }], t)

  it("only pairs one read and one input, excluding cache writes and retries", () => {
    for (const dims of [[read], [input], [read, read, input], [read, { ...input, quantity: -1 }]]) {
      expect(detail(dims).row.hit).toBeNull()
    }
    expect(detail([read, input], step).row.hit).toBeNull()
    expect(detail([read, input, { dim: "cache_write_tokens", quantity: 90 }]).row.hit).toBe(0.7)
    expect(detail([{ ...read, quantity: 0 }, input]).row.hit).toBe(0)
  })

  it("keeps the step's amount and public model even with a differently priced receipt", () => {
    expect(detail([read])).toMatchObject({ row: { model: step.model }, cost: "$0.000007" })
    expect(detail([read], { ...current, microdollars: 0 }).cost).toBe("$0.00")
    expect(detail([read], { ...current, cost_pending: true, charge: "pending" }).cost).toBe("Pending")
    expect(memberStep(step, undefined, t).row).toMatchObject({ hit: null, tries: 2 })
    const label = (key: string) => memberStep(step, [{ ...recent, key, key_id: "stable-id" }], t).row.key
    expect(label("stable-id")).toBeUndefined()
    expect(label("Editor")).toBe("Editor")
  })
})

it("explains a historical pause without depending on the most recent 500 receipts", () => {
  const denied = { ...step, status: "denied", reason: "session_paused" as const }
  expect(memberStep(denied, [], t).row.reason).toBe("session_paused")
  expect(validDetail({ session, steps: [denied], total: 1 }, session)).toBe(true)
  expect(validDetail({ session, steps: [{ ...denied, status: "ok" }], total: 1 }, session)).toBe(false)
})

it("reads a complete timeline in bounded pages and refuses to combine changing snapshots", async () => {
  const rows = Array.from({ length: 500 }, (_, i) => ({ ...step, request_id: String(i) }))
  const first = { session: { ...session, requests: 500 }, total: 500, steps: rows.slice(0, 100) }
  const get = (changed = false) => vi.fn(async (url: string) => {
    const entries = new URL(url).searchParams
    expect(entries.get("limit")).toBe("100")
    const from = Number(entries.get("offset"))
    return Response.json({ ...first, total: changed ? 501 : 500, steps: rows.slice(from, from + 100) })
  })
  const fetch = get(), signal = new AbortController().signal
  vi.stubGlobal("window", { location: { origin: "https://portal.invalid" } })
  vi.stubGlobal("fetch", fetch)
  try {
    const path = "/portal/api/sessions/task-1?limit=100&offset=0"
    const all = await completeSteps(path, first, signal)
    expect(all.steps).toEqual(rows)
    expect(fetch).toHaveBeenCalledTimes(4)
    vi.stubGlobal("fetch", get(true))
    await expect(completeSteps(path, first, signal)).rejects.toThrow()
  } finally {
    vi.unstubAllGlobals()
  }
})
