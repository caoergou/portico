import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { useI18n } from "@/i18n"
import { money, unitMoney, unitPair } from "@/lib/currency"
import { Heading } from "@/components/heading"
import { DisplayPriceSource } from "./models/facts"
import type { Price } from "./models/data"

type TierRates = {
  input_microdollars_per_1m?: number
  output_microdollars_per_1m?: number
  cache_read_microdollars_per_1m?: number
  cache_write_microdollars_per_1m?: number
}
type Quote = TierRates & {
  currency: string
  cache_write_1h_microdollars_per_1m?: number
  explicit_cache_read_microdollars_per_1m?: number
  tiers?: (TierRates & { above_tokens: number })[]
}
export type Item = {
  id: string; account: string; model: string; observed: string; checked?: string
  kind: "addition" | "price" | "retirement"; source: string
  date?: string; previous?: string; successor?: string; later?: string; deferred: boolean; applies?: boolean
  before?: Quote; after?: Quote
  estimate?: { currency: string; before: number; after: number; difference: number }
  effective: Record<string, Price | null>
  groups?: string[]; fixed?: string[]
  context?: number; inputs?: string[]
  /** The models that do not use the new price yet. */
  behind?: string[]
  estimate_reason?: "price" | "write" | "read" | "currency" | "tier" | "usage" | "empty"
  excluded?: number; cache_unknown?: boolean
  callers?: { id?: string; name: string; service: boolean; requests: number }[]
}

type T = ReturnType<typeof useI18n>["t"]
/** The models in Tollarch, first those that still need a step. */
export const modelNames = (i: Item) => [...new Set([...(i.behind ?? []).filter(name => name in i.effective), ...Object.keys(i.effective)])]
// The source line stands for a price only while every shown name has the same origin and factor.
const sourceKey = (p: Price) => JSON.stringify([p.source, p.list, p.read_at, p.base_model, p.cost_factor_bps, p.official_pricing])
const sameSource = (rates: (Price | null | undefined)[]) =>
  !!rates[0] && rates.every(r => !!r && sourceKey(r) === sourceKey(rates[0]!))
const dimensions = ["input", "output", "cache_read", "cache_write", "cache_write_1h", "explicit_cache_read"] as const
type Dimension = typeof dimensions[number]
const raw = (q: Quote | undefined, key: Dimension) => q?.[`${key}_microdollars_per_1m`]
function amount(q: Quote | undefined, key: Dimension) {
  const n = raw(q, key)
  return n == null || !q?.currency ? "—" : unitMoney(n / 1e6, q.currency)
}
const delta = (i: Item, key: Dimension) => amount(i.before, key) + " → " + amount(i.after, key)

// A tier has no currency of its own. Match the two quotes by threshold, even
// if a provider moved, added or dropped a tier between observations.
function priceTiers(i: Item) {
  function byThreshold(quote?: Quote) {
    const tiers = new Map<number, Quote>()
    if (!quote || !Array.isArray(quote.tiers)) return tiers
    for (const tier of quote.tiers) {
      if (Number.isSafeInteger(tier?.above_tokens)) tiers.set(tier.above_tokens, { ...tier, currency: quote.currency })
    }
    return tiers
  }
  const before = byThreshold(i.before), after = byThreshold(i.after)
  const thresholds = new Set([...before.keys(), ...after.keys()])
  return [...thresholds].sort((a, b) => a - b).map(threshold => ({
    threshold, before: before.get(threshold), after: after.get(threshold),
  }))
}

function tierChanges(i: Item, t: T, locale: string) {
  return priceTiers(i).flatMap(({ threshold, before, after }) => {
    const count = threshold.toLocaleString(locale)
    if (!before || !after) {
      const label = t(after ? "change.tierAdded" : "change.tierRemoved", count)
      const quote = after ?? before
      const rates = dimensions.filter(k => raw(quote, k) != null).map(k => t(`change.${k}`) + " " + amount(quote, k))
      return [rates.length ? [label, ...rates].join(" · ") + " " + t("change.unit") : label]
    }
    const changes = dimensions.filter(k => raw(before, k) !== raw(after, k)).map(k => {
      const from = amount(before, k), to = amount(after, k)
      const name = t(`change.${k}`)
      return from === to ? t("change.rateChanged", name) : name + " " + from + " → " + to + " " + t("change.unit")
    })
    return changes.length ? [[t("change.tier", count), ...changes].join(" · ")] : []
  })
}

export function priceState(i: Item, t: T) {
  const a = raw(i.before, "input"), b = raw(i.before, "output")
  const c = raw(i.after, "input"), d = raw(i.after, "output")
  if (i.before?.currency && i.before.currency === i.after?.currency && a && b && c != null && d != null &&
      [a, b, c, d].every(Number.isSafeInteger) && BigInt(a) * BigInt(d) === BigInt(b) * BigInt(c)) {
    const percent = Math.round(Math.abs(c - a) * 10000 / a) / 100
    if (percent) return t(c > a ? "change.up" : "change.down", percent)
  }
  return t("change.price")
}

export function Candidate({ item: i }: { item: Item }) {
  const { t, locale } = useI18n()
  const kinds = new Map([["text", t("models.inputText")], ["image", t("models.inputImage")], ["video", t("models.inputVideo")], ["audio", t("vendors.type.audio")], ["pdf", "PDF"]])
  const facts = [
    ...dimensions.slice(0, 2).filter(k => i.after?.currency && raw(i.after, k) != null).map(k => t(`change.${k}`) + " " + amount(i.after, k) + " " + t("change.unit")),
    i.context && t("change.context", i.context.toLocaleString(locale)),
    i.inputs?.length && t("change.reads", new Intl.ListFormat(locale).format(i.inputs.map(k => kinds.get(k) ?? k))),
  ].filter(Boolean)
  return <><p>{t("change.noAccess")}</p>{!!facts.length && <p className="text-xs text-muted-foreground">{facts.join(" · ")}</p>}</>
}

export function PriceFact({ item: i }: { item: Item }) {
  const { t, locale } = useI18n()
  const names = modelNames(i)
  const rates = names.map(name => i.effective[name])
  const p = rates[0]
  const partly = !!i.behind?.length && i.behind.length < names.length
  const same = p && !partly && rates.every(r => r?.currency === p.currency && (["input", "output", "cache_read", "cache_write"] as const).every(k => r[k] === p[k]))
  const changed = dimensions.filter(k => raw(i.before, k) !== raw(i.after, k))
  const tiers = !changed.length && i.before?.currency && i.before.currency === i.after?.currency ? tierChanges(i, t, locale) : []
  const keys = changed.length && !changed.includes("input") && !changed.includes("output") ? changed : dimensions.slice(0, 2)
  return <>
    {tiers.length ? tiers.map(line => <p key={line} className="tabular-nums max-sm:text-xs">{line}</p>) :
      <p className="tabular-nums max-sm:text-xs">{keys.map(k => t(`change.${k}`) + " " + delta(i, k)).join(" · ")} <span className="whitespace-nowrap">{t("change.unit")}</span></p>}
    {rates.length > 0 && <p className="text-xs text-muted-foreground">
      {i.applies ? t("change.applies") : same && p.input != null && p.output != null ? <>
        {!!tiers.length && t("change.baseRates") + " · "}
        {t("change.current", unitPair(p.input, p.output, p.currency))}{sameSource(rates) && <> · <DisplayPriceSource price={p} /></>} ·
      </> : !!i.behind?.length && t("change.behind", i.behind.join(", ")) + " ·"}
      {" "}<span className="text-warning">{t("change.bill")}</span>
    </p>}
  </>
}

function Rates({ before, after, current, providerOnly }: { before?: Quote; after?: Quote; current?: Price | null; providerOnly?: boolean }) {
  const { t } = useI18n()
  return <Table className="max-sm:text-xs">
    <TableHeader><TableRow>
      <TableHead className="whitespace-normal">{t("change.unit")}</TableHead>
      <TableHead className="text-right whitespace-normal">{t("change.before")}</TableHead>
      <TableHead className="text-right whitespace-normal">{t("change.now")}</TableHead>
      {!providerOnly && <TableHead className="text-right whitespace-normal">{t("change.here")}</TableHead>}
    </TableRow></TableHeader>
    <TableBody>{dimensions.map(k => {
      const value = k === "cache_write_1h" || k === "explicit_cache_read" ? null : current?.[k]
      if (raw(before, k) == null && raw(after, k) == null && value == null) return null
      return <TableRow key={k}>
        <TableCell className="whitespace-normal">{t(`change.${k}`)}</TableCell>
        <TableCell className="text-right">{amount(before, k)}</TableCell>
        <TableCell className="text-right">{amount(after, k)}</TableCell>
        {!providerOnly && <TableCell className="text-right">{value == null ? "—" : unitMoney(value, current?.currency)}</TableCell>}
      </TableRow>
    })}</TableBody>
  </Table>
}

export function PriceDetails({ item: i }: { item: Item }) {
  const { t, locale } = useI18n()
  const estimate = i.estimate
  const cost = (n: number) => money(n / 1e6, estimate?.currency)
  const difference = estimate?.difference ?? 0
  const change = difference ? t(difference > 0 ? "change.more" : "change.less", cost(Math.abs(difference))) : t("change.equal")
  const current = i.effective[modelNames(i)[0]]
  return <div className="space-y-2">
    <Rates before={i.before} after={i.after} current={current} />
    {current && <p className="text-xs text-muted-foreground">
      {t("change.currentSource")} · <DisplayPriceSource price={current} />
    </p>}
    {priceTiers(i).map(({ threshold, before, after }) => <div key={threshold}>
      <p>{t("change.tier", threshold.toLocaleString(locale))}</p>
      <Rates before={before} after={after} providerOnly />
    </div>)}
    <Heading level={3}>{t("change.cost")}</Heading>
    <p>{estimate ? t("change.estimate", cost(estimate.before), cost(estimate.after), change) : t(i.cache_unknown ? "change.cacheUnknown" : i.estimate_reason ? `change.reason.${i.estimate_reason}` : "change.unknown")}</p>
    {!!i.excluded && <p>{i.excluded === 1 ? t("change.excludedOne") : t("change.excluded", i.excluded)}</p>}
  </div>
}
