import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, describe, expect, it, vi } from "vitest"

import { I18nProvider } from "@/i18n"
import { COPY_RESET_MS, CopyID, copyText } from "./copy-id"

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

function renderCopy(props: { id: string; copyLabel?: string; manualLabel?: string }, locale = "en") {
  vi.stubGlobal("localStorage", { getItem: (key: string) => (key === "tollarch-locale" ? locale : "") })
  return renderToStaticMarkup(createElement(I18nProvider, null, createElement(CopyID, props)))
}

describe("CopyID and copyText", () => {
  it("uses the request ID aria-label by default and respects entity-specific labels", () => {
    expect(renderCopy({ id: "req-1" })).toContain('aria-label="Copy request ID"')
    expect(renderCopy({ id: "tgt-1", copyLabel: "Copy target ID", manualLabel: "Select and copy the target ID." }))
      .toContain('aria-label="Copy target ID"')
    expect(renderCopy({ id: "prov-1", copyLabel: "Copy provider request ID" }))
      .toContain('aria-label="Copy provider request ID"')
  })

  it("falls back to execCommand on non-HTTPS when clipboard API is unavailable or rejected", async () => {
    let removed = false
    let selected = false
    let appendedTo = ""
    const focus = vi.fn()
    const fakeTextarea = {
      value: "",
      className: "",
      setAttribute: vi.fn(),
      select: vi.fn(() => {
        selected = true
        fakeDocument.activeElement = fakeTextarea
      }),
      remove: vi.fn(() => { removed = true }),
    }
    const opener = {
      closest: vi.fn(() => null),
      focus,
    }
    const fakeDocument: Record<string, unknown> = {
      activeElement: opener,
      createElement: vi.fn(() => fakeTextarea),
      body: { appendChild: vi.fn(() => { appendedTo = "body" }) },
      execCommand: vi.fn(() => true),
    }
    class FakeHTMLElement {}
    Object.setPrototypeOf(opener, FakeHTMLElement.prototype)
    vi.stubGlobal("HTMLElement", FakeHTMLElement)
    vi.stubGlobal("navigator", {})
    vi.stubGlobal("document", fakeDocument)

    const ok = await copyText("req-http-fallback")
    expect(ok).toBe(true)
    expect(appendedTo).toBe("body")
    expect(fakeTextarea.value).toBe("req-http-fallback")
    expect(selected).toBe(true)
    expect(fakeDocument.execCommand).toHaveBeenCalledWith("copy")
    expect(removed).toBe(true)
    expect(focus).toHaveBeenCalledWith({ preventScroll: true })
  })

  it("mounts fallback textarea inside the enclosing dialog and restores focus", async () => {
    let appendedTo = ""
    let removed = false
    const focus = vi.fn()
    const dialog = { appendChild: vi.fn(() => { appendedTo = "dialog" }) }
    const fakeTextarea = {
      value: "",
      className: "",
      setAttribute: vi.fn(),
      select: vi.fn(() => { fakeDocument.activeElement = fakeTextarea }),
      remove: vi.fn(() => { removed = true }),
    }
    const opener = {
      closest: vi.fn(() => dialog),
      focus,
    }
    const fakeDocument: Record<string, unknown> = {
      activeElement: opener,
      createElement: vi.fn(() => fakeTextarea),
      body: { appendChild: vi.fn(() => { appendedTo = "body" }) },
      execCommand: vi.fn(() => true),
    }
    class FakeHTMLElement {}
    Object.setPrototypeOf(opener, FakeHTMLElement.prototype)
    vi.stubGlobal("HTMLElement", FakeHTMLElement)
    vi.stubGlobal("navigator", {})
    vi.stubGlobal("document", fakeDocument)

    expect(await copyText("dialog-secret")).toBe(true)
    expect(appendedTo).toBe("dialog")
    expect(removed).toBe(true)
    expect(focus).toHaveBeenCalledWith({ preventScroll: true })
  })

  it("returns false instead of fake success when a focus trap steals focus from textarea", async () => {
    let removed = false
    const focus = vi.fn()
    const fakeTextarea = {
      value: "",
      className: "",
      setAttribute: vi.fn(),
      select: vi.fn(() => {
        // Focus trap immediately pulls focus back to opener.
        fakeDocument.activeElement = opener
      }),
      remove: vi.fn(() => { removed = true }),
    }
    const opener = {
      closest: vi.fn(() => null),
      focus,
    }
    const execCommand = vi.fn(() => true)
    const fakeDocument: Record<string, unknown> = {
      activeElement: opener,
      createElement: vi.fn(() => fakeTextarea),
      body: { appendChild: vi.fn() },
      execCommand,
    }
    class FakeHTMLElement {}
    Object.setPrototypeOf(opener, FakeHTMLElement.prototype)
    vi.stubGlobal("HTMLElement", FakeHTMLElement)
    vi.stubGlobal("navigator", {})
    vi.stubGlobal("document", fakeDocument)

    expect(await copyText("blocked-by-trap")).toBe(false)
    expect(execCommand).not.toHaveBeenCalled()
    expect(removed).toBe(true)
    expect(focus).toHaveBeenCalledWith({ preventScroll: true })
  })

  it("falls back to selecting the visible element when provided and clipboard rejects", async () => {
    const fakeRange = { selectNodeContents: vi.fn() }
    const fakeSelection = { removeAllRanges: vi.fn(), addRange: vi.fn() }
    const execCommand = vi.fn(() => true)
    vi.stubGlobal("navigator", {
      clipboard: { writeText: vi.fn(() => Promise.reject(new Error("denied"))) },
    })
    vi.stubGlobal("window", { getSelection: vi.fn(() => fakeSelection) })
    vi.stubGlobal("document", {
      createRange: vi.fn(() => fakeRange),
      execCommand,
    })

    const el = { textContent: "visible-id" } as HTMLElement
    expect(await copyText("visible-id", el)).toBe(true)
    expect(fakeRange.selectNodeContents).toHaveBeenCalledWith(el)
    expect(execCommand).toHaveBeenCalledWith("copy")
    expect(fakeSelection.removeAllRanges).toHaveBeenCalledTimes(2)
  })

  it("refuses to copy via fallback if the visible element text does not match", async () => {
    const execCommand = vi.fn(() => true)
    vi.stubGlobal("navigator", {})
    vi.stubGlobal("document", { execCommand })

    const el = { textContent: "different" } as HTMLElement
    expect(await copyText("expected", el)).toBe(false)
    expect(execCommand).not.toHaveBeenCalled()
  })

  it("exposes COPY_RESET_MS for auto-reset feedback", () => {
    expect(COPY_RESET_MS).toBe(2500)
  })
})
