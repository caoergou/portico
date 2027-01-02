import { createElement, type ReactElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, describe, expect, it, vi } from "vitest"
import { TooltipProvider } from "@/components/ui/tooltip"
import { I18nProvider } from "@/i18n"
import { en } from "@/i18n/en"
import { Volume } from "../traces"
import { RequestView } from "./request"
import { Results } from "./results"
import type { Summary, Trace } from "./data"

afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

const render = (node: ReactElement) =>
  renderToStaticMarkup(createElement(I18nProvider, null, createElement(TooltipProvider, { delayDuration: 0, children: node })))

const summary: Summary = { calls: 5, failed: 2, unknown: 0, buckets: [
  { time: "2026-12-18T01:00:00Z", end: "2026-12-18T02:00:00Z", calls: 3, failed: 0, unknown: 0 },
  { time: "2026-12-18T02:00:00Z", end: "2026-12-18T03:00:00Z", calls: 2, failed: 2, unknown: 0 },
] }
const activeWindow = { start: Date.parse(summary.buckets[0].time), end: Date.parse(summary.buckets[0].end) }

const sampleRows: Trace[] = [
  {
    request_id: "req_single_undef",
    time: "2026-12-18T01:00:00Z",
    user: "alice",
    capability: "model:gpt-5",
    requested_model: "gpt-5",
    status: "ok",
    latency_ms: 420,
    microdollars: 1500,
    currency: "USD",
  },
  {
    request_id: "req_single_one",
    time: "2026-12-18T01:30:00Z",
    user: "alice",
    capability: "model:gpt-5",
    requested_model: "gpt-5",
    status: "ok",
    latency_ms: 310,
    microdollars: 900,
    currency: "USD",
    attempts: [{ status: "ok", supplier_name: "OpenAI", http_status: 200, latency_ms: 300 }],
  },
  {
    request_id: "req_fallback",
    time: "2026-12-18T02:15:00Z",
    user: "bob",
    capability: "model:claude-sonnet-4-5",
    requested_model: "claude-sonnet-4-5",
    status: "ok",
    latency_ms: 1200,
    microdollars: 2400,
    currency: "USD",
    attempts: [
      { status: "error", supplier_name: "Anthropic A", http_status: 429, latency_ms: 200 },
      { status: "ok", supplier_name: "Bedrock B", http_status: 200, latency_ms: 950 },
    ],
  },
  {
    request_id: "req_retry",
    time: "2026-12-18T02:45:00Z",
    user: "bob",
    capability: "model:gpt-5",
    requested_model: "gpt-5",
    status: "error",
    latency_ms: 1800,
    microdollars: 0,
    currency: "USD",
    attempts: [
      { status: "error", account_name: "OpenAI", http_status: 502, latency_ms: 800 },
      { status: "error", account_name: "OpenAI", http_status: 502, latency_ms: 900 },
    ],
  },
  {
    request_id: "req_denied_no_egress",
    time: "2026-12-18T03:00:00Z",
    user: "carol",
    capability: "model:gpt-5",
    requested_model: "gpt-5",
    status: "denied",
    microdollars: 0,
    currency: "USD",
    price_source: "no_egress",
  },
]

describe("the list of requests and its chart", () => {
  const list = (rows: Trace[], names = new Map<string, string>(), locale = "en") => {
    vi.stubGlobal("localStorage", { getItem: () => locale })
    const html = render(createElement(Results, { rows, names, open: () => {} }))
    const text = (part: string) => part.replace(/<[^>]+>/g, "|").replace(/\|+/g, "|")
    const found = [...html.matchAll(/<tr[^>]*>.*?<\/tr>/g)].map(([tr]) => tr).slice(1).filter((tr) => !tr.includes("data-day="))
    return { html, heads: [...html.matchAll(/<th [^>]*>(.*?)<\/th>/g)].map((m) => m[1]),
      rows: found.map((tr) => ({ tr, text: text(tr), notes: text(tr.match(/<p data-notes[^>]*>(.*?)<\/p>/)?.[1] ?? ""), cells: [...tr.matchAll(/<td[^>]*>(.*?)<\/td>/g)].map((m) => text(m[1])) })) }
  }

  it("has a column for what tells requests apart, and no request ID, copy button or attempts column", () => {
    const { heads, rows } = list(sampleRows)
    expect(heads.map((h) => h.replace(/ \(UTC.*\)/, ""))).toEqual(["Time", "Member", "Model", "Client", "Tokens (in / out)", "Duration", "Cost"])
    expect(rows).toHaveLength(sampleRows.length)
    rows.forEach((row, i) => {
      const id = sampleRows[i].request_id
      expect(row.text).not.toContain(id)
      expect(row.tr).not.toContain("Copy")
      // A real link, so that the browser can copy its address.
      expect(row.tr).toMatch(new RegExp(`<a [^>]*href="/traces\\?id=${id}"`))
    })
  })

  it("tells two requests by one member to one model apart, with the client's address below its name", () => {
    const row = { ...sampleRows[1], client: "claude-code", client_version: "2.1.44", client_ip: "2001:0db8:85a3:0000:1234:8a2e:0370:7334",
      dims: [{ dim: "input_tokens", quantity: 1204, unit_price: 3e-6, currency: "USD", cost: 0.003612 }, { dim: "cache_read_tokens", quantity: 40000, unit_price: 3e-7, currency: "USD", cost: 0.012 },
        { dim: "output_tokens", quantity: 310, unit_price: 15e-6, currency: "USD", cost: 0.00465 }] }
    const other = { ...row, client_ip: "203.0.113.7", latency_ms: 8420, dims: [{ ...row.dims[0], quantity: 129, cost: 0.000387 }, { ...row.dims[2], quantity: 1, cost: 0.000001 }] }
    const [first, second] = list([row, other]).rows
    expect(first.cells.slice(3)).toEqual(["|Claude Code 2.1.44|2001:0db8:85a3:0000:1234:8a2e:0370:7334|", "41,204 / 310", "|310 ms|", "|$0.0203|"])
    expect(second.cells.slice(3)).toEqual(["|Claude Code 2.1.44|203.0.113.7|", "129 / 1", "|8.4 s|", "|$0.000388|"])
    // No address is cut, and below the table width the same facts stand under the model.
    expect(first.tr).toMatch(/<span [^>]*class="[^"]*truncate[^"]*"[^>]*>alice<\/span>/)
    expect(first.tr.match(/truncate/g)).toHaveLength(1)
    expect(first.tr).toContain('<span class="whitespace-nowrap">310 ms</span>')
    expect(first.cells[2]).toMatch(/\$0\.0203.*Claude Code 2\.1\.44 · 2001:0db8:85a3:0000:1234:8a2e:0370:7334.* · \|310 ms\| · 41,204 \/ 310 tokens/)
  })

  it("offers the place of an address without a word more in the row", () => {
    const row = { ...sampleRows[1], client: "codex", client_ip: "8.8.8.8" }
    const [bare, placed] = list([row, { ...row, client_ip_location: { country: "US", operator: "Google LLC" } }]).rows
    const words = (row: typeof bare) => row.text.replaceAll("|", "")
    expect(words(placed)).toBe(words(bare))
    expect(placed.tr.match(/<button[^>]*aria-haspopup="dialog"[^>]*>8\.8\.8\.8<\/button>/g)).toHaveLength(2)
    expect(bare.tr).not.toContain(">8.8.8.8</button>")
  })

  it("shows the name of a service account and marks it, also beside a namesake", () => {
    const row = { ...sampleRows[1], user: "svc_1", service_account: { name: "Report job" } }
    const { rows } = list([row, { ...sampleRows[1], user: "u1" }, { ...row, service_account: { deleted: true } }, { ...row, service_account: {} }], new Map([["u1", "Report job"]]))
    expect(rows.map((r) => r.cells[1])).toEqual(["|Report job| |Service account|", "|Report job|", "|Deleted service account| |svc_1|", "|Service account| |svc_1|"])
    expect(rows[0].cells[2]).toContain("Report job · Service account · ")
    expect(rows[0].text).not.toContain("svc_1")
  })

  it("marks a test of an administrator once, in place of the client, and names who ran it", () => {
    const { rows } = list([{ ...sampleRows[1], user: "u1", capability: "channel:probe/east", origin: "test" }], new Map([["u1", "Alex"]]))
    expect(rows[0].cells[1]).toBe("|Alex|")
    expect(rows[0].cells[2]).toContain("|Alex| · |Administrator test|")
    expect(rows[0].cells[3]).toBe("|Administrator test|")
  })

  it("adds a second line only when there is something to say", () => {
    const dims = [{ dim: "input_tokens", quantity: 5 }]
    const base = { ...sampleRows[1], dims }
    const { rows } = list([base, { ...sampleRows[2] }, { ...sampleRows[3], cause: "overloaded" }, { ...sampleRows[4], cause: "limit", charge: "not_billed", cost_status: "not_billed" },
      { ...base, guardrail_action: "redact_restore", redacted_count: 2 }, { ...base, guardrail_action: "audit", redacted_count: 2 },
      { ...base, charge: "unpriced", cost_status: "unpriced", cost_pending: true }, { ...base, status: "unknown", charge: "pending", cost_status: "ended", cost_pending: true },
      { ...base, status: "error", cause: "canceled" }, { ...base, status: "pending", charge: "pending", cost_status: "running" }])
    expect(rows.map((row) => row.notes)).toEqual(["",
      "|2 attempts, switched to a backup| #1 the account · HTTP 429 · 200 ms → #2 the account · HTTP 200 · 950 ms|".replaceAll("the account", en["status.account"]),
      "|Failed: Provider overloaded| · |2 attempts, same provider| #1 OpenAI · HTTP 502 · 800 ms → #2 OpenAI · HTTP 502 · 900 ms|",
      "|Refused: Limit reached| · Not sent to a provider", "2 redacted", "", "", "|Unconfirmed|",
      "|Canceled by the client|", "|In progress|"])
    // Success is a dot with a name for a screen reader. A canceled request has no alarming color.
    expect(rows[0].tr).toMatch(/bg-success"><\/span><span class="sr-only">Succeeded</)
    expect(rows[8].tr).toContain('rounded-full bg-muted-foreground"')
    expect(rows[8].tr).not.toMatch(/(bg|text)-destructive"/)
  })

  it("uses the gateway verdict for unsent requests and never invents an attempt", () => {
    const unsent = { ...sampleRows[0], status: "error", cause: "no_route", observed: { kind: "not_sent" }, charge: "not_billed", cost_status: "not_billed" }
    const { rows } = list([
      unsent, { ...unsent, attempts: [], skipped_channels: [{ reason: "cooldown" }] },
      { ...unsent, status: "denied" }, { ...unsent, observed: { kind: "not_recorded" } },
      sampleRows[0], sampleRows[1], sampleRows[2], { ...unsent, status: "pending", observed: { kind: "running" } },
    ])
    for (const row of rows.slice(0, 3)) {
      expect(row.notes).toContain("Not sent to a provider")
      expect(row.text).not.toContain("1 attempt")
      expect(row.cells[6]).toContain("Not billed")
    }
    for (const row of rows.slice(3, 5)) expect(row.notes).toContain("Attempts not recorded")
    // One attempt is the normal case, so only more are named.
    expect(rows[5].text).not.toContain("attempt")
    expect(rows[6].notes).toContain("2 attempts, switched to a backup")
    expect(rows[7].notes).not.toContain("Attempts not recorded")
    // Only calls of models record attempts.
    const others = list(["tool:web-search", "mcp:docs", "skill:notes"].map((capability) => ({ ...sampleRows[0], capability, observed: { kind: "ok" } })))
    for (const row of others.rows) expect(row.text).not.toContain("Attempts not recorded")
  })

  it("distinguishes a local rejection from an earlier provider reply", () => {
    const local = { status: "error", failure_stage: "not_sent" }
    const rejected = { ...sampleRows[0], status: "error", observed: { kind: "not_sent" } }
    const { rows } = list([
      { ...rejected, attempts: [local] },
      { ...rejected, attempts: [{ status: "error", http_status: 429 }, local] },
    ])
    expect(rows[0].notes).toContain("Not sent to a provider")
    expect(rows[0].text).not.toContain("1 attempt")
    expect(rows[1].notes).toContain("HTTP 429")
    expect(rows[1].text).not.toContain("Not sent to a provider")
  })

  it("reads unknown values as unknown and never as zero", () => {
    const { rows } = list([{ ...sampleRows[1], microdollars: undefined, latency_ms: undefined, charge: "pending", cost_status: "ended", cost_pending: true },
      { ...sampleRows[1], client: "none", dims: [{ dim: "input_tokens", quantity: 12004 }] }, { ...sampleRows[4], charge: "not_billed", cost_status: "not_billed" }])
    expect(rows[0].cells.slice(3)).toEqual(["|Client not recorded|", "|—|Unknown|", "|—|Unknown|", "|Pending|"])
    expect(rows[0].cells[2]).not.toMatch(/\b0\b/)
    expect(rows[1].cells.slice(3, 5)).toEqual(["|Client not provided|", "12,004 / —"])
    // Below the table width every fact keeps its place, with its name in the hidden text.
    expect(rows[0].cells[2]).toContain(" · |—|Duration: Unknown| · |— tokens|Tokens (in / out): Unknown|")
    expect(rows[1].cells[2]).toContain(" · |310 ms| · 12,004 / — tokens|")
    expect(rows[2].cells[2]).toContain(" · |—|Duration: Not sent to a provider| · |— tokens|Tokens (in / out): Not sent to a provider|")
    expect(rows[2].cells.slice(3)).toEqual(["|Client not recorded|", "|—|Not sent to a provider|", "|—|Not sent to a provider|", "|Not billed|"])
  })

  it("says the cost in the same words as the record", () => {
    const dims = [{ dim: "input_tokens", quantity: 5 }], priced = { dim: "output_tokens", quantity: 5, currency: "USD", cost: 0.02, unit_price: 0.004 }
    const base: Trace = { ...sampleRows[1], microdollars: undefined, currency: undefined, observed: { kind: "ok" } }
    const cases: [Partial<Trace>, string][] = [
      [{ dims, charge: "unpriced", cost_status: "unpriced", cost_pending: true }, "Unpriced"],
      [{ dims: [priced, { ...dims[0], price_status: "unknown" }], charge: "unpriced", cost_status: "unpriced", cost_pending: true }, "$0.02 + Unpriced"],
      [{ charge: "pending", cost_status: "no_usage", cost_pending: true }, "Pending"],
      [{ dims: [priced, dims[0]], charge: "pending", cost_status: "ended", cost_pending: true }, "$0.02 + Pending"],
      [{ status: "pending", charge: "pending", cost_status: "running", cost_pending: true }, "Pending"],
      [{ attempts: [], status: "denied", charge: "not_billed", cost_status: "not_billed", observed: { kind: "not_sent" } }, "Not billed"],
      [{ charge: "not_billed", cost_status: "not_billed", status: "error", attempts: [{ status: "error", http_status: 400, request_line: "POST https://api.example.com/v1/chat/completions" }], observed: { kind: "http_error" } }, "Not billed"],
      [{}, "Unknown"],
      [{ microdollars: 0, currency: "USD" }, "$0.00"],
    ]
    for (const [change, cost] of cases) {
      const row = { ...base, ...change }
      const shown = list([row]).rows[0]
      expect(shown.cells.at(-1), cost).toBe(`|${cost}|`)
      // Said once, and quietly unless it is an amount.
      expect(shown.notes, cost).not.toMatch(/cost|unpriced|pending|usage|early/i)
      expect(shown.tr.match(/<span class="([^"]*)">[^<]*<\/span><\/td><\/tr>$/)?.[1], cost).toBe(cost === "$0.00" ? "" : "text-muted-foreground")
      const record = render(createElement(RequestView, { row, names: new Map() })).replace(/<[^>]+>/g, "|").replace(/\|+/g, "|")
      expect(record, cost).toMatch(new RegExp(`\\|(Cost|Total)\\|${cost.replace(/[$+.]/g, "\\$&")}\\|`))
    }
  })

  it("labels estimated charges for the full selection and the individual time bucket", () => {
    const buckets = [{ ...summary.buckets[0], estimated_requests: 1 }, { ...summary.buckets[1], estimated_requests: 1 }]
    const html = render(createElement(Volume, { summary: { ...summary, estimated_requests: 2, buckets } }))
    expect(html).toContain("Includes 2 estimated charges")
    expect(html).toContain("Includes 1 estimated charge")
  })

  it("renders interactive Volume histogram bars with peak/granularity label, legend, and active window clear control", () => {
    const html = render(
      createElement(Volume, {
        summary,
        activeWindow,
        onSelectWindow: () => {},
      }),
    )
    expect(html).toContain('type="button"')
    expect(html).toContain('aria-pressed="true"')
    expect(html).toContain('aria-pressed="false"')
    expect(html).toContain("Peak ")
    expect(html).toContain("each bar is 1 hour")
    expect(html).not.toContain("buckets")
    const oneDay = render(createElement(Volume, { summary: { ...summary, buckets: [{ ...summary.buckets[0], end: "2026-12-19T01:00:00Z" }] } }))
    expect(oneDay).toMatch(/each bar is 1 day(?!s)/)
    expect(html).toContain("Clear window")
    expect(html).toContain("Succeeded")
    expect(html).toContain("</span>Failed<")
    // A color that no bar has is not explained.
    expect(html).not.toContain("Canceled / refused")
    expect(render(createElement(Volume, { summary: { ...summary, failed: 0, stopped: 2 } }))).toContain("</span>Canceled / refused<")
  })

  it("keeps a week of daily bars on a phone without a horizontal scrollbar", () => {
    const at = (day: number) => new Date(Date.UTC(2026, 11, day)).toISOString()
    const buckets = Array.from({ length: 7 }, (_, i) => ({ time: at(1 + i), end: at(2 + i), calls: i + 1, failed: 0, unknown: 0 }))
    const html = render(createElement(Volume, { summary: { calls: 28, failed: 0, unknown: 0, buckets } }))
    const row = html.match(/<div class="flex w-full justify-between[^"]*"/)?.[0] ?? ""
    expect(row).toContain("max-sm:w-max")
    // Seven 44px bars and six 2px gaps fit the 329px content width left by the page padding at 375px.
    expect(row).toContain("max-sm:gap-0.5")
  })

  it("uses the same opaque colors for each request outcome and its legend", () => {
    const counts = { calls: 3, failed: 1, unknown: 1 }
    const html = render(createElement(Volume, { summary: { ...counts, buckets: [{ ...summary.buckets[0], ...counts }] } }))
    for (const color of ["success", "chart-2", "destructive"]) {
      expect(html).toContain(`fill-${color}"`)
      expect(html).toContain(`bg-${color}"`)
    }
  })

  it("keeps the selected period in sight when the bars get another width", () => {
    // Showing tests can add older requests, and one bar then covers more time.
    const at = (hour: number) => new Date(Date.UTC(2026, 11, 1, hour)).toISOString()
    const bars = (size: number, count: number) => Array.from({ length: count }, (_, i) => ({ time: at(i * size), end: at((i + 1) * size), calls: 1, failed: 0, unknown: 0 }))
    const dimmed = (size: number, count: number, from: number, to: number) => {
      const html = render(createElement(Volume, { summary: { calls: count, failed: 0, unknown: 0, buckets: bars(size, count) },
        activeWindow: { start: Date.parse(at(from)), end: Date.parse(at(to)) }, onSelectWindow: () => {} }))
      return [...html.matchAll(/<button[^>]*aria-pressed[^>]*>/g)].map(([tag]) => tag.includes("opacity-40"))
    }
    expect(dimmed(1, 4, 2, 3)).toEqual([true, true, false, true])
    expect(dimmed(6, 3, 7, 8)).toEqual([true, false, true])
    expect(dimmed(1, 4, 1, 3)).toEqual([true, false, false, true])
  })

  it("renders localized zh-CN labels for columns, attempts and the volume histogram", () => {
    vi.stubGlobal("localStorage", { getItem: () => "zh-CN" })
    const html = render(
      createElement("div", null,
        createElement(Volume, {
          summary,
          activeWindow,
          onSelectWindow: () => {},
        }),
        createElement(Results, { rows: sampleRows, names: new Map(), open: () => {} }),
      ),
    )
    expect(html).toContain("Token（输入 / 输出）")
    expect(html).toContain('<span class="whitespace-nowrap">1.2 秒</span>')
    expect(html).toContain("2 次尝试，切换到备用")
    expect(html).toContain("2 次尝试，同一供应商")
    expect(html).toContain("峰值 ")
    expect(html).toContain("每根柱代表 1 小时")
    expect(html).not.toContain("分桶")
    expect(html).toContain("清除时段")
  })
})
