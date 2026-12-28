import { expect, it, vi } from "vitest"
import { DialogContent } from "./dialog"
import { SheetContent } from "./sheet"

it("focuses the first field on opening a dialog unless its caller took focus", () => {
  const field = { focus: vi.fn() }
  const event = new Event("open", { cancelable: true })
  Object.defineProperty(event, "target", { value: { querySelector: () => field } })
  DialogContent({}).props.children[1].props.onOpenAutoFocus(event)
  expect(event.defaultPrevented).toBe(true)
  expect(field.focus).toHaveBeenCalledOnce()
  DialogContent({}).props.children[1].props.onOpenAutoFocus(event)
  expect(field.focus).toHaveBeenCalledOnce()
})

it("keeps the focus outline off the entire sheet", () => {
  expect(SheetContent({}).props.children[1].props.className.split(" ")).toContain("outline-none")
})
