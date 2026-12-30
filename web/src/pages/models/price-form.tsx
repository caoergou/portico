import * as React from "react"

import { RadioOption } from "@/components/radio-option"
import { Input } from "@/components/ui/input"
import { useI18n } from "@/i18n"
import { listPrice } from "@/lib/model-price"
import { editRate } from "../vendors/account"
import type { Rate } from "../vendors/contract"
import type { Price } from "./data"
import type { OfficialPrice, Settings, SupplierStatus } from "./suppliers"
import { AccountPrice, cacheText, PriceSource, Rates, unpricedEffect } from "./facts"
import { completePrice, microInput } from "./validation"

/** What an administrator types for a model on one provider, per million tokens. */
export type PriceDraft = { input: string; output: string; cacheRead: string; cacheWrite: string }
export type PriceProblem = "inputMissing" | "outputMissing" | "number"

export const draftOf = (rate: Rate): PriceDraft => ({
  input: microInput(rate.input_microdollars_per_1m), output: microInput(rate.output_microdollars_per_1m),
  cacheRead: microInput(rate.cache_read_microdollars_per_1m), cacheWrite: microInput(rate.cache_write_microdollars_per_1m),
})

export const sameDraft = (a: PriceDraft, b: PriceDraft) => fields.every(([key]) => a[key] === b[key])

/** Reads the form. Empty input and output are an answer: no price of one's own. */
export function readDraft(saved: Rate, draft: PriceDraft): { rate?: Rate; none?: true; problem?: PriceProblem } {
  const [input, output] = [draft.input.trim(), draft.output.trim()]
  if (!input && !output) {
    // A cache price typed on its own is not an answer: nothing would be saved.
    const known = draftOf(saved)
    const typed = (["cacheRead", "cacheWrite"] as const).some((key) => draft[key].trim() && draft[key] !== known[key])
    return typed ? { problem: "inputMissing" } : { none: true }
  }
  if (!input) return { problem: "inputMissing" }
  if (!output) return { problem: "outputMissing" }
  try {
    return { rate: editRate(saved, input, output, saved.currency, draft.cacheRead, draft.cacheWrite) }
  } catch {
    return { problem: "number" }
  }
}

const fields = [["input", "models.inputPrice"], ["output", "models.outputPrice"], ["cacheRead", "models.cacheHitPrice"], ["cacheWrite", "models.cacheCreationPrice"]] as const
const problems = { inputMissing: "models.inputMissing", outputMissing: "models.outputMissing", number: "vendors.priceError" } as const

/** The price without one of one's own, as the gateway gives it, or what follows when there is none. */
export type Otherwise = { price?: Price | null; effect?: string; note?: string }
export const withoutOwn = (status: SupplierStatus, price?: Price | null): Otherwise =>
  ({ price: status.own_price || status.official_price ? status.price_without_own : price, effect: status.unpriced_effect })

const keyOf = (o: OfficialPrice) => "list:" + o.list.id + "/" + o.model
const offered = (status: SupplierStatus, o: OfficialPrice) => !!status.official_offers?.some((x) => keyOf(x) === keyOf(o))

/** The prices of the maker, and the current choice also when nothing offers it any more. */
export function officialPrices(status?: SupplierStatus): OfficialPrice[] {
  const now = status?.official_price
  return [...(now && !offered(status, now) ? [now] : []), ...(status?.official_offers ?? [])]
}

/** What the price follows now: "own", "none", or the key of an official price. Without one to choose, the form has no choice. */
export const startChoice = (status?: SupplierStatus) => !officialPrices(status).length ? undefined
  : status!.own_price ? "own" : status!.official_price ? keyOf(status!.official_price) : "none"

/** What to save for the choice and the amounts. Nothing when both are as they were. */
export function priceSettings(status: SupplierStatus | undefined, choice: string | undefined, saved: Rate, draft: PriceDraft, before: PriceDraft):
  { settings: Pick<Settings, "clear_rate_card" | "official_price" | "clear_official_price"> & { rate_card?: Rate }; problem?: PriceProblem } {
  const same = choice === startChoice(status)
  const official = officialPrices(status).find((o) => keyOf(o) === choice)
  // 只要任一接口格式仍缺价且当前选项在可选项内，就允许再次保存同一官方价以补齐缺价格式。
  if (official) return { settings: same && !(status?.unpriced && offered(status, official)) ? {} : { official_price: { list: official.list.id, model: official.model } } }
  const none = !status || status.own_price ? { clear_rate_card: true } : status.official_price ? { clear_official_price: true } : {}
  if (choice === "none") return { settings: none }
  if (same && sameDraft(draft, before)) return { settings: {} }
  const { rate, problem } = readDraft(saved, draft)
  return { settings: rate ? { rate_card: rate } : problem ? {} : none, problem }
}

const amountsOf = ({ input, output, cacheRead, cacheWrite }: PriceDraft): PriceDraft => ({ input, output, cacheRead, cacheWrite })

/** The currency of the saved price changed, so the amounts of the draft no longer fit. */
export type NewCurrency = { from: string; to: string }

/** The draft on top of newer saved settings: only what the person changed comes along.
 * An amount never changes its currency, an edited amount stays a price of one's own, and a
 * removal concerns the price that was there, never another kind that somebody chose meanwhile.
 * own says whether the amounts were and are a price of one's own. */
export function carryDraft<T extends PriceDraft & { choice?: string }>(draft: T, before: T, now: T, currency: NewCurrency, own: { before: boolean; now: boolean }, status?: SupplierStatus):
  { draft: T; newCurrency?: NewCurrency } {
  const edits = Object.fromEntries(Object.entries(draft).filter(([key, value]) => before[key as keyof T] !== value))
  const next = { ...now, ...edits }
  const edited = !sameDraft(draft, before)
  const removes = draft.choice === "none" || (edited && !draft.input.trim() && !draft.output.trim())
  const sameKind = (before.choice ?? (own.before ? "own" : "none")) === (now.choice ?? (own.now ? "own" : "none"))
  if (removes && !sameKind) return { draft: { ...next, ...amountsOf(now), choice: now.choice } }
  const gone = next.choice?.startsWith("list:") && !officialPrices(status).some((o) => keyOf(o) === next.choice)
  if (gone) next.choice = now.choice
  if (edited && currency.from !== currency.to) return { draft: { ...next, ...amountsOf(now) }, newCurrency: currency }
  if (edited && (draft.choice ?? "own") === "own") {
    if (now.choice) next.choice = "own"
    // The newer amounts are not a newer version of this price, so none of them is mixed in.
    if (!sameKind) Object.assign(next, amountsOf(draft))
  }
  return { draft: next }
}

/** Says that the amounts of a draft were not kept, and why. */
export function CurrencyChanged({ change }: { change?: NewCurrency }) {
  const { t } = useI18n()
  return change ? <p role="status" data-new-currency="" className="text-xs text-warning">{t("models.currencyChanged", change.from, change.to)}</p> : null
}

function EmptyMeans({ price, effect, note, type }: Otherwise & { type?: string }) {
  const { t } = useI18n()
  return (
    <p data-price-empty="" className="text-xs text-muted-foreground tabular-nums">
      {completePrice(price)
        ? <>{t("models.emptyUses")}<AccountPrice price={price} type={type} /> · {price.source === "rate_card" ? t("vendors.bindingAccountPrice") : <PriceSource price={price} cache />}</>
        : t("models.emptyUnpriced", unpricedEffect(t, effect)).trim()}
      {note && <span data-price-note="" className="block">{note}</span>}
    </p>
  )
}

/** The fields of a price, with what happens when they stay empty. */
export function PriceFields({ draft, change, currency, problem, otherwise, type, autoFocus }: {
  draft: PriceDraft; change: (next: Partial<PriceDraft>) => void; currency: string; problem?: PriceProblem; otherwise?: Otherwise; type?: string; autoFocus?: boolean
}) {
  const { t } = useI18n()
  const id = React.useId()
  const wrong = (key: string) => problem === "number" || problem === key + "Missing"
  return (
    <div className="space-y-2">
      {otherwise && <EmptyMeans {...otherwise} type={type} />}
      <div className="grid max-w-2xl grid-cols-2 items-end gap-3 sm:grid-cols-4">
        {fields.map(([key, label]) => (
          <label key={key} className="block min-w-0 space-y-1">
            <span className="block text-xs text-muted-foreground">{t(label)}</span>
            <Input className="tabular-nums" inputMode="decimal" name={key} value={draft[key]} autoFocus={autoFocus && key === "input"}
              aria-describedby={wrong(key) ? id + "problem" : key.startsWith("cache") ? id + "hint" : undefined}
              aria-invalid={wrong(key) || undefined} onChange={(e) => change({ [key]: e.target.value })} />
          </label>
        ))}
      </div>
      <p className="text-xs text-muted-foreground">{t("models.perMillion", currency)}</p>
      <p id={id + "hint"} data-cache-hint="" className={draft.input && draft.output && (!draft.cacheRead || !draft.cacheWrite) ? "text-xs text-warning" : "text-xs text-muted-foreground"}>{t("models.cacheHint")}</p>
      {problem && <p id={id + "problem"} role="alert" className="text-xs text-destructive">{t(problems[problem])}</p>}
    </div>
  )
}

/** Where the price comes from: a price of the maker, one's own, or neither. The amounts are only for one's own. */
export function PriceChoice({ status, choice, choose, otherwise, factorPath, type, autoFocus, showFactor = true, children }: {
  status: SupplierStatus; choice: string; choose: (choice: string) => void; otherwise: Otherwise; factorPath: string; type?: string; autoFocus?: boolean; showFactor?: boolean; children: React.ReactNode
}) {
  const { t, locale } = useI18n()
  const name = React.useId()
  const of = { name, chosen: choice, choose, autoFocus }
  const prices = officialPrices(status)
  const factor = prices.find((o) => o.price)?.price?.cost_factor_bps ?? 10000
  return (
    <fieldset data-price-choice="" className="min-w-0 max-w-2xl space-y-2">
      <legend className="mb-1 text-xs text-muted-foreground">{t("models.priceChoice")}</legend>
      {prices.map((o) => (
        <RadioOption key={keyOf(o)} {...of} value={keyOf(o)} title={listPrice(t, locale, o.list)} note={o.price ? <>
          <span data-official={o.list.id} className="block text-foreground tabular-nums">{o.price.official_pricing ? <><AccountPrice price={o.price} type={type} /> · <PriceSource price={o.price} cache /></> : [<Rates key="r" price={o.price} type={type} />, cacheText(t, o.price)].map((x, i) => x && <React.Fragment key={i}>{i > 0 && " · "}{x}</React.Fragment>)}</span>
          {o.undated && <span className="block">{t("models.officialUndated", o.model)}</span>}
          {o.peak_only && <span data-official-peak="" className="block">{t("models.officialPeakOnly")}</span>}
          {!offered(status, o) && <span className="block">{t("models.officialKept")}</span>}
        </> : <span className="text-warning">{t("models.officialGone")}</span>} />
      ))}
      <p className="px-3 text-xs text-muted-foreground">
        {t("models.officialHint")}
        {showFactor && (
          <>
            {" "}
            {t("models.accountFactor", (factor / 10000).toFixed(factor % 100 ? 4 : 2))}{" "}
            <a href={factorPath} className="inline-flex items-center text-primary underline-offset-4 hover:underline max-md:flex max-md:min-h-11">{t("models.changeFactor")}</a>
          </>
        )}
      </p>
      <RadioOption {...of} value="own" title={t("models.choiceOwn")} note={t("models.choiceOwnHint")}>
        {choice === "own" && <div className="px-3 pb-3">{children}</div>}
      </RadioOption>
      <RadioOption {...of} value="none" title={t(completePrice(otherwise.price) ? "models.choiceAuto" : "models.choiceNone")} note={completePrice(otherwise.price)
        ? <span className="tabular-nums"><AccountPrice price={otherwise.price} type={type} /> · {otherwise.price.source === "rate_card" ? t("vendors.bindingAccountPrice") : <PriceSource price={otherwise.price} cache />}</span>
        : unpricedEffect(t, otherwise.effect)} />
    </fieldset>
  )
}

/** The amounts of a price of one's own, and before them the choice when the maker publishes a price. */
export function PriceForm({ status, choice, choose, otherwise, factorPath, autoFocus, showFactor = true, ...fields }: Omit<React.ComponentProps<typeof PriceFields>, "otherwise"> & {
  status?: SupplierStatus; choice?: string; choose: (choice: string) => void; otherwise?: Otherwise; factorPath: string; showFactor?: boolean
}) {
  if (!status || !choice) return <PriceFields {...fields} otherwise={otherwise} autoFocus={autoFocus} />
  return <PriceChoice status={status} choice={choice} choose={choose} otherwise={otherwise ?? {}} factorPath={factorPath} type={fields.type} autoFocus={autoFocus} showFactor={showFactor}>
    <PriceFields {...fields} otherwise={otherwise} />
  </PriceChoice>
}
