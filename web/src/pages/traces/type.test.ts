import { createElement as h, type ReactElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, expect, it, vi } from "vitest"

import { TooltipProvider } from "@/components/ui/tooltip"
import { I18nProvider } from "@/i18n"
import { auditPath, validAudit, validRequests, type RequestList, type Trace } from "./data"
import { CostReasons } from "./cost-reasons"
import { FilterBar } from "./filter-bar"
import { RequestView } from "./request"
import { Results } from "./results"

afterEach(() => vi.unstubAllGlobals())

const render = (node: ReactElement) => renderToStaticMarkup(h(I18nProvider, null, h(TooltipProvider, { children: node })))
const names = new Map([["carol", "Carol"]])
const image = { request_id: "req-image", time: "2026-12-23T12:00:00Z", user: "carol", status: "ok",
  capability: "tool:image-generation", type: "images", origin: "client", latency_ms: 120, client_ip: "192.0.2.5" }

it("keeps the type on every page, chart window and CSV, but opens a request ID on its own", () => {
  const q = new URLSearchParams("type=images&origin=client&user=carol")
  for (const csv of [false, true]) {
    const path = auditPath(q, csv, 2, { start: 1, end: 50 })!
    const params = new URLSearchParams(path.split("?")[1])
    expect(params.get("type")).toBe("images")
    expect(params.get("origin")).toBe("client")
    expect(params.get("user")).toBe("carol")
    expect(params.get("offset")).toBe(csv ? null : "100")
    expect(params.get("until")).toBe(new Date(50).toISOString())
  }
  q.set("id", "req-docs")
  expect(auditPath(q)).toBe("/admin/api/audit?request_id=req-docs&limit=1&include_config=0")
})

it("offers Type only when the gateway offers it or a saved selection needs clearing", () => {
  function filters(types?: string[], query = "") {
    const choices = { models: [], accounts: [], types }
    return render(h(FilterBar, { query: new URLSearchParams(query), names, choices, search: "",
      ip: { checking: false, refused: false, shown: vi.fn() }, onSearch: vi.fn(), onSubmitExact: vi.fn(), update: vi.fn() }))
  }
  expect(filters()).not.toContain('data-filter="type"')
  expect(filters(["model", "images", "search", "mcp"])).toContain('data-filter="type"')
  const saved = filters(undefined, "type=images")
  expect(saved).toContain('data-remove="type"')
  expect(saved).toContain("Images")
})

it.each(["en", "zh-CN"])("names tools without model-only placeholders in %s", (locale) => {
  vi.stubGlobal("localStorage", { getItem: () => locale })
  const rows = [
    image,
    { ...image, request_id: "req-find", capability: "tool:web-search", type: "search" },
    { ...image, request_id: "req-docs", capability: "mcp:private-id", type: "mcp", tool_name: "Docs <img src=x>" },
  ]
  const labels = [locale === "en" ? "Images" : "图片", locale === "en" ? "Web search" : "联网搜索", "MCP · Docs &lt;img src=x&gt;"]
  const html = render(h(Results, { rows, names, open: vi.fn() }))
  const body = html.slice(html.indexOf("<tbody"))
  expect(body).not.toMatch(/tokens?|尝试|attempt|tool:|private-id|<img/i)
  rows.forEach((row, index) => {
    expect(body).toContain(labels[index])
    const details = render(h(RequestView, { row, names }))
    expect(details).toContain(labels[index])
    expect(details).toContain("192.0.2.5")
    expect(details).not.toMatch(/tokens?|tool:|private-id|<img/i)
  })
})

it("rejects malformed type and tool name fields", () => {
  const data = { rows: [image], matched: 1 }
  expect(validAudit(data)).toBe(true)
  for (const field of [{ type: {} }, { tool_name: false }]) {
    const invalid = { ...image, ...field } as unknown as Trace
    expect(validAudit({ ...data, rows: [invalid] })).toBe(false)
  }
  const choices = { models: [], accounts: [], types: [null] } as unknown as RequestList["choices"]
  expect(validRequests({ ...data, summary: { calls: 1, failed: 0, unknown: 0, buckets: [] }, choices })).toBe(false)
})

it.each(["en", "zh-CN"])("uses the tool name in cost groups without offering a model price in %s", (locale) => {
  vi.stubGlobal("localStorage", { getItem: () => locale })
  const items = [
    { model: "mcp:internal-id", type: "mcp", tool_name: "Files <img>", requests: 2 },
    { model: "tool:image-generation", type: "images", requests: 1 },
    { model: "mcp:gone", type: "mcp", requests: 1 },
  ]
  const reasons = [{ reason: "unpriced", requests: 4, items }]
  const options = { cost: "unknown", busy: false, choose: vi.fn() }
  const html = render(h(CostReasons, { ...options, reasons }))
  expect(html).toContain("MCP · Files &lt;img&gt;")
  expect(html).toContain(locale === "en" ? "Images" : "图片")
  expect(html).not.toMatch(/tool:|mcp:|<img|href=|A new price|新价格/)
  const model = { type: "model", model: items[0].model, requests: 1, can_set_price: true }
  const mixed = [{ reason: "unpriced", requests: 3, items: [items[0], model] }]
  const both = render(h(CostReasons, { ...options, reasons: mixed }))
  expect(both).toContain("MCP · Files &lt;img&gt;")
  expect(both.match(/href="\/models\?model=mcp%3Ainternal-id"/g)).toHaveLength(1)
})
