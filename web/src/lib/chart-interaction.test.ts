import * as React from "react"
import { act, createElement, useEffect } from "react"
import { createRoot } from "react-dom/client"
import { describe, expect, it, onTestFinished, vi } from "vitest"

import { calloutAlignClass, stepChartIndex, useChartInteraction } from "./chart-interaction"

describe("stepChartIndex", () => {
  it("handles empty series", () => {
    expect(stepChartIndex(null, 0, "Escape")).toBeNull()
    expect(stepChartIndex(0, 0, "ArrowRight")).toBeUndefined()
    expect(stepChartIndex(0, 0, "ArrowLeft")).toBeUndefined()
    expect(stepChartIndex(0, 0, "Home")).toBeUndefined()
    expect(stepChartIndex(0, 0, "End")).toBeUndefined()
    expect(stepChartIndex(0, 0, "Enter")).toBeUndefined()
  })

  it("starts from the edges when nothing is active", () => {
    expect(stepChartIndex(null, 5, "ArrowRight")).toBe(0)
    expect(stepChartIndex(null, 5, "ArrowDown")).toBe(0)
    expect(stepChartIndex(null, 5, "ArrowLeft")).toBe(4)
    expect(stepChartIndex(null, 5, "ArrowUp")).toBe(4)
  })

  it("steps and clamps within bounds", () => {
    expect(stepChartIndex(0, 4, "ArrowLeft")).toBe(0)
    expect(stepChartIndex(0, 4, "ArrowUp")).toBe(0)
    expect(stepChartIndex(3, 4, "ArrowRight")).toBe(3)
    expect(stepChartIndex(3, 4, "ArrowDown")).toBe(3)
    expect(stepChartIndex(1, 4, "ArrowRight")).toBe(2)
    expect(stepChartIndex(2, 4, "ArrowLeft")).toBe(1)
  })

  it("supports Home, End, Escape, and ignores unhandled keys", () => {
    expect(stepChartIndex(2, 5, "Home")).toBe(0)
    expect(stepChartIndex(2, 5, "End")).toBe(4)
    expect(stepChartIndex(2, 5, "Escape")).toBeNull()
    expect(stepChartIndex(2, 5, "Enter")).toBeUndefined()
    expect(stepChartIndex(2, 5, "Tab")).toBeUndefined()
  })
})

describe("calloutAlignClass", () => {
  it("stretches across narrow mobile viewports", () => {
    expect(calloutAlignClass(0, 7, 375, "left-14")).toBe("left-2 right-2")
    expect(calloutAlignClass(6, 7, 419, "left-16")).toBe("left-2 right-2")
  })

  it("places callouts away from the active side on wider viewports or unmeasured width", () => {
    expect(calloutAlignClass(0, 6, 640, "left-14")).toBe("right-2")
    expect(calloutAlignClass(3, 6, 640, "left-14")).toBe("right-2")
    expect(calloutAlignClass(4, 6, 640, "left-14")).toBe("left-14")
    expect(calloutAlignClass(4, 6, 0, "left-16")).toBe("left-16")
    expect(calloutAlignClass(1, 6, 0, "left-16")).toBe("right-2")
    expect(calloutAlignClass(3, 4, 420, "left-14")).toBe("left-14")
  })
})

async function mountHook(initialCount: number, initialResetKey?: string | number) {
  vi.useFakeTimers()
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true)
  const doc = Object.assign(new EventTarget(), {
    activeElement: null as unknown,
    body: { style: { visibility: "" } },
  })
  const win = Object.assign(new EventTarget(), {
    document: doc,
    HTMLIFrameElement: class {},
    setTimeout,
    clearTimeout,
  })
  vi.stubGlobal("document", doc)
  vi.stubGlobal("window", win)

  const childEl = { id: "close" } as unknown as HTMLElement
  const outsideEl = { id: "outside" } as unknown as HTMLElement
  const containerEl = {
    id: "plot",
    contains: (target: unknown) => target === containerEl || target === childEl,
    focus: vi.fn(() => {
      doc.activeElement = containerEl
      latest.containerProps.onFocus({
        target: containerEl,
        currentTarget: containerEl,
      } as unknown as React.FocusEvent<HTMLElement>)
    }),
  } as unknown as HTMLElement
  const containerRef = { current: containerEl }

  let latest!: ReturnType<typeof useChartInteraction>
  function Probe({ count, resetKey }: { count: number; resetKey?: string | number }) {
    const state = useChartInteraction({ count, containerRef, resetKey })
    useEffect(() => {
      latest = state
    })
    return null
  }

  const root = createRoot(
    Object.assign(new EventTarget(), { nodeType: 1, tagName: "DIV", ownerDocument: doc }) as HTMLElement,
  )
  onTestFinished(async () => {
    await act(async () => root.unmount())
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })

  await act(async () => {
    root.render(createElement(Probe, { count: initialCount, resetKey: initialResetKey }))
  })

  return {
    get state() {
      return latest
    },
    doc,
    win,
    containerEl,
    childEl,
    outsideEl,
    setCount: async (count: number, resetKey?: string | number) => {
      await act(async () => {
        root.render(createElement(Probe, { count, resetKey }))
      })
    },
  }
}

describe("useChartInteraction", () => {
  it("handles keyboard focus, stepping, Escape focus return, and blur", async () => {
    const h = await mountHook(4)
    expect(h.state.activeIdx).toBeNull()
    expect(h.state.kbdFocused).toBe(false)

    // Focus from a child (e.g. Close button) does not auto-select.
    await act(async () => {
      h.state.containerProps.onFocus({
        target: h.childEl,
        currentTarget: h.containerEl,
      } as unknown as React.FocusEvent<HTMLElement>)
    })
    expect(h.state.selected).toBeNull()
    expect(h.state.kbdFocused).toBe(false)

    // Keyboard Tab onto the container selects the last bucket and sets kbdFocused.
    await act(async () => {
      h.state.containerProps.onFocus({
        target: h.containerEl,
        currentTarget: h.containerEl,
      } as unknown as React.FocusEvent<HTMLElement>)
    })
    expect(h.state.selected).toBe(3)
    expect(h.state.activeIdx).toBe(3)
    expect(h.state.kbdFocused).toBe(true)

    // Unhandled key leaves event untouched.
    const tabPrevent = vi.fn()
    await act(async () => {
      h.state.containerProps.onKeyDown({ key: "Tab", preventDefault: tabPrevent } as unknown as React.KeyboardEvent<HTMLElement>)
    })
    expect(tabPrevent).not.toHaveBeenCalled()

    // ArrowLeft steps down and prevents default.
    const leftPrevent = vi.fn()
    await act(async () => {
      h.state.containerProps.onKeyDown({ key: "ArrowLeft", preventDefault: leftPrevent } as unknown as React.KeyboardEvent<HTMLElement>)
    })
    expect(leftPrevent).toHaveBeenCalledTimes(1)
    expect(h.state.selected).toBe(2)

    // Moving focus to a child inside the container keeps kbdFocused.
    await act(async () => {
      h.state.containerProps.onBlur({
        currentTarget: h.containerEl,
        relatedTarget: h.childEl,
      } as unknown as React.FocusEvent<HTMLElement>)
    })
    expect(h.state.kbdFocused).toBe(true)

    // Escape while focused on the Close button clears state and returns focus without re-selecting.
    h.doc.activeElement = h.childEl
    const escPrevent = vi.fn()
    await act(async () => {
      h.state.containerProps.onKeyDown({ key: "Escape", preventDefault: escPrevent } as unknown as React.KeyboardEvent<HTMLElement>)
    })
    expect(escPrevent).toHaveBeenCalledTimes(1)
    expect(h.state.selected).toBeNull()
    expect(h.state.hovered).toBeNull()
    expect(h.containerEl.focus).toHaveBeenCalledTimes(1)

    // Escape when nothing is active does not prevent default.
    const idleEsc = vi.fn()
    await act(async () => {
      h.state.containerProps.onKeyDown({ key: "Escape", preventDefault: idleEsc } as unknown as React.KeyboardEvent<HTMLElement>)
    })
    expect(idleEsc).not.toHaveBeenCalled()

    // Blur to an outside element clears kbdFocused, selected, and hovered.
    await act(async () => {
      h.state.containerProps.onKeyDown({ key: "Home", preventDefault: vi.fn() } as unknown as React.KeyboardEvent<HTMLElement>)
    })
    expect(h.state.selected).toBe(0)
    expect(h.state.kbdFocused).toBe(true)
    await act(async () => {
      h.state.containerProps.onBlur({
        currentTarget: h.containerEl,
        relatedTarget: h.outsideEl,
      } as unknown as React.FocusEvent<HTMLElement>)
    })
    expect(h.state.kbdFocused).toBe(false)
    expect(h.state.selected).toBeNull()
    expect(h.state.hovered).toBeNull()
  })

  it("suppresses auto-selection on pointer focus, clears stale hover on second toggle, and resets on key/count change", async () => {
    const h = await mountHook(4, "day")

    await act(async () => {
      h.state.containerProps.onPointerDownCapture()
      h.state.containerProps.onFocus({
        target: h.containerEl,
        currentTarget: h.containerEl,
      } as unknown as React.FocusEvent<HTMLElement>)
    })
    expect(h.state.selected).toBeNull()
    expect(h.state.kbdFocused).toBe(false)

    // pointerup clears the pointer flag on the next tick.
    await act(async () => {
      h.state.containerProps.onPointerDownCapture()
      h.win.dispatchEvent(new Event("pointerup"))
      vi.runAllTimers()
    })

    // Toggling selects; pinned selection beats hover preview.
    await act(async () => {
      h.state.toggleSelect(1)
      h.state.setHovered(3)
    })
    expect(h.state.selected).toBe(1)
    expect(h.state.hovered).toBe(3)
    expect(h.state.activeIdx).toBe(1)

    // Blur while pointer-pinned (kbdFocused === false) keeps the callout pinned.
    await act(async () => {
      h.state.containerProps.onBlur({
        currentTarget: h.containerEl,
        relatedTarget: h.outsideEl,
      } as unknown as React.FocusEvent<HTMLElement>)
    })
    expect(h.state.selected).toBe(1)

    // Second tap/click on the same bar clears BOTH selected and stale hovered.
    await act(async () => {
      h.state.setHovered(1)
      h.state.toggleSelect(1)
    })
    expect(h.state.selected).toBeNull()
    expect(h.state.hovered).toBeNull()
    expect(h.state.activeIdx).toBeNull()

    // Re-pin and test inside vs outside pointerdown.
    await act(async () => {
      h.state.toggleSelect(1)
    })
    await act(async () => {
      const inside = new Event("pointerdown")
      Object.defineProperty(inside, "target", { value: h.childEl })
      h.doc.dispatchEvent(inside)
    })
    expect(h.state.selected).toBe(1)

    await act(async () => {
      const outside = new Event("pointerdown")
      Object.defineProperty(outside, "target", { value: h.outsideEl })
      h.doc.dispatchEvent(outside)
    })
    expect(h.state.selected).toBeNull()
    expect(h.state.hovered).toBeNull()

    // Shrinking count clears selection and growing back does not resurrect it.
    await act(async () => {
      h.state.toggleSelect(3)
    })
    expect(h.state.selected).toBe(3)
    await h.setCount(2, "day")
    expect(h.state.selected).toBeNull()
    expect(h.state.activeIdx).toBeNull()
    await h.setCount(4, "day")
    expect(h.state.selected).toBeNull()

    // Changing resetKey clears active selection even when count stays identical.
    await act(async () => {
      h.state.toggleSelect(2)
      h.state.setHovered(1)
    })
    await h.setCount(4, "week")
    expect(h.state.selected).toBeNull()
    expect(h.state.hovered).toBeNull()
    expect(h.state.activeIdx).toBeNull()
  })
})
