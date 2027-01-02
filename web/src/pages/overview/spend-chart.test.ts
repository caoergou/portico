import { createElement as h } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { describe, expect, it, vi } from "vitest"

import { I18nProvider } from "@/i18n"
import { setDisplayCurrency } from "@/lib/currency"
import type { DailyBucket } from "./overview-data"
import { SpendChart } from "./spend-chart"

vi.mock("./use-width", () => ({ useWidth: () => [{ current: null }, 600] }))

const days: DailyBucket[] = [
  {
    day: "2026-12-07",
    calls: 2,
    errors: 0,
    cost: { USD: 1.5 },
    pending_cost_rows: 0,
    by_capability: { "model:managed/alpha": 1.5 },
  },
  {
    day: "2026-12-08",
    calls: 3,
    errors: 1,
    cost: { USD: 0.5 },
    pending_cost_rows: 1,
    by_capability: { "model:managed/alpha": 0.5 },
  },
]

function render(data: DailyBucket[], bucket: "day" | "week" = "day", locale = "en") {
  vi.stubGlobal("localStorage", { getItem: () => locale })
  return renderToStaticMarkup(h(I18nProvider, null, h(SpendChart, { days: data, bucket })))
}

describe("SpendChart accessibility", () => {
  it("exposes a single tab stop with group semantics and focus-visible ring", () => {
    const html = render(days)
    expect(html.match(/tabindex="0"/g)).toHaveLength(1)
    expect(html).toContain('role="group"')
    expect(html).toContain('aria-label="Daily spend trend"')
    expect(html).toContain("focus-visible:outline-ring")
    expect(html).not.toContain("focus:outline-hidden")
    expect(html).toContain('<p class="sr-only" aria-live="polite" aria-atomic="true"></p>')

    const weekly = render(days, "week")
    expect(weekly).toContain('aria-label="Weekly spend trend"')
  })

  it("omits the tab stop when empty and preserves the sr-only data table", () => {
    const empty = render([])
    expect(empty).not.toContain('tabindex="0"')
    expect(empty).toContain("No requests in this range")

    const html = render(days)
    expect(html).toContain('<table class="sr-only">')
    expect(html).toContain("<th>Day</th><th>Spent</th><th>Requests</th><th>Failed</th>")
    expect(html).toContain("<td>$1.50</td><td>2</td><td>0</td>")
  })
})

describe("SpendChart scale", () => {
  function ticks(usd: number, bucket: "day" | "week" = "day", locale = "en") {
    const day = { ...days[0], cost: { USD: usd }, by_capability: { "model:managed/alpha": usd } }
    const svg = render([day], bucket, locale).split("</svg>")[0]
    return Array.from(svg.matchAll(/<text [^>]*text-anchor="end"[^>]*>([^<]+)<\/text>/g), ([, label]) => label.replace("&lt;", "<"))
      .filter((label) => !label.includes("/"))
  }

  it("keeps both ends when the midpoint would repeat a sub-cent label", () => {
    expect(ticks(0.004)).toEqual(["$0.00", "< $0.01"])
    expect(ticks(0.000001, "week")).toEqual(["$0.00", "< $0.01"])
    expect(ticks(0.01)).toEqual(["$0.00", "< $0.01", "$0.01"])
    expect(ticks(2)).toEqual(["$0", "$1", "$2"])
  })

  it("distinguishes a tiny positive amount from zero after display conversion", () => {
    setDisplayCurrency({ display: "CNY", rates: { CNY: 0.125 } })
    try {
      expect(ticks(0.0005, "day", "zh-CN")).toEqual(["0.00", "< 0.01"])
      expect(ticks(0.0125)).toEqual(["0.00", "0.05", "0.10"])
    } finally {
      setDisplayCurrency(undefined)
    }
  })
})

describe("SpendChart legend, colors and day zone", () => {
  const modelDay = (models: Record<string, number>): DailyBucket => ({
    day: "2026-12-07",
    calls: 1,
    errors: 0,
    cost: { USD: Object.values(models).reduce((sum, usd) => sum + usd, 0) },
    pending_cost_rows: 0,
    by_capability: Object.fromEntries(Object.entries(models).map(([name, usd]) => [`model:managed/${name}`, usd])),
  })
  const MODEL_DOT = /<span aria-hidden="true" class="size-2\.5 shrink-0 rounded-full bg-(chart-[^"]+)"><\/span><span class="truncate font-mono text-foreground">([^<]+)<\/span>/g
  const modelColors = (html: string) =>
    new Map([...html.matchAll(MODEL_DOT)].map(([, dot, model]) => [model, dot]))

  it("explains hatched bars in the legend in both languages", () => {
    const html = render(days)
    expect(html).toContain('aria-label="Spend chart legend"')
    expect(html).toMatch(/<ul aria-label="Spend chart legend"[^>]*>.*Includes requests with unknown cost.*<\/ul>/)
    expect(html).toMatch(/<pattern id="[^"]*-legend"/)
    expect(render(days, "day", "zh-CN")).toContain("含费用未知的请求")
    const clean = days.map((day) => ({ ...day, pending_cost_rows: 0 }))
    expect(render(clean)).not.toContain("Includes requests with unknown cost")
  })

  it("keeps a model's color when a range filter changes its rank", () => {
    const before = modelColors(render([modelDay({ alpha: 5, beta: 4, gamma: 3 })]))
    const after = modelColors(render([modelDay({ gamma: 5, beta: 4, alpha: 3 })]))
    expect(before.size).toBe(3)
    expect(after.size).toBe(3)
    for (const model of ["alpha", "beta", "gamma"]) expect(after.get(model), model).toBe(before.get(model))
  })

  it("states that the chart counts UTC days in both languages", () => {
    expect(render(days)).toContain("Counted by UTC day")
    expect(render(days, "week")).toContain("Counted by UTC day")
    expect(render(days, "day", "zh-CN")).toContain("按 UTC 日期统计")
  })
})
