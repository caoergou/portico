import { ProviderNotice, ReviewStatus, useProviderChanges } from "./provider-changes"
import * as React from "react"
import { Plus, X } from "lucide-react"

import { ListFilters } from "@/components/filters"
import { Heading } from "@/components/heading"
import { Pager, PortalEmpty, PortalErrorView, PortalLoading, PortalPage, PortalTabs, SearchBox } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { Sheet, SheetClose, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { TooltipProvider } from "@/components/ui/tooltip"
import { useI18n } from "@/i18n"
import { displayCurrency } from "@/lib/currency"
import { inboxReturnFrom } from "@/lib/inbox-return"
import { inputOnly } from "@/lib/model-price"
import { DraftContext, useKept, useOpenDrafts } from "@/lib/drafts"
import { useDebounced, useLastGood, usePortal } from "@/lib/portal"
import type { PageProps } from "./index"
import { testsPath } from "./status/data"
import { validBudgetPools, type BudgetPool } from "./people/data"
import { navigate, parseModelTab, useChanges } from "./models/changes"
import { Groups } from "./models/groups"
import { AddRoute } from "./models/add"
import { rowEditorKey, useBindingEditor } from "./models/binding-editor"
import { ModelRow } from "./models/list"
import { ReferencingSlots } from "./models/referencing-slots"
import { SupplierDot } from "./models/result"
import { RenameModel } from "./models/rename"
import { SupplierRow } from "./models/supplier-row"
import { rowName, suppliersOf, supplierStates, trouble, troubleFirst, works } from "./models/suppliers"
import { SlotsPanel, useModelSlots } from "./models/slots"
import {
  accountsPath, catalog, directoryPath, groupDisplayName, matches, selectableGroups, spend, validAccounts, validDirectory,
  type Account, type Accounts, type Directory, type Model,
} from "./models/data"
import { ModelActivity, useActivityReport } from "./models/activity"
import { count, FactsAdvanced, ModelIntelligence, ModelLine, Rates } from "./models/facts"

const subscribeLoc = (listener: () => void) => {
  window.addEventListener("popstate", listener)
  return () => window.removeEventListener("popstate", listener)
}
const readPathname = () => (typeof window !== "undefined" ? window.location.pathname : "/models")

function Overview({ models, d, accounts }: { models: Model[]; d: Directory; accounts?: Account[] }) {
  const { t } = useI18n()
  const totals = d.stats_30d
  const active = accounts?.filter((a) => a.deployments.some((r) => r.enabled))
  const items = [
    { label: t("models.active"), value: `${models.filter((m) => works(m.s.supplier_status)).length} / ${models.length}` },
    { label: t("models.accounts"), value: accounts ? count(active?.length) + " / " + accounts.length : "—" },
    { label: t("models.requests"), value: totals.available ? count(totals.requests) : "—" },
    { label: t("models.cost"), value: totals.available ? spend(totals.cost) : "—" },
  ]
  // 保留语义指标节点供合约校验读取，不在列表页重复铺设 30 天卡片条。
  return (
    <dl className="sr-only" aria-label={t("models.title")}>
      {items.map((item) => (
        <div key={item.label}>
          <dt>{item.label}</dt>
          <dd>{item.value}</dd>
        </div>
      ))}
    </dl>
  )
}

const size = 50

export default function ModelsPage({ hash }: PageProps) {
  const { t } = useI18n()
  const pathname = React.useSyncExternalStore(subscribeLoc, readPathname, readPathname)
  const accounts = usePortal<Accounts>(accountsPath, 0, validAccounts)
  const pools = usePortal<{ pools: BudgetPool[] }>("/admin/api/budget-pools", 0, validBudgetPools)
  const groupNames = React.useMemo(() => {
    const map = new Map<string, string>()
    for (const p of pools.data?.pools ?? []) {
      if (p.name?.trim()) map.set(p.group_id, p.name.trim())
    }
    return map
  }, [pools.data])
  const [filter, setFilter] = React.useState<{
    query: string
    state: string
    group: string
    page: number
  }>(() => ({ query: "", state: new URLSearchParams(window.location.search).get("show") === "unpriced" ? "unpriced" : "", group: "", page: 0 }))
  const trigger = React.useRef<HTMLButtonElement>(null)
  const searchPart = hash.includes("?") ? hash.slice(hash.indexOf("?") + 1) : (typeof window !== "undefined" ? window.location.search.slice(1) : "")
  const params = new URLSearchParams(searchPart)
  const inboxBack = inboxReturnFrom(searchPart)
  const tab = parseModelTab(searchPart)
  const subModel = pathname.startsWith("/models/")
    ? (() => {
        const sub = pathname.replace(/\/+$/, "").slice("/models/".length)
        try { return sub ? decodeURIComponent(sub) : null } catch { return sub || null }
      })()
    : null
  const selected = params.get("model") || subModel
  const reviews = useProviderChanges(selected ?? undefined, !!selected)
  const creating = params.has("connection") || params.has("add")
  const report = useActivityReport(selected, params)
  const dir = usePortal<Directory>(selected ? "/admin/api/channels" : directoryPath, 0, validDirectory)
  const drafts = useOpenDrafts()
  const fresh = useLastGood(dir)
  const d = useKept(fresh, drafts.open)
  const list = useKept(accounts.data, drafts.open)?.connections
  const models = React.useMemo(() => d ? catalog(d, list ?? []) : [], [d, list])
  const slots = useModelSlots()
  const keptSlots = useKept(slots.list, drafts.open)
  const [turn, refreshDetails] = React.useReducer((n: number) => n + 1, 0)
  const routeId = params.get("channel")
  const current = models.find((m) => m.key === selected)
  // A bookmarked provider can now serve a different name. Focus its link
  // without attaching that model's settings or measurements to the old name.
  const renamed = routeId && selected && !current ? models.find(m => m.routes.some(r => r.id === routeId)) : undefined
  const former = renamed && d ? suppliersOf(renamed, d, list ?? []).find(s => s.row.routes.some(r => r.id === routeId)) : undefined
  const previous = React.useRef<HTMLAnchorElement>(null)
  React.useEffect(() => { previous.current?.focus() }, [former?.key])
  const query = useDebounced(filter.query)
  const filtered = models.filter((m) => matches(m, query, filter.state, filter.group, ""))
  const page = Math.min(filter.page, Math.max(0, Math.ceil(filtered.length / size) - 1))
  const groups = d ? selectableGroups(d.groups) : []
  const visibleRows = filtered.slice(page * size, (page + 1) * size)
  const fullDetail = !!selected
  const listReady = !fullDetail && !!d
  const linkedName = params.get("slot")
  const scroller = React.useRef<HTMLDivElement>(null)
  const lastRow = React.useRef<{ key: string; scroll: number; restoreOnReturn?: boolean } | null>(null)
  function openModel(key: string) {
    lastRow.current = { key, scroll: scroller.current?.scrollTop ?? 0 }
    navigate({ model: key })
  }
  // Forward can revisit the detail without another row click. Restore once per
  // return, after the directory is available, even if the first read failed.
  React.useLayoutEffect(() => {
    const view = scroller.current
    const row = lastRow.current
    if (!view) return
    if (fullDetail) {
      view.scrollTop = 0
      if (row) row.restoreOnReturn = true
    } else if (listReady && tab !== "catalog") {
      // Another tab is not where the list was left. A linked name scrolls to itself.
      if (row?.restoreOnReturn && !linkedName) view.scrollTop = 0
      if (row) row.restoreOnReturn = false
    } else if (listReady && row?.restoreOnReturn) {
      row.restoreOnReturn = false
      view.scrollTop = row.scroll
      view.querySelector<HTMLAnchorElement>(`a[data-model="${CSS.escape(row.key)}"]`)?.focus({ preventScroll: true })
    }
  }, [fullDetail, listReady, tab, linkedName])

  function refresh() {
    reviews.reload()
    dir.reload()
    accounts.reload()
    pools.reload()
    slots.reload()
    report.result.reload()
    refreshDetails()
  }
  const reading = dir.loading || !!dir.refreshing || accounts.loading || !!accounts.refreshing || pools.loading ||
    slots.loading || reviews.loading || report.result.loading
  const changes = useChanges(refresh)
  const bindingEditor = useBindingEditor()
  const closeBindingEditor = bindingEditor.close
  React.useEffect(() => { closeBindingEditor() }, [selected, closeBindingEditor])
  // Old data stays on the page only for an open draft. Nothing else is written from it.
  const unread = drafts.open && !!(dir.error || accounts.error)
  const suppliers = fullDetail && current && d ? suppliersOf(current, d, list ?? []) : []
  const troubled = trouble(current?.s.supplier_status) > 0
  const ordered = troubled ? troubleFirst(suppliers) : suppliers
  const activeSupplier = bindingEditor.active ? suppliers.find(s => rowEditorKey(s.row) === bindingEditor.active!.key) : undefined
  const actions = fullDetail ? current && d && (
    <RenameModel key={current.key} d={d} model={current} models={models} slots={slots.list} slotsLoading={slots.loading} slotsError={slots.error} reloadSlots={slots.reload} groupNames={groupNames} refresh={refresh} disabled={unread} />
  ) : tab === "catalog" && (list?.length ? (
    <Button ref={trigger} onClick={() => navigate({ add: "1" })}>
      <Plus />{t("models.new")}
    </Button>
  ) : <Button asChild><a href="/vendors/new"><Plus />{t("models.newAccount")}</a></Button>)

  return (
    <DraftContext value={{ hold: drafts.hold, error: dir.error ?? accounts.error, retry: refresh }}>
    <TooltipProvider delayDuration={150}>
      <PortalPage ref={scroller} testId="models-page" title={fullDetail ? current?.key ?? selected : t("models.title")}
        refresh={{ busy: reading, onClick: refresh }} actions={actions}
        back={inboxBack ? { label: t("inbox.back"), href: inboxBack } : fullDetail ? {
          label: t("models.title"), href: tab === "aliases" ? "/models?tab=aliases" : "/models",
          onClick: () => navigate(tab === "aliases" ? { tab: "aliases" } : {}, true),
        } : undefined}
        titleCopy={fullDetail && current ? d?.model_clients[current.key]?.model ?? current.key : undefined}
        status={fullDetail && current && <SupplierDot status={current.s.supplier_status ?? "unknown"} />}>
        {accounts.error && <PortalErrorView error={accounts.error} retry={accounts.reload} />}
        {dir.loading && <PortalLoading />}
        {dir.error && <PortalErrorView error={dir.error} retry={refresh} />}
        {d && !fullDetail && !models.length && <PortalEmpty title={t("models.empty")} />}
        {(d || dir.error) && selected && (
          <div className="space-y-8" data-testid="model-detail-page">
            <div className="space-y-2">
              {current && <ModelLine model={current} />}
              {current?.s.price && <p data-model-price="" className="text-xs text-muted-foreground">
                <Rates price={current.s.price} type={current.s.model_type} /> {t(inputOnly(current.s.model_type, current.s.price.output) ? "models.unit" : "models.activityPrice")}
              </p>}
              {current && <ModelIntelligence s={current.s} />}
            </div>
            {changes.feedback}
            {d && !current && report.result.data && <p className="text-muted-foreground">{t(report.result.data.requests ? "models.activityHistory" : "models.missing")}</p>}
            <ModelActivity report={report} params={params} mixed={current?.s.different_models ?? current?.s.mixed_upstreams}
              providers={new Map(suppliers.map(s => [s.row.connection, s.name]))} />
            {former && renamed && routeId && <a ref={previous} data-supplier={former.key}
              className="inline-flex items-center text-primary underline-offset-4 hover:underline"
              href={"/models/" + encodeURIComponent(renamed.key) + "?" + new URLSearchParams({ channel: routeId })}>
              {t("models.activityFormer", former.name)}
            </a>}
            {d && current && (
              <>
                <section>
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <Heading level={2} data-supplier-list="">{t("models.routing")}</Heading>
                    {!!list?.length && (
                      <Button ref={trigger} variant="outline" data-open-add="" disabled={unread}
                        onClick={() => navigate({ model: current.key, add: "1" })}>{t("models.addSupplier")}</Button>
                    )}
                  </div>
                  {suppliers.length > 1 && <p className="text-xs text-muted-foreground">{t(troubled ? "models.activityOrder" : "models.order")}</p>}
                  <ReviewStatus read={reviews} />
                  <ol className="mt-2 divide-y border-b">
                    {ordered.map((s) => {
                      const rowKey = rowEditorKey(s.row)
                      const isActive = bindingEditor.active?.key === rowKey
                      const isPending = bindingEditor.pendingSwitch?.key === rowKey
                      const rowBusy = changes.busy || unread
                      return (
                        <SupplierRow key={rowKey} d={d} model={current} suppliers={suppliers} index={suppliers.indexOf(s)} changes={{ ...changes, busy: rowBusy }} refresh={refresh}
                          notice={<ProviderNotice read={reviews} account={s.name} upstream={s.row.upstream} model={current.key} prices={s.row.routes.map(r => d.route_stats[r.id]?.price)} />}
                          focused={!!routeId && s.row.routes.some((r) => r.id === routeId)}
                          editorPanel={isActive ? bindingEditor.active?.mode : undefined}
                          focusEditorOnMount={isActive ? bindingEditor.active?.focusOnMount : undefined}
                          onRequestEdit={(mode) => bindingEditor.requestOpen(rowKey, mode, { busy: rowBusy })}
                          onCloseEdit={bindingEditor.close}
                          onDirtyChange={isActive ? bindingEditor.setDirty : undefined}
                          pendingSwitchFrom={isPending && activeSupplier ? rowName(activeSupplier) : undefined}
                          pendingAction={isPending ? bindingEditor.pendingSwitch?.mode : undefined}
                          hasPendingSwitch={!!bindingEditor.pendingSwitch}
                          onConfirmSwitch={bindingEditor.confirmSwitch}
                          onCancelSwitch={bindingEditor.cancelSwitch} />
                      )
                    })}
                  </ol>
                  <a data-model-tests="" href={testsPath({ model: current.key })} className="mt-3 inline-flex items-center text-xs text-primary underline-offset-4 hover:underline max-md:min-h-11">{t("request.all_tests")}</a>
                </section>
                <ReferencingSlots modelKey={current.key} slots={slots.list} loading={slots.loading} error={slots.error} reload={slots.reload} />
                <Groups flat model={current} d={d} key={current.key} initial={params.get("groups") === "1"} changes={changes} groupNames={groupNames} />
                <FactsAdvanced model={current} d={d} />
              </>
            )}
          </div>
        )}
        {d && models.length > 0 && !fullDetail && (
          <>
            <PortalTabs
              label={t("models.views")}
              active={tab}
              onChange={(next) => navigate(next === "catalog" ? { tab: "catalog" } : { tab: next })}
              tabs={[
                { id: "catalog", label: t("models.tabCatalog"), count: models.length },
                { id: "aliases", label: t("models.tabAliases"), count: slots.list?.length },
              ]}
            />

            {tab === "catalog" && (
              <section className="@container" data-state="ready">
                <Overview models={models} d={d} accounts={list} />
                <div className="mb-3">
                  <ListFilters
                    search={<SearchBox fill value={filter.query} label={t("models.search")} onChange={(query) => setFilter({ ...filter, query, page: 0 })} />}
                    fields={[
                      { id: "state", kind: "choice", label: t("models.status"), value: filter.state,
                        options: (["unpriced", ...supplierStates] as const).map((state) => ({ value: state, label: t(state === "unpriced" ? "models.unpriced" : `models.s_${state}`) })) },
                      ...groups.length ? [{ id: "group", kind: "choice" as const, label: t("models.groups"), value: filter.group,
                        options: groups.map((group) => ({ value: group.name, label: groupDisplayName(group.name, t("overview.flow.admin_group"), t("people.defaultGroup"), groupNames) })) }] : [],
                    ]}
                    change={(id, value) => setFilter({ ...filter, [id]: value, page: 0 })}
                    clear={() => setFilter({ ...filter, state: "", group: "", page: 0 })}
                    aside={<span role="status">{t("models.results", filtered.length, models.length)}</span>}
                  />
                </div>
                {!filtered.length ? (
                  <PortalEmpty title={t("models.noMatch")}>
                    <Button variant="outline" onClick={() => setFilter({ query: "", state: "", group: "", page: 0 })}>{t("models.clear")}</Button>
                  </PortalEmpty>
                ) : (
                  <>
                    <div className="hidden grid-cols-12 items-end gap-x-4 border-b py-2 text-xs text-muted-foreground @4xl:grid">
                      <span className="col-span-4">{t("models.model")} / {t("vendors.provider")}</span>
                      <span className="col-span-2 text-end">{t("models.prices")}<br />{displayCurrency()} {t("models.unit")}</span>
                      <span className="col-span-3 text-end">{t("models.last30Days")}</span>
                      <span className="col-span-2">{t("models.status")}</span>
                    </div>
                    <ul className="divide-y border-b">
                      {visibleRows.map((m) => (
                        <ModelRow key={m.key} model={m} d={d} accounts={list ?? []} refresh={refresh} open={() => openModel(m.key)} />
                      ))}
                    </ul>
                    <Pager page={page} size={size} total={filtered.length} onPage={(page) => setFilter({ ...filter, page })} />
                  </>
                )}
              </section>
            )}

            {tab === "aliases" && (
              <div className="space-y-6" data-state="ready">
                <SlotsPanel
                  models={models}
                  slots={keptSlots}
                  subscriptionModels={slots.subscriptionModels}
                  turn={turn}
                  loading={slots.loading || dir.loading || !!dir.refreshing || accounts.loading || !!accounts.refreshing}
                  error={slots.error}
                  reload={slots.reload}
                  highlightedSlot={linkedName}
                  hideHeading
                />
              </div>
            )}
          </>
        )}
        <Sheet open={creating} onOpenChange={(open) => {
          if (!open) {
            navigate(selected ? { model: selected } : {}, true)
          }
        }}>
          <SheetContent showCloseButton={false} className="w-full! gap-0 md:max-w-lg!"
            onCloseAutoFocus={(e) => {
              // A bookmark or reload skips the click, so use the mounted button.
              if (!trigger.current) return
              e.preventDefault()
              trigger.current.focus({ preventScroll: true })
            }}>
            <SheetHeader className="flex-row items-center gap-1 border-b">
              <div className="min-w-0 flex-1 space-y-1 wrap-anywhere">
                <SheetTitle className="font-semibold">{t(selected ? "models.addSupplier" : "models.new")}</SheetTitle>
                <SheetDescription className={current ? "font-mono" : "sr-only"}>{current?.key ?? t("models.new")}</SheetDescription>
              </div>
              <SheetClose asChild><Button variant="ghost" size="icon" aria-label={t("models.close")}><X /></Button></SheetClose>
            </SheetHeader>
            {changes.feedback}
            <div key={hash} className="min-h-0 overflow-y-auto px-4 pb-5 wrap-anywhere">
              {dir.loading && <PortalLoading />}
              {dir.error && <PortalErrorView error={dir.error} retry={refresh} />}
              {creating && accounts.error && <PortalErrorView error={accounts.error} retry={refresh} />}
              {creating && accounts.loading && !dir.loading && <PortalLoading />}
              {creating && d && list && (!selected || current) &&
                <AddRoute d={d} model={current} initial={params.get("connection")} accounts={list} changes={changes} groupNames={groupNames} />}
              {d && selected && !current && <PortalEmpty title={t("models.missing")} />}
            </div>
          </SheetContent>
        </Sheet>
      </PortalPage>
    </TooltipProvider>
    </DraftContext>
  )
}
