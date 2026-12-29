import * as React from "react"

import { PortalErrorView, PortalLoading } from "@/components/portal"
import { Input } from "@/components/ui/input"
import { useI18n } from "@/i18n"
import { unitAmount } from "@/lib/currency"
import { listPrice } from "@/lib/model-price"
import { MissingRate } from "../models/facts"
import type { Price } from "../models/data"
import type { OfficialPrice } from "../models/suppliers"
import { officialTerms, termsKey } from "./account"
import { directoryPost } from "./actions"
import type { Account } from "./contract"
import { Choice } from "./options"

const results = ["confirm", "unmatched", "official", "own", "other"] as const
type PreviewModel = {
  model: string; upstream_model: string; enabled: boolean; result: typeof results[number]
  price: Price | null; before: Price | null; offers?: OfficialPrice[]
}
type Preview = { models: PreviewModel[]; missing_rate?: string }

const field = "block min-w-0 space-y-1"
const currencies = ["CNY", "USD", "EUR", "GBP", "HKD", "JPY", "SGD"]

/** A price in the currency that the provider charges, to compare with its quotation.
 * Every other page converts amounts to the display currency. */
function contractPrice(t: ReturnType<typeof useI18n>["t"], p: Price) {
  const one = (value: number) => unitAmount(value) + " " + p.currency
  return [p.input != null && p.output != null && unitAmount(p.input) + " / " + one(p.output),
    p.cache_read != null && t("models.cacheHit", one(p.cache_read)),
    p.cache_write != null && t("models.cacheCreation", one(p.cache_write))].filter(Boolean).join(" · ")
}

/** The currency and the rate of an account that charges official prices, and what
 * they do to each of its models. The gateway works out every price. */
export function OfficialPricingFields({ account, factor, invalid, clearInvalid }: {
  account: Account; factor: string; invalid: boolean; clearInvalid?: () => void
}) {
  const { t } = useI18n()
  const saved = account.official_pricing
  const [currency, setCurrency] = React.useState(saved?.currency ?? "")
  const [rate, setRate] = React.useState(saved && saved.currency !== "USD" ? String(saved.rate_micros / 1e6) : "")
  const terms = officialTerms(factor, currency, rate)
  const badRate = invalid && !!currency && !officialTerms("1", currency, rate)
  const options = currencies.includes(currency) || !currency ? currencies : [currency, ...currencies]
  const clear = () => { if (invalid) clearInvalid?.() }
  return <div className="space-y-3" data-official-pricing="">
    <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
      <input type="hidden" name="official_currency" value={currency} />
      <Choice label={t("vendors.officialCurrency")} value={currency} placeholder={t("vendors.officialCurrencyChoose")}
        change={value => { setCurrency(value); clear() }} options={options.map(c => ({ value: c, label: c }))} />
      {currency && currency !== "USD" && <label className={field}><span>{t("vendors.officialRate", currency)}</span>
        <Input name="official_rate" inputMode="decimal" defaultValue={rate} aria-invalid={badRate || undefined}
          className={badRate ? "border-destructive" : undefined}
          onInput={e => { setRate(e.currentTarget.value); clear() }} />
      </label>}
    </div>
    {terms ? <PricePreview key={termsKey(terms)} account={account} terms={terms} />
      : <p className="text-xs text-muted-foreground">{t("vendors.officialIncomplete")}</p>}
  </div>
}

function PricePreview({ account, terms }: { account: Account; terms: NonNullable<ReturnType<typeof officialTerms>> }) {
  const { t, locale } = useI18n()
  const [preview, setPreview] = React.useState<Preview>()
  const [error, setError] = React.useState<unknown>()
  const [attempt, setAttempt] = React.useState(0)
  const body = JSON.stringify({ revision: account.revision, ...terms, clear_rate_card: true })
  React.useEffect(() => {
    const controller = new AbortController()
    // Typing a number changes the terms with every key.
    const wait = setTimeout(() => {
      directoryPost<Preview>("/admin/api/connections/" + encodeURIComponent(account.id) + "/official-pricing/preview", {
        body: JSON.parse(body), signal: controller.signal,
        validate: r => Array.isArray(r.models) && r.models.every(m => typeof m.model === "string" && results.includes(m.result)),
      }).then(r => { if (!controller.signal.aborted) setPreview(r) }, err => { if (!controller.signal.aborted) setError(err) })
    }, 300)
    return () => { clearTimeout(wait); controller.abort() }
  }, [account.id, body, attempt])
  if (error) return <PortalErrorView error={error} retry={() => { setError(undefined); setAttempt(attempt + 1) }} />
  if (!preview) return <PortalLoading />
  const unpriced = preview.models.filter(m => !m.price).length
  return <section data-official-preview="" className="space-y-2">
    <input type="hidden" name="official_previewed" value={termsKey(terms)} />
    <p className="font-medium" role="status">{preview.models.length
      ? t("vendors.officialPreview", preview.models.length - unpriced, unpriced) : t("vendors.officialPreviewEmpty")}</p>
    <MissingRate currency={preview.missing_rate} link />
    <ul className="max-h-110 divide-y overflow-y-auto border-y text-xs">
      {results.flatMap(result => preview.models.filter(m => m.result === result)).map(m => (
        <li key={m.model + "\n" + m.upstream_model} data-official-result={m.result} className="space-y-1 py-2">
          <p className="font-mono text-sm wrap-anywhere">{m.model}{m.upstream_model !== m.model && <span className="block text-xs text-muted-foreground">{m.upstream_model}</span>}</p>
          {m.price ? <p className="tabular-nums">
            {contractPrice(t, m.price)}
            <span className="block text-muted-foreground">
              {m.result === "official" && m.price.list ? listPrice(t, locale, m.price.list) + " · " + m.price.base_model
                : t(m.result === "own" ? "vendors.officialKeepsOwn" : "vendors.officialKeepsOther")}
            </span>
          </p> : <p className="text-warning">{t(m.result === "confirm" ? "vendors.officialConfirm" : "vendors.officialUnmatched",
            m.offers?.map(o => o.model).filter((name, i, all) => all.indexOf(name) === i).join(t("vendors.listSeparator")) ?? "")}</p>}
        </li>
      ))}
    </ul>
  </section>
}
