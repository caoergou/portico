import * as React from "react"
import { PencilIcon, RefreshCwIcon } from "lucide-react"
import { CopyName } from "@/components/copy-id"
import { GroupTagPicker, type GroupTagOption } from "@/components/group-tag-picker"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { DraftReview, lockOf } from "../models/draft-review"
import { LatestAccount } from "./latest-account"
import { useHeldDraft } from "@/lib/drafts"
import { Heading } from "@/components/heading"
import type { Refresh } from "@/components/refresh-button"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Pager, PortalErrorView, PortalPage, PortalTabs, type PageBackLink } from "@/components/portal"
import { useI18n } from "@/i18n"
import { useTime } from "@/lib/time-zone"
import { cn } from "@/lib/utils"
import { groupLabel } from "../overview/overview-data"
import { ProviderFailures, RecentFailures } from "../status/verdict"

import { AccountDot, accountHealth } from "./account-state"
import { ModelMetrics } from "./history"
import type { Attempts } from "./history-data"
import { ContractPrice, MissingRate, PriceSource } from "../models/facts"
import { SupplierDot, SupplierNotes } from "../models/result"
import { Confirm, ConfirmRemoval } from "../models/removal-warning"
import { otherRemains, places, providerRows, removeRow } from "../models/rows"
import { rowEditorKey, useBindingEditor, type PendingBindingAction } from "../models/binding-editor"
import { useChanges, type Changes } from "../models/changes"
import { SupplierSettings } from "../models/supplier-settings"
import { type Supplier, type SupplierState, type SupplierStatus } from "../models/suppliers"
import { editableRate } from "../models/validation"
import { OfficialPrices } from "./official-prices"
import { sentences, whyUnpriced } from "./official-pricing"
import type { Account as ModelAccount, Directory as ModelsDirectory, Price, Route as ModelRoute } from "../models/data"
import { pricePair } from "@/lib/model-price"
import { catalogRate, contractOf, defaultRate, formatRatePair, modelRef, resolvedRate } from "./account"
import { AlreadyAdded, AccountSaveError, BlockedAddress, RateLimited, publish, retryRoute, setPaused, sync } from "./actions"
import { CatalogPicker, ModelFacts } from "./catalog"
import { boundRate } from "./catalog-list"
import { PAGE_SIZE, type Account, type Directory, type Model, type Outcome, type Rate, type Route } from "./contract"
import { OutcomeActions, OutcomeList, useRetest } from "./outcomes"
import { SaveFailure, type Report } from "./results"
import { SelectionBar } from "./selection-bar"
import { SubscriptionDecision } from "./subscription-decision"
import { useVendorWrite } from "./use-vendor-write"

type Props = {
  edited?: Account
  back?: PageBackLink; refreshAction?: Refresh
  fullPage?: boolean; stats?: Attempts; account: Account; directory: Directory; groupNames?: Map<string, string>; edit: () => void; refresh: () => void
  complete: (reports: Report[]) => void; changed: () => void; saved: (value: Account) => void
}

/** What a provider signs in with, by name: a masked value alone does not say that it is a key. */
export function Credential({ account }: { account: Account }) {
  const { t } = useI18n()
  const value = account.has_secret ? account.masked_hint || "••••" : account.credential_env
  return value ? <>{t("vendors.credential")} <code>{value}</code></> : t("vendors.noKey")
}

function toModelsDirectory(directory: Directory): ModelsDirectory {
  return {
    channels: (directory.channels ?? []) as unknown as ModelRoute[],
    channel_status: directory.channel_status as unknown as ModelsDirectory["channel_status"],
    model_summaries: (directory.model_summaries ?? {}) as unknown as ModelsDirectory["model_summaries"],
    model_clients: {},
    route_stats: (directory.route_stats ?? {}) as unknown as ModelsDirectory["route_stats"],
    protocols: directory.protocols,
    groups: directory.groups as unknown as ModelsDirectory["groups"],
    suppliers: directory.suppliers,
    health_verdict: directory.health_verdict,
    stats_30d: { available: false, requests: null, success_rate: null, failovers: null, cost: {}, pending_cost_rows: null },
  }
}

/** A saved route's price before the gateway reports one; a model bound to
 * another base model has no catalog price of its own. */
export function savedRouteFallbackRate(card: Model | undefined, bound: string | undefined, upstream: string): Rate {
  return boundRate(catalogRate(card ?? { id: upstream }), !!bound)
}

// One row is one provider model on this account. Its API formats share one
// state, price and place in the provider order, and change together.
function SavedRoute({
  routes, card, account, directory, supplier, modelsDirectory, changes, disabled, retry, remove, refresh, credBlocked,
  hidden, label, editing, focusEditorOnMount, onRequestEdit, onCloseEdit, onDirtyChange,
  pendingSwitchFrom, pendingAction, hasPendingSwitch, onConfirmSwitch, onCancelSwitch, unsaved,
}: {
  routes: Route[]; card?: Model; account: Account; directory: Directory; supplier?: SupplierStatus; modelsDirectory: ModelsDirectory; changes: Changes
  disabled: boolean; credBlocked: boolean
  refresh: () => void; retry: () => void; remove: () => void
  hidden: boolean; label: string; editing: boolean; focusEditorOnMount?: boolean
  onRequestEdit: () => void; onCloseEdit: (key: string) => boolean; onDirtyChange?: (dirty: boolean) => void
  pendingSwitchFrom?: string; pendingAction?: PendingBindingAction["mode"]; hasPendingSwitch: boolean
  onConfirmSwitch?: () => void; onCancelSwitch?: () => void
  /** What is not saved yet. The results of a test replace the page and its drafts. */
  unsaved?: string
}) {
  const { t } = useI18n()
  const [removing, setRemoving] = React.useState(false)
  const [asking, setAsking] = React.useState(false)
  if (asking && (!unsaved || hasPendingSwitch || removing)) setAsking(false)
  const section = React.useRef<HTMLLIElement>(null)
  const priceButton = React.useRef<HTMLButtonElement>(null)
  const removeButton = React.useRef<HTMLButtonElement>(null)
  const retryButton = React.useRef<HTMLButtonElement>(null)
  const opener = React.useRef<typeof removeButton>(undefined)
  const mounted = React.useRef(true)
  React.useEffect(() => {
    mounted.current = true
    return () => { mounted.current = false }
  }, [])
  // A button cannot take the focus while a save disables it, so it waits for the end of the save.
  const refocus = React.useRef(false)
  React.useEffect(() => {
    if (changes.busy || !refocus.current) return
    refocus.current = false
    // Someone who moved on during the save keeps their place.
    const at = document.activeElement
    if (at?.isConnected && at !== document.body && !section.current?.contains(at)) return
    priceButton.current?.focus()
  }, [changes.busy])
  function focusPrice() {
    if (priceButton.current?.disabled) refocus.current = true
    else priceButton.current?.focus()
  }
  React.useEffect(() => {
    const back = opener.current
    opener.current = undefined
    if (back) back.current?.focus()
  }, [removing])
  const route = routes[0]
  const rowKey = rowEditorKey({ routes })
  const params = new URLSearchParams({ model: route.public_model })
  const ref = modelRef(account, routes.find(r => r.enabled) ?? route, directory)
  // The same verdict as on the page of the model. Without one it is unknown, never working.
  const states = routes.map((r): SupplierState => r.enabled ? supplier?.formats.find(f => f.route_id === r.id)?.status ?? "unknown" : "disabled")
  // Right after the provider was resumed, the directory still calls the model off.
  const verdict = supplier && supplier.status !== "disabled" ? supplier.status : "unknown"
  const state: SupplierState = routes.some(r => r.enabled) ? verdict : "disabled"
  const sameState = states.every(s => s === states[0])
  const off = routes.filter(r => !r.enabled)
  const peers = (directory.channels ?? []).filter(c => c.public_model === route.public_model)
  const rows = providerRows(peers, c => directory.channel_status[c.id]?.connection_id)
  const index = rows.findIndex(row => row.connection === account.id && row.upstream === route.upstream_model)
  const place = rows.length > 1 && index >= 0 ? places(rows)[index] : undefined
  const modelSummary = directory.model_summaries?.[route.public_model]
  const differentModels = modelSummary?.different_models ?? modelSummary?.mixed_upstreams
  const bound = route.base_model
  const status = directory.channel_status[route.id]
  const source = status?.catalog_model
  const stat = directory.route_stats?.[route.id]
  const price = stat?.price
  const samePrice = routes.every(r => JSON.stringify(directory.route_stats?.[r.id]?.price ?? null) === JSON.stringify(price ?? null) &&
    JSON.stringify(r.rate_card ?? null) === JSON.stringify(route.rate_card ?? null))
  // A chosen official price applies before the default price of the provider.
  const effective = route.rate_card ?? (supplier?.official_price ? undefined : defaultRate(account)) ??
    (stat ? resolvedRate(price) : savedRouteFallbackRate(card, bound, route.upstream_model))
  const own = !stat ? route.rate_card : undefined
  const type = source?.model_type ?? card?.model_type ?? modelSummary?.model_type
  const priceText = !samePrice ? t("models.pricesDiffer")
    : own?.input_microdollars_per_1m != null && own.output_microdollars_per_1m != null
      ? formatRatePair(t, own, type)
      : price && Number.isFinite(price.input) && Number.isFinite(price.output)
        ? pricePair(t, type, price.input!, price.output!, price.currency)
        : "—"
  const catalogEntry = card ?? source ?? undefined
  const officialRate = catalogEntry ? catalogRate(catalogEntry) : undefined
  const hasCustomRate = routes.some(r => Boolean(
    r.rate_card &&
    officialRate?.input_microdollars_per_1m != null &&
    officialRate?.output_microdollars_per_1m != null &&
    (r.rate_card.input_microdollars_per_1m !== officialRate.input_microdollars_per_1m ||
     r.rate_card.output_microdollars_per_1m !== officialRate.output_microdollars_per_1m),
  ))
  const isUnpriced = priceText === "—"
  // At an account that charges official prices, the row says why one does not apply.
  const contract = contractOf(account)
  const why = contract && supplier?.unpriced ? sentences(t, whyUnpriced(t, supplier.published_in), t("vendors.officialSetHere")) : ""
  const fallbackStatus: SupplierStatus = {
    model: route.public_model,
    connection_id: account.id,
    upstream_model: route.upstream_model,
    status: state,
    test_requests: routes.length,
    formats: routes.map(r => ({ route_id: r.id, protocol: r.protocol, enabled: r.enabled, status: r.enabled ? "unknown" : "disabled" })),
    own_price: routes.some(r => !!r.rate_card),
    unpriced: isUnpriced,
  }
  // The account and the directory are two reads. The editor compares a draft only with settings
  // and prices of the same revision, so it keeps the last pair until both have arrived.
  const inStep = routes.every(r => (directory.channels?.find(c => c.id === r.id)?.revision ?? r.revision) === r.revision)
  const supplierObj: Supplier = {
    key: `${account.id}:${route.upstream_model}`,
    row: {
      key: `${account.id}:${route.upstream_model}`,
      connection: account.id,
      upstream: route.upstream_model,
      routes: routes as unknown as ModelRoute[],
      priority: route.priority,
      enabled: off.length === 0 ? "all" : off.length === routes.length ? "none" : "some",
    },
    status: supplier ?? fallbackStatus,
    name: account.name,
    account: account as unknown as ModelAccount,
    place: place ?? 0,
  }
  const latest = { account, directory, d: modelsDirectory, supplier: supplierObj }
  const [pair, setPair] = React.useState(latest)
  if (inStep && (pair.account !== account || pair.directory !== directory)) setPair(latest)
  const shown = inStep ? latest : pair
  function closePanel() {
    const closed = onCloseEdit(rowKey)
    if (closed !== false && mounted.current) focusPrice()
  }
  function cancelSwitch() {
    onCancelSwitch?.()
    focusPrice()
  }
  function boundPrice() {
    if (!samePrice) return t("models.pricesDiffer")
    if (account.billing_mode === "subscription_quota" || account.billing_mode === "free_pool") {
      return t(`vendors.billingShort.${account.billing_mode}`)
    }
    if (route.rate_card) return t("vendors.bindingCustomPrice")
    if (!price) return t("models.unpriced")
    if (price.source === "rate_card") return t("vendors.bindingAccountPrice")
    return <PriceSource price={price as Price} unknown={t("vendors.bindingSourceUnknown")} />
  }
  const formats = routes.map(r => directory.protocols.find(p => p.id === r.protocol)?.name || t("vendors.unknown"))
  return <li ref={section} hidden={hidden} className="space-y-1 py-3" data-testid="vendor-row">
    <div className="flex flex-wrap items-center justify-between gap-2">
      <a href={"/models?" + params} className="inline-flex min-h-8 min-w-0 items-center gap-1 font-mono font-medium text-primary hover:underline">
        {route.public_model}
      </a>
      <span className="inline-flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
        {routes.map((r, i) => <span key={r.id} className="inline-flex items-center gap-1.5">
          {formats[i]}{!sameState && states[i] !== state && <SupplierDot status={states[i]} />}{i < routes.length - 1 && <span aria-hidden>·</span>}
        </span>)}
        {place != null && <><span aria-hidden>·</span><span data-row-place={place}>{place === 0 ? t("models.primary") : t("models.backupN", place)}</span></>}
        <span aria-hidden>·</span><SupplierDot status={state} />
      </span>
    </div>
    <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
      {bound ? <div className="min-w-0 space-y-1 wrap-anywhere">
        <code className="text-foreground">{t("vendors.modelPair", route.upstream_model, bound)}</code>
        <p>{!status ? t("vendors.bindingRefresh") : <>
          {source ? t("vendors.bindingCapabilities", source.id) : t("vendors.bindingCheck")} · {boundPrice()}
        </>}</p>
      </div> : <span className="min-w-0 truncate font-mono">{route.upstream_model !== route.public_model && route.upstream_model}</span>}
      <span className="inline-flex flex-wrap items-center gap-2 tabular-nums">
        {editableRate(effective) ? (
          <button
            ref={priceButton}
            type="button"
            data-testid="vendor-price"
            aria-expanded={editing}
            disabled={disabled || changes.busy}
            title={t("vendors.priceAutoHint")}
            aria-label={t("vendors.editPrice")}
            onClick={onRequestEdit}
            className={cn(
              "group inline-flex cursor-pointer items-center gap-1 rounded px-1 py-0.5 text-xs tabular-nums text-muted-foreground transition-colors hover:bg-muted hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-hidden disabled:pointer-events-none disabled:opacity-50",
              editing && "bg-muted text-foreground",
            )}
          >
            {hasCustomRate && <span className="rounded bg-muted px-1 text-foreground">{t("vendors.customPriceTag")}</span>}
            {samePrice && !own && price && (price.official_pricing || contract)
              // One text, which wraps as a whole on a phone.
              ? <span data-price-source={price.source} className="min-w-0 text-start"><ContractPrice price={price as Price} type={type} /> · <PriceSource price={price as Price} /></span>
              : <>
                <span>{priceText}</span>
                {samePrice && price?.source && <span data-price-source={price.source}>· <PriceSource price={price as Price} /></span>}
              </>}
            {isUnpriced ? (
              <span className="underline decoration-dashed underline-offset-4">{t("vendors.setPriceShort")}</span>
            ) : (
              <PencilIcon aria-hidden className="size-3 shrink-0 opacity-60 transition-opacity group-hover:opacity-100 group-focus-visible:opacity-100" />
            )}
          </button>
        ) : (
          <span title={t("vendors.price")} className="tabular-nums">{priceText}</span>
        )}
      </span>
    </div>
    {why && <p data-official-why="set" className="text-xs text-warning">{why}</p>}
    {pendingSwitchFrom && onConfirmSwitch && onCancelSwitch && (
      <Confirm
        label={t(pendingAction === "close" ? "models.discardAndClose" : "models.discardAndSwitch")}
        busy={changes.busy}
        run={() => {
          onConfirmSwitch()
          if (pendingAction === "close") focusPrice()
        }}
        cancel={cancelSwitch}
        testId="confirm-switch-editor"
      >
        {pendingAction === "close"
          ? t("models.closeDiscardPrompt", pendingSwitchFrom)
          : t("models.switchDiscardPrompt", pendingSwitchFrom, label)}
      </Confirm>
    )}
    {editing && changes.feedback}
    {editing && (
      <SupplierSettings
        d={shown.d}
        supplier={shown.supplier}
        changes={changes}
        close={closePanel}
        refresh={refresh}
        toPrice
        focusOnMount={focusEditorOnMount}
        onDirtyChange={onDirtyChange}
      />
    )}
    {supplier && state !== "disabled" && <>
      <SupplierNotes status={supplier} />
      <RecentFailures period={directory.health_verdict} figures={supplier.recent} account={account.id} model={supplier.upstream_model} />
      <MissingRate currency={supplier.missing_rate} link />
    </>}
    <ModelFacts
      model={bound && source ? source : card ?? { id: route.upstream_model }}
      catalog={source ?? (
        !differentModels && modelSummary && ((modelSummary as Partial<Model>).context || (modelSummary as Partial<Model>).max_output)
          ? { id: route.upstream_model, ...(modelSummary as Partial<Model>) }
          : undefined
      )}
    />
    {ref && <CopyName key={ref} name={ref}><code className="min-w-0 text-xs">{ref}</code></CopyName>}
    {(catalogEntry?.retired || catalogEntry?.status === "deprecated") && catalogEntry?.successor_model &&
      <p className="text-xs text-warning">{t("vendors.successorHint", catalogEntry.successor_model)}</p>}
    {differentModels &&
      <p className="text-xs text-warning">{t("vendors.mixed")}</p>}
    {off.length > 0 && off.length < routes.length &&
      <p className="text-xs text-warning">{t("models.someOff", off.length, routes.length)}</p>}
    <div className="flex flex-wrap items-center gap-2 pt-1">
      {off.length > 0 && <Button ref={retryButton} variant="outline" size="sm" data-testid="vendor-retry" disabled={disabled || credBlocked}
        title={credBlocked ? t("vendors.credentialRetryBlocked") : undefined} onClick={() => {
          if (!unsaved) return retry()
          if (hasPendingSwitch) onCancelSwitch?.()
          setRemoving(false)
          setAsking(true)
        }}>
        {t("vendors.retryRoute")}
      </Button>}
      {!removing && <Button ref={removeButton} variant="ghost" size="sm" className="-ms-2.5" data-testid="vendor-remove" disabled={disabled || editing} onClick={() => { if (hasPendingSwitch) onCancelSwitch?.(); setRemoving(true) }}>
        {t("models.remove")}
      </Button>}
    </div>
    {asking && unsaved && <Confirm label={t("vendors.discardAndTest")} size="sm" autoFocus testId="vendor-retry-confirm" busy={disabled}
      run={() => { setAsking(false); retry() }} cancel={() => { setAsking(false); retryButton.current?.focus() }}>
      {unsaved} {t("vendors.testDiscardPrompt")}
    </Confirm>}
    {!hasPendingSwitch && removing && <ConfirmRemoval model={route.public_model} provider={account.name} groups={modelSummary?.removal_groups}
      others={otherRemains(rows, account.id, route.upstream_model)}
      size="sm" autoFocus testId="vendor-remove-confirm" busy={disabled}
      cancel={() => { opener.current = removeButton; setRemoving(false) }} run={() => { setRemoving(false); remove() }} />}
    {off.length > 0 && credBlocked && <p className="text-xs text-destructive">{t("vendors.credentialRetryBlocked")}</p>}
  </li>
}

type Tested = { account: Account; rows: Outcome[]; desired: string[] }

function TestedModels({ tested, names, directory, saved, done }: {
  tested: Tested; names: ReadonlyMap<string, string>; directory: Directory; saved: (value: Account) => void; done: () => void
}) {
  const { account, rows, busy, error, run } = useRetest(tested, tested.desired, saved)
  const unread = !!useHeldDraft(false).error
  return <>
    <OutcomeList account={account} rows={rows} names={names} directory={directory} desired={tested.desired} />
    {error instanceof AccountSaveError ? <SaveFailure error={error} /> : !!error && <PortalErrorView error={error} />}
    <OutcomeActions run={run} busy={busy || unread} done={done} />
  </>
}

const NO_NAMES: ReadonlyMap<string, string> = new Map()

export function AccountDetail({ edited, fullPage, back, refreshAction, stats, account: original, directory, groupNames, edit, complete, changed, refresh, saved }: Props) {
  const { t } = useI18n()
  const time = useTime()
  const begin = useVendorWrite("/admin/api/connections")
  const [paused, setPause] = React.useState<{ updated: Account; prior: string[] }>()
  const [confirm, setConfirm] = React.useState(false)
  const account = original
  const [prices, setPrices] = React.useState(new Map<string, Rate>())
  const [baseModels, setBaseModels] = React.useState(new Map<string, string>())
  const candidate = fullPage && typeof window !== "undefined" ? new URLSearchParams(window.location.search).get("candidate") : null
  const [tab, setTab] = React.useState<"saved" | "catalog">(!candidate && account.deployments.length ? "saved" : "catalog")
  const active = account.deployments.filter(d => d.enabled).length
  const [snapshot, setSnapshot] = React.useState(account.sync_state)
  const [truncated, setTruncated] = React.useState(false)
  const [selected, setSelected] = React.useState<string[]>([])
  const [busy, setBusy] = React.useState<"sync" | "publish" | "pause" | "remove">()
  const [directoryError, setDirectoryError] = React.useState<unknown>()
  const [error, setError] = React.useState<unknown>()
  const [tested, setTested] = React.useState<Tested>()
  // Old data stays on the page for an open draft, and for what only this page knows: how to undo
  // a pause and what the tests found. Nothing else is written from it.
  const read = useHeldDraft(!!paused || !!tested || selected.length > 0)
  const rawChanges = useChanges(refresh)
  const changes: Changes = {
    ...rawChanges,
    busy: rawChanges.busy || !!busy || !!read.error,
    save: (task, opts) => rawChanges.save(async () => {
      await task()
      savedRoutes()
    }, opts),
  }
  const bindingEditor = useBindingEditor()
  const modelsDirectory = React.useMemo(() => toModelsDirectory(directory), [directory])
  const blocked = !!busy || rawChanges.busy || !!error || !!read.error
  const [page, setPage] = React.useState(0)
  const [names, setNames] = React.useState(NO_NAMES)
  const [selectionBase, setSelectionBase] = React.useState<Account>()
  const [ownWrites, setOwnWrites] = React.useState<{ from: number; to: number }>()
  function savedRoutes() {
    // Several route writes may finish before a read updates the account.
    if (selected.length && selectionBase?.revision === account.revision) {
      const from = account.revision
      setOwnWrites(last => ({ from, to: (last?.from === from ? last.to : from) + 1 }))
    }
    changed()
  }
  const own = selectionBase && (
    (ownWrites?.from === selectionBase.revision && ownWrites.to === account.revision) ||
    (selectionBase.revision + 1 === account.revision && edited?.id === account.id && edited.revision === account.revision)
  )
  if (selected.length && own && selectionBase !== account) setSelectionBase(account)
  const publisher = selected.length && selectionBase && !own ? selectionBase : account
  const review = error instanceof AccountSaveError && error.messageKey === "portal.conflict" && selected.length > 0
    ? lockOf(!!read.error, publisher.revision !== account.revision, true) : undefined
  const defaults = publisher.default_groups ?? []
  // Until someone changes the groups, they follow the default of the provider.
  const [chosenGroups, setChosenGroups] = React.useState<string[]>()
  const configured = React.useMemo(() => new Set(account.deployments.map(d => d.upstream_model)), [account.deployments])
  const savedBaseModels = React.useMemo(() => new Map(account.deployments.flatMap(d => d.base_model ? [[d.upstream_model, d.base_model] as const] : [])), [account.deployments])
  // Saved bindings are read-only here; a draft binding never outranks what the account already stores.
  const draftBaseModels = React.useMemo(
    () => savedBaseModels.size ? new Map([...baseModels].filter(([id]) => !savedBaseModels.has(id))) : baseModels,
    [baseModels, savedBaseModels],
  )
  const selectionBaseModels = React.useMemo(() => new Map([...draftBaseModels, ...savedBaseModels]), [draftBaseModels, savedBaseModels])
  const preset = directory.presets.find(p => p.id === account.provider)
  const stamp = Date.parse(snapshot?.last_synced_at ?? "")
  const proxy = account.proxy || "system"
  const health = accountHealth(account, directory)
  const hasCredErr = health?.state === "credential_error"

  const rowOf = (routes: Route[]) => ({ key: "", connection: account.id, upstream: routes[0].upstream_model, routes, priority: 0, enabled: "none" as const })

  async function remove(routes: Route[]) {
    if (busy || rawChanges.busy || error) return
    setBusy("remove")
    try {
      await removeRow(rowOf(routes), directory.model_summaries?.[routes[0].public_model]?.removal_groups)
      savedRoutes()
      refresh()
    } catch (e) { setError(e) } finally { setBusy(undefined) }
  }
  // Only the gateway knows whether a disabled format counts against the supplier.
  // Use its verdict for both the total and the explanation on each row.
  const supplierByRoute = new Map<string, SupplierStatus>()
  for (const s of directory.suppliers ?? []) {
    for (const f of s.formats) supplierByRoute.set(f.route_id, s)
  }
  // The gateway saves the routes of one public model at a time, so each public model has its own row.
  const rows = providerRows(account.deployments, d => d.public_model)
    .sort((a, b) => a.routes[0].public_model.localeCompare(b.routes[0].public_model) || a.upstream.localeCompare(b.upstream))
  const unpricedRows = rows.filter(row => supplierByRoute.get(row.routes[0].id)?.unpriced).length
  const activeRow = bindingEditor.active ? rows.find(r => rowEditorKey(r) === bindingEditor.active!.key) : undefined
  const labelOf = ({ public_model, upstream_model }: Route) => public_model === upstream_model ? public_model : `${public_model} (${upstream_model})`
  const unsaved = [
    bindingEditor.dirty && activeRow && t("vendors.unsavedEdits", labelOf(activeRow.routes[0])),
    selected.length > 0 && t("vendors.unsavedSelection"),
  ].filter(Boolean).join(" ") || undefined
  const catalogSection = React.useRef<HTMLElement>(null)
  const toCatalog = React.useRef(!!candidate)
  React.useEffect(() => {
    if (!toCatalog.current) return
    toCatalog.current = false
    catalogSection.current?.focus()
  }, [tab])

  async function pause(undo = false) {
    if (busy) return
    setBusy("pause")
    setConfirm(false)
    try {
      const result = await setPaused(account, undo ? paused?.prior : undefined)
      saved(result.updated)
      setPause(result)
      setSelected([])
      changed()
      // The prices and revisions of the routes are in the other read.
      refresh()
    } catch (e) { setError(e) } finally { setBusy(undefined) }
  }

  async function update() {
    if (busy) return
    setBusy("sync")
    setDirectoryError(undefined)
    try {
      const response = await sync(account)
      setSnapshot(response.sync_state)
      setSelected([])
      setTruncated(response.diff.truncated)
      changed()
    } catch (e) { setDirectoryError(e) } finally { setBusy(undefined) }
  }

  const groupName = (name: string) => groupNames?.get(name) || groupLabel(name, t("overview.flow.admin_group"))
  const scopes = [...new Set([...defaults, ...directory.groups.filter(g => !g.admin && g.name !== "selfhost").map(g => g.name)])]
  const groupOptions: GroupTagOption[] = scopes.map(name => ({ id: name, label: groupName(name) }))
  const groups = chosenGroups?.filter(g => scopes.includes(g)) ?? defaults

  function pick(next: string[]) {
    // A new selection starts a new round; earlier results stay under the saved models.
    setTested(undefined)
    if (error instanceof AlreadyAdded || (error instanceof AccountSaveError && error.rejected && !review)) setError(undefined)
    if (!selected.length && next.length) { setSelectionBase(account); setOwnWrites(undefined) }
    setSelected(next)
  }

  async function run(route?: Route[]) {
    if (read.error || busy || error || (!route && !selected.length)) return
    const write = begin(() => {
      changed()
      setBusy(undefined)
      setError(new AccountSaveError(0, ""))
    })
    if (!write) return
    setBusy("publish")
    setError(undefined)
    try {
      const response = route ? await retryRoute(account, route, write.current) : await publish(publisher, selected, prices, write.current, draftBaseModels, chosenGroups && groups)
      if (!write.current()) return
      if (!route) {
        saved(response.connection)
        changed()
        refresh()
        setTested({ account: response.connection, rows: response.results, desired: groups })
        setSelected([])
        setBaseModels(prev => {
          if (!prev.size) return prev
          const next = new Map(prev)
          for (const id of selected) next.delete(id)
          return next.size === prev.size ? prev : next
        })
        return
      }
      complete([{ name: response.connection.name, account: response.activationError ? undefined : response.connection,
        error: response.activationError, results: response.results }])
    } catch (e) {
      if (!write.current()) return
      if (!route && e instanceof AccountSaveError && e.messageKey === "portal.conflict") refresh()
      // The request may already have staged rows. Reload before submitting any other tests.
      changed()
      setError(e)
    } finally {
      write.finish()
      setBusy(undefined)
    }
  }

  const failure = error instanceof AlreadyAdded ? <p role="alert" className="text-destructive">{t("vendors.alreadyAdded")}</p> :
    error instanceof AccountSaveError ? <SaveFailure error={error} /> :
    !!error && <PortalErrorView error={error} retry={refresh} />
  const footer = fullPage ? "sticky bottom-0 z-10 space-y-2 border-t bg-background py-3" : "space-y-2 border-t p-4"
  const controls = <>
    {active > 0 && <Dialog open={confirm} onOpenChange={setConfirm}>
      <DialogTrigger asChild><Button variant="ghost" disabled={blocked}>{t("vendors.pause")}</Button></DialogTrigger>
      <DialogContent showCloseButton={false}>
        <DialogHeader>
          <DialogTitle>{t("vendors.pause")}</DialogTitle>
          <DialogDescription>{t("vendors.pauseHint", active)}</DialogDescription>
        </DialogHeader>
        <DialogFooter>
          <Button variant="outline" onClick={() => setConfirm(false)}>{t("vendors.cancel")}</Button>
          <Button variant="destructive" disabled={blocked} onClick={() => pause()}>{t("vendors.confirm")}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>}
    <Button variant="outline" data-testid="vendor-edit" disabled={blocked} onClick={edit}>
      <PencilIcon />{t("vendors.edit")}
    </Button>
  </>
  const content = <>
    <div className={fullPage ? "min-w-0 wrap-anywhere" : "min-h-0 flex-1 overflow-y-auto px-4 py-4 wrap-anywhere md:px-6"}>
      <div className="space-y-4">
        {read.error && <PortalErrorView error={read.error} retry={read.retry} />}
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="space-y-1 text-muted-foreground">
            {fullPage && <p>{account.base_url}</p>}
            <p className="text-xs">
              <Credential account={account} /> · {directory.proxy_labels?.[proxy] ??
                (proxy === "system" ? t("vendors.system") : proxy === "direct" ? t("vendors.direct") : proxy)}
            </p>
          </div>
          {!fullPage && <div className="flex flex-wrap gap-2">{controls}</div>}
        </div>

        {account.subscription && <SubscriptionDecision key={[account.id, account.revision, account.subscription.revision].join("/")}
          account={account} decision={account.subscription} refresh={refresh} blocked={blocked} />}

        {hasCredErr && (
          <div role="alert" className="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-destructive/40 bg-destructive/10 p-3 text-xs text-destructive">
            <p className="min-w-0 flex-1 font-medium">{t("vendors.credentialErrorBanner")}</p>
            <Button variant="destructive" disabled={!!busy || !!read.error} onClick={edit}>{t("vendors.credentialErrorAction")}</Button>
          </div>
        )}

        <ModelMetrics account={account} directory={directory} stats={stats} />

        {paused && !confirm && <div role="status" className="flex flex-wrap items-center gap-2">
          {t(active ? "vendors.resumed" : "vendors.pausedAccount")}
          {!active && <Button variant="outline" disabled={blocked} onClick={() => pause(true)}>{t("vendors.undo")}</Button>}
        </div>}

        <PortalTabs
          label={account.name}
          active={tab}
          onChange={(next) => setTab(next === "catalog" ? "catalog" : "saved")}
          tabs={[
            { id: "saved", label: t("vendors.tabSaved"), count: rows.length },
            { id: "catalog", label: t("vendors.tabCatalog") },
          ]}
        />

        {/* 两张面板同时保留在 DOM，确保跨面板操作测试与列表搜索状态平滑。 */}
        <section className={tab === "saved" ? "space-y-3" : "hidden"}>
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex flex-wrap items-center gap-2">
              <Heading level={3}>{t("vendors.routes")}</Heading>
              <Badge variant="secondary" className="tabular-nums">{rows.filter(row => row.enabled !== "none").length} / {rows.length}</Badge>
            </div>
            <Button type="button" variant="outline" data-testid="vendor-add-models" onClick={() => { toCatalog.current = true; setTab("catalog") }}>
              {t("vendors.addModels")}
            </Button>
          </div>
          <p className="text-xs text-muted-foreground">
            {!account.deployments.length ? t("vendors.noSavedRoutes") : !contractOf(account) ? t("vendors.routeHint")
              : sentences(t, t("vendors.officialSavedHint"), unpricedRows > 0 && t("vendors.officialSavedUnpriced", unpricedRows), t("vendors.officialSavedLink"))}
          </p>
          {!(activeRow && rows.indexOf(activeRow) >= page * PAGE_SIZE && rows.indexOf(activeRow) < (page + 1) * PAGE_SIZE) && changes.feedback}
          {!account.official_pricing && <OfficialPrices account={account} directory={directory} disabled={blocked || confirm} done={applied => { if (applied) savedRoutes(); refresh() }} />}
          {rows.length > 0 && (
            <>
              <ul className="divide-y">{rows.map((row, i) => ({ row, here: Math.floor(i / PAGE_SIZE) === page }))
                // The open row stays on every page, out of sight, so that its draft is not lost.
                .filter(({ row, here }) => here || row === activeRow)
                .map(({ row: { routes }, here }) => {
                  const rowKey = rowEditorKey({ routes })
                  const isActive = bindingEditor.active?.key === rowKey
                  const isPending = bindingEditor.pendingSwitch?.key === rowKey
                  return <SavedRoute key={rowKey} refresh={refresh} account={account} routes={routes} directory={directory}
                    supplier={supplierByRoute.get(routes[0].id)} modelsDirectory={modelsDirectory} changes={changes}
                    card={snapshot?.upstream.find(m => m.id === routes[0].upstream_model)} credBlocked={hasCredErr}
                    disabled={blocked || confirm}
                    hidden={!here} label={labelOf(routes[0])}
                    editing={isActive}
                    focusEditorOnMount={isActive ? bindingEditor.active?.focusOnMount : undefined}
                    onRequestEdit={() => bindingEditor.requestOpen(rowKey, isActive ? "settings" : "price", { busy: blocked || confirm })}
                    onCloseEdit={bindingEditor.close}
                    onDirtyChange={isActive ? bindingEditor.setDirty : undefined}
                    pendingSwitchFrom={isPending && activeRow ? labelOf(activeRow.routes[0]) : undefined}
                    pendingAction={isPending ? bindingEditor.pendingSwitch?.mode : undefined}
                    hasPendingSwitch={!!bindingEditor.pendingSwitch}
                    onConfirmSwitch={bindingEditor.confirmSwitch}
                    onCancelSwitch={bindingEditor.cancelSwitch}
                    unsaved={unsaved}
                    retry={() => run(routes.filter(r => !r.enabled))} remove={() => remove(routes)} />
                })}</ul>
              <Pager page={page} total={rows.length} size={PAGE_SIZE} onPage={next => { bindingEditor.cancelSwitch(); setPage(next) }} />
            </>
          )}
        </section>

        <section ref={catalogSection} tabIndex={-1} aria-label={t("vendors.addModels")} className={tab === "catalog" ? "space-y-3 outline-none" : "hidden"}>
          <div className="flex flex-wrap items-center justify-between gap-2">
            <Heading level={3}>{t(account.deployments.length ? "vendors.publishMore" : "vendors.directory")}</Heading>
            {preset?.model_catalog !== false && <Button type="button" variant="outline" data-testid="vendor-sync" disabled={blocked} onClick={update}>
              <RefreshCwIcon className={busy === "sync" ? "animate-spin" : ""} />{t("vendors.sync")}
            </Button>}
          </div>
          <p className="text-xs text-muted-foreground">
            {Number.isFinite(stamp) ? t("vendors.synced", time.full(stamp)) :
              preset?.model_catalog !== false ? t("vendors.never") : t("vendors.local")}
          </p>
          {directoryError instanceof BlockedAddress && <p className="text-xs text-warning">{t("vendors.egress")}</p>}
          {!!directoryError && <PortalErrorView error={directoryError} retry={blocked ? undefined : update}
            message={directoryError instanceof RateLimited ? t("vendors.rateLimited") : undefined} />}
          {snapshot?.last_error && snapshot.upstream.length > 0 && <p role="status" className="text-warning">{t("vendors.syncError")}</p>}
          <fieldset disabled={!!busy || !!read.error || !!review} className="min-w-0">
            <CatalogPicker initialQuery={candidate ?? ""} billing={account} account={account} prices={prices} setPrices={setPrices} baseModels={draftBaseModels} savedBaseModels={savedBaseModels} setBaseModels={setBaseModels}
              configured={configured} onNames={setNames}
              preset={preset} base={account.base_url} snapshot={snapshot?.upstream}
              hideLocalNotice={preset?.model_catalog === false}
              truncated={truncated} selected={selected} change={pick} />
          </fieldset>
          <a href={"/models?connection=" + encodeURIComponent(account.id)} className="inline-flex items-center text-xs text-primary underline-offset-4 hover:underline max-md:min-h-11">{t("vendors.addRoute")}</a>
        </section>
      </div>
    </div>
    {tab === "catalog" ? <footer className={footer}>
      {review ? <>
        <PortalErrorView error={error} message={t("portal.draftConflict")} />
        <DraftReview ref={null} lock={review} held={read} refresh={refresh}
          keep={() => { setSelectionBase(account); setError(undefined) }}
          discard={() => { pick([]); setChosenGroups(undefined); setError(undefined) }}>
          <LatestAccount before={publisher} current={account} directory={directory} groupNames={groupNames} />
        </DraftReview>
      </> : failure}
      {tested ? <TestedModels tested={tested} names={names} directory={directory} done={() => setTested(undefined)}
        saved={value => { saved(value); changed(); refresh() }} /> : busy === "publish" ? <p role="status">{t("vendors.checking", selected.length)}</p> : <>
        <SelectionBar selected={selected} names={names} baseModels={selectionBaseModels} change={pick} disabled={!!busy || !!read.error || !!review}>
          <div className="flex w-full min-w-0 items-center gap-2 sm:w-96">
            <span aria-hidden className="shrink-0 text-xs text-muted-foreground">{t("vendors.scope")}</span>
            <GroupTagPicker
              options={groupOptions}
              value={groups}
              onChange={setChosenGroups}
              disabled={!!busy || !!read.error || !!review}
              ariaLabel={t("vendors.scope")}
              placeholder={t("vendors.groupPlaceholder")}
              addLabel={t("vendors.groupAdd")}
              searchPlaceholder={t("vendors.groupSearch")}
              emptyText={t("vendors.groupNoMatch")}
              selectAllLabel={t("vendors.allGroupsShort")}
              clearAllLabel={t("vendors.adminsOnlyShort")}
              removeLabel={label => t("vendors.removeGroup", label)}
              testId="vendor-scope"
            />
          </div>
          <Button disabled={!selected.length || blocked || confirm || !!paused?.prior.length} onClick={() => run()}>{t("vendors.publish")}</Button>
        </SelectionBar>
        {selected.length > 0 && <p className="text-xs text-muted-foreground">{t("vendors.risk")}</p>}
      </>}
    </footer> : !!error && <footer className={footer}>{failure}</footer>}
  </>
  if (!fullPage) {
    return content
  }
  return <PortalPage testId="vendors-page" title={account.name} back={back} refresh={refreshAction} actions={controls}
    status={<span className="flex flex-wrap items-center gap-x-3"><AccountDot account={account} directory={directory} />
      {health?.state !== "disabled" && <ProviderFailures period={directory.health_verdict} health={health} />}</span>}>
    {content}
  </PortalPage>
}
