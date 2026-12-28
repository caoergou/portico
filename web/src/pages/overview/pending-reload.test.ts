import { act, createElement } from "react"
import { createRoot } from "react-dom/client"
import { expect, it, vi } from "vitest"

import { I18nProvider } from "@/i18n"
import { PENDING_CHANGED } from "@/lib/pending"
import * as portal from "@/lib/portal"
import OverviewPage from "../overview"

// Only the effects of the page matter here, so nothing is drawn.
vi.mock("@/components/portal", () => ({ PortalPage: () => null, PortalErrorView: () => null }))

it("reads the status again after an administrator decided something, and stops when the page closes", async () => {
  const document = Object.assign(new EventTarget(), { nodeType: 9, body: {}, documentElement: {} })
  const window = Object.assign(new EventTarget(), {
    document, location: new URL("https://portal.invalid/overview"), history: { replaceState: vi.fn() },
    HTMLIFrameElement: class {}, setTimeout, clearTimeout,
  })
  vi.stubGlobal("document", document)
  vi.stubGlobal("window", window)
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true)
  const reloads = new Map<string, () => void>()
  vi.spyOn(portal, "usePortal").mockImplementation((path) => {
    const reload = reloads.get(path ?? "") ?? vi.fn<() => void>()
    reloads.set(path ?? "", reload)
    return { data: undefined, error: null, loading: true, refreshing: false, reload }
  })
  const root = createRoot(Object.assign(new EventTarget(), { nodeType: 1, tagName: "DIV", ownerDocument: document }) as unknown as HTMLElement)
  await act(async () => root.render(createElement(I18nProvider, { children: createElement(OverviewPage, { hash: "" }) })))
  const reload = reloads.get("/admin/api/overview/status")
  const reloadPending = reloads.get("/admin/api/pending")
  expect(reload).not.toHaveBeenCalled()
  expect(reloadPending).not.toHaveBeenCalled()
  await act(async () => { window.dispatchEvent(new Event(PENDING_CHANGED)) })
  expect(reload).toHaveBeenCalledOnce()
  expect(reloadPending).toHaveBeenCalledOnce()
  await act(async () => root.unmount())
  window.dispatchEvent(new Event(PENDING_CHANGED))
  expect(reload).toHaveBeenCalledOnce()
  expect(reloadPending).toHaveBeenCalledOnce()
  vi.unstubAllGlobals()
})
