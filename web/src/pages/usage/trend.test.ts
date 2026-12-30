import { CostTable } from "./cost-table"
import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { expect, it } from "vitest"
import { I18nProvider } from "@/i18n"
import { Trend } from "./trend"
import type { Bucket } from "./data"

const day: Bucket = { label: "2026-12-12", models: new Map(), cost: {}, calls: 1, pending_cost_rows: 0, tokens: null }
function render(data: Partial<Bucket>) {
  const trend = createElement(Trend, { buckets: [{ ...day, ...data }] })
  return renderToStaticMarkup(createElement(I18nProvider, { children: trend }))
}

it("preserves unknown, zero and pending costs in the accessible chart without non-proportional stretching", () => {
  // Nothing to plot: a sentence instead of an empty chart, and no "Peak —".
  const unknown = render({ unpriced_rows: 1 })
  expect(unknown).toContain("No priced spending in this period.")
  expect(unknown).toContain("Requests without a known cost: 1.")
  expect(unknown).not.toContain("Peak")
  expect(unknown).not.toContain("<svg")
  expect(render({ cost: { USD: 0 } })).toContain("No priced spending in this period.")
  // A day without requests spent nothing.
  expect(render({ calls: 0 }).split("<table")[1]).toContain("$0.00")
  expect(render({ cost: { USD: 8.9 } })).toContain("Peak $8.90")
  expect(render({ cost: { USD: 8.9 } })).not.toContain("View chart data")
  const html = render({ cost: { USD: 1 }, pending_cost_rows: 1, models: new Map([["test", 1]]) })
  expect(html).not.toContain('preserveAspectRatio="none"')
  expect(html).not.toContain("<details")
  expect(html).toContain('class="sr-only"')
  expect(html).toContain("$1.00 + Pending")
  expect(html.split("<table")[1]).toContain("test")
})

it("explains that a plotted amount can include a partially priced request", () => {
  const html = render({ cost: { USD: 0.14 }, unpriced_rows: 1 })
  expect(html).toContain("Includes requests with unknown or partial costs")
  expect(html).toContain("$0.14 + Unpriced")
})

it("limits the color key to six models, without double counting the rest", () => {
  const models = new Map(Array.from({ length: 8 }, (_, i) => ["model-" + i, i + 1]))
  const html = render({ models, cost: { USD: 36 } }).split("<table")[1]
  expect(html).toContain("model-7")
  expect(html).not.toContain("model-1")
  expect(html).toMatch(/Other.*\$3\.00/)
  expect(render({ models, cost: { EUR: 36 } })).not.toContain("model-7")
})

it("keeps the model colors of a day whose parts add up with a rounding error", () => {
  const models = new Map([["a", 4.31], ["b", 2.77], ["c", 1.09], ["d", 0.53]])
  // 579 requests added in another order differed by this much. No part is lost and none is made up.
  for (const error of [-5e-15, 5e-15]) {
    const html = render({ models, cost: { USD: 8.7 * (1 + error) } })
    for (const color of [1, 2, 3, 4]) expect(html.split("<table")[0]).toContain(`fill="var(--chart-${color})"`)
    expect(html).not.toContain("Other")
  }
})

it("names the clock of its hours in the heading, the hour and nowhere twice for a day", () => {
  const draw = (label: string) => renderToStaticMarkup(createElement(I18nProvider, {
    children: createElement(Trend, { buckets: [{ ...day, label, cost: { USD: 1 } }], zone: "UTC+8" }),
  }))
  expect(draw("10:00")).toContain("Peak $1.00 · UTC+8</p>")
  expect(draw("10:00")).toContain("<title>10:00 UTC+8\n")
  expect(draw("2026-12-12").split("<svg")[1].split("</svg")[0]).not.toContain("UTC")
})

it("renders the visible chart legend and labels all 7 days on a 7-day chart", () => {
  const sevenDays: Bucket[] = Array.from({ length: 7 }, (_, i) => ({
    ...day,
    label: `2026-12-${String(10 + i).padStart(2, "0")}`,
    cost: { USD: i + 1 },
    models: new Map([["alpha", i + 0.5], ["beta", 0.5]]),
  }))
  const html = renderToStaticMarkup(createElement(I18nProvider, { children: createElement(Trend, { buckets: sevenDays }) }))
  expect(html).toContain('aria-label="Chart legend"')
  expect(html).toContain("bg-chart-1")
  expect(html).toContain("bg-chart-2")
  const svg = html.split("<svg")[1].split("</svg>")[0]
  // All 7 days must be labeled on the X axis.
  const axisLabels = [...svg.matchAll(/<text[^>]*text-anchor="middle"[^>]*>([^<]+)<\/text>/g)].map(m => m[1])
  expect(axisLabels).toHaveLength(7)
})

it("exposes a single tab stop on the plotted chart container instead of per bar", () => {
  const twoDays: Bucket[] = [
    { ...day, label: "2026-12-10", cost: { USD: 1 }, models: new Map([["alpha", 1]]) },
    { ...day, label: "2026-12-11", cost: { USD: 2 }, models: new Map([["alpha", 2]]) },
  ]
  const html = renderToStaticMarkup(createElement(I18nProvider, { children: createElement(Trend, { buckets: twoDays }) }))
  expect(html.match(/tabindex="0"/g)).toHaveLength(1)
  expect(html).not.toContain("focus:outline-hidden")
  expect(html).toContain("focus-visible:outline-ring")
  expect(html).toContain('role="group"')
  expect(html).toContain('<p class="sr-only" aria-live="polite" aria-atomic="true"></p>')
  const svg = html.split("<svg")[1].split("</svg>")[0]
  expect(svg).not.toContain('tabindex="0"')
})

it("shows an unknown search fee without inventing a quantity", () => {
  const table = createElement(CostTable, { dims: [{ dim: "unpriced_search_fee", quantity: 1, price_status: "unknown" }], cost: "—" })
  const html = renderToStaticMarkup(createElement(I18nProvider, { children: table }))
  expect(html).toContain("Search fee")
  expect(html).not.toContain(">1<")
})
