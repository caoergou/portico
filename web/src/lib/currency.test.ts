import { afterEach, describe, expect, it } from "vitest"
import { eventCost } from "@/pages/status/data"
import { formatUSD } from "@/pages/overview/overview-data"
import { amountsWrite, limitsInDisplay, poolInDisplay } from "@/pages/people/data"
import { amount as sessionAmount } from "@/pages/sessions/data"
import { unitPrice } from "@/pages/usage/data"
import { formatRatePair, rateInDisplay, rates } from "@/pages/vendors/account"
import { formatMoney, inDisplay, money, rateCurrencies, setDisplayCurrency, unitAmount, unitMoney, unitPair } from "./currency"

afterEach(() => setDisplayCurrency(undefined))

describe("display currency", () => {
  it("shows settled amounts as settled when no setting is known", () => {
    expect(inDisplay({ USD: 1, CNY: 7 })).toEqual({ USD: 1, CNY: 7 })
    expect(formatUSD(412.6)).toBe("$412.60")
  })

  it("converts only amounts whose currency has a rate", () => {
    setDisplayCurrency({ display: "CNY", rates: { CNY: 0.125 } })
    expect(inDisplay({ USD: 1, CNY: 2 })).toEqual({ CNY: 10 })
    // EUR has no rate: it stays apart and is never added to the CNY figure.
    expect(inDisplay({ USD: 1, EUR: 3 })).toEqual({ CNY: 8, EUR: 3 })
    expect(formatUSD(1)).toBe("8.00 CNY")
    expect(eventCost({ cost: { USD: 1, EUR: 3 }, pending: true }, "Pending", "—")).toBe("8.00 CNY + 3.00 EUR + Pending")
    // Unknown stays unknown, never zero.
    expect(eventCost({ cost: {}, pending: false }, "Pending", "—")).toBe("—")
    expect(rateCurrencies()).toEqual(["CNY"])
  })

  it("rejects a malformed setting", () => {
    for (const bad of [null, { display: "cny", rates: {} }, { display: "USD", rates: { CNY: 0 } }, { display: "USD", rates: [] }]) {
      setDisplayCurrency({ display: "CNY", rates: { CNY: 0.14 } })
      setDisplayCurrency(bad)
      expect(inDisplay({ USD: 1 })).toEqual({ USD: 1 })
    }
  })

  it("formats small amounts without showing zero", () => {
    expect(formatMoney(0.004, "CNY")).toBe("< 0.01 CNY")
    expect(formatMoney(0, "CNY")).toBe("0.00 CNY")
    expect(formatMoney(1234.5, "USD")).toBe("$1,234.50")
  })
})

describe("one display currency everywhere", () => {
  const cny = () => setDisplayCurrency({ display: "CNY", rates: { CNY: 0.125 } })

  it("shows a USD limit, price or charge in the display currency", () => {
    cny()
    expect(money(50, "USD")).toBe("400.00 CNY")
    expect(money(2, "EUR")).toBe("2.00 EUR")
    expect(unitMoney(0.000001, "USD")).toBe("0.000008 CNY")
    expect(unitMoney(3, "USD")).toBe("24.00 CNY")
    expect(formatRatePair(String, { currency: "USD", input_microdollars_per_1m: 3_000_000, output_microdollars_per_1m: 15_000_000 })).toBe("24.00 / 120.00 CNY")
    expect(sessionAmount(1_000_000, "USD")).toBe("8.00 CNY")
    expect(unitPrice(1, "USD")).toBe("8.00 CNY")
  })

  it("prefills forms in the display currency and keeps a currency without a rate", () => {
    cny()
    const quota = { revision: 1, limits: [
      { period: "monthly" as const, currency: "USD", amount: 50_000_000 },
      { period: "daily" as const, currency: "EUR", amount: 1_000_000 },
    ] }
    expect(limitsInDisplay(quota).limits).toEqual([
      { period: "monthly", currency: "CNY", amount: 400_000_000 },
      { period: "daily", currency: "EUR", amount: 1_000_000 },
    ])
    // Saving one edit rewrites the converted limit and keeps the one without a rate.
    expect(amountsWrite(limitsInDisplay(quota), "CNY", { weeklyCNY: "100" })?.limits).toEqual([
      { period: "monthly", currency: "CNY", amount: 400_000_000 },
      { period: "daily", currency: "EUR", amount: 1_000_000 },
      { period: "weekly", currency: "CNY", amount: 100_000_000 },
    ])
    const pool = poolInDisplay({ group_id: "g", name: "g", shared_pool_enabled: true, shared_pool_currency: "USD",
      shared_pool_daily_micros: 0, shared_pool_weekly_micros: 0, shared_pool_monthly_micros: 100_000_000 })
    expect([pool.shared_pool_currency, pool.shared_pool_monthly_micros]).toEqual(["CNY", 800_000_000])
    expect(rateInDisplay({ currency: "USD", input_microdollars_per_1m: 400_000, output_microdollars_per_1m: 1_600_000 }))
      .toEqual({ currency: "CNY", input_microdollars_per_1m: 3_200_000, output_microdollars_per_1m: 12_800_000 })
    expect(rateInDisplay({ currency: "EUR", input_microdollars_per_1m: 1 })).toEqual({ currency: "EUR", input_microdollars_per_1m: 1 })
    expect(rateInDisplay({ currency: "USD", input_microdollars_per_1m: 400_000, output_microdollars_per_1m: 1_600_000,
      explicit_cache_read_microdollars_per_1m: 50_000, cache_write_1h_microdollars_per_1m: 800_000,
      explicit_cache_read_bps: 1_000, cache_write_1h_bps: 20_000,
      tiers: [{ above_tokens: 200_000, input_microdollars_per_1m: 1_000_000, output_microdollars_per_1m: 2_000_000,
        cache_read_microdollars_per_1m: 100_000 }] })).toEqual({
      currency: "CNY", input_microdollars_per_1m: 3_200_000, output_microdollars_per_1m: 12_800_000,
      explicit_cache_read_microdollars_per_1m: 400_000, cache_write_1h_microdollars_per_1m: 6_400_000,
      explicit_cache_read_bps: 1_000, cache_write_1h_bps: 20_000,
      tiers: [{ above_tokens: 200_000, input_microdollars_per_1m: 8_000_000, output_microdollars_per_1m: 16_000_000,
        cache_read_microdollars_per_1m: 800_000 }] })
  })

  it("does not rewrite a saved price the form only showed converted", () => {
    cny()
    const saved = { currency: "USD", input_microdollars_per_1m: 400_000, output_microdollars_per_1m: 1_600_000 }
    const form = (input: string) => {
      const f = new FormData()
      f.set("rate_currency", "CNY")
      f.set("input_microdollars_per_1m", input)
      f.set("output_microdollars_per_1m", "12.8")
      return f
    }
    expect(rates(form("3.2"), saved)).toBeUndefined()
    expect(rates(form("3"), saved)).toEqual({ currency: "CNY", input_microdollars_per_1m: 3_000_000, output_microdollars_per_1m: 12_800_000 })
  })
})

describe("a unit price", () => {
  it("has two decimals from 1 up and three significant digits below", () => {
    for (const [value, text] of [[12.797568, "12.80"], [1, "1.00"], [0.431561, "0.432"], [0.0375, "0.0375"], [0.5, "0.50"],
      [0.99999, "1.00"], [0.0000012345, "0.00000123"], [1e-18, "0.000000000000000001"],
      [1.2345e-21, "1.23e-21"], [0, "0.00"], [1234.5, "1,234.50"]] as const) expect(unitAmount(value)).toBe(text)
  })

  it("writes the currency once per pair", () => {
    setDisplayCurrency({ display: "CNY", rates: { CNY: 0.125 } })
    expect(unitPair(1.6, 4.8, "USD")).toBe("12.80 / 38.40 CNY")
    expect(unitPair(1, 2, "EUR")).toBe("1.00 / 2.00 EUR")
    setDisplayCurrency(undefined)
    expect(unitPair(3, 15)).toBe("$3.00 / $15.00")
  })
})
