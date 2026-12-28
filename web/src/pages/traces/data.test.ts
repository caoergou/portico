import { describe, expect, it } from "vitest"
import { auditPath, selectedWindow, bill, exact, isExactRequestId, outcome, usesDefaultRange, validAudit, validRequests, type RequestList, type Trace } from "./data"

const row: Trace = {
  request_id: "req+alpha/2", user: "sam", capability: "model:managed/small", status: "ok", time: "2026-11-13T11:00:00Z",
  attempts: [
    { status: "error", http_status: 429, connection_id: "a", latency_ms: 0 },
    { status: "ok", http_status: 200, connection_id: "b", dims: [{ dim: "input_tokens", quantity: 1, cost: .04, currency: "USD" }] },
  ],
  dims: [{ dim: "input_tokens", quantity: 1, cost: .04, currency: "USD" }],
}

describe("admin request history", () => {
  it("restores a chart window separately from the date filters and keeps it in the CSV", () => {
    const start = "2026-11-13T11:00:00Z", end = "2026-11-13T12:00:00Z"
    const q = new URLSearchParams({ from: "2026-11-01", since: start, until: end, page: "2", type: "mcp", cost: "unknown" })
    const bar = selectedWindow(q)
    expect(bar).toEqual({ start: Date.parse(start), end: Date.parse(end) })
    const csv = new URLSearchParams(auditPath(q, true, 1, bar)?.split("?")[1])
    expect(Object.fromEntries(csv)).toEqual({ from: "2026-11-01", type: "mcp", cost: "unknown",
      since: "2026-11-13T11:00:00.000Z", until: "2026-11-13T12:00:00.000Z" })
    for (const since of ["", "bad", "2026-11-13", "2026-11-31T09:00:00Z", end]) {
      expect(selectedWindow(new URLSearchParams({ since, until: end }))).toBeNull()
    }
    expect(selectedWindow(new URLSearchParams({ since: start }))).toBeNull()
  })

  it("sends every filter for the list and the CSV, and isolates ID lookups, including tests", () => {
    const q = new URLSearchParams("user=sam&from=2026-11-01&status=ok&multiple=1&model=small&account=b")
    const filters = "user=sam&status=ok&from=2026-11-01&model=small&account=b&multiple=1"
    expect(auditPath(q)).toBe("/admin/api/audit?limit=50&include_config=0&" + filters)
    expect(auditPath(q, true)).toBe("/admin/api/audit.csv?" + filters)
    const bar = { start: Date.parse("2026-11-13T11:00:00Z"), end: Date.parse("2026-11-13T12:00:00Z") }
    const window = "&since=2026-11-13T11%3A00%3A00.000Z&until=2026-11-13T12%3A00%3A00.000Z"
    expect(auditPath(q, false, 2, bar)).toBe("/admin/api/audit?limit=50&include_config=0&" + filters + window + "&offset=100")
    expect(auditPath(q, true, 2, bar)).toBe("/admin/api/audit.csv?" + filters + window)
    expect(auditPath(new URLSearchParams("client=other&ip=2001:db8::9"), true)).toBe("/admin/api/audit.csv?client=other&ip=2001%3Adb8%3A%3A9")
    expect(auditPath(new URLSearchParams("origin=test&model=small"))).toBe("/admin/api/audit?limit=50&include_config=0&model=small&origin=test")
    expect(auditPath(new URLSearchParams("origin=all"), true)).toBe("/admin/api/audit.csv?origin=all")
    expect(auditPath(new URLSearchParams("q=%20Alex%20"))).toBe("/admin/api/audit?limit=50&include_config=0&q=Alex")
    q.set("id", row.request_id)
    expect(auditPath(q)).toBe("/admin/api/audit?request_id=req%2Balpha%2F2&limit=1&include_config=0")
    const probe = { ...row, capability: "channel:probe/account", origin: "test", attempts: [] }
    expect(exact([probe], row.request_id)).toBe(probe)
    expect(exact([row], "req")).toBeUndefined()
    expect(exact([{ ...probe, capability: "tool:x", origin: "client" }], row.request_id)).toMatchObject({ capability: "tool:x" })
    for (const invalid of ["from=2025-02-29", "to=2026-09-31", "from=2026-10-10&to=2026-10-09"]) {
      expect(auditPath(new URLSearchParams(invalid))).toBeNull()
    }
  })

  it("applies default bounds when no range is specified, while preserving range=all, explicit bounds, and exact ID lookups", () => {
    const bounds = { from: "2026-12-17T00:00:00Z", to: "2026-12-24T00:00:00Z" }
    const dayStart = Date.parse("2026-12-23T00:00:00Z")

    expect(usesDefaultRange(new URLSearchParams())).toBe(true)
    expect(usesDefaultRange(new URLSearchParams("status=error&model=small"))).toBe(true)
    expect(usesDefaultRange(new URLSearchParams("range=all"))).toBe(false)
    expect(usesDefaultRange(new URLSearchParams("range=custom"))).toBe(false)
    expect(usesDefaultRange(new URLSearchParams("from=2026-12-01"))).toBe(false)
    expect(usesDefaultRange(new URLSearchParams("to=2026-12-15"))).toBe(false)

    // Default poll includes 7d bounds, include_config=0, and day_start.
    const defaultPoll = new URLSearchParams(auditPath(new URLSearchParams(), false, 0, null, dayStart, bounds)!.split("?")[1])
    expect(Object.fromEntries(defaultPoll)).toEqual({
      limit: "50",
      include_config: "0",
      from: bounds.from,
      to: bounds.to,
      day_start: "2026-12-23T00:00:00.000Z",
    })

    // Default CSV inherits the same bounded window and omits include_config.
    const defaultCSV = new URLSearchParams(auditPath(new URLSearchParams("model=small"), true, 0, null, undefined, bounds)!.split("?")[1])
    expect(Object.fromEntries(defaultCSV)).toEqual({
      from: bounds.from,
      to: bounds.to,
      model: "small",
    })

    // Explicit range=all sends no from/to bounds on list or CSV.
    const allPoll = new URLSearchParams(auditPath(new URLSearchParams("range=all&status=error"), false, 0, null, dayStart, bounds)!.split("?")[1])
    expect(Object.fromEntries(allPoll)).toEqual({
      limit: "50",
      include_config: "0",
      status: "error",
      day_start: "2026-12-23T00:00:00.000Z",
    })
    expect(auditPath(new URLSearchParams("range=all&status=error"), true, 0, null, undefined, bounds)).toBe("/admin/api/audit.csv?status=error")

    // Exact request_id lookup is never bounded by defaultBounds.
    expect(auditPath(new URLSearchParams("id=req_old_123"), false, 0, null, dayStart, bounds)).toBe(
      "/admin/api/audit?request_id=req_old_123&limit=1&include_config=0",
    )
  })

  it("keeps a saved bar outside the default period, and takes empty bounds for none", () => {
    const bounds = { from: "2026-12-17T00:00:00Z", to: "2026-12-24T00:00:00Z" }
    const sent = (q: URLSearchParams, csv: boolean) => Object.fromEntries(new URLSearchParams(auditPath(q, csv, 0, selectedWindow(q), undefined, bounds)!.split("?")[1]))
    const bar = { since: "2026-10-05T00:00:00.000Z", until: "2026-10-06T00:00:00.000Z" }
    for (const csv of [false, true]) {
      const list = csv ? {} : { limit: "50", include_config: "0" }
      expect(sent(new URLSearchParams(bar), csv)).toEqual({ ...list, ...bar })
      // Only a valid bar counts.
      expect(sent(new URLSearchParams({ since: bar.since }), csv)).toEqual({ ...list, ...bounds })
      expect(sent(new URLSearchParams({ since: bar.until, until: bar.since }), csv)).toEqual({ ...list, ...bounds })
      expect(sent(new URLSearchParams("from=&to="), csv)).toEqual({ ...list, ...bounds })
    }
    expect(usesDefaultRange(new URLSearchParams(bar))).toBe(false)
    expect(usesDefaultRange(new URLSearchParams("from=&to="))).toBe(true)
  })

  it("recognizes exact request ID formats and rejects member or model filter terms on Enter", () => {
    expect(isExactRequestId("0123456789abcdef")).toBe(true)
    expect(isExactRequestId("A1B2C3D4E5F60718")).toBe(true)
    expect(isExactRequestId("req_01J9XYZabc+1/2-3.4")).toBe(true)
    expect(isExactRequestId("  req_abc123  ")).toBe(true)
    expect(isExactRequestId("req-trace-402-budget")).toBe(true)
    expect(isExactRequestId("alice")).toBe(false)
    expect(isExactRequestId("gpt-5")).toBe(false)
    expect(isExactRequestId("claude-sonnet-4-5")).toBe(false)
    expect(isExactRequestId("")).toBe(false)
  })

  it("uses the one request total", () => {
    expect(bill(row)).toEqual({ cost: { USD: .04 }, pending: false, unbilled: false })
    expect(bill({ ...row, microdollars: 1234, currency: "USD" }).cost.USD).toBe(.001234)
    // The gateway says whether a request was billed; the page does not work it out.
    expect(bill({ ...row, status: "denied", attempts: [], dims: [], cost_pending: true, charge: "not_billed", cost_status: "not_billed" }).unbilled).toBe(true)
    expect(bill({ ...row, status: "error", attempts: [], dims: [], cost_pending: true, charge: "not_billed", cost_status: "not_billed" }).unbilled).toBe(true)
    expect(bill({ ...row, status: "error", attempts: [], dims: [], cost_pending: true }).unbilled).toBe(false)
    expect(bill({ ...row, status: "denied", attempts: [] }).unbilled).toBe(false)
    expect(outcome("inflight")).toBe("pending")
  })

  it("keeps zero, sub-cent, missing and multi-currency amounts separate", () => {
    const d = { dim: "input_tokens", quantity: 0 }
    expect(bill({ ...row, dims: [{ ...d, cost: 0, currency: "USD" }, { ...d, price_status: "unknown" },
      { ...d, cost: 1e-8, currency: "EUR" }, { ...d, cost: .2, currency: "EUR" }] }))
      .toEqual({ cost: { USD: 0, EUR: .20000001 }, pending: true, unbilled: false })
  })

  it("rejects damaged rows", () => {
    expect(validAudit({ rows: [row], matched: 1 })).toBe(true)
    expect(validAudit({ rows: [{ ...row, cause: "balance_exhausted", attempts: [{ status: "error", failure_class: "balance_exhausted", http_status: 402 }] }], matched: 1 })).toBe(true)
    expect(validAudit({ rows: [{ ...row, attempts: [{ status: "error", failure_class: 42 as unknown as string }] }], matched: 1 })).toBe(false)
    expect(validAudit({ rows: [{...row, attempts: [{ status: "ok", latency_ms: -1 }] }], matched: 1 })).toBe(false)
    expect(validAudit({ rows: [], matched: 0 })).toBe(true)
    expect(validAudit(undefined)).toBe(false)
  })

  it("rejects a list without a usable summary or choices", () => {
    const bucket = { time: "2026-11-13T11:00:00Z", end: "2026-11-13T12:00:00Z", calls: 1, failed: 0, unknown: 0 }
    const page: RequestList = { rows: [row], matched: 1, summary: { calls: 1, failed: 0, unknown: 0, buckets: [bucket] },
      choices: { models: ["small"], accounts: [{ id: "a", name: "First" }] } }
    expect(validRequests(page)).toBe(true)
    expect(validRequests({ rows: [row], matched: 1 } as unknown as RequestList)).toBe(false)
    expect(validRequests({ ...page, hidden_tests: 12, unknown_origin: 0 })).toBe(true)
    for (const broken of [{ hidden_tests: -1 }, { unknown_origin: "3" }]) expect(validRequests({ ...page, ...broken } as unknown as RequestList)).toBe(false)
    expect(validRequests({ ...page, summary: { ...page.summary, failed: -1 } })).toBe(false)
    expect(validRequests({ ...page, summary: { ...page.summary, buckets: [{ ...bucket, end: bucket.time }] } })).toBe(false)
    expect(validRequests({ ...page, choices: { models: ["small"], accounts: [{ id: "a" }] } } as unknown as RequestList)).toBe(false)
  })
})
