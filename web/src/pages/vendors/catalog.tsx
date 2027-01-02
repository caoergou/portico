import * as React from "react"
import { ChevronRightIcon, PencilIcon, PlusIcon } from "lucide-react"

import { CAPABILITY_COLUMNS, CapabilityMatrix } from "@/components/capability-matrix"
import { PortalEmpty, PortalErrorView, PortalLoading, SearchBox } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Toggle } from "@/components/ui/toggle"
import { localizedCopy, useI18n } from "@/i18n"
import { usePortal } from "@/lib/portal"
import { cn } from "@/lib/utils"
import { FamilySection, ModelRow, PriceHead, priceText, PriceText, toggled } from "../models/model-list"
import { editableRate, microInput } from "../models/validation"
import { BaseModel } from "./base-model"
import { ContractPrice } from "../models/facts"
import type { Otherwise } from "../models/price-form"
import { PriceWhenAdded } from "./official-pricing"
import { PriceEditor, type PriceEdit } from "./price"
import { canPick, catalogQuery, catalogRate, contractOf, formatRatePair, normalizeModel, priceBeforeSaving, rateFields, suggested, suggestedRate, validModel, type Billing } from "./account"
import { validCard } from "./actions"
import { SORTS, boundBaseModel, boundRate, modelFamilies, partitionCatalog, releaseDate, resetForSort, shownPrice, sortModels, splitCatalogExtras, type Sort } from "./catalog-list"
import { MAX_SELECTION, type Account, type Catalog, type Model, type Preset, type Rate } from "./contract"
import { type CatalogModel, type CatalogModelType, type Role, MODEL_TYPES, classifyModelType, recommendModels } from "./mainstream"

type PickerProps = {
  initialQuery?: string
  preset?: Preset
  base: string
  snapshot?: Model[]
  truncated?: boolean
  selected: string[]
  change: (selected: string[]) => void
  prices: Map<string, Rate>
  setPrices: (prices: Map<string, Rate>, reviewed?: Rate[]) => void
  /** Bindings not yet saved on the account. */
  baseModels?: Map<string, string>
  setBaseModels?: (baseModels: Map<string, string>) => void
  /** Bindings already saved on the account; they win over draft entries. */
  savedBaseModels?: ReadonlyMap<string, string>
  configured?: Set<string>
  billing?: Billing
  /** The saved account that gets the models. */
  account?: Account
  /** The billing settings can still change on the same page. */
  draft?: boolean
  hasDefaultPrice?: boolean
  hideLocalNotice?: boolean
  /** Display names of the loaded directory, for the selection bar. */
  onNames?: (names: ReadonlyMap<string, string>) => void
  /** The page scrolls the list on phones instead of the list scrolling inside itself. */
  scrollWithPage?: boolean
}

const validCatalog = (c: Catalog) => typeof c.available === "boolean" && Array.isArray(c.models) && c.models.every(row => validCard(row.model))
const NO_MODELS: CatalogModel[] = []

function adaptCatalogRow(model: CatalogModel): CatalogModel {
  if (model.status === "alpha" || model.status === "beta" || model.status === "deprecated") {
    return { ...model, catalog_status: model.status, retired: model.retired || model.status === "deprecated", status: undefined }
  }
  return model
}

// Public names can refer to different models. Only use this route's exact
// catalog entry to fill gaps in the account's latest model snapshot.
export function ModelFacts({ model, catalog, words, children }: { model: Model; catalog?: Model | null; words?: boolean; children?: React.ReactNode }) {
  const { t, locale } = useI18n()
  const fallback = catalog?.id === model.id ? catalog : undefined
  const inputs = model.modalities?.input ?? fallback?.modalities?.input
  const supports = (kind: string) => Array.isArray(inputs) && inputs.length ? inputs.includes(kind) : undefined
  function limit(field: "context" | "max_output") {
    const n = [model[field], fallback?.[field]].find(v => v != null && Number.isSafeInteger(v) && v > 0)
    return n?.toLocaleString(locale) ?? "—"
  }
  const values = {
    tool_call: model.tool_call ?? fallback?.tool_call,
    reasoning: model.reasoning ?? fallback?.reasoning,
    image: supports("image"),
    audio: supports("audio"),
    pdf: supports("pdf"),
    structured_output: model.structured_output ?? fallback?.structured_output,
  }
  const labels = {
    tool_call: t("vendors.tools"),
    reasoning: t("vendors.reason"),
    image: t("vendors.vision"),
    audio: t("models.audio"),
    pdf: t("models.pdf"),
    structured_output: t("vendors.structured"),
  }
  // A model known to have none of them is not an unknown one.
  const named = CAPABILITY_COLUMNS.filter(([id]) => values[id]).map(([id]) => labels[id]).join(" · ")
    || (CAPABILITY_COLUMNS.some(([id]) => values[id] == null) && t("vendors.unknown"))
  return (
    <span className="mt-1 flex flex-wrap items-center gap-3 text-xs tabular-nums text-muted-foreground">
      {words
        ? named && <span>{named}</span>
        : <CapabilityMatrix values={values} labels={labels} unknownLabel={t("vendors.unknown")} noneLabel={t("vendors.noListedCapabilities")} compact />}
      <span>{t("vendors.context")} {limit("context")}</span>
      <span>{t("models.maxOutput")} {limit("max_output")}</span>
      {children}
    </span>
  )
}

// A phone has no column headers, so the dash needs a name there.
const Unread = ({ label }: { label: string }) =>
  <span className="text-muted-foreground"><span className="text-xs sm:hidden">{label} </span>—</span>

type Suggestion = { model: Model; rate: Rate }

function ReviewSuggestions({ offers, selected, apply, applied }: {
  offers: Suggestion[]; selected: number; apply: () => void; applied: React.RefObject<HTMLParagraphElement | null>
}) {
  const { t } = useI18n()
  const [open, setOpen] = React.useState(false)
  const trigger = React.useRef<HTMLButtonElement>(null)
  const title = t("vendors.reviewSuggestions", offers.length)
  const missingCache = offers.some(({ rate }) => rate.cache_read_microdollars_per_1m == null || rate.cache_write_microdollars_per_1m == null)
  return <>
    <Button type="button" variant="outline" ref={trigger} aria-haspopup="dialog" aria-expanded={open}
      data-testid="vendor-review-suggestions" onClick={() => setOpen(true)}>{title}</Button>
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogContent data-testid="vendor-suggestions" showCloseButton={false} className="flex flex-col sm:max-w-2xl"
        onCloseAutoFocus={e => {
          e.preventDefault()
          // Applying removes the trigger. Keep focus with the prices that changed.
          ;(trigger.current ?? applied.current)?.focus()
        }}>
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{t("vendors.suggestionEffect", offers.length, selected, t("vendors.submit"))}</DialogDescription>
          {missingCache && <p className="text-xs text-warning">{t("vendors.suggestionCache")}</p>}
        </DialogHeader>
        <ul tabIndex={0} aria-label={title} className="min-h-0 divide-y overflow-y-auto overscroll-contain border-y tabular-nums focus-visible:-outline-offset-2!">
          {offers.map(({ model, rate }) => <li key={model.id} data-suggestion={model.id} className="space-y-1 py-2 wrap-anywhere">
            <div className="flex flex-wrap items-baseline justify-between gap-x-3">
              <span className="min-w-0">
                <span className="font-semibold">{model.name || model.id}</span>
                {model.name && model.name !== model.id && <code className="ms-2 text-xs text-muted-foreground">{model.id}</code>}
              </span>
              <span className="text-xs text-muted-foreground">{t("vendors.priceUnit", rate.currency)}</span>
            </div>
            <dl className="grid grid-cols-2 gap-x-4 sm:grid-cols-4">
              {rateFields.map(([key, label]) => rate[key] != null && <div key={key} className="flex flex-wrap items-baseline gap-x-1.5">
                <dt className="text-xs text-muted-foreground">{t(label)}</dt>
                <dd>{microInput(rate[key])}</dd>
              </div>)}
            </dl>
          </li>)}
        </ul>
        <DialogFooter>
          <Button type="button" variant="outline" data-testid="vendor-cancel-suggestions" onClick={() => setOpen(false)}>{t("vendors.cancel")}</Button>
          <Button type="button" data-testid="vendor-apply-suggestions" onClick={apply}>{t("vendors.applySuggestions")}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  </>
}

type RowActions = { toggle: (id: string) => void; setPrice: (id: string, rate?: Rate) => void; edit: (id: string, open: boolean, pending?: PriceEdit) => void }
type RowProps = {
  model: CatalogModel; checked: boolean; full: boolean; role?: Role; override?: Rate; baseModel?: string; actions: RowActions
  editingDraft: boolean
  pending?: PriceEdit
  detected?: Rate
  /** The directory has not answered, so nothing is known about the model. */
  unread: boolean
  billing?: Billing
  /** Set when the account charges official prices. Only the gateway knows the price then. */
  charging?: Account
  draft?: boolean
}

const CatalogRow = React.memo(function CatalogRow({ model: m, checked, full, role, override, baseModel, actions, unread, billing, charging, draft, editingDraft, pending, detected }: RowProps) {
  const { t, locale } = useI18n()
  const [editingSaved, setEditingSaved] = React.useState(false)
  const editing = draft ? editingDraft : editingSaved
  const setEditing = (value: boolean) => draft ? actions.edit(m.id, value) : setEditingSaved(value)
  const pickable = canPick(m)
  const added = m.status === "configured"
  const contract = contractOf(charging)
  // A model bound to another one takes its price from that model, not its own catalog entry.
  const official = contract ? { currency: contract.currency } : boundRate(catalogRate(m), !!baseModel)
  const rate = override ?? official
  const type = m.model_type // the saved row has no other source
  const shown = shownPrice(rate, !!contract)
  const price = priceText(shown, type)
  const date = releaseDate(m)
  const successor = m.retired ? m.successor_model : undefined
  const state = successor ? undefined : m.retired || m.status === "retired" ? t("vendors.retired") : added ? t("vendors.configured")
    : m.gateway_supported === false ? t("vendors.unsupported") : !pickable ? t("vendors.unknown") : undefined
  const reason = role && t("vendors.recommendedFor", t(`vendors.role.${role}`))
  // Of a model priced as another one, only the gateway knows the price.
  const unknown = unread || !!baseModel
  const unpriced = charging ? t("vendors.officialWhenAdded") : unknown ? "—" : t("models.unpriced")
  const preferred = billing?.preferred_currency
  const otherwise = unknown ? undefined : { price: priceBeforeSaving(m, billing), effect: "skipped",
    note: draft ? t("vendors.beforeBilling") : preferred && preferred !== rate.currency ? t("vendors.preferredFirst", preferred) : undefined }
  const amount = contract && override ? <ContractPrice price={{ source: "rate_card", currency: shown.currency, input: shown.input ?? null, output: shown.output ?? null }} type={type} /> : charging && !price ? <span className="text-xs whitespace-normal">{unpriced}</span> : unknown && !price ? <Unread label={t("vendors.price")} /> : <span><PriceText price={shown} type={type} /></span>
  const editor = (otherwise?: Otherwise) => <PriceEditor close={() => setEditing(false)} rate={rate} contract={contract} type={type} otherwise={otherwise}
    pending={pending} remember={draft ? edit => actions.edit(m.id, true, edit) : undefined}
    save={value => actions.setPrice(m.id, value)} remove={override ? () => actions.setPrice(m.id) : undefined} />
  return <ModelRow id={m.id} name={m.name} title={localizedCopy(locale, m.description, m.description_zh) || undefined} muted={!pickable && !checked}
    pick={{ checked: checked || added, tickable: pickable, highlight: checked, disabled: !checked && (!pickable || full), toggle: () => actions.toggle(m.id) }}
    notes={<>
      {state && <span className="text-xs text-muted-foreground">{state}</span>}
      {reason && <span className={cn("text-xs", pickable ? "text-primary" : "text-muted-foreground")}>{reason}</span>}
    </>}
    details={<>
      {baseModel && <span className="block font-mono text-xs text-primary">{t("vendors.baseModelBound", baseModel)}</span>}
      {successor && <span className="block text-xs text-warning">{t("vendors.successorHint", successor)}</span>}
    </>}
    aside={<span className={cn("w-24 shrink-0 text-xs tabular-nums max-sm:w-auto", !date && "text-muted-foreground")}>
      {date || (unread ? <Unread label={t("vendors.releaseDate")} /> : t("vendors.releaseUnknown"))}
    </span>}
    endBelow
    end={<div className="flex w-44 shrink-0 flex-col items-end text-end text-sm wrap-anywhere tabular-nums max-sm:w-full max-sm:items-start max-sm:ps-7 max-sm:pb-2 max-sm:text-start sm:max-w-1/2">
      {pickable && editableRate(rate) ? <button type="button" data-testid="vendor-price" title={t("vendors.priceAutoHint")}
        aria-label={t("vendors.editPriceOf", m.name || m.id, price ?? unpriced)} aria-expanded={editing} onClick={() => setEditing(!editing)}
        className="inline-flex max-w-full scroll-mb-40 cursor-pointer items-center gap-1 rounded-md text-end hover:text-primary focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-hidden max-sm:min-h-11 max-sm:text-start">
        <PencilIcon aria-hidden className="size-3 shrink-0 opacity-60 transition-opacity group-hover/model:opacity-100 group-focus-within/model:opacity-100" />
        {amount}
      </button> : amount}
      {override && <span className="text-xs text-muted-foreground">{t("vendors.customPriceTag")}</span>}
      {detected && <Button type="button" size="sm" variant="link" className="h-auto px-0 whitespace-normal"
        data-testid="vendor-adopt-suggested-rate" onClick={() => actions.setPrice(m.id, detected)}>
        {t("vendors.useDetectedPrice", formatRatePair(t, detected, type))}
      </Button>}
    </div>}>
    {editing && (charging ? <PriceWhenAdded account={charging} model={m.id} baseModel={baseModel}>{editor}</PriceWhenAdded> : editor(otherwise))}
  </ModelRow>
})

export function CatalogPicker({
  initialQuery, preset, base, billing, account, draft, hasDefaultPrice, snapshot, truncated, selected, change, prices, setPrices, baseModels, setBaseModels, savedBaseModels, configured, hideLocalNotice, onNames, scrollWithPage,
}: PickerProps) {
  const { t } = useI18n()
  const [query, setQuery] = React.useState(initialQuery ?? "")
  const term = React.useDeferredValue(query.trim().toLowerCase())
  const manualInput = React.useRef<HTMLInputElement>(null)
  const [manual, setManual] = React.useState("")
  const [manualBase, setManualBase] = React.useState("")
  const [choice, setChoice] = React.useState<Model>()
  const basePending = !!manualBase.trim() && !choice
  const [error, setError] = React.useState(false)
  const [recommendedOnly, setRecommendedOnly] = React.useState(false)
  const [hideAdded, setHideAdded] = React.useState(false)
  const [typeFilter, setTypeFilter] = React.useState<"all" | CatalogModelType>("all")
  const [sort, setSort] = React.useState<Sort>("family")
  const [collapsed, setCollapsed] = React.useState<ReadonlySet<string>>(new Set())
  // Picks the directory does not list. They stay on the page when unticked.
  const [entered, setEntered] = React.useState<string[]>([])
  const pid = preset?.id || ""
  const form = preset?.form
  const local = snapshot === undefined && !!pid
  // The whole directory is read once and filtered here. The delay covers an address being typed.
  const catalog = usePortal<Catalog>(local ? "/admin/api/model-catalog?" + catalogQuery(pid, base, "") : null, 200, validCatalog)
  const loaded = catalog.data
  const unread = local && !loaded?.available
  const pool = React.useMemo(() => {
    const rows = (snapshot as CatalogModel[] | undefined) ?? loaded?.models.map(row => adaptCatalogRow(row.model as CatalogModel)) ?? NO_MODELS
    const seen = new Set<string>()
    return rows.filter(m => m.status !== "unchecked").map(m => {
      // Preserve the lifecycle before the configured marker replaces a live status.
      const retired = m.retired || m.status === "retired" || m.status === "deprecated" ||
        m.catalog_status === "retired" || m.catalog_status === "deprecated"
      return normalizeModel(retired ? { ...m, retired: true } : m, form) as CatalogModel
    }).filter(m => !seen.has(m.id) && seen.add(m.id))
  }, [snapshot, loaded, form])
  const models = React.useMemo(
    () => configured?.size ? pool.map(m => configured.has(m.id) ? { ...m, status: "configured" } : m) : pool,
    [pool, configured],
  )
  const known = React.useMemo(() => new Map(models.map(m => [m.id, m])), [models])
  const recommended = React.useMemo(() => recommendModels(models, preset), [models, preset])
  const families = React.useMemo(() => modelFamilies(pool, preset), [pool, preset])
  const bound = React.useMemo(
    () => new Set([...(savedBaseModels?.keys() ?? []), ...(baseModels?.keys() ?? [])]),
    [savedBaseModels, baseModels],
  )
  const sorted = React.useMemo(() => sortModels(models, sort, bound), [models, sort, bound])
  const marked = React.useMemo(() => new Set(selected), [selected])
  // Filtering and collapsing unmount rows. Keep open drafts by provider model ID.
  const [editing, setEditing] = React.useState<ReadonlyMap<string, PriceEdit | undefined>>(new Map())
  const applied = React.useRef<HTMLParagraphElement>(null)
  // The row and the review use the same offers, before filtering or folding the list.
  const suggestions = React.useMemo(() => {
    const offers = new Map<string, Suggestion>()
    if (contractOf(account)) return offers
    for (const model of models) {
      // A bound base model has a price of that model, not the detected price of its own name.
      if (!model.suggested_rate_card || !canPick(model) || prices.has(model.id) || boundBaseModel(savedBaseModels, baseModels, model.id)) continue
      const listed = catalogRate(model)
      if (listed.input_microdollars_per_1m != null || listed.output_microdollars_per_1m != null) continue
      const rate = suggestedRate(model)
      if (rate) offers.set(model.id, { model, rate })
    }
    return offers
  }, [models, prices, account, savedBaseModels, baseModels])
  // A catalog price from another provider is only a suggestion. Fill it in as
  // the draft custom price, cache prices and rules included, so a recognized
  // model at a compatible API does not need its price typed.
  const canPrefill = !contractOf(account) && !hasDefaultPrice && !billing?.rate_card && (billing?.billing_mode ?? "paygo") === "paygo"
  // Prices this effect filled in, and models it must stop filling: an edited or
  // removed price is the administrator's decision. from names the price map the
  // fill started from, so a development StrictMode replay before the update
  // commits is not mistaken for a removal.
  const autoPrefilled = React.useRef(new Map<string, { rate: Rate; from: Map<string, Rate> }>())
  const prefillBlocked = React.useRef(new Set<string>())
  React.useEffect(() => {
    const next = new Map(prices)
    let changed = false
    for (const [id, auto] of autoPrefilled.current) {
      if (prices === auto.from && !prices.has(id)) continue
      if (next.get(id) !== auto.rate) {
        autoPrefilled.current.delete(id)
        prefillBlocked.current.add(id)
      }
    }
    if (!canPrefill) {
      for (const [id, auto] of autoPrefilled.current) {
        if (next.get(id) === auto.rate) {
          next.delete(id)
          changed = true
        }
      }
      autoPrefilled.current.clear()
      if (changed) setPrices(next)
      return
    }
    for (const model of models) {
      if (!canPick(model) || next.has(model.id) || autoPrefilled.current.has(model.id) ||
          prefillBlocked.current.has(model.id) || boundBaseModel(savedBaseModels, baseModels, model.id)) continue
      if (model.suggested_rate_card?.source !== "catalog") continue
      const listed = catalogRate(model)
      if (listed.input_microdollars_per_1m != null || listed.output_microdollars_per_1m != null) continue
      const rate = suggestedRate(model)
      if (!rate) continue
      next.set(model.id, rate)
      autoPrefilled.current.set(model.id, { rate, from: prices })
      changed = true
    }
    if (changed) setPrices(next)
  }, [canPrefill, models, prices, savedBaseModels, baseModels, setPrices])
  const batch: Suggestion[] = []
  if (draft && snapshot && !account && !hasDefaultPrice && !billing?.rate_card && (billing?.billing_mode ?? "paygo") === "paygo") {
    for (const id of marked) {
      const offer = suggestions.get(id)
      if (!offer || editing.has(id)) continue
      // A partial catalog price can include a cache amount even without a pair.
      const listed = catalogRate(offer.model)
      if (listed.cache_read_microdollars_per_1m == null && listed.cache_write_microdollars_per_1m == null) batch.push(offer)
    }
  }
  function applySuggestions() {
    const next = new Map(prices)
    for (const { model, rate } of batch) next.set(model.id, rate)
    setPrices(next, batch.map(offer => offer.rate))
  }

  const extras = React.useMemo(
    // Before a live read, the preset's own models stay on offer even when the directory lacks them.
    () => [...new Set([...(local ? suggested(preset).filter(id => !configured?.has(id)) : []), ...entered, ...selected])]
      .filter(id => !known.has(id)).map((id): CatalogModel => ({ id })),
    [local, preset, configured, entered, selected, known],
  )

  React.useEffect(() => {
    onNames?.(new Map(pool.filter(m => m.name).map(m => [m.id, m.name!])))
  }, [pool, onNames])

  const typeCounts = React.useMemo(() => {
    const counts = new Map<CatalogModelType, number>()
    for (const m of models) counts.set(classifyModelType(m), (counts.get(classifyModelType(m)) ?? 0) + 1)
    return counts
  }, [models])
  const types = MODEL_TYPES.filter(kind => typeCounts.has(kind))
  const matches = (m: CatalogModel) =>
    (!term || [m.id, m.name, m.canonical_model_id, m.description, m.description_zh].some(v => v?.toLowerCase().includes(term))) &&
    (!recommendedOnly || recommended.has(m.id)) && (!hideAdded || m.status !== "configured") &&
    (typeFilter === "all" || classifyModelType(m) === typeFilter)
  const list = sorted.filter(matches)
  const extraRows = extras.filter(matches)
  const { added: addedRows, remaining: otherExtraRows } = splitCatalogExtras(extraRows, marked)
  const total = list.length + extraRows.length
  const filtered = !!term || recommendedOnly || hideAdded || typeFilter !== "all"
  // Keep the rows in place while the group is open, including the focused checkbox.
  const [openSelection, setOpenSelection] = React.useState<ReadonlySet<string>>()
  const { featured, regular, earlier, retired } = partitionCatalog(list, sort, recommended, openSelection ?? marked, filtered)
  const extraLabel = unread ? "" : t("vendors.notInCatalog")
  const groups = sort === "family"
    ? [
        { key: "added", label: extraLabel, rows: addedRows },
        { key: "featured", label: t("vendors.recommendedBadge"), rows: featured },
        ...families.map(f => ({ key: "family:" + f.key, label: f.label || t("vendors.otherFamilies"), rows: regular.filter(m => f.ids.has(m.id)) })),
        { key: "entered", label: extraLabel, rows: otherExtraRows },
      ].filter(g => g.rows.length > 0)
    : [{ key: "all", label: "", rows: [...addedRows, ...regular, ...otherExtraRows] }]
  // The open group keeps a model in place that is no longer picked. Selecting all leaves it out.
  const present = openSelection ? partitionCatalog(list, sort, recommended, marked, filtered) : { featured, regular }
  const remaining = [...present.featured, ...present.regular].filter(m => canPick(m) && !marked.has(m.id))
  const fits = selected.length + remaining.length <= MAX_SELECTION
  const full = selected.length >= MAX_SELECTION

  function renderRow(m: CatalogModel) {
    return <CatalogRow key={m.id} model={m} checked={marked.has(m.id)} full={full}
      role={recommended.get(m.id)} override={prices.get(m.id)} baseModel={boundBaseModel(savedBaseModels, baseModels, m.id)} actions={actions} unread={unread && !known.has(m.id)} billing={billing} draft={draft}
      charging={contractOf(account) && account} editingDraft={editing.has(m.id)} pending={editing.get(m.id)} detected={suggestions.get(m.id)?.rate} />
  }

  // Rows get one stable object, so ticking a model redraws that row only.
  const current = React.useRef<RowActions>(null)
  React.useEffect(() => {
    current.current = {
      edit: (id, open, pending) => setEditing(prev => {
        const next = new Map(prev)
        if (open) next.set(id, pending)
        else next.delete(id)
        return next
      }),
      toggle(id) {
        if (!known.has(id)) setEntered(ids => ids.includes(id) ? ids : [...ids, id])
        change(marked.has(id) ? selected.filter(item => item !== id) : [...selected, id])
      },
      setPrice(id, rate) {
        const next = new Map(prices)
        if (rate) next.set(id, rate)
        else next.delete(id)
        setPrices(next)
      },
    }
  })
  const [actions] = React.useState<RowActions>(() => ({
    edit: (id, open, pending) => current.current?.edit(id, open, pending),
    toggle: id => current.current?.toggle(id),
    setPrice: (id, rate) => current.current?.setPrice(id, rate),
  }))

  function regroup() {
    setOpenSelection(undefined)
    setCollapsed(new Set())
  }
  function changeSort(value: Sort) {
    setSort(value)
    const next = resetForSort(marked, entered)
    setOpenSelection(next.openSelection)
    setEntered(next.entered)
  }
  function search(value: string) {
    setQuery(value)
    regroup()
  }
  function clearFilters() {
    search("")
    setRecommendedOnly(false)
    setHideAdded(false)
    setTypeFilter("all")
  }
  function add() {
    const id = normalizeModel({ id: manual.trim() }, form).id
    const bm = choice?.id ?? ""
    const listed = known.get(id)
    if (basePending || full || !manual.trim() || !validModel(id) || (bm && !validModel(bm)) || configured?.has(id) || marked.has(id) || (listed && !canPick(listed))) {
      setError(true)
      return
    }
    if (setBaseModels && (bm || baseModels?.has(id))) {
      const next = new Map(baseModels)
      if (bm) next.set(id, bm)
      else next.delete(id)
      setBaseModels(next)
    }
    manualInput.current?.focus()
    setManual("")
    setChoice(undefined)
    setManualBase("")
    setError(false)
    change([...selected, id])
  }

  return (
    <div className="space-y-2">
      <div className={models.length || extras.length || filtered ? "flex flex-wrap items-center gap-2" : "hidden"}>
        <SearchBox fill value={query} onChange={search} label={t("vendors.findModel")} />
        <Toggle variant="outline" pressed={recommendedOnly} onPressedChange={v => { setRecommendedOnly(v); regroup() }}
          data-testid="vendor-recommended">{t("vendors.recommendedBadge")}</Toggle>
        {!!configured?.size && <Toggle variant="outline" pressed={hideAdded} onPressedChange={v => { setHideAdded(v); regroup() }}>
          {t("vendors.hideAdded")}
        </Toggle>}
        {types.length > 1 && <Select value={typeFilter} onValueChange={value => { setTypeFilter(value as typeof typeFilter); regroup() }}>
          <SelectTrigger prefix={t("vendors.type")} data-testid="vendor-model-types"><SelectValue /></SelectTrigger>
          <SelectContent>
            <SelectItem value="all">{t("vendors.typeAll")}</SelectItem>
            {types.map(kind => <SelectItem key={kind} value={kind}>{t(`vendors.type.${kind}`)} ({typeCounts.get(kind)})</SelectItem>)}
          </SelectContent>
        </Select>}
        <Select value={sort} onValueChange={value => changeSort(value as Sort)}>
          <SelectTrigger prefix={t("vendors.sort")} data-testid="vendor-model-sort"><SelectValue /></SelectTrigger>
          <SelectContent>
            {SORTS.map(key => <SelectItem key={key} value={key} description={key === "family" ? t("vendors.sort.familyHint") : undefined}>
              {t(`vendors.sort.${key}`)}
            </SelectItem>)}
          </SelectContent>
        </Select>
      </div>
      <div className="flex flex-wrap items-start justify-between gap-x-4">
        <details className="peer min-w-0 grow" data-testid="vendor-manual-details">
          <summary className="cursor-pointer py-2 text-primary max-md:min-h-11">{t("vendors.manual")}</summary>
          <div className="mb-2 space-y-2 rounded-lg border bg-muted/30 p-2.5">
            <label className="block space-y-1 text-xs"><span className="block">{t("vendors.providerModelID")}</span>
              <Input ref={manualInput} value={manual} aria-label={t("vendors.providerModelID")} autoComplete="off" className="scroll-mb-96 font-mono" spellCheck={false}
                onChange={e => { setManual(e.target.value); setError(false) }}
                onKeyDown={e => { if (!e.nativeEvent.isComposing && e.key === "Enter") { e.preventDefault(); add() } }} />
            </label>
            {setBaseModels && <BaseModel choice={choice} pending={error && basePending}
              choose={model => { setChoice(model); setManualBase(""); setError(false) }}
              value={manualBase} validate={validCatalog} add={add}
              change={value => { setManualBase(value); setError(false) }}>
              {choice && <ModelFacts words model={choice} />}
            </BaseModel>}
            <Button type="button" variant="outline" disabled={full} onMouseDown={e => e.preventDefault()} onClick={add}><PlusIcon />{t("vendors.pick")}</Button>
          </div>
          {error && !basePending && <p role="alert" className="text-destructive">
            {t(choice && !validModel(choice.id) ? "vendors.baseModelError" : "vendors.modelError")}
          </p>}
        </details>
        {!total && !filtered && !catalog.loading && !catalog.error && !unread &&
          <p className="w-full text-xs text-muted-foreground peer-open:hidden">{t("vendors.emptyModels")}</p>}
        {total > 0 && <div className="flex min-h-9 flex-wrap items-center gap-x-4 text-sm">
          <span role="status" className="text-muted-foreground tabular-nums">{t("vendors.modelCount", total)}</span>
          {remaining.length > 0 && <Button type="button" size="sm" variant="link" className="px-0" data-testid="vendor-select-filtered"
            disabled={!fits} onClick={() => change([...selected, ...remaining.map(m => m.id)])}>
            {t(filtered ? "vendors.selectMatches" : "vendors.selectFiltered", remaining.length)}
          </Button>}
        </div>}
      </div>
      {remaining.length > 0 && !fits && !full && <p className="text-xs text-muted-foreground">{t("vendors.selectFilteredLimit", remaining.length)}</p>}
      {full && <p role="alert">{t("vendors.limit")}</p>}
      {catalog.error && <PortalErrorView error={catalog.error} retry={catalog.reload} />}
      {loaded && !loaded.available && <p role="status">{t("vendors.notLoaded")}</p>}
      {loaded?.refresh_failed && <p role="status">{t("vendors.syncError")}</p>}
      {local && !hideLocalNotice && <p className="text-xs text-muted-foreground">{t("vendors.local")}</p>}
      {(truncated || loaded?.truncated) && <p className="text-xs text-warning">{t("vendors.cut")}</p>}
      {batch.length > 1 && <ReviewSuggestions offers={batch} selected={marked.size} apply={applySuggestions} applied={applied} />}
      {selected.some(id => prices.has(id)) && <p ref={applied} tabIndex={-1} className="text-xs text-muted-foreground">{t("vendors.reviewHint")}</p>}
      {catalog.loading && <PortalLoading />}
      {total > 0 ? <div>
        {/* Reserve the same scrollbar space so the date and its heading wrap together. */}
        <div aria-hidden className="flex items-end gap-4 overflow-hidden px-2.5 pb-1 text-xs text-muted-foreground scrollbar-gutter-stable max-sm:hidden">
          {/* Match ModelRow's checkbox inset and wrap the date with its column. */}
          <div className="flex min-w-0 grow flex-wrap gap-x-4 ps-7">
            <span className="grow basis-40">{t("vendors.model")}</span>
            <span className="w-24 shrink-0">{t("vendors.releaseDate")}</span>
          </div>
          <PriceHead className="w-44 max-w-1/2" unit={!contractOf(account)} />
        </div>
        <div className={cn("scroll-pt-10 border-y", scrollWithPage ? "sm:max-h-110 sm:overflow-y-auto sm:scrollbar-gutter-stable" : "max-h-110 overflow-y-auto sm:scrollbar-gutter-stable")} data-state="ready" data-testid="vendor-model-list">
          {groups.map(({ key, label, rows }) => <FamilySection key={key} label={label} count={rows.length} headerClassName={scrollWithPage ? "max-sm:top-(--vendor-page-header)" : undefined}
            open={!collapsed.has(key)} fold={() => setCollapsed(toggled(collapsed, key))}>
            {rows.map(renderRow)}
          </FamilySection>)}
          {earlier.length > 0 && <FamilySection label={t("vendors.earlier")} count={earlier.length} accessibleLabel={t("vendors.earlierCount", earlier.length)}
            headerClassName={scrollWithPage ? "max-sm:top-(--vendor-page-header)" : undefined} open={!!openSelection} fold={() => setOpenSelection(openSelection ? undefined : marked)}>
            {earlier.map(renderRow)}
          </FamilySection>}
          {retired.length > 0 && <details className="group/retired">
            <summary className="flex min-h-9 cursor-pointer list-none items-center gap-1.5 bg-muted px-2.5 font-semibold focus-visible:-outline-offset-2! max-sm:min-h-11">
              <ChevronRightIcon className="size-4 group-open/retired:rotate-90" />
              <span className="grow">{t("vendors.retired")}</span>
              <span className="font-normal text-muted-foreground tabular-nums">{retired.length}</span>
            </summary>
            {retired.map(renderRow)}
          </details>}
        </div>
      </div> : filtered && !catalog.loading && !catalog.error && (
        <PortalEmpty title={t("vendors.noMatchingModels")}>
          <Button type="button" variant="outline" onClick={clearFilters}>{t("vendors.clearFilter")}</Button>
        </PortalEmpty>
      )}
    </div>
  )
}
