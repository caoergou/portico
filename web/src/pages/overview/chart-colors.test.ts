import { createElement as h } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { describe, expect, it, vi } from "vitest"

import { I18nProvider } from "@/i18n"
import { FlowSankey } from "./flow-sankey"
import { orderedModelColors, overviewModels } from "./model-colors"
import { buildSankey, type DailyBucket, type FlowRow, type FlowStats } from "./overview-data"
import { SpendChart } from "./spend-chart"

vi.mock("@/hooks/use-mobile", () => ({ useIsMobile: () => false }))
vi.mock("./use-width", () => ({ useWidth: () => [{ current: null }, 800] }))

const LABELS = { other: "Other", noGroup: "None", unknownClient: "Unknown", adminGroup: "Admins" }
const flow = (model: string, calls: number): FlowRow => ({
  group: "eng", user: "u", client: "c", model, connection: "p", outcome: "ok", calls, usd: 1,
})
const stats = (flows: FlowRow[]): FlowStats => ({
  from: "2026-12-01T00:00:00Z", to: "2026-12-07T23:59:59Z", flows, failovers: [],
  accounts: [{ id: "p", name: "Provider" }], probes: 0, alerts: [],
})
const day = (models: Record<string, number>): DailyBucket => ({
  day: "2026-12-07", calls: 1, errors: 0,
  cost: { USD: Object.values(models).reduce((sum, usd) => sum + usd, 0) },
  pending_cost_rows: 0,
  by_capability: Object.fromEntries(Object.entries(models).map(([name, usd]) => [`model:managed/${name}`, usd])),
})

describe("overview model colors", () => {
  it("collects every model of the range from both charts and ignores non-model capabilities", () => {
    expect(overviewModels(
      [{ ...day({ alpha: 10 }), by_capability: { "model:managed/alpha": 10, "tool:search": 2 } }],
      [flow("beta", 5), flow("", 1)],
    )).toEqual(["alpha", "beta"])
  })

  it("reuses the chart colors for models past the sixth instead of the other gray", () => {
    const colors = orderedModelColors(["a", "b", "c", "d", "e", "f", "g", "h"])
    expect(colors.get("a")?.color).toBe("var(--chart-1)")
    expect(colors.get("g")?.color).toBe("var(--chart-1)")
    expect(colors.get("h")?.color).toBe("var(--chart-2)")
    expect([...colors.values()].some((entry) => entry.color === "var(--chart-other)")).toBe(false)
  })

  it("gives a model the same color in the spend chart and the route diagram", () => {
    vi.stubGlobal("localStorage", { getItem: () => "en" })
    // The spend chart shows alpha and beta; the route diagram shows beta and
    // gamma; both use the range-wide list of all three models.
    const models = overviewModels([day({ alpha: 10, beta: 5 })], [flow("beta", 10), flow("gamma", 3)])
    expect([...models].sort()).toEqual(["alpha", "beta", "gamma"])
    const spendHtml = renderToStaticMarkup(h(I18nProvider, null, h(SpendChart, { days: [day({ alpha: 10, beta: 5 })], bucket: "day", models })))
    const flowHtml = renderToStaticMarkup(h(I18nProvider, null, h(FlowSankey, {
      model: buildSankey(stats([flow("beta", 10), flow("gamma", 3)]), [], "group", "calls", LABELS),
      measure: "calls", outside: 0, models,
    })))
    const spend = new Map([...spendHtml.matchAll(/rounded-full bg-(chart-[^"]+)"><\/span><span class="truncate font-mono text-foreground">([^<]+)<\/span>/g)].map(([, dot, model]) => [model, `var(--${dot})`]))
    const route = new Map([...flowHtml.matchAll(/<title>([^<·]+?) · [^<]*<\/title><rect [^>]*fill="(var\(--chart-[^"]+\))"/g)].map(([, name, color]) => [name.trim(), color]))
    expect(spend.get("beta")).toBe("var(--chart-2)")
    expect(route.get("beta")).toBe("var(--chart-2)")
    expect(spend.get("beta")).toBe(route.get("beta"))
    expect(spend.has("gamma")).toBe(false)
    expect(route.has("alpha")).toBe(false)
  })
})
