import { createElement as h, type ReactNode } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { beforeEach, describe, expect, it, vi } from "vitest"

import { I18nProvider } from "@/i18n"
import { PortalError } from "@/lib/portal"
import { ProxyPanel } from "./editor"
import type { ProxyRow } from "./proxy"

const writes = vi.hoisted(() => new Map<string, { name: string; busy: boolean; deletion?: boolean; error?: unknown }>())
const sidePanel = vi.hoisted(() => ({ select: (() => {}) as (id: string) => void }))
vi.mock("./proxy-writes", () => ({ useProxyWrites: () => ({ rows: writes, update: vi.fn() }) }))
// The real panel stands in a portal. What it covers is everything outside it.
vi.mock("@/components/side-panel", () => ({
  PanelFooter: ({ children }: { children: ReactNode }) => children,
  SidePanel: ({ panel, children }: { panel: { id: string; select: (id: string) => void }; children: ReactNode }) => {
    sidePanel.select = panel.select
    return panel.id ? h("aside", null, children) : null
  },
}))

const row = (id: string): ProxyRow => ({
  id, name: "Exit " + id, scheme: "http", address: id + ".test:8080", revision: 1,
  has_auth: false, configured: true, read_only: false, connections: [],
})

function render(id: string, select = vi.fn()) {
  const html = renderToStaticMarkup(h(I18nProvider, null, h(ProxyPanel, {
    panel: { id, select, close: vi.fn() },
    proxies: { data: { echo_configured: false, echo_source: "default", proxies: [row("a"), row("b")] }, reload: vi.fn() } as never,
    onUnsaved: vi.fn(), done: vi.fn(), returnFocus: vi.fn(),
  })))
  const [page, panel = ""] = html.split("<aside>")
  return { page, panel }
}

describe("a proxy write that outlives its form", () => {
  beforeEach(() => writes.clear())

  it("shows the failure of another proxy in the open panel, and on the page without one", () => {
    writes.set("a", { name: "Exit a", busy: false, error: new PortalError(503, "late-write") })
    for (const id of ["b", "new"]) {
      const open = render(id)
      expect(open.panel, id).toContain("late-write")
      expect(open.page, id).not.toContain("late-write")
    }
    expect(render("").page).toContain("late-write")
    // Its own form has it in the footer, once.
    expect(render("a").panel.split("late-write")).toHaveLength(2)
  })

  it("names the other proxy and what was tried, and what its message closes", () => {
    writes.set("a", { name: "Exit a", busy: false, error: new PortalError(409, "late-write") })
    for (const id of ["b", "new", ""]) {
      const { page, panel } = render(id)
      const shown = id ? panel : page
      expect(shown, id).toContain("Saving Exit a failed")
      expect(shown, id).toContain("Exit a has newer values than the ones you edited, so nothing was saved")
      // The sentence of the form's own conflict speaks of the save in front of the reader.
      expect(shown, id).not.toContain("before saving")
      expect(shown, id).toContain(">Dismiss</button>")
      expect(shown, id).not.toContain(">Close</button>")
    }
    writes.set("a", { name: "Exit a", busy: false, deletion: true, error: new PortalError(409, "late-write") })
    expect(render("b").panel).toContain("Deleting Exit a failed")
    expect(render("b").panel).toContain("Proxy not deleted")
    // A proxy that the list does not have cannot be opened again.
    writes.set("gone", { name: "Exit gone", busy: false, error: new PortalError(409, "late-write") })
    expect(render("b").panel).toContain("Saving Exit gone failed")
    expect(render("b").panel).not.toContain("Exit gone has newer values")
  })

  it("does not call a write failed when no refusal of the server says so", () => {
    // No answer, an answer that could not be read, and a fault on the way.
    for (const error of [new TypeError("fetch failed"), new PortalError(200, "late-write"), new PortalError(502, "late-write")]) {
      for (const deletion of [false, true]) {
        writes.set("a", { name: "Exit a", busy: false, deletion, error })
        const { panel } = render("new")
        expect(panel).toContain((deletion ? "The delete" : "The save") + " of Exit a was not confirmed")
        expect(panel).toContain("It may have gone through. Reload the page and check the list of proxies before you try again.")
        expect(panel).not.toContain("failed")
        expect(panel).not.toContain("Could not complete the request. Try again.")
      }
    }
    for (const status of [400, 401, 403, 409]) {
      writes.set("a", { name: "Exit a", busy: false, error: new PortalError(status, "late-write") })
      expect(render("new").panel, String(status)).toContain("Saving Exit a failed")
      expect(render("new").panel, String(status)).not.toContain("It may have gone through")
    }
  })

  it("says what a form opened during a write waits for, and leaves other forms open", () => {
    writes.set("a", { name: "Exit a", busy: true })
    expect(render("a").panel).toContain("Your last save of this proxy is still running")
    writes.set("a", { name: "Exit a", busy: true, deletion: true })
    expect(render("a").panel).toContain("Your delete of this proxy is still running")
    for (const id of ["b", "new"]) {
      expect(render(id).panel, id).not.toContain("still running")
      expect(render(id).panel, id).not.toMatch(/<fieldset[^>]*disabled/)
    }
  })
  it("can be closed when opened again during a write, with Save and Delete still off", () => {
    writes.set("a", { name: "Exit a", busy: true })
    const select = vi.fn()
    const { panel } = render("a", select)
    const off = (label: string) => {
      const button = panel.match(/<button[^>]*>[^<]*<\/button>/g)?.find(b => b.endsWith(">" + label + "</button>"))
      expect(button, label).toBeDefined()
      return button!.includes(' disabled=""')
    }
    expect(panel).toContain("still running")
    expect(off("Save")).toBe(true)
    expect(off("Delete")).toBe(true)
    expect(off("Cancel")).toBe(false)
    // The close button of the panel goes the same way.
    sidePanel.select("")
    expect(select).toHaveBeenCalledExactlyOnceWith("")
  })
})
