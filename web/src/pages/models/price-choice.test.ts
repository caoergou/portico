import { createElement as h } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, describe, expect, it, vi } from "vitest"

import { I18nProvider } from "@/i18n"
import type { Price } from "./data"
import { PriceForm, priceSettings, startChoice, withoutOwn, type PriceDraft } from "./price-form"
import type { OfficialPrice, SupplierStatus } from "./suppliers"

const price = (input: number, output: number, extra: Partial<Price> = {}): Price =>
  ({ currency: "USD", source: "official", input, output, cache_read: 0.1, cache_write: null, ...extra })
const china: OfficialPrice = { model: "glm-5.2", price: price(1.2, 4.2), list: { id: "zhipuai", name: "Zhipu AI", display_names: { en: "Zhipu AI", "zh-CN": "智谱 AI" }, site: "china", official: true } }
const world: OfficialPrice = { model: "glm-5.2", price: price(1.4, 4.4), list: { id: "zai", name: "Z.AI", site: "global", official: true } }
const status = (extra: Partial<SupplierStatus> = {}): SupplierStatus =>
  ({ model: "glm", connection_id: "a", upstream_model: "glm-5.2", status: "working", test_requests: 1, formats: [], unpriced_effect: "refused", official_offers: [world, china], ...extra })
const empty: PriceDraft = { input: "", output: "", cacheRead: "", cacheWrite: "" }
const typed: PriceDraft = { input: "3", output: "4", cacheRead: "", cacheWrite: "" }
const usd = { currency: "USD" }
const own = { currency: "USD", input_microdollars_per_1m: 3e6, output_microdollars_per_1m: 4e6 }

describe("the choice of a price", () => {
  it("starts with what applies now, and is absent when the maker is not known", () => {
    expect(startChoice(status())).toBe("none")
    expect(startChoice(status({ official_price: china }))).toBe("list:zhipuai/glm-5.2")
    expect(startChoice(status({ own_price: true }))).toBe("own")
    expect(startChoice(status({ official_offers: undefined }))).toBeUndefined()
    expect(startChoice()).toBeUndefined()
  })

  it("sends only what changes", () => {
    const at = (s: SupplierStatus | undefined, choice: string | undefined, draft = empty, before = empty) => priceSettings(s, choice, usd, draft, before)
    expect(at(status(), "none").settings).toEqual({})
    expect(at(status(), "list:zhipuai/glm-5.2").settings).toEqual({ official_price: { list: "zhipuai", model: "glm-5.2" } })
    expect(at(status({ official_price: china }), "list:zhipuai/glm-5.2").settings).toEqual({})
    // 任一接口缺价时，再次保存当前已选的官方价会重新下发以补齐缺价格式；已不在可选项中的不会下发。
    expect(at(status({ unpriced: true, official_price: china }), "list:zhipuai/glm-5.2").settings).toEqual({ official_price: { list: "zhipuai", model: "glm-5.2" } })
    expect(at(status({ unpriced: true, official_price: { ...china, price: null }, official_offers: [world] }), "list:zhipuai/glm-5.2").settings).toEqual({})
    expect(at(status({ official_price: china }), "none").settings).toEqual({ clear_official_price: true })
    expect(at(status({ own_price: true }), "none", typed, typed).settings).toEqual({ clear_rate_card: true })
    expect(at(status({ own_price: true }), "own", typed, typed).settings).toEqual({})
    // The amounts of the official price are filled in, and choosing one's own keeps them.
    expect(at(status({ official_price: china }), "own", typed, typed).settings.rate_card).toMatchObject(own)
    expect(at(status(), "own", typed).settings.rate_card).toMatchObject(own)
    // Empty amounts are no price of one's own, as in the form without a choice.
    expect(at(status({ official_price: china }), "own", empty, typed).settings).toEqual({ clear_official_price: true })
    expect(at(status(), "own", { ...typed, output: "" })).toEqual({ settings: {}, problem: "outputMissing" })
    expect(at(undefined, undefined, empty, typed).settings).toEqual({ clear_rate_card: true })
  })

  it("names the price that applies without the choice", () => {
    const listed = price(2, 3, { source: "provider" })
    expect(withoutOwn(status({ official_price: china, price_without_own: listed }), china.price).price).toBe(listed)
    expect(withoutOwn(status(), listed).price).toBe(listed)
  })
})

describe("the form", () => {
  afterEach(() => vi.unstubAllGlobals())
  const form = (s: SupplierStatus, choice = startChoice(s), otherwise = withoutOwn(s, null)) => renderToStaticMarkup(h(I18nProvider, null, h(PriceForm, {
    status: s, choice, choose() {}, otherwise, factorPath: "/vendors/a?edit=1", draft: empty, change() {}, currency: "USD",
  })))
  const chosen = (html: string) => [...html.matchAll(/<input type="radio"[^>]*>/g)].filter(([x]) => x.includes("checked")).map(([x]) => /value="([^"]*)"/.exec(x)![1])

  it("offers both sites with their amounts and chooses neither", () => {
    const html = form(status())
    expect(chosen(html)).toEqual(["none"])
    expect(html).toContain("Official price of Z.AI (Global)")
    expect(html).toContain("Official price of Zhipu AI (China)")
    expect(html).toContain("$1.40 / $4.40")
    expect(html).toContain("$1.20 / $4.20")
    expect(html).toContain("A reseller may charge a different amount.")
    expect(html).toContain("Contract multiplier of this provider: 1.00")
    expect(html).toContain('href="/vendors/a?edit=1"')
    expect(html).toContain("Members with a spending limit cannot see or call this model.")
    expect(html).not.toContain('name="input"')
  })

  it("shows the amounts for a price of one's own only", () => {
    const html = form(status({ own_price: true }))
    expect(chosen(html)).toEqual(["own"])
    expect(html).toContain('name="input"')
    // Empty amounts are an answer here too, so the form says what they do.
    expect(html).toContain("With input and output empty, this model has no price at this provider.")
    expect(form(status({ official_offers: undefined, own_price: true }))).not.toContain('type="radio"')
  })

  it("keeps a choice that nothing offers any more", () => {
    const azure: OfficialPrice = { model: "gpt-5", price: price(1, 2, { source: "catalog" }), list: { id: "azure", name: "Azure" } }
    const kept = form(status({ official_price: azure, official_offers: undefined }))
    expect(chosen(kept)).toEqual(["list:azure/gpt-5"])
    expect(kept).toContain("Catalog price of Azure")
    expect(kept).toContain("you cannot return to this one")
    expect(kept).not.toContain("earlier version")
    // 改过基准模型后，原官方价不再在可选项里，不能误称为“旧版本保留”。
    const moved = form(status({ official_price: china, official_offers: [world] }))
    expect(moved).toContain("no longer offered")
    expect(moved).not.toContain("earlier version")
    const gone = form(status({ official_price: { ...china, price: null }, official_offers: [world] }))
    expect(chosen(gone)).toEqual(["list:zhipuai/glm-5.2"])
    expect(gone).toContain("no longer in the public catalog")
  })

  it("notes the peak price only for entries with prices by time of day", () => {
    const peak: OfficialPrice = { ...china, peak_only: true }
    const html = form(status({ official_offers: [world, peak] }))
    expect(html).toContain("Tollarch always uses the peak price.")
    expect(html.match(/data-official-peak=""/g)).toHaveLength(1)
    expect(form(status({ official_offers: [world] }))).not.toContain("peak price")

    vi.stubGlobal("navigator", { languages: ["zh-CN"] })
    const zh = form(status({ official_offers: [world, peak] }))
    expect(zh).toContain("Tollarch 始终按高峰价计算。")
    expect(zh.match(/data-official-peak=""/g)).toHaveLength(1)
  })

  it("names the maker and the factor in Chinese", () => {
    vi.stubGlobal("navigator", { languages: ["zh-CN"] })
    const half = { ...china, undated: true, price: price(0.6, 2.1, { cost_factor_bps: 5000 }) }
    const html = form(status({ official_offers: [half] }), undefined, { price: price(2, 3, { source: "provider" }) })
    expect(html).toContain("智谱 AI（中国站）官方价")
    expect(html).toContain("这里是 glm-5.2 的价格")
    expect(html).toContain("合同折扣系数：0.50")
    expect(html).toContain("自动")
    expect(html).toContain("供应商报价")
  })
})
