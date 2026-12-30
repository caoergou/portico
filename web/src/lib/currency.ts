// The display currency and fixed rates the gateway sends with the session.
// They change how amounts are shown, never what was charged.
export type DisplaySetting = { display: string; rates: Record<string, number> }

const usd: DisplaySetting = { display: "USD", rates: {} }
let setting = usd

export const currencyCode = (c: unknown): c is string => typeof c === "string" && /^[A-Z]{3}$/.test(c)

export function validDisplay(v: unknown): v is DisplaySetting {
  const s = v as DisplaySetting
  return !!s && currencyCode(s.display) && !!s.rates && typeof s.rates === "object" && !Array.isArray(s.rates)
    && Object.entries(s.rates).every(([c, r]) => currencyCode(c) && Number.isFinite(r) && r > 0)
}

// An unreadable setting shows every amount in the currency it was settled in.
export function setDisplayCurrency(v: unknown) {
  setting = validDisplay(v) ? { display: v.display, rates: { ...v.rates } } : usd
}

export const displayCurrency = () => setting.display
export const rateCurrencies = () => Object.keys(setting.rates).sort()

const usdPer = (code: string) => (code === "USD" ? 1 : setting.rates[code])

// Rank balances in micro-units, before any display rounding. Read the rate
// as its decimal digits and exponent, as the gateway does in quota.exchange.
export function compareMicros(a: number, from: string, b: number, to: string) {
  if (from === to) return Math.sign(a - b)
  const left = usdPer(from), right = usdPer(to)
  if (!(left > 0 && right > 0)) return undefined
  const product = (micros: number, rate: number) => {
    const [mantissa, exponent] = rate.toExponential().split("e")
    const digits = mantissa.replace(".", "")
    return { units: BigInt(micros) * BigInt(digits), power: Number(exponent) - digits.length + 1 }
  }
  const x = product(a, left), y = product(b, right)
  const power = Math.min(x.power, y.power)
  const delta = x.units * 10n ** BigInt(x.power - power) - y.units * 10n ** BigInt(y.power - power)
  return delta < 0n ? -1 : delta > 0n ? 1 : 0
}

// Known subtotals converted to target when both currencies have configured rates.
// An amount whose currency has no rate keeps its own currency: it is neither dropped
// nor added to another currency.
export function inCurrency(cost: Record<string, number>, target: string): Record<string, number> {
  if (!currencyCode(target)) return { ...cost }
  const to = usdPer(target)
  const out: Record<string, number> = {}
  for (const [code, value] of Object.entries(cost)) {
    if (code === target) {
      out[target] = (out[target] ?? 0) + value
      continue
    }
    const from = usdPer(code)
    const dest = from > 0 && to > 0 ? target : code
    out[dest] = (out[dest] ?? 0) + (dest === code ? value : (value * from) / to)
  }
  return out
}

export function inDisplay(cost: Record<string, number>): Record<string, number> {
  return inCurrency(cost, setting.display)
}

// One amount in the display currency. Without both rates it keeps its own currency.
export function toDisplay(value: number, code: string): [string, number] {
  const [[shown, amount]] = Object.entries(inDisplay({ [code]: value }))
  return [shown, amount]
}

const sign = (text: string, code: string) => (code === "USD" ? "$" + text : text + " " + code)

// Two decimals; USD keeps its sign, other currencies are followed by their code.
// The amount is shown as it is: callers with a settled or configured amount use money().
export function formatMoney(value: number, code: string) {
  if (value > 0 && value < 0.01) return code === "USD" ? "< $0.01" : "< 0.01 " + code
  return sign(value.toLocaleString("en-US", { minimumFractionDigits: 2, maximumFractionDigits: 2 }), code)
}

// Any amount a page shows: converted to the display currency, then formatted.
export function money(value: number, code = "USD") {
  const [shown, amount] = toDisplay(value, code)
  return formatMoney(amount, shown)
}

// Amounts in several currencies as one text, converted where a rate allows it.
export function moneySum(cost: Record<string, number>) {
  return Object.entries(inDisplay(cost)).map(([code, amount]) => formatMoney(amount, code)).join(" + ") || formatMoney(0, setting.display)
}

// Preserve the millionths used in the request export. Currency conversion
// may produce even smaller values, which should never appear as zero.
export function estimateAmount(cost: Record<string, number>) {
  return Object.entries(inDisplay(cost)).map(([code, amount]) => {
    const text = amount > 0 && amount < 0.000001 ? unitAmount(amount)
      : amount.toLocaleString("en-US", { minimumFractionDigits: 2, maximumFractionDigits: 6 })
    return sign(text, code)
  }).join(" + ")
}

export const validCost = (cost: unknown) => cost === undefined ||
  (!!cost && typeof cost === "object" && !Array.isArray(cost) && Object.values(cost).every((n) => Number.isFinite(n) && n >= 0))

export const hasAmount = (cost?: Record<string, number>): cost is Record<string, number> => !!cost && Object.values(cost).some((n) => n > 0)

// The one rule for a unit price: two decimals from 1 up, three significant digits
// below it, so a small price stays readable and never rounds to zero.
export function unitAmount(value: number) {
  const small = value > 0 && value < 1
  // Fixed-point formatting past 20 places is unavailable on some browsers.
  if (small && value < 1e-18) return value.toExponential(2)
  const digits = small ? Math.max(2, 2 - Math.floor(Math.log10(value))) : 2
  return value.toLocaleString("en-US", { minimumFractionDigits: 2, maximumFractionDigits: digits })
}

// A unit price already in the currency we will show.
export function formatUnitMoney(value: number, code: string) {
  return sign(unitAmount(value), code)
}

// A unit price converted like money(). Editors, stored prices and settlement keep the exact value.
export function unitMoney(value: number, code = "USD") {
  const [shown, amount] = toDisplay(value, code)
  return formatUnitMoney(amount, shown)
}

// An input and an output price. The currency code is written once.
export function unitPair(input: number, output: number, code = "USD") {
  const [shown, first] = toDisplay(input, code)
  const [, second] = toDisplay(output, code)
  return shown === "USD" ? `$${unitAmount(first)} / $${unitAmount(second)}` : `${unitAmount(first)} / ${unitAmount(second)} ${shown}`
}
