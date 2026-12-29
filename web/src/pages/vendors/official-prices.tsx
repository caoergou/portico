import * as React from "react"

import { Heading } from "@/components/heading"
import { PortalErrorView } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { Toggle } from "@/components/ui/toggle"
import { useI18n } from "@/i18n"
import { listOwner, listPrice, type PriceList } from "@/lib/model-price"
import { PortalError } from "@/lib/portal"
import { AccountPrice, cacheText, PriceSource } from "../models/facts"
import type { Price } from "../models/data"
import { completePrice } from "../models/validation"
import { chooseOfficialPrices, type OfficialPrice, type SupplierStatus } from "../models/suppliers"
import { contractOf, lacksPrice } from "./account"
import { MAX_SELECTION, type Account, type Directory, type Route } from "./contract"

type Row = { key: string; status: SupplierStatus; offers: OfficialPrice[]; routes: Route[]; /** No cost is known without a choice here. */ unpriced: boolean }

/** The models that an administrator can give an official price here. Those are the ones
 * without a price; at an account that charges official prices, all that do not have one yet,
 * and those without any price come first. */
export function toConfirm(account: Account, directory: Directory): Row[] {
  const contract = contractOf(account)
  return (directory.suppliers ?? []).flatMap((status) => {
    if (status.connection_id !== account.id || !status.official_offers?.length) return []
    if (contract ? status.formats.every((f) => directory.route_stats?.[f.route_id]?.price?.official_pricing) : !status.unpriced || status.own_price) return []
    const routes = status.formats.flatMap((f) => account.deployments.find((d) => d.id === f.route_id) ?? [])
    return routes.length === status.formats.length ? [{ key: status.model + "\n" + status.upstream_model, status, offers: status.official_offers, routes, unpriced: contract ? lacksPrice(routes, directory) : true }] : []
  }).sort((a, b) => Number(b.unpriced) - Number(a.unpriced))
}

/** What the model costs before an official price is confirmed. */
function PriceNow({ row, directory }: { row: Row; directory: Directory }) {
  const { t } = useI18n()
  const prices = row.routes.map((r) => directory.route_stats?.[r.id]?.price as Price | null | undefined)
  const [price] = prices
  const differ = prices.some((p) => JSON.stringify(p ?? null) !== JSON.stringify(price ?? null))
  return <p data-official-now="" className="clear-left text-xs text-muted-foreground tabular-nums">
    {differ ? t("models.pricesDiffer") : completePrice(price) ? <>{t("vendors.officialNow")}<AccountPrice price={price} contract /> · <PriceSource price={price} cache /></> : t("vendors.officialNowNone")}
  </p>
}

/** Prices several models at once. Each one is ticked by the administrator, and all are saved or none. */
export function OfficialPrices({ account, directory, disabled, done }: { account: Account; directory: Directory; disabled?: boolean; done: (saved: boolean) => void }) {
  const { t, locale } = useI18n()
  const [open, setOpen] = React.useState(false)
  const [picks, setPicks] = React.useState<ReadonlyMap<string, string>>(new Map()) // the list chosen for each row
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState<unknown>()
  const [saved, setSaved] = React.useState(0)
  // The control that had the focus is gone after each of these steps, so the next one takes it.
  const focus = React.useRef<"title" | "opener" | "status" | "error">(null)
  const target = (name: "title" | "opener" | "status" | "error") => (node: HTMLElement | null) => {
    if (!node || focus.current !== name) return
    focus.current = null
    node.focus()
  }
  const contract = contractOf(account)
  const rows = toConfirm(account, directory)
  // A price in use can be right as it is, so only a missing one asks for something.
  const waiting = rows.filter((row) => row.unpriced).length
  const chosen = rows.flatMap((row) => {
    const offer = row.offers.find((o) => o.list.id === picks.get(row.key))
    return offer ? [{ row, offer }] : []
  })
  const lists = new Map<string, { list: PriceList; rows: Row[] }>()
  // A price that somebody typed is replaced only one by one.
  for (const row of rows) if (!row.status.own_price) for (const { list } of row.offers) {
    if (!lists.has(list.id)) lists.set(list.id, { list, rows: [] })
    lists.get(list.id)!.rows.push(row)
  }

  function tick(of: Row[], list: string, on: boolean) {
    const next = new Map(picks)
    for (const { key } of of) if (on) next.set(key, list); else next.delete(key)
    setPicks(next)
    setError(undefined)
  }
  function close(next: "opener" | "status") {
    focus.current = next
    setOpen(false)
    setPicks(new Map())
    setError(undefined)
  }
  async function apply() {
    if (busy || !chosen.length) return
    setBusy(true)
    setError(undefined)
    try {
      await chooseOfficialPrices(chosen.map(({ row, offer }) => ({ routes: row.routes, offer })), chosen[0].row.status.connection_revision)
      close("status")
      setSaved(chosen.length)
      done(true)
    } catch (e) {
      // The amounts that were ticked are not the ones that would be charged now.
      if (contract && e instanceof PortalError && e.status === 409) setPicks(new Map())
      focus.current = "error"
      setError(e)
    } finally { setBusy(false) }
  }

  const factor = rows.flatMap((r) => r.offers).find((o) => o.price)?.price?.cost_factor_bps ?? 10000
  if (!rows.length && !saved) return null
  if (!open || !rows.length) return <div className="space-y-1">
    {saved > 0 && <p ref={target("status")} tabIndex={-1} role="status" data-official-saved="" className="text-xs text-success outline-none">
      {t(saved === 1 ? "vendors.officialSavedOne" : "vendors.officialSaved", saved)}
    </p>}
    {rows.length > 0 && <Button ref={target("opener")} variant="outline" className="h-auto min-h-9 max-w-full py-1.5 text-start whitespace-normal" data-official-open="" disabled={disabled} onClick={() => { focus.current = "title"; setOpen(true); setSaved(0) }}>{!contract ? t("vendors.officialOpen", waiting) : waiting > 0 ? t("vendors.officialConfirmOpen", waiting) : t("vendors.officialConfirmTitle")}</Button>}
  </div>
  return (
    <section data-official-prices="" className="space-y-3 rounded-lg border p-4">
      <Heading level={3} ref={target("title")} tabIndex={-1} className="outline-none">{t(contract ? "vendors.officialConfirmTitle" : "vendors.officialTitle")}</Heading>
      <div className="space-y-1 text-xs text-muted-foreground">
        <p>{t(contract ? "vendors.officialConfirmIntro" : "vendors.officialIntro")}</p>
        <p>{t("models.officialHint")}</p>
        {!contract && <p>{t("models.accountFactor", (factor / 10000).toFixed(factor % 100 ? 4 : 2))}</p>}
      </div>
      <fieldset disabled={busy || disabled} className="min-w-0 space-y-3">
        <div className="flex flex-wrap items-center gap-2">
          <span className="text-xs text-muted-foreground">{t("vendors.officialTickAll")}</span>
          {[...lists.values()].map(({ list, rows: of }) => {
            const all = of.every((row) => picks.get(row.key) === list.id)
            return <Toggle key={list.id} variant="outline" data-official-list={list.id} pressed={all} onPressedChange={() => tick(of, list.id, !all)}>
              {listOwner(t, locale, list)} ({of.length})
            </Toggle>
          })}
        </div>
        <div className="divide-y border-y">
          {rows.map((row) => (
            <fieldset key={row.key} data-official-row={row.status.model} className="min-w-0 py-2">
              <legend className="float-left w-full font-mono wrap-anywhere">
                {row.status.model}{row.status.upstream_model !== row.status.model && <span className="block text-xs text-muted-foreground">{row.status.upstream_model}</span>}
              </legend>
              {contract && <PriceNow row={row} directory={directory} />}
              <div className="clear-left flex flex-wrap gap-x-6">
                {row.offers.map((o) => (
                  <label key={o.list.id} className="flex cursor-pointer items-start gap-2 py-1 text-xs max-md:min-h-11 max-md:py-2">
                    <input type="checkbox" value={o.list.id} checked={picks.get(row.key) === o.list.id} className="mt-0.5 size-4 shrink-0 accent-primary"
                      onChange={(e) => tick([row], o.list.id, e.target.checked)} />
                    <span className="min-w-0 tabular-nums">
                      <span className="block">{o.price?.official_pricing ? <PriceSource price={o.price} cache /> : listPrice(t, locale, o.list)}</span>
                      <span className="block text-muted-foreground">{contract && t("vendors.officialAfter")}<AccountPrice price={o.price} type={directory.model_summaries?.[row.status.model]?.model_type} />{o.price && !o.price.official_pricing && cacheText(t, o.price) && " · " + cacheText(t, o.price)}</span>
                      {o.undated && <span className="block text-muted-foreground">{t("models.officialUndated", o.model)}</span>}
                      {o.peak_only && <span data-official-peak="" className="block text-muted-foreground">{t("models.officialPeakOnly")}</span>}
                    </span>
                  </label>
                ))}
              </div>
            </fieldset>
          ))}
        </div>
        {chosen.length > MAX_SELECTION && <p role="alert" className="text-xs text-destructive">{t("vendors.officialLimit", MAX_SELECTION)}</p>}
        <div className="flex flex-wrap gap-2">
          <Button data-official-apply="" disabled={!chosen.length || chosen.length > MAX_SELECTION} onClick={apply}>
            {t(chosen.length === 1 ? "vendors.officialApplyOne" : "vendors.officialApply", chosen.length)}
          </Button>
          <Button variant="outline" onClick={() => close("opener")}>{t("vendors.cancel")}</Button>
        </div>
      </fieldset>
      {!!error && <PortalErrorView ref={target("error")} error={error} retry={() => { setError(undefined); done(false) }}
        message={error instanceof PortalError && error.status === 409 ? t(contract ? "vendors.officialTermsConflict" : "vendors.officialConflict") : undefined} />}
    </section>
  )
}
