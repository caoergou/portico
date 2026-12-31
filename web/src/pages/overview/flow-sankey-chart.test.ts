import { createElement as h } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { describe, expect, it, vi } from "vitest"

import { I18nProvider } from "@/i18n"
import { FlowSankey } from "./flow-sankey"
import { buildSankey, type FlowRow, type FlowStats } from "./overview-data"

vi.mock("@/hooks/use-mobile", () => ({ useIsMobile: () => false }))
vi.mock("./use-width", () => ({ useWidth: () => [{ current: null }, 800] }))

const LABELS = { other: "Other", noGroup: "None", unknownClient: "Unknown", adminGroup: "Admins" }
const flow = (over: Partial<FlowRow>): FlowRow => ({
  group: "eng",
  user: "u",
  client: "c",
  model: "alpha",
  connection: "p",
  outcome: "ok",
  calls: 1,
  usd: 1,
  ...over,
})
const stats = (flows: FlowRow[]): FlowStats => ({
  from: "2026-12-01T00:00:00Z",
  to: "2026-12-07T23:59:59Z",
  flows,
  failovers: [],
  accounts: [{ id: "p", name: "Provider" }],
  probes: 0,
  alerts: [],
})

function renderMeasure(flows: FlowRow[], measure: "calls" | "usd", models?: readonly string[]) {
  vi.stubGlobal("localStorage", { getItem: () => "en" })
  const model = buildSankey(stats(flows), [], "group", measure, LABELS)
  return renderToStaticMarkup(h(I18nProvider, null, h(FlowSankey, { model, measure, outside: 0, models })))
}

const NODE = /<title>([^<·]+?) · [^<]*<\/title><rect [^>]*fill="(var\(--chart-[^"]+\))"/g
const nodeColors = (html: string) =>
  new Map([...html.matchAll(NODE)].map(([, name, color]) => [name.trim(), color]))

describe("FlowSankey model colors", () => {
  it("keeps each model's color when the measure filter changes the node order", () => {
    // Calls rank alpha first; spend ranks beta first.
    const flows = [
      flow({ model: "alpha", calls: 100, usd: 40 }),
      flow({ model: "beta", calls: 40, usd: 100 }),
    ]
    const calls = nodeColors(renderMeasure(flows, "calls"))
    const usd = nodeColors(renderMeasure(flows, "usd"))
    expect(calls.get("alpha")).toBe("var(--chart-1)")
    expect(calls.get("beta")).toBe("var(--chart-2)")
    expect(usd.get("alpha"), "alpha").toBe(calls.get("alpha"))
    expect(usd.get("beta"), "beta").toBe(calls.get("beta"))
  })

  it("keeps a model's color when the measure filter folds a different model into Other", () => {
    // Calls keep alpha and zzz (aaa is 0.5%); spend keeps aaa and alpha (zzz is 0.5%).
    const flows = [
      flow({ model: "aaa", calls: 1, usd: 100 }),
      flow({ model: "alpha", calls: 100, usd: 100 }),
      flow({ model: "zzz", calls: 100, usd: 1 }),
    ]
    const models = ["aaa", "alpha", "zzz"]
    const calls = nodeColors(renderMeasure(flows, "calls", models))
    const usd = nodeColors(renderMeasure(flows, "usd", models))
    expect(calls.get("alpha")).toBe("var(--chart-2)")
    expect(usd.get("alpha"), "alpha").toBe(calls.get("alpha"))
    expect(calls.has("aaa")).toBe(false)
    expect(usd.has("zzz")).toBe(false)
  })
})
