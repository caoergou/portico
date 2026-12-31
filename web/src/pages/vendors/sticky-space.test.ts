import { afterEach, expect, it, vi } from "vitest"
import { CONTROL_SCROLL_CLASS, syncStickySpace } from "./sticky-space"

afterEach(() => vi.unstubAllGlobals())

function fakeElement(height: number) {
  const props = new Map<string, string>()
  return {
    props,
    style: {
      setProperty: (name: string, value: string) => props.set(name, value),
      removeProperty: (name: string) => props.delete(name),
    },
    getBoundingClientRect: () => ({ height }),
  }
}

it("keeps focused editor controls clear of both the page header and the sticky footer", () => {
  for (const kind of ["input", "button", "select", "textarea", "summary", "a"]) {
    expect(CONTROL_SCROLL_CLASS).toContain(`max-sm:[&_${kind}]:scroll-mb-(--vendor-footer-space)`)
    expect(CONTROL_SCROLL_CLASS).toContain(`max-sm:[&_${kind}]:scroll-mt-(--vendor-focus-top)`)
  }
})

it("measures the page header and footer, follows their size changes and removes the variables on cleanup", () => {
  const footer = fakeElement(236.2)
  const header = fakeElement(108.1)
  const form = Object.assign(fakeElement(0), {
    closest: (selector: string) => selector === '[data-testid="vendors-page"]' ? { querySelector: (tag: string) => tag === "header" ? header : null } : null,
  })
  let notify: (() => void) | undefined
  const observed: unknown[] = []
  let disconnected = false
  vi.stubGlobal("ResizeObserver", class {
    constructor(callback: () => void) { notify = callback }
    observe(node: unknown) { observed.push(node) }
    disconnect() { disconnected = true }
  })
  const win = new EventTarget()
  vi.stubGlobal("window", win)

  const cleanup = syncStickySpace(form as unknown as HTMLElement, footer as unknown as HTMLElement)
  expect(observed).toEqual([footer, header])
  expect(form.props.get("--vendor-footer-space")).toBe("calc(237px + 0.5rem)")
  expect(form.props.get("--vendor-page-header")).toBe("109px")
  expect(form.props.get("--vendor-focus-top")).toBe("calc(109px + 2.75rem + 0.5rem)")

  footer.getBoundingClientRect = () => ({ height: 300 })
  header.getBoundingClientRect = () => ({ height: 120 })
  notify?.()
  expect(form.props.get("--vendor-footer-space")).toBe("calc(300px + 0.5rem)")
  expect(form.props.get("--vendor-page-header")).toBe("120px")
  expect(form.props.get("--vendor-focus-top")).toBe("calc(120px + 2.75rem + 0.5rem)")

  cleanup()
  expect(disconnected).toBe(true)
  expect([...form.props.keys()]).toEqual([])
  footer.getBoundingClientRect = () => ({ height: 50 })
  win.dispatchEvent(new Event("resize"))
  expect([...form.props.keys()]).toEqual([])
})
