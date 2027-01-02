import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { describe, expect, it, vi } from "vitest"
import { TooltipProvider } from "@/components/ui/tooltip"
import { I18nProvider } from "@/i18n"
import { validDetail, validLive, type ContextCliff, type LiveList, type Step, type Summary } from "./data"
import { Diagnostics, Timeline } from "./timeline"

const step: Step = {
  request_id: "one", at: "2026-12-13T01:00:00Z", model: "public", status: "ok",
  latency_ms: 9, retries: 0, failovers: 0, microdollars: null, cost_pending: true,
}
const row: Summary = {
  id: "sample", source: "header", started_at: step.at, last_at: step.at, model: step.model,
  requests: 5, errors: 0, denied: 0, retries: 0, failovers: 0, latency_ms: 11, ttft_p50_ms: null,
  cost_microdollars: null, pending_cost_rows: 1, unpriced_rows: 1, most_expensive_request_id: null,
  cache_savings_microdollars: null, cache_savings_pending: 1, estimated_extra_microdollars: null,
  cache_reports: 2, cache_input_reports: 1, total_turns: 5, cache_input_fraction: 0,
  sample_coverage: 0.2, cache_health: "insufficient",
}
const cliff: ContextCliff = {
  status: "approaching", model: "first", input_tokens: 232000, threshold_tokens: 272000,
}

function render(session: Summary, steps?: Step[]) {
  const content = steps
    ? createElement(Timeline, { data: { session, steps, total: steps.length }, start: 0, open: vi.fn() })
    : createElement(Diagnostics, { row: session })
  return renderToStaticMarkup(createElement(I18nProvider, { children: createElement(TooltipProvider, { children: content }) }))
}

describe("session health", () => {
  it("shows paired turns over all turns and a real zero hit rate without inferring a warning or price", () => {
    const live = render(row), timeline = render(row, [step])
    expect(live).toContain("1/5 turns · 20% coverage")
    expect(live).toContain("Not enough samples")
    expect(live).toContain("Cache hit rate 0%")
    expect(timeline).toContain("1 of 5 requests reported cache data")
    expect(timeline).toContain("0% of input from cache")
    expect(timeline).not.toContain("20% coverage")
    for (const html of [live, timeline]) {
      expect(html).not.toContain("Cache hits")
      expect(html).not.toMatch(/1\/2 turns|degraded|Low cache|\$0|data-context-cliff/)
    }
    const missing = render({ ...row, cache_input_reports: 0, cache_input_fraction: null, sample_coverage: 0 })
    expect(missing).toContain("0/5 turns · 0% coverage")
    expect(missing).toContain("Cache hit rate —")
    expect(missing).not.toContain("Cache hits")
    expect(missing).not.toContain("Cache hit rate 0%")
  })

  it("uses only the latest projected model for diagnostics across switches", () => {
    const switched = { ...row, model: "first", diagnostic_model: "last" }
    for (const html of [render(switched), render(switched, [step])]) {
      expect(html).toContain("Latest model · last")
      expect(html).not.toContain("Latest model · first")
    }
    expect(render(row)).toContain("Latest model · —")
    expect(render({ ...row, context_cliff: cliff })).toContain("Latest model · first")
  })

  it("displays the server verdict and reason without applying local cutoffs", () => {
    const samples = { ...row, cache_reports: 5, cache_input_reports: 5, sample_coverage: 1, cache_input_fraction: 0.5 }
    expect(render({ ...samples, cache_health: "normal" })).toContain("Cache normal")
    const degraded = { ...samples, cache_health: "degraded" as const }
    expect(render({ ...degraded, cache_health_reason: "low_hit_rate" })).toContain("Low cache hit rate")
    expect(render({ ...degraded, cache_health_reason: "sudden_drop" })).toContain("Cache hit rate dropped")
    const timeline = render({ ...degraded, cache_health_reason: "low_hit_rate", cache_warning_since: 5 }, [step])
    expect(timeline).toContain("Low cache hit rate since step 5")
    expect(timeline).not.toMatch(/coverage|Refused · 0|Retries · 0|Backup switches · 0/)
  })

  it("uses each step's evidence without copying the latest threshold onto past or unknown models", () => {
    const latest = { ...cliff, status: "triggered" as const, model: "<img src=x>", input_tokens: 120, threshold_tokens: 100 }
    const summary = { ...row, context_cliff: latest }
    expect(render(summary)).toContain("120 input tokens · Threshold 100 tokens · Model &lt;img src=x&gt;")
    const html = render(summary, [
      { ...step, context_cliff: cliff }, { ...step, request_id: "two" },
      { ...step, request_id: "three", context_cliff: latest },
    ])
    const [, first, missing, last] = html.split("<li>")
    expect(first).toContain('data-context-cliff="approaching"')
    expect(first).toContain("232,000 input tokens · Threshold 272,000 tokens · Model first")
    expect(missing).not.toContain("data-context-cliff")
    expect(last).toContain('data-context-cliff="triggered"')
    expect(last).not.toContain("272,000")
    expect(html).not.toMatch(/<img|\$0/)
  })

  it("rejects invalid sample units and malformed threshold evidence in live and historical data", () => {
    const live = (changes: Partial<Summary>): LiveList => ({
      total: 1, sessions: [{ ...row, state: "passive_observed", in_flight: 0, cost_pending: true, ...changes }],
    })
    expect(validLive(live({ context_cliff: cliff }))).toBe(true)
    expect(validLive(live({ cache_input_reports: 0, sample_coverage: 0 }))).toBe(false)
    expect(validLive(live({ cache_input_fraction: null }))).toBe(false)
    expect(validLive(live({ cache_input_reports: 0, sample_coverage: 0, cache_input_fraction: null }))).toBe(true)
    expect(validLive(live({ sample_coverage: 1 }))).toBe(false)
    expect(validLive(live({ diagnostic_model: "" }))).toBe(false)
    for (const bad of [{ total_turns: 1 }, { cache_input_reports: 6 }, { sample_coverage: 20 }, { sample_coverage: -1 }]) {
      expect(validLive(live(bad))).toBe(false)
    }
    for (const bad of [{ model: "" }, { threshold_tokens: 0 }, { threshold_tokens: 2 ** 53 }, { input_tokens: -1 }]) {
      const context_cliff = { ...cliff, ...bad }
      expect(validLive(live({ context_cliff }))).toBe(false)
      expect(validDetail({ session: row, total: 1, steps: [{ ...step, context_cliff }] }, row)).toBe(false)
    }
  })
})
