import { createElement as h } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, expect, it, vi } from "vitest"
import { TooltipProvider } from "@/components/ui/tooltip"
import { I18nProvider } from "@/i18n"
import { Trend } from "./activity"
import type { Activity } from "./activity-data"

afterEach(() => vi.unstubAllGlobals())

it("keeps seven daily bars on a phone without a horizontal scrollbar", () => {
  vi.stubGlobal("localStorage", { getItem: () => "en" })
  const at = (day: number) => new Date(Date.UTC(2026, 11, day)).toISOString()
  const buckets = Array.from({ length: 7 }, (_, i) => ({ time: at(1 + i), end: at(2 + i), calls: i + 1, failed: 0, cost: { USD: 0 }, pending_cost_rows: 0 }))
  const activity = { from: at(1), to: at(8), failed: 0, buckets } as unknown as Activity
  const html = renderToStaticMarkup(h(I18nProvider, null, h(TooltipProvider, { delayDuration: 0, children: h(Trend, { activity, selection: { model: "m", account: "" } }) })))
  const row = html.match(/<div class="flex gap-1[^"]*border-b[^"]*"/)?.[0] ?? ""
  // Seven 44px bars and six 2px gaps fit the 333px content width left inside the chart at 375px.
  expect(row).toContain("max-sm:gap-0.5")
  expect(html.match(/max-sm:w-11/g)).toHaveLength(7)
})
