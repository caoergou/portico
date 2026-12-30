import * as React from "react"

import { ownMark } from "@/components/brand-mark"
import { ListFilters } from "@/components/filters"
import { Pager, PortalEmpty, PortalErrorView, PortalLoading, SearchBox } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { useI18n } from "@/i18n"
import { useAddressValue } from "@/lib/list-query"
import { useDebounced, type usePortal } from "@/lib/portal"
import { opensRow, plainClick } from "@/lib/rows"
import { confirmedUSD, formatPercent, formatUSD } from "../overview/overview-data"
import { providerStates } from "../status/health"
import { ProviderDot, ProviderFailures, stateText } from "../status/verdict"
import { canPick } from "./account"
import { accountHealth } from "./account-state"
import { PAGE_SIZE, type Account, type Directory } from "./contract"
import { Credential } from "./detail"
import { matchesProviderIdOrName, providerDisplayName } from "./mainstream"

import { approvalStatus, subscriptionStates } from "./approval-status"
import type { usePoolFilter } from "./account-pools"
import { reportPage, type useReports } from "./subscription-providers"
import { UsageSummary } from "./subscription-usage"
import { ProviderSummary } from "./history"
import type { History } from "./history-data"

export const validHistory = (data: History) => Array.isArray(data.upstreams) && data.upstreams.every(row =>
  typeof row.upstream_id === "string" && [row.requests, row.succeeded, row.failed, row.pending_cost_rows].every(Number.isSafeInteger))

type Props = {
  group?: ReturnType<typeof usePoolFilter>; reports?: ReturnType<typeof useReports>
  poolAction: React.ReactNode; history: ReturnType<typeof usePortal<History>>
  accounts: Account[]; directory: Directory; open: (id: string, edit?: boolean) => void
}

function setFilter(name: string, value: string) {
  const url = new URL(window.location.href)
  if (value) url.searchParams.set(name, value)
  else url.searchParams.delete(name)
  window.history.replaceState(window.history.state, "", url)
}

export function AccountList({ accounts, directory, open, history, group, reports, poolAction }: Props) {
  const { t, locale } = useI18n()
  const params = new URLSearchParams(window.location.search)
  const poolID = params.get("inPool")
  const hasPlans = accounts.some(a => a.subscription)
  const linked = new Map<string, NonNullable<ReturnType<typeof useReports>["data"]>["reports"]>()
  for (const report of reports?.data?.reports ?? []) {
    for (const id of report.account_ids) {
      const rows = linked.get(id) ?? []
      rows.push(report)
      linked.set(id, rows)
    }
  }
  const [query, setQuery] = useAddressValue(params.get("q") ?? "")
  const state = params.get("state") ?? ""
  const [filter, setState] = useAddressValue(["active", "inactive", "plans", "review", ...providerStates].includes(state) ? state : "")
  const [position, setPosition] = React.useState({ query, filter, page: 0 })
  const setPage = (page: number) => setPosition({ query, filter, page })
  if (position.page && (position.query !== query || position.filter !== filter)) setPage(0)
  const term = useDebounced(query).trim().toLowerCase()
  const rows = React.useMemo(() => {
    const names = new Map(directory.presets.map(p => [p.id, p.name]))
    return accounts.map(account => {
      const routes = account.deployments
      const enabled = new Set(routes.filter(d => d.enabled).map(d => d.public_model)).size
      const total = new Set(routes.map(d => d.public_model)).size
      const rawProvider = names.get(account.provider || "") || account.provider || account.name
      const provider = providerDisplayName(account.provider || "", rawProvider, locale)
      const pending = account.sync_state?.upstream.filter(m => m.status === "new" && canPick(m)).length
      const health = accountHealth(account, directory)
      return { account, provider, health, pending, enabled, total }
    }).sort((a, b) => a.provider.localeCompare(b.provider, locale) || a.account.name.localeCompare(b.account.name, locale))
  }, [accounts, directory, locale])
  const members = new Set(group?.pool?.account_ids)
  const scoped = poolID ? rows.filter(row => members.has(row.account.id)) : rows
  const review = new Set(scoped.filter(({ account }) => account.subscription &&
    ["invalidated", "unknown", "restricted", "attention"].includes(approvalStatus(account.subscription))).map(r => r.account.id))
  const filtered = scoped.filter(({ account, provider, health, enabled }) => {
    if (filter === "plans" ? !account.subscription : filter === "review" ? !review.has(account.id) :
      filter && filter !== (health?.state ?? "unknown") && filter !== (enabled ? "active" : "inactive")) return false
    const matches = (value?: string) => value?.toLowerCase().includes(term)
    return !term || [provider, account.provider, account.name, account.base_url].some(matches) ||
      matchesProviderIdOrName(account.provider || "", provider, term, locale) ||
      account.deployments.some(d => matches(d.public_model) || matches(d.upstream_model))
  })
  const current = Math.max(0, Math.min(position.page, Math.ceil(filtered.length / PAGE_SIZE) - 1))
  const attempts = new Map(history.data?.upstreams.map(row => [row.upstream_id, row]))
  // Each allowance has one scope. A filtered list never changes its denominator.
  const first = linked.get(filtered[0]?.account.id)?.[0]
  const common = first && first.account_ids.length > 1 && filtered.every(({ account }) => {
    const entries = linked.get(account.id)
    return entries?.length === 1 && entries[0] === first
  }) ? first : null
  const context = new URLSearchParams()
  if (poolID) context.set("inPool", poolID)
  if (query) context.set("q", query)
  if (filter) context.set("state", filter)
  const groups = new Map<string, Account[]>()
  for (const { account } of filtered) {
    const id = account.provider || account.id
    if (!groups.has(id)) groups.set(id, [])
    groups.get(id)!.push(account)
  }
  // With at least one icon the names keep one left edge.
  const marked = filtered.some(({ account }) => ownMark(account))
  const shown = new Set<string>()
  const summarized = new Set<typeof first>()
  const change = (id: string, value: string) => {
    if (id === "state") setState(value)
    setFilter(id, value)
    // The page reads the accounts of a group.
    if (id === "inPool") {
      setPage(0)
      window.dispatchEvent(new PopStateEvent("popstate"))
    }
  }
  function move(event: React.KeyboardEvent<HTMLTableElement>) {
    if (!["ArrowUp", "ArrowDown"].includes(event.key)) return
    const names = Array.from(event.currentTarget.querySelectorAll<HTMLElement>("a[data-row-title]"))
    const index = names.findIndex(el => el === event.target)
    if (index < 0) return
    event.preventDefault()
    names[index + (event.key === "ArrowDown" ? 1 : -1)]?.focus()
  }

  if (group?.loading) return <PortalLoading />
  if (group?.error) return <PortalErrorView error={group.error} retry={group.reload} />
  if (poolID && !group?.pool) return <PortalEmpty title={t("vendors.poolGone")}>
    <a href="/vendors" className="text-primary underline">{t("vendors.back")}</a>
  </PortalEmpty>
  return <section className="space-y-4" data-state="ready">
    <ListFilters
      search={<SearchBox fill label={t("vendors.search")} value={query}
        onChange={value => { setQuery(value); setFilter("q", value) }} />}
      more={poolAction}
      lead={!!review.size && filter !== "review" && <Button variant="ghost" className="-ms-3 text-warning"
        onClick={() => { setQuery(""); setFilter("q", ""); change("state", "review") }}>
        {t("vendors.subReviewNeeded")} · {review.size}
      </Button>}
      fields={[{ id: "state", kind: "choice", label: t("vendors.state"), value: filter, options: [
        ...hasPlans || filter === "plans" ? [{ value: "plans", label: t("vendors.subFilter") }] : [],
        ...review.size || filter === "review" ? [{ value: "review", label: t("vendors.subReviewNeeded"), note: String(review.size) }] : [],
        { value: "active", label: t("vendors.active") }, { value: "inactive", label: t("vendors.inactive") },
        ...providerStates.map(state => ({ value: state, label: stateText(t, state) })),
      ] },
      // Only a link from the panel of the groups sets it.
      ...group?.pool ? [{ id: "inPool", kind: "choice" as const, label: t("vendors.pool"), value: group.pool.id, options: [{ value: group.pool.id, label: group.pool.name }] }] : []]}
      change={change} clear={() => { change("state", ""); if (group?.pool) change("inPool", "") }}
      aside={<>{t("vendors.accounts", filtered.length)} · {t("vendors.days")}</>}
    />
    {reports?.error ? <a className="block py-2 text-sm text-warning underline" href={reportPage(undefined, context)}>{t("vendors.plugError")}</a> :
      common && <a href={reportPage(common, context)}
        className="flex flex-wrap items-center gap-x-4 gap-y-1 border-y py-3 text-sm wrap-anywhere hover:underline">
        <span><strong>{common.source}</strong> · {t("vendors.plugShared", common.account_ids.length)}</span>
        <span className="flex flex-wrap items-center gap-x-2 text-xs tabular-nums"><UsageSummary usage={common.usage} models={common.models} /></span>
      </a>}
    {history.error && <PortalErrorView error={history.error} retry={history.reload} />}
    {!filtered.length ? <PortalEmpty title={t("vendors.noMatch")} /> : <>
      <Table className="table-fixed" onKeyDown={move}>
        <TableHeader>
          <TableRow>
            <TableHead className="w-3/5 lg:w-2/5">{t("vendors.accountLabel")}</TableHead>
            <TableHead className="w-2/5 lg:w-1/4">{t("vendors.state")}</TableHead>
            <TableHead className="hidden text-end lg:table-cell">{t("vendors.success")}</TableHead>
            <TableHead className="hidden text-end lg:table-cell">{t("vendors.cost")}</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>{filtered.slice(current * PAGE_SIZE, (current + 1) * PAGE_SIZE).map(({ account, provider, health, pending, enabled, total }) => {
          const stats = attempts.get(account.id)
          const plans = common ? [] : linked.get(account.id) ?? []
          const repeat = summarized.has(plans[0])
          if (plans.length === 1) summarized.add(plans[0])
          const selection = new URLSearchParams(context)
          selection.set("account", account.id)
          const access = "/vendors?subscriptions=access&" + selection
          const usage = "/vendors?subscriptions=usage&" + selection
          const cost = stats ? confirmedUSD(stats.cost, stats.pending_cost_rows) : null
          const spend = cost === null ? "—" : formatUSD(cost)
          const wait = stats?.pending_cost_rows ? t("vendors.waiting", stats.pending_cost_rows) : ""
          const count = stats?.requests.toLocaleString(locale) ?? "—"
          const success = stats && typeof stats.success_rate === "number" ? formatPercent(stats.success_rate, locale) : "—"
          const key = account.provider || account.id
          const group = groups.get(key)!
          const show = group.length > 1 && !shown.has(key)
          shown.add(key)
          return <React.Fragment key={account.id}>
            {show && <ProviderSummary name={provider} accounts={group} directory={directory} stats={attempts} />}
            <TableRow data-testid="vendor-account" className="tabular-nums" onClick={e => { if (opensRow(e)) open(account.id) }}>
            <TableCell className="py-3 whitespace-normal wrap-anywhere">
              <div data-row-main="" className="flex items-start gap-3">
                {marked && <span className="w-4 shrink-0">{ownMark(account)}</span>}
                <div className="min-w-0 space-y-1">
                  <Button asChild variant="link" className="h-auto max-w-full justify-start p-0 text-start whitespace-normal text-foreground">
                    <a href={"/vendors/" + encodeURIComponent(account.id)} data-row-title="" onClick={e => {
                      if (!plainClick(e)) return
                      e.preventDefault()
                      open(account.id)
                    }}>{account.name}</a>
                  </Button>
                  <p className="text-xs text-muted-foreground">{provider} · <Credential account={account} /></p>
                  <p className="text-xs text-muted-foreground lg:hidden">{t("vendors.success")} {success}{stats ? " · " + t("vendors.requests", count) : ""} · {t("vendors.cost")} {spend} {wait}</p>
                </div>
              </div>
            </TableCell>
            <TableCell className="space-y-1 text-xs whitespace-normal wrap-anywhere">
              <div className="flex flex-col items-start">
                <div className="flex flex-wrap items-center gap-x-1.5 gap-y-1">
                  {account.subscription && <span className="text-muted-foreground">{t("vendors.healthLabel")}</span>}
                  <ProviderDot health={health} />
                </div>
                {health?.state !== "disabled" && health?.state !== "working" && <ProviderFailures period={directory.health_verdict} health={health} />}
              </div>
              <p className="text-muted-foreground">{t("vendors.activeModels", enabled, total)}</p>
              {account.subscription && <a href={access} className="block py-1 text-primary hover:underline">
                {review.has(account.id) ? <span className="font-medium underline">{t("vendors.subReviewRow")}</span> : t("vendors.subAccess")}
                {" · "}{t(subscriptionStates[approvalStatus(account.subscription)])}
              </a>}
              {plans.length > 0 && <a href={usage} className="block py-1 hover:underline">
                {plans.length > 1 ? t("vendors.subReports", plans.length) : <>
                  {plans[0].account_ids.length > 1 && <span className="block">{t("vendors.subGrouping")} · {plans[0].source}</span>}
                  {!repeat && <UsageSummary usage={plans[0].usage} models={plans[0].models} />}
                </>}
              </a>}
              {health?.state === "credential_error" && (
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  data-testid="vendor-quick-fix-key"
                  className="mt-1 border-destructive/50 px-2 text-xs text-destructive hover:bg-destructive/10"
                  onClick={e => { e.stopPropagation(); open(account.id, true) }}
                >
                  {t("vendors.credentialErrorAction")}
                </Button>
              )}
              {!!pending && <p className="text-muted-foreground">{t("vendors.available", pending)}</p>}
            </TableCell>
            <TableCell className="hidden text-end whitespace-normal lg:table-cell">
              {success}{stats && <p className="text-xs text-muted-foreground">{t("vendors.requests", count)}</p>}
            </TableCell>
            <TableCell className="hidden text-end whitespace-normal wrap-anywhere lg:table-cell">
              {spend}{wait && <p className="text-xs text-muted-foreground">{wait}</p>}
            </TableCell>
          </TableRow></React.Fragment>
        })}</TableBody>
      </Table>
      <Pager page={current} total={filtered.length} size={PAGE_SIZE} onPage={setPage} />
    </>}
  </section>
}
