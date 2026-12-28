import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, describe, expect, it, vi } from "vitest"

import { Table, TableBody, TableCell, TableRow } from "./ui/table"
import { PortalTabs } from "./portal"

afterEach(() => {
  vi.restoreAllMocks()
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
