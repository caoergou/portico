import { createElement as h } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { describe, expect, it, vi } from "vitest"

import { I18nProvider } from "@/i18n"
import type { DailyBucket } from "./overview-data"
import { SpendChart } from "./spend-chart"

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
