import { createElement as h } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, expect, it, vi } from "vitest"

import { I18nProvider } from "@/i18n"
import { IPPlace, ListedIP, validPlace, type Place } from "./ip-place"

afterEach(() => { vi.unstubAllGlobals() })

function draw(node: Parameters<typeof renderToStaticMarkup>[0], locale = "en") {
  vi.stubGlobal("localStorage", { getItem: () => locale })
  return renderToStaticMarkup(h(I18nProvider, null, node))
}
const text = (html: string) => html.replace(/<[^>]+>/g, "|").replace(/\|+/g, "|")
const show = (value: Place | undefined, locale = "en", explain = false) => text(draw(h(IPPlace, { value, explain }), locale))

it("names the country in the language of the console, and says that the place is approximate", () => {
  const place = { country: "CN", area: "上海市", operator: "电信" }
  expect(show(place)).toBe("|China · 上海市 · 电信 (approximate)|")
  expect(show(place, "zh-CN")).toBe("|中国 · 上海市 · 电信（大致位置）|")
  expect(show(place, "en", true)).toMatch(/\(approximate\)\|Estimated from the IP address\. A VPN, a proxy or a cloud server shows its exit/)
  expect(show(place, "zh-CN", true)).toMatch(/（大致位置）\|根据 IP 地址估算。/)
})

it("leaves out what is not known", () => {
  expect(show({ country: "US", operator: "Example Net" })).toBe("|United States · Example Net (approximate)|")
  expect(show({ country: "US" })).toBe("|United States (approximate)|")
})

it("tells an internal address, one without data and none at all apart", () => {
  for (const explain of [false, true]) {
    expect(show({ internal: true }, "en", explain)).toBe("|Internal address|")
    expect(show({ internal: true }, "zh-CN", explain)).toBe("|内网地址|")
    expect(show({}, "en", explain)).toBe("|No location data|")
    expect(show({}, "zh-CN", explain)).toBe("|没有位置信息|")
  }
  expect(show(undefined)).toBe("")
})

it("keeps the place out of the row of a list, behind a button that is the address", () => {
  expect(text(draw(h(ListedIP, { value: "8.8.8.8", place: { country: "US" } })))).toBe("|8.8.8.8|")
  expect(draw(h(ListedIP, { value: "8.8.8.8", place: { country: "US" } }))).toMatch(/^<button[^>]*aria-haspopup="dialog"/)
  expect(draw(h(ListedIP, { value: "8.8.8.8" }))).toBe("8.8.8.8")
})

it("refuses an answer of another shape", () => {
  for (const good of [undefined, {}, { internal: true }, { country: "US", area: "a", operator: "b" }]) expect(validPlace(good)).toBe(true)
  for (const bad of [null, "US", { country: "usa" }, { area: 1 }, { internal: "yes" }]) expect(validPlace(bad as never)).toBe(false)
})
