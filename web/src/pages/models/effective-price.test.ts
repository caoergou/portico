import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { describe, expect, it } from "vitest"

import { I18nProvider } from "@/i18n"
import type { Price } from "./data"
import { EffectivePriceTrace, effectivePriceLayer } from "./effective-price"

const basePrice: Price = {
  currency: "USD",
  source: "catalog",
  input: 3,
  output: 15,
  read_at: "2026-12-20T00:00:00Z",
}

describe("effectivePriceLayer", () => {
  it("reports unpriced only when backend says unpriced, otherwise unknown", () => {
    expect(effectivePriceLayer(null, { unpriced: true })).toBe("unpriced")
    expect(effectivePriceLayer({ ...basePrice, input: null }, { unpriced: true })).toBe("unpriced")
    expect(effectivePriceLayer(null)).toBe("unknown")
    expect(effectivePriceLayer({ ...basePrice, input: null }, { unpriced: false })).toBe("unknown")
    expect(effectivePriceLayer({ ...basePrice, output: null })).toBe("unknown")
  })

  it("treats explicit zero as a known priced layer", () => {
    expect(effectivePriceLayer({ ...basePrice, input: 0, output: 0, source: "plan" })).toBe("plan")
    expect(effectivePriceLayer({ ...basePrice, input: 0, output: 0, source: "rate_card" }, { own_price: true })).toBe("own")
  })

  it("reports differ when protocols do not share a single price", () => {
    expect(effectivePriceLayer(basePrice, { unpriced: false }, true)).toBe("differ")
  })

  it("distinguishes own custom price from inherited account price", () => {
    expect(effectivePriceLayer({ ...basePrice, source: "rate_card" }, { own_price: true })).toBe("own")
    expect(effectivePriceLayer({ ...basePrice, source: "rate_card" }, { own_price: false })).toBe("account")
  })

  it("maps backend sources directly", () => {
    expect(effectivePriceLayer({ ...basePrice, source: "catalog" })).toBe("catalog")
    expect(effectivePriceLayer({ ...basePrice, source: "base_model", base_model: "gpt-4o" })).toBe("base_model")
    expect(effectivePriceLayer({ ...basePrice, source: "official" })).toBe("official")
    expect(effectivePriceLayer({ ...basePrice, source: "provider" })).toBe("provider")
    expect(effectivePriceLayer({ ...basePrice, source: "plan" })).toBe("plan")
    expect(effectivePriceLayer({ ...basePrice, source: "unexpected" })).toBe("unknown")
  })
})

describe("EffectivePriceTrace", () => {
  it("renders unpriced status only when backend marks it unpriced, without $0.00", () => {
    const html = renderToStaticMarkup(createElement(I18nProvider, {
      children: createElement(EffectivePriceTrace, {
        price: null,
        status: { unpriced: true },
      }),
    }))
    expect(html).toContain('data-price-layer="unpriced"')
    expect(html).toContain("Unpriced")
    expect(html).not.toMatch(/\$0(\.0+)?/)
  })

  it("renders unknown when price is incomplete and backend did not mark unpriced", () => {
    const html = renderToStaticMarkup(createElement(I18nProvider, {
      children: createElement(EffectivePriceTrace, {
        price: { ...basePrice, input: null },
        status: { unpriced: false },
      }),
    }))
    expect(html).toContain('data-price-layer="unknown"')
    expect(html).toContain("Unknown")
    expect(html).not.toContain("Unpriced")
  })

  it("does not repeat Custom after Custom price or Account price", () => {
    const ownHtml = renderToStaticMarkup(createElement(I18nProvider, {
      children: createElement(EffectivePriceTrace, {
        price: { ...basePrice, source: "rate_card" },
        status: { own_price: true },
        factorPath: "/vendors/acc-1?edit=1",
      }),
    }))
    expect(ownHtml).toContain('data-price-layer="own"')
    expect(ownHtml).toContain("Custom price")
    expect(ownHtml).not.toContain("Custom price · Custom")
    expect(ownHtml).not.toMatch(/\$3(\.0+)?/)
    expect(ownHtml).not.toContain("If removed")
    expect(ownHtml).not.toContain("data-price-factor")
    expect(ownHtml).not.toContain("/vendors/acc-1?edit=1")

    const accHtml = renderToStaticMarkup(createElement(I18nProvider, {
      children: createElement(EffectivePriceTrace, {
        price: { ...basePrice, source: "rate_card" },
        status: { own_price: false },
      }),
    }))
    expect(accHtml).toContain('data-price-layer="account"')
    expect(accHtml).toContain("Account price")
    expect(accHtml).not.toContain("Custom")
  })

  it("shows the account factor only when the price in use carries it", () => {
    const trace = (props: Parameters<typeof EffectivePriceTrace>[0]) => renderToStaticMarkup(createElement(I18nProvider, {
      children: createElement(EffectivePriceTrace, { factorPath: "/vendors/acc-1?edit=1", ...props }),
    }))
    const official = trace({ price: { ...basePrice, source: "official", cost_factor_bps: 8500 } })
    expect(official).toContain('data-price-factor="8500"')
    expect(official).toContain("0.85")
    expect(official).toContain("/vendors/acc-1?edit=1")
    expect(official).toContain("max-md:min-h-11")
    expect(trace({ price: { ...basePrice, source: "plan", input: 0, output: 0 } })).not.toContain("data-price-factor")
    expect(trace({ price: { ...basePrice, cost_factor_bps: 8500 }, pricesDiffer: true })).not.toContain("data-price-factor")
  })

  it("shows prices differ instead of first protocol price", () => {
    const html = renderToStaticMarkup(createElement(I18nProvider, {
      children: createElement(EffectivePriceTrace, {
        price: basePrice,
        pricesDiffer: true,
      }),
    }))
    expect(html).toContain('data-price-layer="differ"')
    expect(html).toContain("Prices differ")
    expect(html).not.toContain("Public catalog")
  })
})
