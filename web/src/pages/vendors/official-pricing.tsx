import * as React from "react"

import { PortalErrorView, PortalLoading } from "@/components/portal"
import { Input } from "@/components/ui/input"
import { useI18n } from "@/i18n"
import { ContractPrice, MissingRate, PriceSource } from "../models/facts"
import type { Price } from "../models/data"
import type { Otherwise } from "../models/price-form"
import { officialTerms } from "./account"
import { directoryPost } from "./actions"
import type { Account, Directory } from "./contract"
import { Choice } from "./options"

const results = ["unmatched", "official", "own", "other"] as const
/** One route of the account. */
type PreviewModel = {
  route_id?: string; protocol: string; model: string; upstream_model: string; enabled: boolean; result: typeof results[number]
  price: Price | null; before: Price | null; published_in?: string[]
}
type Preview = { models: PreviewModel[]; missing_rate?: string }

const nameOf = (m: PreviewModel) => m.model + "\n" + m.upstream_model

type PreviewLine = PreviewModel & { protocols: string[] }

/** One list item and one count per provider model. Separate formats when their
 * prices, sources or enabled states differ. */
function previewGroups(models: PreviewModel[]) {
  const groups = new Map<string, Map<string, PreviewLine>>()
  for (const m of models) {
    const name = nameOf(m)
    const lines = groups.get(name) ?? new Map<string, PreviewLine>()
    const key = JSON.stringify([m.enabled, m.result, m.price, m.published_in])
    const existing = lines.get(key)
    if (existing) existing.protocols.push(m.protocol)
    else lines.set(key, { ...m, protocols: [m.protocol] })
    groups.set(name, lines)
  }
  return Array.from(groups, ([name, formats]) => {
    const lines = [...formats.values()].sort((a, b) => Number(b.enabled) - Number(a.enabled) || results.indexOf(a.result) - results.indexOf(b.result))
    // As on the provider page, preview all formats of a disabled model. Once
    // any are enabled, show the others for reference only.
    const enabled = lines.filter(m => m.enabled)
    const counted = enabled.length ? enabled : lines
    const official = counted.filter(m => m.result === "official").length
    const category = counted.some(m => m.result === "unmatched") ? "unmatched"
      : official === counted.length ? "official" : official ? "mixed" : "other"
    return { name, lines, category, enabled: enabled.length > 0, partial: category === "unmatched" && counted.some(m => m.result !== "unmatched") }
  })
}

const field = "block min-w-0 space-y-1"
const currencies = ["CNY", "USD", "EUR", "GBP", "HKD", "JPY", "SGD"]

/** Says beside a field what it still needs. */
export const Missing = ({ id, children }: { id: string; children: React.ReactNode }) =>
  <span id={id} data-missing="" className="block text-xs text-warning">{children}</span>

/** The prices of an account as the gateway works them out for settings that are not saved. */
function usePreview(account: Account, body: string, delay: number) {
  const [preview, setPreview] = React.useState<Preview>()
  const [error, setError] = React.useState<unknown>()
  const [attempt, setAttempt] = React.useState(0)
  React.useEffect(() => {
    const controller = new AbortController()
    const wait = setTimeout(() => {
      directoryPost<Preview>("/admin/api/connections/" + encodeURIComponent(account.id) + "/official-pricing/preview", {
        body: JSON.parse(body), signal: controller.signal,
        validate: r => Array.isArray(r.models) && r.models.every(m => typeof m.model === "string" && results.includes(m.result)),
      }).then(r => { if (!controller.signal.aborted) setPreview(r) }, err => { if (!controller.signal.aborted) setError(err) })
    }, delay)
    return () => { clearTimeout(wait); controller.abort() }
  }, [account.id, body, delay, attempt])
  return { preview, error, retry: () => { setError(undefined); setAttempt(attempt + 1) } }
}

type T = ReturnType<typeof useI18n>["t"]

/** Sentences in a row, the missing ones left out. */
export const sentences = (t: T, ...parts: (string | false | undefined)[]) =>
  parts.reduce<string>((all, next) => all && next ? t("vendors.twoSentences", all, next) : all || next || "", "")

/** The gateway found no usable price for this model. */
export const whyUnpriced = (t: T, currencies?: string[]) =>
  currencies?.length ? t("vendors.officialOtherCurrency", currencies.join(t("vendors.listSeparator"))) : t("vendors.officialUnmatched")

/** The currency and the rate of an account that charges official prices, and what
 * they do to each of its models. The gateway works out every price. */
export function OfficialPricingFields({ account, protocols, askedPrices, factor, invalid, clearInvalid }: {
  account: Account; protocols: Directory["protocols"]; askedPrices?: () => string; factor: string; invalid: boolean; clearInvalid?: () => void
}) {
  const { t } = useI18n()
  const saved = account.official_pricing
  const hint = React.useId()
  const [currency, setCurrency] = React.useState(saved?.currency ?? "")
  const [rate, setRate] = React.useState(saved && saved.currency !== "USD" ? String(saved.rate_micros / 1e6) : "")
  const fields = React.useRef<HTMLDivElement>(null)
  // The form holds the values of its fields, so it is read again after every change.
  const onInput = React.useCallback((read: () => void) => {
    const form = fields.current?.closest("form")
    form?.addEventListener("input", read)
    return () => form?.removeEventListener("input", read)
  }, [])
  const body = React.useSyncExternalStore(onInput, () => askedPrices?.() ?? "")
  const complete = !!officialTerms(factor, currency, rate)
  const noRate = !!currency && !officialTerms("1", currency, rate)
  const options = currencies.includes(currency) || !currency ? currencies : [currency, ...currencies]
  const clear = () => { if (invalid) clearInvalid?.() }
  return <div ref={fields} className="space-y-3" data-official-pricing="">
    <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
      <div className={field}>
        <input type="hidden" name="official_currency" value={currency} />
        <Choice label={t("vendors.officialCurrency")} value={currency} placeholder={t("vendors.officialCurrencyChoose")}
          change={value => { setCurrency(value); clear() }} options={options.map(c => ({ value: c, label: c }))} />
        {!currency && <Missing id={hint + "-currency"}>{t("vendors.officialCurrencyMissing")}</Missing>}
      </div>
      {currency && currency !== "USD" && <label className={field}><span>{t("vendors.officialRate", currency)}</span>
        <Input name="official_rate" inputMode="decimal" defaultValue={rate} aria-invalid={(invalid && noRate) || undefined} aria-describedby={hint + "-rate"}
          className={invalid && noRate ? "border-destructive" : undefined}
          onInput={e => { setRate(e.currentTarget.value); clear() }} />
        {noRate ? <Missing id={hint + "-rate"}>{t("vendors.officialRateMissing", currency)}</Missing>
          : <span id={hint + "-rate"} className="block text-xs text-muted-foreground">{t("vendors.officialRateHint", currency)}</span>}
      </label>}
    </div>
    {body ? <PricePreview key={body} account={account} protocols={protocols} body={body} />
      : <p className="text-xs text-muted-foreground">{t(complete ? "vendors.invalidAddress" : "vendors.officialNoPreview")}</p>}
  </div>
}

function PricePreview({ account, protocols, body }: { account: Account; protocols: Directory["protocols"]; body: string }) {
  const { t } = useI18n()
  const { preview, error, retry } = usePreview(account, body, 300) // typing a number changes the body with every key
  if (error) return <PortalErrorView error={error} retry={retry} />
  if (!preview) return <PortalLoading />
  const groups = previewGroups(preview.models)
  const categories = ["unmatched", "official", "mixed", "other"] as const
  const count = (category: typeof categories[number]) => groups.filter(g => g.category === category).length
  const mixed = count("mixed"), unpriced = count("unmatched")
  const missing = groups.some(g => g.partial) ? "vendors.officialPreviewMissingFormat" : "vendors.officialPreviewUnpriced"
  return <section data-official-preview="" className="space-y-2">
    <input type="hidden" name="official_previewed" value={body} />
    <p className="font-medium" role="status">{groups.length
      ? sentences(t, t("vendors.officialPreview", count("official"), count("other"), groups.length),
        mixed > 0 && t("vendors.officialPreviewMixed", mixed), unpriced > 0 && t(missing, unpriced))
      : t("vendors.officialPreviewEmpty")}</p>
    <MissingRate currency={preview.missing_rate} link />
    <ul className="divide-y border-y text-xs">
      {categories.flatMap(category => groups.filter(g => g.category === category)).map(group => (
        <li key={group.name} className="space-y-2 py-2">
          {group.lines.map(m => <FormatPrice key={m.route_id ?? m.protocols.join("\n")} m={m} protocols={protocols}
            split={group.lines.length > 1} inactive={group.enabled && !m.enabled} />)}
        </li>
      ))}
    </ul>
  </section>
}

function FormatPrice({ m, protocols, split, inactive }: {
  m: PreviewLine; protocols: Directory["protocols"]; split: boolean; inactive: boolean
}) {
  const { t } = useI18n()
  return <div data-official-result={m.result} className="space-y-1">
    <p className="font-mono text-sm wrap-anywhere">{m.model}{m.upstream_model !== m.model && <span className="block text-xs text-muted-foreground">{m.upstream_model}</span>}</p>
    {(split || !m.enabled) && <p data-official-formats="">
      {m.protocols.map(id => protocols.find(p => p.id === id)?.name ?? id).join(t("models.formatSeparator"))}
      {!m.enabled && <> · {t("vendors.disabled")}</>}
    </p>}
    {m.price ? <>
      <p><ContractPrice price={m.price} cache /></p>
      <p className="text-muted-foreground">{m.result === "official" ? <><PriceSource price={m.price} cache /> · {m.price.base_model}</>
        : m.result === "own" ? t("vendors.officialKeepsOwn") : <>{t("vendors.officialKeepsOther")}<PriceSource price={m.price} /></>}</p>
    </> : <p className={inactive ? "text-muted-foreground" : "text-warning"}>
      {sentences(t, whyUnpriced(t, m.published_in), !inactive && t("vendors.officialSetLater"))}
    </p>}
  </div>
}

/** What a model gets without a price of its own once it is added to an account that
 * charges official prices. Only the gateway knows it. */
export function PriceWhenAdded({ account, model, baseModel, children }: {
  account: Account; model: string; baseModel?: string; children: (otherwise?: Otherwise) => React.ReactNode
}) {
  const { t } = useI18n()
  const { preview, error, retry } = usePreview(account, JSON.stringify({ revision: account.revision,
    models: [baseModel ? { upstream_model: model, base_model: baseModel } : model] }), 0)
  if (error) return <><PortalErrorView error={error} retry={retry} />{children()}</>
  if (!preview) return <PortalLoading />
  const m = preview.models.find(m => !m.price) ?? preview.models[0] // a format without a price needs one
  return children(m && { price: m.price, note: !m.price ? whyUnpriced(t, m.published_in) : undefined })
}
