import { act, createElement as h, Fragment } from "react"
import { createRoot } from "react-dom/client"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, describe, expect, it, vi } from "vitest"

import * as filters from "@/components/filters"
import * as heading from "@/components/heading"
import * as portal from "@/components/portal"
import { I18nProvider, LOCALES } from "@/i18n"
import { TimeZoneProvider } from "@/lib/time-zone"
import { LOCALE_KEY } from "@/lib/prefs"
import UsagePage from "../usage"

vi.mock("./requests", () => ({ Requests: () => null }))
vi.mock("./trend", () => ({ Trend: () => null }))

afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

function draw(language: string, search = "") {
  vi.stubGlobal("localStorage", { getItem: (key: string) => (key === LOCALE_KEY ? language : "") })
  vi.stubGlobal("window", { location: new URL("https://portal.invalid/usage" + search) })
  return renderToStaticMarkup(h(I18nProvider, null, h(TimeZoneProvider, { local: "UTC", children: h(UsagePage, { hash: "#usage" }) })))
}

const chip = (html: string, id: string) =>
  html.match(new RegExp(`<button[^>]*data-filter="${id}"[^>]*>[\\s\\S]*?<\\/button>`))?.[0] ?? ""

describe("the result filter of My usage", () => {
  it("is a flag that toggles the unsuccessful requests instead of a single-choice dropdown", () => {
    const off = chip(draw("en"), "failed")
    expect(off).toContain('aria-pressed="false"')
    expect(off).toContain('data-value=""')
    expect(off).toContain("Unsuccessful")
    expect(off).not.toContain("aria-haspopup")
    expect(off).not.toContain("aria-expanded")

    const on = chip(draw("en", "?failed=1"), "failed")
    expect(on).toContain('aria-pressed="true"')
    expect(on).toContain('data-value="1"')
    expect(on).toContain("Unsuccessful")
    expect(on).not.toContain("aria-haspopup")
    expect(on).not.toContain("data-remove")

    expect(chip(draw("zh-CN"), "failed")).toContain("未成功")
    expect(chip(draw("zh-CN", "?failed=1"), "failed")).toContain('aria-pressed="true"')
  })
})

describe("the count on the filter button of My usage", () => {
  it("follows the active locale", async () => {
    const key = "fr-XA"
    const locales = LOCALES as Record<string, (typeof LOCALES)["en"]>
    locales[key] = { ...locales.en }
    expect((1234567).toLocaleString(key)).not.toBe((1234567).toLocaleString("en-US"))

    vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true)
    vi.stubGlobal("localStorage", { getItem: (k: string) => (k === LOCALE_KEY ? key : ""), setItem() {}, removeItem() {} })
    const doc = Object.assign(new EventTarget(), { documentElement: { lang: "" } })
    const make = (type: number): object => Object.assign(new EventTarget(), {
      nodeType: type, nodeName: type === 3 ? "#text" : "DIV", tagName: type === 3 ? undefined : "DIV",
      ownerDocument: doc, style: {}, nodeValue: "", value: "",
      setAttribute() {}, removeAttribute() {}, appendChild() {}, insertBefore() {}, removeChild() {},
    })
    Object.assign(doc, {
      createElement: () => make(1), createElementNS: () => make(1),
      createTextNode: (text: string) => Object.assign(make(3), { nodeValue: text }),
    })
    vi.stubGlobal("document", doc)
    vi.stubGlobal("window", Object.assign(new EventTarget(), {
      location: new URL("https://portal.invalid/usage"), document: doc, HTMLIFrameElement: class {}, setTimeout, clearTimeout,
      matchMedia: () => Object.assign(new EventTarget(), { matches: false }),
    }))
    const row = { request_id: "r1", time: "2026-12-24T03:00:00Z", capability: "model:m", requested_model: "m", status: "ok", latency_ms: 1200, client: "codex" }
    const usage = {
      recent: [row], matched: 1234567, slot_names: [],
      choices: { models: ["m"], clients: ["codex"], keys: [] },
      summary: { calls: 1234567, unsuccessful: 0, cost: { USD: 1 }, pending_cost_rows: 0, unpriced_rows: 0, unranked_rows: 0 },
      buckets: [],
    }
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      const { pathname } = new URL(url)
      if (pathname === "/portal/api/usage") return Response.json(usage)
      if (pathname === "/portal/api/models") return Response.json({ models: [] })
      if (pathname === "/portal/api/keys") return Response.json({ keys: [] })
      if (pathname === "/portal/api/me/limits") return Response.json({ limits: [] })
      return Response.json({})
    }))

    let fields: readonly filters.FilterField[] = []
    let action = ""
    vi.spyOn(filters, "ListFilters").mockImplementation((props) => {
      fields = props.fields
      action = props.action ?? ""
      return null as never
    })
    vi.spyOn(portal, "PortalPage").mockImplementation(({ children }) => h(Fragment, null, children))
    for (const name of ["PortalLoading", "PortalEmpty", "PortalErrorView", "StatStrip", "Pager"] as const) {
      vi.spyOn(portal, name).mockReturnValue(null as never)
    }
    vi.spyOn(heading, "Heading").mockReturnValue(null as never)
    const root = createRoot(make(1) as HTMLElement)
    try {
      await act(async () => {
        root.render(h(I18nProvider, null, h(TimeZoneProvider, { local: "UTC", children: h(UsagePage, { hash: "#usage" }) })))
      })
      await act(async () => { await new Promise(resolve => setTimeout(resolve, 30)) })

      expect(action).toBe("Show " + (1234567).toLocaleString(key) + " requests")
      expect(action).not.toContain((1234567).toLocaleString("en-US"))
      expect(fields.find(field => field.id === "failed")).toMatchObject({ kind: "flag", label: "Unsuccessful", on: "Unsuccessful", value: "" })
    } finally {
      await act(async () => root.unmount())
      delete locales[key]
    }
  })
})
