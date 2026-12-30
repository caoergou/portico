import { afterEach, expect, it, vi } from "vitest"
import { pluginFilter, pluginMatches } from "./plugin-catalog"
import { previewPlugin, readPreview } from "./plugin-preview"

afterEach(() => vi.unstubAllGlobals())

it("finds the example by provider and subscription, never as a tool", () => {
  const plugin = { ...previewPlugin, name: "Studio 用量报告（示例）" }
  const filter = pluginFilter("?kind=provider&subtype=subscription")
  for (const word of ["studio", "用量", "供应商", "订阅"]) {
    expect(pluginMatches(plugin, filter, word, "供应商", "订阅")).toBe(true)
  }
  expect(pluginMatches(plugin, pluginFilter("?kind=tool"), "", "供应商", "订阅")).toBe(false)
})

it("accepts only the demo's local states, including after a reload with storage disabled", () => {
  const getItem = vi.fn()
  vi.stubGlobal("sessionStorage", { getItem })
  for (const value of ["linked", "enabled", "disabled", "paused"]) {
    getItem.mockReturnValue(value)
    expect(readPreview()).toBe(value)
    expect(getItem).toHaveBeenCalledWith("tollarch.demo.reader.v1")
  }
  for (const value of ["", "installed", '{"access":"inference"}', null]) {
    getItem.mockReturnValue(value)
    expect(readPreview()).toBe("available")
  }
  getItem.mockImplementation(() => { throw new Error() })
  expect(readPreview()).toBe("available")
})
