import * as React from "react"

import { PortalErrorView } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import { useHeldDraft } from "@/lib/drafts"
import { PortalError } from "@/lib/portal"
import { exactDuration } from "@/lib/time"
import { contractOf, rateToEdit, resolvedRate } from "../vendors/account"
import type { Rate } from "../vendors/contract"
import type { Changes } from "./changes"
import type { Account, Directory, Route } from "./data"
import { DraftReview, lockOf, useLockFocus } from "./draft-review"
import { EffectivePriceTrace } from "./effective-price"
import { Rates, SavedPrice } from "./facts"
import { carryDraft, CurrencyChanged, draftOf, PriceForm, priceSettings, startChoice, withoutOwn, type NewCurrency, type PriceProblem } from "./price-form"
import { ProviderModelCombobox } from "./provider-model-combobox"
import { Failures, PassedRecords, protocolName } from "./result"
import { saveSupplier, testSupplier, type InputKind, type Settings, type Supplier, type TestOutcome } from "./suppliers"
import { completePrice, editableRate } from "./validation"

export const validProviderModel = (id: string) => !!id && !/[\s\p{Cc}]/u.test(id) && new TextEncoder().encode(id).length <= 256

/** A provider model ID, typed or picked from the account's model list. */
export function ProviderModel({ account, value, onChange, invalid }: {
  account?: Account; value: string; onChange: (id: string) => void; invalid?: boolean
}) {
  return <ProviderModelCombobox account={account} value={value} onChange={onChange} invalid={invalid} />
}

const inputNames: Record<InputKind, "models.inputImage" | "models.inputVideo"> = { image: "models.inputImage", video: "models.inputVideo" }
const inputKinds = Object.keys(inputNames) as InputKind[]
const text = (v: unknown) => JSON.stringify(v ?? null)
const modelType = (d: Directory, routes: Route[]) => d.model_summaries[routes[0].public_model]?.model_type

// What the formats of this supplier do not have in common. Saving a field
// makes it the same for all of them; the others stay as they are.
function useInputLabels() {
  const { t, locale } = useI18n()
  return (r: Route) => !r.input_modalities ? t("models.defaultInputs")
    : new Intl.ListFormat(locale).format([t("models.inputText"), ...inputKinds.filter(k => r.input_modalities!.includes(k)).map(k => t(inputNames[k]))])
}

function Differences({ routes, d }: { routes: Route[]; d: Directory }) {
  const { t } = useI18n()
  const inputs = useInputLabels()
  const price = (r: Route) => d.route_stats[r.id]?.price ?? null
  const type = modelType(d, routes)
  const differ = (of: (r: Route) => unknown) => routes.some((r) => text(of(r)) !== text(of(routes[0])))
  const rows: [string, (r: Route) => React.ReactNode][] = []
  if (differ(price)) rows.push([t("models.pricesDiffer"), (r) => <Rates price={price(r)} type={type} />])
  if (differ((r) => r.input_modalities)) rows.push([t("models.inputsDiffer"), inputs])
  if (routes.some((r) => r.enabled) && differ((r) => r.enabled)) rows.push([t("models.formatsOff"), (r) => t(r.enabled ? "models.on" : "models.s_disabled")])
  return rows.map(([label, value]) => (
    <p key={label} data-difference="" className="text-xs text-warning">
      {label}{t("models.colon")}{routes.map((r, i) => <React.Fragment key={r.id}>{i > 0 && " · "}{protocolName(d, r.protocol)} {value(r)}</React.Fragment>)}
    </p>
  ))
}

type Props = {
  d: Directory; supplier: Supplier; changes: Changes; close: () => void; refresh: () => void
  toPrice?: boolean; focusOnMount?: boolean; onDirtyChange?: (dirty: boolean) => void
}

export function SupplierSettings({ d, supplier, changes, close, refresh, toPrice, focusOnMount, onDirtyChange }: Props) {
  const { t, locale } = useI18n()
  const inputs = useInputLabels()
  const { row, account, status } = supplier
  const stored = account?.deployments.filter((r) => row.routes.some((x) => x.id === r.id)) as (Route | undefined)[] | undefined
  const own = stored?.find(r => r?.rate_card && row.routes.some(x => x.id === r.id && x.revision === r.revision))?.rate_card
  const price = d.route_stats[row.routes[0].id]?.price
  const pricesDiffer = row.routes.some((r) => text(d.route_stats[r.id]?.price) !== text(price))
  const factorPath = "/vendors/" + encodeURIComponent(row.connection) + "?edit=1"
  // The price line shows the factor that applies now. Otherwise it only concerns the maker's prices to choose from.
  const factorApplies = !pricesDiffer && completePrice(price) && price.cost_factor_bps != null
  const plain = (own ?? row.routes[0].rate_card ?? resolvedRate(price)) as Rate
  const saved = rateToEdit({ ...plain, currency: plain.currency?.trim().toUpperCase() || "USD" }, !!status.own_price, contractOf(account))
  const priced = editableRate(saved)
  const accepts = (kind: InputKind) => row.routes.every((r) => !r.input_modalities || r.input_modalities.includes(kind))
  const start = startChoice(status)
  const current = {
    remove: undefined as "own" | "base" | undefined,
    model: row.upstream, image: accepts("image"), video: accepts("video"), choice: start,
    ...draftOf(saved),
  }
  const version = JSON.stringify(row.routes.map(r => [r.id, r.revision]).sort())
  const base = price?.source === "base_model" ? price.base_model : undefined
  const latest = {
    version, currency: saved.currency, own: !!status.own_price, initial: current,
    on: text(row.routes.map(r => r.enabled)),
    settings: text([base, status.own_price, saved, current, row.routes.map(r => ({ ...r, revision: 0, enabled: true }))]),
  }
  const [baseline, setBaseline] = React.useState(latest)
  const { initial } = baseline
  const [conflict, setConflict] = React.useState(false)
  // What the page showed when an official price was chosen here: another revision can mean another amount.
  const [chosenAt, setChosenAt] = React.useState<{ version: string; account?: number }>()
  // That choice is void. The one message about it comes before every other question of this form.
  const [chooseAgain, setChooseAgain] = React.useState<PortalError>()
  const [readAgain, setReadAgain] = React.useState(false)
  const [draft, setDraft] = React.useState(initial)
  const changed = (Object.keys(initial) as (keyof typeof initial)[]).some((k) => draft[k] !== initial[k])
  // A pause also makes a new version. When nothing else is new, there is nothing to compare.
  if (!conflict && baseline.version !== version && baseline.on !== latest.on && baseline.settings === latest.settings) setBaseline(latest)
  // After that message the form starts from what is saved, unless there are other edits to compare.
  if (readAgain && !conflict && !changed && (baseline.version !== version || baseline.settings !== latest.settings)) {
    setBaseline(latest)
    setDraft(current)
  }
  const stale = baseline.version !== version
  const held = useHeldDraft()
  const lock = chooseAgain ? "refused" : lockOf(!!held.error, stale, conflict)
  const blocked = !!lock
  const { form, message } = useLockFocus<HTMLFormElement>(lock)
  const remove = status.own_price && !start ? "own" : base ? "base" : undefined
  // The prices to choose belong to the saved model.
  const other = !!start && draft.model.trim() !== initial.model
  function voidChoice(error: PortalError) {
    setDraft({ ...draft, choice: initial.choice })
    setChosenAt(undefined)
    setChooseAgain(error)
  }
  if (!other && !changes.busy && chosenAt && (chosenAt.version !== version || chosenAt.account !== status.connection_revision)) voidChoice(new PortalError(409, ""))
  const offers = other ? { ...status, official_price: undefined, official_offers: undefined } : status
  // "No price" stays chosen for another provider model, where the choice itself is not shown.
  const clearing = other && draft.choice === "none" && start !== "none"
  const removing = !!draft.remove || clearing
  const undoButton = React.useRef<HTMLButtonElement>(null)
  const resetButton = React.useRef<HTMLButtonElement>(null)
  const swapped = React.useRef(false)
  // The button that was pressed is gone, so its counterpart takes the focus.
  React.useEffect(() => {
    if (!swapped.current) return
    swapped.current = false
    ;(undoButton.current ?? resetButton.current ?? form.current)?.focus()
  }, [removing, form])
  const [newCurrency, setNewCurrency] = React.useState<NewCurrency>()
  const [problem, setProblem] = React.useState<"badModel" | PriceProblem>()
  const [testing, setTesting] = React.useState(false)
  const [outcome, setOutcome] = React.useState<TestOutcome>()
  const [error, setError] = React.useState<unknown>()
  const flight = React.useRef<AbortController | null>(null)
  React.useEffect(() => () => flight.current?.abort(), [])
  const switched = inputKinds.filter((k) => draft[k] !== initial[k])
  React.useEffect(() => {
    onDirtyChange?.(changed)
  }, [changed, onDirtyChange])
  React.useEffect(() => () => {
    onDirtyChange?.(false)
  }, [onDirtyChange])
  React.useEffect(() => {
    if (focusOnMount && !toPrice) form.current?.focus()
  }, [focusOnMount, toPrice, form])
  React.useEffect(() => {
    if (toPrice) form.current?.querySelector<HTMLInputElement>('[name="input"]')?.focus()
  }, [toPrice, form])

  function edit(next: Partial<typeof initial>) {
    flight.current?.abort()
    setDraft({ ...draft, ...next })
    setOutcome(undefined)
    setError(undefined)
    setProblem(undefined)
    setReadAgain(false)
    if ("choice" in next) setChosenAt(next.choice?.startsWith("list:") && next.choice !== initial.choice ? { version, account: status.connection_revision } : undefined)
  }
  function settings(): Settings | undefined {
    const out: Settings = {}
    const model = draft.model.trim()
    if (!validProviderModel(model)) return void setProblem("badModel")
    if (model !== initial.model) out.upstream_model = model
    if (switched.length) out.inputs = Object.fromEntries(switched.map((k) => [k, draft[k]]))
    if (draft.remove === "own") return { ...out, clear_rate_card: true }
    if (draft.remove === "base") return { ...out, base_model: "" }
    const price = clearing ? priceSettings(status, "none", saved, draft, initial)
      : priceSettings(offers, other ? undefined : draft.choice, saved, draft, initial)
    if (price.problem) return void setProblem(price.problem)
    return { ...out, ...price.settings }
  }
  /** Whether an official price was refused because it may have another amount now. */
  function refusedChoice(sent: Settings, e: unknown) {
    if (!sent.official_price || !(e instanceof PortalError) || e.status !== 409) return false
    voidChoice(e)
    return true
  }
  function read() {
    setChooseAgain(undefined)
    setReadAgain(true)
    refresh()
  }
  async function test() {
    if (blocked || changes.busy) return
    const next = settings()
    if (!next || testing) return
    const control = new AbortController()
    flight.current = control
    setTesting(true)
    setOutcome(undefined)
    setError(undefined)
    try {
      const result = await testSupplier(row, next, control.signal)
      if (!control.signal.aborted) setOutcome(result)
    } catch (e) {
      if (control.signal.aborted || refusedChoice(next, e)) return
      setError(e)
      if (e instanceof PortalError && e.status === 409) {
        setConflict(true)
        refresh()
      }
    } finally {
      setTesting(false)
    }
  }
  function submit(e: React.FormEvent) {
    e.preventDefault()
    if (blocked || changes.busy) return
    const next = settings()
    if (!next) return
    if (!Object.keys(next).length) return close()
    changes.save(async () => {
      try {
        await saveSupplier(row, next, status.connection_revision)
        close()
      } catch (e) {
        if (e instanceof PortalError && e.status === 409 && !next.official_price) setConflict(true)
        throw e
      }
    }, { refused: (e) => refusedChoice(next, e) })
  }
  function keep() {
    const { draft: next, newCurrency } = carryDraft(draft, initial, current, { from: baseline.currency, to: saved.currency }, { before: baseline.own, now: !!status.own_price }, status)
    // The newer settings can have no price of that kind to remove, or one that this form cannot change.
    if (next.remove === "own" ? !status.own_price : !base) next.remove = undefined
    if (!priced) Object.assign(next, draftOf(saved), { choice: start })
    setBaseline(latest)
    setNewCurrency(priced ? newCurrency : undefined)
    setConflict(false)
    edit(next)
    setChosenAt(undefined)
  }
  const failed = outcome?.results.filter((r) => !r.ok) ?? []
  const slowest = Math.max(0, ...(outcome?.results.map((r) => r.elapsed_ms) ?? []))
  return (
    <form ref={form} tabIndex={-1} onSubmit={submit} data-supplier-settings="" className="mt-3 rounded-lg bg-muted p-4 outline-none">
      {chooseAgain && <div ref={message} tabIndex={-1} data-choose-again="" className="mb-4 scroll-mt-60 outline-none md:scroll-mt-24">
        <PortalErrorView error={chooseAgain} message={t("models.officialChooseAgain")} retry={read} />
      </div>}
      <DraftReview ref={message} lock={chooseAgain ? undefined : lock} held={held} refresh={refresh} keep={keep} discard={close}>
        {row.routes.map(r => <p key={r.id}>{protocolName(d, r.protocol)} · {r.upstream_model} · {inputs(r)} · <SavedPrice price={d.route_stats[r.id]?.price ?? null} type={modelType(d, row.routes)} /></p>)}
        {!priced && <p className="text-warning">{t("models.readOnlyRate")}</p>}
      </DraftReview>
      <fieldset disabled={changes.busy || blocked} className="min-w-0 space-y-4">
        <Differences routes={row.routes} d={d} />
        <div className="max-w-md"><ProviderModel account={account} value={draft.model} invalid={problem === "badModel"} onChange={(model) => edit({ model })} /></div>
        {removing ? <div className="flex flex-wrap items-center gap-2">
          <span role="status">{t("models.removeOnSave")}</span>
          <Button ref={undoButton} type="button" variant="outline" onClick={() => { swapped.current = true; edit(clearing ? { remove: undefined, choice: start } : { remove: undefined }) }}>{t("models.undoRemoval")}</Button>
        </div> : priced ? (
          <div className="space-y-2">
            <EffectivePriceTrace
              price={price}
              status={status}
              pricesDiffer={pricesDiffer}
              factorPath={factorPath}
            />
            <CurrencyChanged change={newCurrency} />
            <PriceForm status={offers} choice={other ? undefined : draft.choice} choose={(choice) => edit({ choice })} factorPath={factorPath} showFactor={!factorApplies}
              draft={draft} change={(next) => { setNewCurrency(undefined); edit(next) }} currency={saved.currency} problem={problem === "badModel" ? undefined : problem}
              otherwise={withoutOwn(status, price)} type={modelType(d, row.routes)} autoFocus={toPrice} />
            {other && <p data-official-later="" className="text-xs text-muted-foreground">{t("models.officialAfterModel")}</p>}
            {remove && <div className="flex flex-wrap items-center gap-2">
              <Button ref={resetButton} type="button" variant="outline" size="sm" data-reset-price="" onClick={() => { swapped.current = true; edit({ remove }) }}>
                {remove === "own" ? t("models.removeOwnPrice") : t("models.removeBasePrice", base!)}
              </Button>
              {remove === "base" && <span data-price-then="" className="text-xs text-muted-foreground">{t("models.unpricedThen")}</span>}
            </div>}
          </div>
        ) : (
          <div className="space-y-2">
            <EffectivePriceTrace
              price={price}
              status={status}
              pricesDiffer={pricesDiffer}
              factorPath={factorPath}
            />
            <p className="text-xs text-warning">{t("models.readOnlyRate")}</p>
          </div>
        )}
        <fieldset className="space-y-1">
          <legend className="text-xs text-muted-foreground">{t("models.policy")}</legend>
          <div className="flex flex-wrap gap-4">
            <label className="flex items-center gap-2 max-md:min-h-11">
              <input type="checkbox" className="size-4 accent-primary" checked disabled readOnly />{t("models.inputText")}
            </label>
            {inputKinds.map((kind) => <label key={kind} className="flex items-center gap-2 max-md:min-h-11">
              <input type="checkbox" name={kind} className="size-4 accent-primary" checked={draft[kind]} onChange={(e) => edit({ [kind]: e.target.checked })} />{t(inputNames[kind])}
            </label>)}
          </div>
          {switched.some((k) => !draft[k]) && row.routes.some((r) => !r.input_modalities) && <p className="text-xs text-muted-foreground">{t("models.inputsNarrow")}</p>}
          {draft.video && !initial.video && <p className="text-xs text-muted-foreground">{t("models.videoLimitNote")}</p>}
        </fieldset>
        <div className="flex flex-wrap items-center gap-2">
          <Button type="submit" variant={failed.length ? "outline" : "default"} data-save-supplier="">{t("models.save")}</Button>
          <Button type="button" variant="outline" data-test-draft="" disabled={testing} onClick={test}>{t("models.testDraft")}</Button>
          <Button type="button" variant="ghost" onClick={close}>{t("models.cancel")}</Button>
          <span role="status" className="text-xs">
            {testing ? <span className="text-muted-foreground">{t("models.testing")}</span>
              : outcome?.passed ? <span className="text-success">{t("models.draftPassed", exactDuration(slowest, locale, t))}</span>
                : outcome ? <span className="text-destructive">{t("models.draftFailed")}</span>
                  : changed && <span className="text-muted-foreground">{t("models.notTested")}</span>}
          </span>
          {!testing && <PassedRecords outcome={outcome} d={d} />}
        </div>
        {status.status !== "disabled" && <p className="text-xs text-muted-foreground">{t("models.savesNow")}</p>}
      </fieldset>
      {failed.length > 0 && <Failures results={failed} d={d} others={outcome!.results.filter((r) => r.ok).map((r) => r.protocol)} />}
      {!!error && !(conflict && stale) && <PortalErrorView error={error} />}
    </form>
  )
}
