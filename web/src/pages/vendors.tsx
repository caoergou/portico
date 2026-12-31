import * as React from "react"
import { KeyRoundIcon, PlusIcon, TicketIcon } from "lucide-react"

import { PortalEmpty, PortalErrorView, PortalLoading, PortalPage, type PageBackLink } from "@/components/portal"
import type { Refresh } from "@/components/refresh-button"
import { Button } from "@/components/ui/button"
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { useI18n } from "@/i18n"
import { inboxReturnFrom } from "@/lib/inbox-return"
import { DraftContext, useKept, useOpenDrafts } from "@/lib/drafts"
import { usePortal } from "@/lib/portal"
import { PENDING_CHANGED } from "./overview/overview-data"
import { validBudgetPools, type BudgetPool } from "./people/data"
import { withoutDistribution } from "./vendors/approval-status"
import { addSubscriptionPath } from "./vendors/subscription-onboarding"
import { SubscriptionStart } from "./vendors/subscription-start"
import { Subscriptions } from "./vendors/subscriptions"
import { useReports } from "./vendors/subscription-providers"
import { AccountPools, usePoolFilter } from "./vendors/account-pools"
import { validAccount, validDirectory } from "./vendors/actions"
import { dismissIconPicker } from "./vendors/artwork"
import { ACCOUNTS, type Account, type Directory } from "./vendors/contract"
import { AccountDetail } from "./vendors/detail"
import { AccountEditor } from "./vendors/editor"
import type { History, Attempts } from "./vendors/history-data"
import { AccountList, validHistory } from "./vendors/list"
import { ResultRefresh, Results, useInviteAvailable, type Report } from "./vendors/results"

const directoryPath = "/admin/api/channels"
type Accounts = { connections: Account[] }
const validAccounts = (data: Accounts) => Array.isArray(data.connections) && data.connections.every(validAccount)
const subscribe = (listener: () => void) => {
  window.addEventListener("popstate", listener)
  return () => window.removeEventListener("popstate", listener)
}
const locationSnapshot = () => window.location.pathname + window.location.search

function parseVendorRoute(loc: string) {
  const [pathname, rawSearch = ""] = loc.split("?")
  const query = new URLSearchParams(rawSearch)
  const clean = pathname.replace(/\/+$/, "")
  if (clean === "/vendors/new" || clean === addSubscriptionPath || query.has("add")) return { id: "", edit: false }
  if (clean.startsWith("/vendors/")) {
    const sub = clean.slice("/vendors/".length)
    try {
      return { id: decodeURIComponent(sub), edit: query.get("edit") === "1" }
    } catch {
      return { id: sub, edit: query.get("edit") === "1" }
    }
  }
  return { id: query.get("connection"), edit: query.get("edit") === "1" }
}

function vendorPath(account: string | null, edit = false) {
  const url = new URL(window.location.href)
  const cleanPath = url.pathname.replace(/\/+$/, "")
  withoutDistribution(url.searchParams)
  url.searchParams.delete("connection")
  url.searchParams.delete("add")
  url.searchParams.delete("edit")
  if (account === null) {
    url.pathname = "/vendors"
  } else if (account === "") {
    url.pathname = "/vendors/new"
  } else if (edit) {
    // 轻量编辑/凭证轮换保持当前底页，仅打开 512px 侧边抽屉。
    if (!cleanPath.startsWith("/vendors/")) {
      url.pathname = "/vendors"
      url.searchParams.set("connection", account)
    } else {
      url.pathname = "/vendors/" + encodeURIComponent(account)
    }
    url.searchParams.set("edit", "1")
  } else {
    url.pathname = "/vendors/" + encodeURIComponent(account)
  }
  return url.pathname + url.search
}

function navigate(account: string | null, replace = false, edit = false) {
  window.history[replace ? "replaceState" : "pushState"](null, "", vendorPath(account, edit))
  window.dispatchEvent(new PopStateEvent("popstate"))
}

export default function VendorsPage() {
  const { t } = useI18n()
  const loc = React.useSyncExternalStore(subscribe, locationSnapshot, locationSnapshot)
  const startSubscription = loc.split("?")[0].replace(/\/+$/, "") === addSubscriptionPath
  const { id, edit: initialEdit } = parseVendorRoute(loc)
  const accounts = usePortal<Accounts>(ACCOUNTS, 0, validAccounts)
  const catalog = usePortal<Directory>(directoryPath, 0, validDirectory)
  const drafts = useOpenDrafts()
  const { connections: list } = useKept(accounts.data, drafts.open) ?? {}
  const directory = useKept(catalog.data, drafts.open)
  const pools = usePortal<{ pools: BudgetPool[] }>(list && directory && id !== null && !startSubscription ? "/admin/api/budget-pools" : null, 0, validBudgetPools)
  const groupNames = React.useMemo(() => {
    const map = new Map<string, string>()
    for (const pool of pools.data?.pools ?? []) {
      if (pool.name?.trim()) map.set(pool.group_id, pool.name.trim())
    }
    return map
  }, [pools.data])
  const history = usePortal<History>(list?.length ? "/admin/api/stats/upstreams" : null, 0, validHistory)
  const account = list?.find(a => a.id === id)
  const kept = useKept(account, drafts.open && !!initialEdit)
  const editing = account ?? (kept?.id === id ? kept : undefined)
  const launcher = React.useRef<HTMLElement | null>(null)
  const dirty = React.useRef(false)
  const [edited, setEdited] = React.useState<Account>()
  // Report readers and fixed name reviews also need fresh evidence when the page is refreshed.
  const [turn, setTurn] = React.useState(0)
  const [reportsBusy, setReportsBusy] = React.useState(false)
  const open = (value: string, edit = false) => {
    launcher.current = document.activeElement as HTMLElement
    navigate(value, false, edit)
  }
  const params = new URLSearchParams(loc.split("?")[1])
  const listParams = new URLSearchParams()
  for (const key of ["q", "state", "inPool"]) {
    const value = params.get(key)
    if (value) listParams.set(key, value)
  }
  const subscriptions = params.has("subscriptions") || params.get("pool") === "usage"
  const usage = params.get("subscriptions") === "usage" || params.get("pool") === "usage"
  const showList = !subscriptions && id === null
  const group = usePoolFilter(showList ? params.get("inPool") : null)
  const reports = useReports(showList && !!list?.some(a => a.subscription))
  function reload() {
    accounts.reload()
    catalog.reload()
    history.reload()
    group.reload()
    reports.reload()
  }
  function changed() {
    dirty.current = true
  }
  function close() {
    const cleanPath = window.location.pathname.replace(/\/+$/, "")
    // 若在详情页打开了轻量编辑抽屉，关闭抽屉返回详情全页；否则返回列表页。
    if (initialEdit && id && cleanPath.startsWith("/vendors/")) {
      navigate(id, true, false)
    } else {
      navigate(null, true)
    }
    if (dirty.current) {
      reload()
      window.dispatchEvent(new Event(PENDING_CHANGED))
    }
    dirty.current = false
  }
  const cleanPath = loc.split("?")[0].replace(/\/+$/, "")
  const onSubDetail = cleanPath.startsWith("/vendors/") && cleanPath !== "/vendors/new"
  const fullPage = id !== null && (!initialEdit || onSubDetail)
  const error = accounts.error || catalog.error
  const add = <Button data-testid="vendor-add" disabled={!list || !directory} onClick={() => open("")}>
    <PlusIcon />{t("vendors.add")}
  </Button>

  const poolAction = list && directory && id === null && <>
    <Button asChild variant="outline"><a href="/vendors?subscriptions=access">{t("vendors.subHome")}</a></Button>
    <AccountPools accounts={list} directory={directory} refresh={reload} onMembershipChange={group.pool ? group.reload : undefined} />
  </>
  const inboxBack = inboxReturnFrom(loc.split("?")[1] ?? "")
  const back = inboxBack ? { label: t("inbox.back"), href: inboxBack } : fullPage ? { label: t(subscriptions ? "vendors.subHome" : "vendors.back"), href: vendorPath(null), onClick: close } : undefined
  const refreshAction = {
    busy: accounts.loading || !!accounts.refreshing || catalog.loading || !!catalog.refreshing ||
      history.loading || !!history.refreshing || group.busy || reports.loading || !!reports.refreshing || reportsBusy,
    onClick: () => { reload(); setTurn(turn + 1) },
  }
  if (startSubscription) {
    const destination = "/vendors?subscriptions=access"
    return <DraftContext value={{ hold: drafts.hold, error, retry: reload }}>
      <PortalPage title={t("vendors.add")} testId="vendors-page" back={{ label: t("vendors.subHome"), href: destination }} refresh={refreshAction}>
        {list && directory && (!error || drafts.open) ?
          <SubscriptionStart accounts={list} navigation={locked => <AccessPages subscription locked={locked} />} directory={directory} cancel={() => window.location.replace(destination)} /> :
          error ? <PortalErrorView error={error} retry={reload} /> : <PortalLoading />}
      </PortalPage>
    </DraftContext>
  }
  if (subscriptions && id === null) return <PortalPage title={t("vendors.subHome")} testId="vendors-page"
    back={{ label: t("vendors.back"), href: listParams.size ? "/vendors?" + listParams : "/vendors" }} refresh={refreshAction}>
    {error ? <PortalErrorView error={error} retry={reload} /> : !list || !directory ? <PortalLoading /> :
      <Subscriptions accounts={list} usage={usage} refresh={reload} turn={turn} onReportsBusy={setReportsBusy} />}
  </PortalPage>
  return <DraftContext value={{ hold: drafts.hold, error, retry: reload }}>
    <ResultRefresh value={{ turn, locked: !!(error || accounts.loading || catalog.loading || accounts.refreshing || catalog.refreshing) }}>
    {fullPage && (!error || drafts.open) && list && directory && (!id || account) ? (
      <Workspace
        fullPage back={back} refreshAction={refreshAction} edited={edited}
        stats={history.data?.upstreams.find(row => row.upstream_id === id)}
        key={id}
        account={account}
        directory={directory}
        accounts={list}
        groupNames={groupNames}
        changed={changed}
        close={close}
        openEdit={() => id && open(id, true)}
        refresh={reload}
      />
    ) : (
      <PortalPage testId="vendors-page" back={back}
        title={fullPage ? account?.name ?? t(id ? "vendors.account" : "vendors.add") : t("nav.vendors")}
        refresh={refreshAction} actions={!fullPage && (!list ? !error : list.length > 0) && add}>
        {error ? <PortalErrorView error={error} retry={reload} /> : !list || !directory ? <PortalLoading /> :
          fullPage ? <PortalEmpty title={t("vendors.missing")}>
            <Button variant="outline" onClick={reload}>{t("vendors.refresh")}</Button>
          </PortalEmpty> :
          list.length ? <AccountList group={group} reports={reports} poolAction={poolAction} history={history} accounts={list} directory={directory} open={open} /> :
          <PortalEmpty title={t("vendors.empty")}>{poolAction}{add}</PortalEmpty>}
      </PortalPage>
    )}
    {id !== null && initialEdit && directory && list && <Sheet open onOpenChange={value => { if (!value) close() }}>
      <SheetContent className="w-full! gap-0 md:max-w-lg!" closeLabel={t("models.close")} onEscapeKeyDown={dismissIconPicker} onCloseAutoFocus={e => {
        if (launcher.current?.isConnected) { e.preventDefault(); launcher.current.focus() }
      }}>
        {id && !editing ? <>
          <SheetHeader><SheetTitle>{t("vendors.account")}</SheetTitle>
            <SheetDescription>{t("vendors.missing")}</SheetDescription></SheetHeader>
          <Button variant="outline" onClick={reload}>{t("vendors.refresh")}</Button>
        </> : <Workspace stats={history.data?.upstreams.find(row => row.upstream_id === id)} key={id + ":edit"} account={editing} missing={!account && !!editing} directory={directory} accounts={list} groupNames={groupNames}
          initialEdit={initialEdit} onEdit={setEdited} changed={changed} close={close} refresh={reload} />}
      </SheetContent>
    </Sheet>}
    </ResultRefresh>
  </DraftContext>
}

type Props = {
  back?: PageBackLink; refreshAction?: Refresh
  fullPage?: boolean; stats?: Attempts; directory: Directory; accounts: Account[]; account?: Account; groupNames?: Map<string, string>
  edited?: Account; onEdit?: (account: Account) => void
  missing?: boolean; initialEdit?: boolean; close: () => void; openEdit?: () => void; changed: () => void; refresh: () => void
}
function Workspace({ missing, edited, onEdit, fullPage, back, refreshAction, stats, directory, accounts, account: original, groupNames, initialEdit, close, openEdit, changed, refresh }: Props) {
  const { t } = useI18n()
  const [savedOverride, setSavedOverride] = React.useState<{ base?: Account; value: Account }>()
  const account = savedOverride && savedOverride.base === original ? savedOverride.value : original
  const [edit, setEdit] = React.useState(!account || !!initialEdit)
  const [reports, setReports] = React.useState<Report[]>()
  const invite = useInviteAvailable(directory, !!reports)
  function complete(items: Report[]) {
    changed()
    if (items[0]?.account) onEdit?.(items[0].account)
    setReports(items)
  }
  const title = reports ? t(account && edit ? (reports[0]?.account ? "vendors.saved" : "vendors.account") : "vendors.results") :
    !account ? t("vendors.add") : edit ? t("vendors.edit") : account.name
  const description = account?.base_url || t("vendors.choose")
  const content = reports ? <Results fullPage={fullPage} reports={reports} directory={directory} added={!original} done={close} invite={invite} /> :
    edit ? <AccountEditor missing={missing} fullPage={fullPage} account={account} accounts={accounts} directory={directory} groupNames={groupNames}
      completed={complete} changed={changed} close={close} cancel={account && !fullPage ? () => setEdit(false) : close} /> :
      account && <AccountDetail edited={edited} fullPage={fullPage} back={back} refreshAction={refreshAction} stats={stats} account={account} directory={directory}
        groupNames={groupNames} edit={() => (fullPage && openEdit ? openEdit() : setEdit(true))}
        refresh={refresh} complete={complete} changed={changed} saved={value => setSavedOverride({ base: original, value })} />
  if (fullPage) return !reports && !edit ? content :
    <PortalPage testId="vendors-page" title={title} back={back} refresh={refreshAction}>
      {!account && !reports && <AccessPages />}
      {content}
    </PortalPage>
  return <>
    <SheetHeader className="border-b pe-16 wrap-anywhere">
      <SheetTitle>{title}</SheetTitle>
      <SheetDescription className={account && !reports ? "" : "sr-only"}>
        {description}
      </SheetDescription>
    </SheetHeader>
    {content}
  </>
}

function AccessPages({ subscription = false, locked = false }: { subscription?: boolean; locked?: boolean }) {
  const { t } = useI18n()
  return <nav aria-label={t("vendors.accessWay")} className="mb-5 flex flex-wrap gap-2 border-b pb-3 max-md:gap-1">
    <Button asChild variant={subscription ? "ghost" : "secondary"} className="max-md:px-1">
      <a href={subscription && !locked ? "/vendors/new" : undefined} aria-disabled={locked || undefined} aria-current={subscription ? undefined : "page"}><KeyRoundIcon aria-hidden />{t("vendors.startAPI")}</a>
    </Button>
    <Button asChild variant={subscription ? "secondary" : "ghost"} className="max-md:px-1">
      <a href={subscription ? undefined : addSubscriptionPath} aria-current={subscription ? "page" : undefined}><TicketIcon aria-hidden />{t("vendors.startSubscription")}</a>
    </Button>
  </nav>
}
