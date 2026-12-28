import { readFileSync } from "node:fs"
import { join } from "node:path"
import { createElement as h } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { describe, expect, it, vi } from "vitest"

import { I18nProvider, translate } from "@/i18n"
import {
  catalogSyncFailureKey,
  Currency,
  DEFAULT_UNITS_PER_USD,
  defaultUnitsPerUSD,
  invalidRateFocusTarget,
  ModelCatalogSection,
  rateValue,
  rebaseCurrency,
  resolveRateOnSelect,
  startCurrency,
  SUPPORTED_CURRENCIES,
} from "./instance"

describe("Currency settings defaults", () => {
  it("provides a positive reference default for every supported non-USD currency", () => {
    for (const code of SUPPORTED_CURRENCIES) {
      if (code === "USD") continue
      const fallback = defaultUnitsPerUSD(code)
      expect(fallback, `missing default for ${code}`).toBeTruthy()
      const parsed = rateValue(fallback ?? "")
      expect(parsed, `invalid default for ${code}`).toBeGreaterThan(0)
    }
    expect(Object.keys(DEFAULT_UNITS_PER_USD).sort()).toEqual(
      SUPPORTED_CURRENCIES.filter((c) => c !== "USD").sort(),
    )
  })

  it("prefills reference rate when switching to an unset currency, preserves saved rates, and cleans up untouched auto-fills", () => {
    // Switching from USD to CNY with empty rates prefills 7.2 and marks it auto-filled.
    const toCNY = resolveRateOnSelect({ CNY: "" }, new Set(), "USD", "CNY")
    expect(toCNY.rates.CNY).toBe("7.2")
    expect(toCNY.autoFilled.has("CNY")).toBe(true)

    // Switching straight back to USD without editing clears the auto-filled value.
    const backToUSD = resolveRateOnSelect(toCNY.rates, toCNY.autoFilled, "CNY", "USD")
    expect(backToUSD.rates.CNY).toBe("")
    expect(backToUSD.autoFilled.size).toBe(0)

    // Switching to CNY when user already has a rate preserves it and does not mark auto-filled.
    const keepSaved = resolveRateOnSelect({ CNY: "8" }, new Set(), "USD", "CNY")
    expect(keepSaved.rates.CNY).toBe("8")
    expect(keepSaved.autoFilled.size).toBe(0)

    // Once user edits the prefilled value (removed from autoFilled), switching away keeps their input.
    const edited = resolveRateOnSelect({ CNY: "7.35" }, new Set(), "CNY", "EUR")
    expect(edited.rates.CNY).toBe("7.35")
    expect(edited.rates.EUR).toBe("0.92")
    expect(edited.autoFilled.has("EUR")).toBe(true)
    expect(edited.autoFilled.has("CNY")).toBe(false)
  })

  it("does not show a bare '7.2' placeholder when USD is active and no rate is saved", () => {
    const html = renderToStaticMarkup(
      h(
        I18nProvider,
        null,
        h(Currency, {
          saved: {
            revision: 0,
            settings: { timezone: "UTC", exchange_rates: {}, display_currency: "USD" },
          },
          reload: vi.fn(),
          done: false,
          setDone: vi.fn(),
        }),
      ),
    )
    expect(html).not.toContain('placeholder="7.2"')
    expect(html).toContain('placeholder="e.g. 7.2"')
    expect(html).toContain('value=""')
  })

  it("prefills the real value when the saved display currency is non-USD without a stored rate", () => {
    const html = renderToStaticMarkup(
      h(
        I18nProvider,
        null,
        h(Currency, {
          saved: {
            revision: 0,
            settings: { timezone: "UTC", exchange_rates: {}, display_currency: "CNY" },
          },
          reload: vi.fn(),
          done: false,
          setDone: vi.fn(),
        }),
      ),
    )
    expect(html).toContain('value="7.2"')
    expect(html).toContain("Reference rate prefilled")
  })

  it("lets a rate that somebody saved replace a suggested one, never a typed one", () => {
    const at = (revision: number, exchange_rates: Record<string, number>) => ({ revision, settings: { timezone: "UTC", display_currency: "USD", exchange_rates } })
    const start = startCurrency(at(4, {}))
    const suggested = { ...start, display: "JPY", ...resolveRateOnSelect(start.rates, start.autoFilled, "USD", "JPY") }
    expect(suggested.autoFilled.has("JPY")).toBe(true)
    const latest = at(5, { JPY: 1 / 160 })
    const kept = rebaseCurrency(suggested, latest)!
    expect([kept.display, kept.rates.JPY, kept.autoFilled.has("JPY")]).toEqual(["JPY", "160", false])
    const typed = { ...suggested, rates: { ...suggested.rates, JPY: "155" }, autoFilled: new Set<string>() }
    expect(rebaseCurrency(typed, latest)!.rates.JPY).toBe("155")
    // Nobody saved one, so the suggestion stays one.
    expect(rebaseCurrency(suggested, at(5, { EUR: 1.25 }))!.autoFilled.has("JPY")).toBe(true)
  })

  it("moves focus only on submit validation failure, never when changing the currency select", () => {
    expect(invalidRateFocusTarget([["CNY", null], ["EUR", 1.1]], "EUR", ["USD", "EUR"])).toBe("CNY")
    expect(invalidRateFocusTarget([["CNY", undefined]], "EUR", ["USD"])).toBe("EUR")
    expect(invalidRateFocusTarget([["CNY", undefined]], "USD", ["USD"])).toBeUndefined()
    expect(invalidRateFocusTarget([["CNY", 0.14]], "CNY", ["USD", "CNY"])).toBeUndefined()

    const source = readFileSync(join(__dirname, "instance.tsx"), "utf8")
    expect(source).not.toContain("pendingFocus")
    const selectStart = source.indexOf("function selectDisplayCurrency")
    const saveStart = source.indexOf("async function save(e: React.FormEvent)", selectStart)
    expect(selectStart).toBeGreaterThan(-1)
    expect(saveStart).toBeGreaterThan(selectStart)
    const selectFn = source.slice(selectStart, saveStart)
    expect(selectFn).not.toContain(".focus")
    const saveFn = source.slice(saveStart, source.indexOf("return (", saveStart))
    expect(saveFn).toContain("invalidRateFocusTarget")
    expect(saveFn).toContain(".focus?.()")
  })
})

describe("catalog sync errors", () => {
  it("uses the dedicated catalog refresh label when the catalog is unavailable", () => {
    const html = renderToStaticMarkup(
      h(I18nProvider, null, h(ModelCatalogSection, { initial: { available: false }, reload: vi.fn() })),
    )
    expect(html).toContain("Refresh model catalog")
    expect(html).not.toContain("Refresh audit log")
    expect(translate("zh-CN", "settings.catalogRefresh")).toBe("刷新模型目录")
  })
  it("asks for a different proxy when the saved one is unavailable", () => {
    const key = catalogSyncFailureKey("catalog_proxy_unavailable")
    expect(translate("en", key)).toContain("Choose an available proxy and try again")
    expect(translate("zh-CN", key)).toContain("请选择可用的代理后重试")
  })

  it("names a proxy save failure in both languages without displaying storage diagnostics", () => {
    const key = catalogSyncFailureKey("catalog_proxy_save_failed")
    expect(translate("en", key)).toContain("Could not save the catalog sync proxy")
    expect(translate("zh-CN", key)).toContain("无法保存模型目录的同步代理")
    expect(catalogSyncFailureKey("catalog_sync_failed")).toBe("settings.catalogSyncFailed")
    expect(catalogSyncFailureKey("private-storage-marker")).toBe("settings.catalogSyncFailed")
  })
})
