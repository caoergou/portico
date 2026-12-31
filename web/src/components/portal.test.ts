import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, describe, expect, it, vi } from "vitest"

import { I18nProvider } from "@/i18n"
import { CopyName } from "./copy-id"
import { Table, TableBody, TableCell, TableRow } from "./ui/table"
import { PortalPage, PortalTabs } from "./portal"

afterEach(() => {
  vi.restoreAllMocks()
})

it("uses a standard copy button in the page header and a compact one in a row", () => {
  const page = createElement(PortalPage, {
    title: "Model",
    titleCopy: "client-model",
    children: createElement(CopyName, { name: "row-model", children: "Row" }),
  })
  const html = renderToStaticMarkup(createElement(I18nProvider, null, page))
  const buttons = html.match(/<button\b[^>]*data-copy-name="[^"]*"[^>]*>/g)
  expect(buttons).toHaveLength(2)
  expect(buttons?.[0]).toContain('data-copy-name="client-model"')
  expect(buttons?.[0]).toContain('data-size="icon"')
  expect(buttons?.[1]).toContain('data-copy-name="row-model"')
  expect(buttons?.[1]).toContain('data-size="icon-sm"')
})

describe("PortalPage phone header", () => {
  const renderPage = (props: Record<string, unknown>) => renderToStaticMarkup(createElement(I18nProvider, null,
    createElement(PortalPage, { title: "Demo Anthropic", children: null, ...props } as never)))

  it("keeps the back icon, title and refresh on the first row, with status and actions below", () => {
    const html = renderPage({ back: { href: "/vendors", label: "All providers" }, status: "Working",
      refresh: { onClick() {} }, actions: createElement("button", { type: "button" }, "Edit provider") })
    const header = html.match(/<header[^>]*>/)?.[0] ?? ""
    expect(header).toContain("max-sm:py-2")
    expect(html).toContain("max-sm:contents")
    const back = html.match(/<a [^>]*href="\/vendors"[^>]*>/)?.[0] ?? ""
    expect(back).toContain("max-sm:order-2")
    expect(back).toContain("max-sm:w-11")
    expect(html).toContain('<span class="max-sm:sr-only">All providers</span>')
    expect(html).toMatch(/<div class="[^"]*max-sm:order-3 max-sm:grow max-sm:basis-0[^"]*"><h1/)
    expect(html).not.toContain("max-sm:order-last")
    expect(html).toMatch(/<div class="[^"]*max-sm:order-5[^"]*max-sm:min-w-0 max-sm:basis-full[^"]*">Working<\/div>/)
    expect(html).toMatch(/<div class="[^"]*max-sm:order-6 max-sm:basis-full[^"]*"><button/)
    const refresh = html.match(/<button [^>]*data-refresh[^>]*>/)?.[0] ?? ""
    expect(refresh).toContain("max-sm:order-4")
    expect(refresh).toContain("max-sm:mx-0!")
    expect(refresh).not.toContain("max-sm:order-6")
  })

  it("keeps the title at its natural width without a back link, with or without actions", () => {
    for (const actions of [undefined, createElement("button", { type: "button" }, "Invite")]) {
      const html = renderPage({ status: "Updated 18:00", refresh: { onClick() {} }, actions })
      expect(html).toMatch(/<div class="[^"]*max-sm:order-5[^"]*max-sm:min-w-0[^"]*">Updated 18:00<\/div>/)
      expect(html).not.toContain("max-sm:basis-full")
      expect(html).toMatch(/<div class="[^"]*max-sm:order-3 max-sm:grow[^"]*"><h1/)
      expect(html).not.toContain("max-sm:basis-0")
      const refresh = html.match(/<button [^>]*data-refresh[^>]*>/)?.[0] ?? ""
      expect(refresh).toContain("max-sm:order-4")
      expect(refresh).toContain("max-sm:mx-0!")
      expect(refresh).not.toContain("max-sm:order-6")
    }
  })

  it("passes the phone order to the refresh menu and resets its phone margins", () => {
    const html = renderPage({ refresh: { onClick() {}, every: { seconds: 30, choices: [30, 60], change() {} } } })
    expect(html).toMatch(/<span class="inline-flex items-center[^"]*max-sm:order-4[^"]*">/)
    const refresh = html.match(/<button [^>]*data-refresh[^>]*>/)?.[0] ?? ""
    expect(refresh).toContain("max-sm:mx-0!")
  })
})

describe("TableRow hover hygiene", () => {
  it("does not apply unconditional hover background to read-only rows or headers", () => {
    const html = renderToStaticMarkup(
      createElement(
        Table,
        null,
        createElement(
          TableBody,
          null,
          createElement(TableRow, null, createElement(TableCell, null, "Read-only")),
        ),
      ),
    )
    expect(html).not.toContain("hover:bg-muted/50")
    expect(html).toContain("data-[state=selected]:bg-muted")
  })
})

describe("PortalTabs roving tabindex", () => {
  const tabs = [
    { id: "first", label: "First" },
    { id: "second", label: "Second" },
    { id: "third", label: "Third" },
  ]

  it("gives tabindex 0 only to the active tab and -1 to inactive tabs", () => {
    const html = renderToStaticMarkup(
      createElement(PortalTabs, {
        tabs,
        active: "second",
        onChange: () => {},
        label: "Views",
      }),
    )
    expect(html).toMatch(/tabindex="-1"[^>]*data-tab="first"|data-tab="first"[^>]*tabindex="-1"/)
    expect(html).toMatch(/tabindex="0"[^>]*data-tab="second"|data-tab="second"[^>]*tabindex="0"/)
    expect(html).toMatch(/tabindex="-1"[^>]*data-tab="third"|data-tab="third"[^>]*tabindex="-1"/)
  })

  it("falls back to tabindex 0 on the first tab when active id is unknown", () => {
    const html = renderToStaticMarkup(
      createElement(PortalTabs, {
        tabs,
        active: "missing",
        onChange: () => {},
        label: "Views",
      }),
    )
    expect(html).toMatch(/tabindex="0"[^>]*data-tab="first"|data-tab="first"[^>]*tabindex="0"/)
    expect(html).toMatch(/tabindex="-1"[^>]*data-tab="second"|data-tab="second"[^>]*tabindex="-1"/)
  })
})
