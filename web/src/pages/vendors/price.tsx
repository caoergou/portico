import * as React from "react"
import { PortalErrorView } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import { draftOf, PriceForm, priceSettings, type Otherwise, type PriceProblem } from "../models/price-form"
import { editableRate } from "../models/validation"
import { rateToEdit } from "./account"
import type { OfficialTerms, Rate } from "./contract"

/** False when nothing was written, so that the form stays open. */
type Written = void | boolean | Promise<void | boolean>
type Props = {
  rate: Rate
  save: (value: Rate) => Written
  /** Removes the administrator's own price. Absent when there is none. */
  remove?: () => Written
  otherwise?: Otherwise
  /** The terms of an account that charges official prices. */
  contract?: OfficialTerms
  type?: string
  disabled?: boolean
  close: () => void
}

/** Draft-only price editor for catalog selection before a model is saved.
 * Saved bindings on /vendors/:id use the shared SupplierSettings editor. */
export function PriceEditor({ rate: saved, save, remove, otherwise, contract, type, disabled, close }: Props) {
  const { t } = useI18n()
  const rate = rateToEdit({ ...saved, currency: saved.currency?.trim().toUpperCase() || "USD" }, !!remove, contract)
  const before = draftOf(rate)
  const [draft, setDraft] = React.useState(before)
  const [saving, setSaving] = React.useState(false)
  const [error, setError] = React.useState<unknown>()
  const [problem, setProblem] = React.useState<PriceProblem>()
  async function write(action: () => Written) {
    if (saving || disabled) return
    setSaving(true)
    setError(undefined)
    try {
      if (await action() !== false) close()
    } catch (e) {
      setError(e)
    } finally {
      setSaving(false)
    }
  }
  function apply() {
    const { settings, problem } = priceSettings(undefined, undefined, rate, draft, before)
    if (problem) return setProblem(problem)
    if (settings.rate_card) return write(() => save(settings.rate_card!))
    if (settings.clear_rate_card && remove) return write(remove)
    close()
  }
  function edit(next: Partial<typeof draft>) {
    setDraft({ ...draft, ...next })
    setProblem(undefined)
  }
  if (!editableRate(rate)) return <p className="text-xs text-warning">{t("models.readOnlyRate")}</p>
  return <div tabIndex={-1} className="w-full min-w-0 py-2 outline-none" data-price-form="">
    <fieldset disabled={disabled || saving} aria-busy={saving} className="min-w-0 space-y-2">
      <legend className="text-xs text-muted-foreground">{t("vendors.priceOverrideLegend")}</legend>
      <PriceForm choose={() => {}} factorPath="" draft={draft} change={edit} currency={rate.currency} problem={problem} otherwise={otherwise} type={type} />
      {saving && <p role="status">{t("models.saving")}</p>}
      {!!error && <PortalErrorView error={error} />}
      <div className="flex flex-wrap justify-end gap-1">
        {remove && <Button type="button" variant="ghost" data-reset-price="" onClick={() => write(remove)}>{t("models.removeOwnPrice")}</Button>}
        <Button type="button" variant="ghost" onClick={close}>{t("vendors.cancel")}</Button>
        <Button type="button" variant="outline" onClick={apply} data-testid="vendor-save-price">{t("vendors.applyPrice")}</Button>
      </div>
    </fieldset>
  </div>
}
