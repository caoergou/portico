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
