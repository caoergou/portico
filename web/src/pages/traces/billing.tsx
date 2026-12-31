import * as React from "react"

import { ListFilters, type FilterField } from "@/components/filters"
import { PortalEmpty, PortalErrorView, PortalLoading, PortalRefreshing } from "@/components/portal"
import { serviceAccountText } from "@/components/service-account"
import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import { pageValue } from "@/lib/list-query"
import { useLastGood, usePortal } from "@/lib/portal"
import { useTime, useZoneChange } from "@/lib/time-zone"
import { useReadBusy, useRefresh } from "@/lib/use-refresh"
import { validBudgetPools, validEntitlements, type BudgetPool, type Entitlements } from "../people/data"
import { useGroupNames } from "../people/service-writes"
import { fundingName } from "./funding"
import { shortSessionId } from "../sessions/data"
import {
  BILLING_PAGE_SIZE,
  BILLING_STATES,
  billingQueryPath,
  isAssignableBillingGroup,
  DEFAULT_BILLING_RANGE,
  validBillingReport,
  type BillingEntry,
  type BillingReport,
} from "./billing-data"
import { BillingGroupsTable, BillingRequestsTable, BillingSummary, stateLabelKey, UNALLOCATED_VALUE } from "./billing-tables"
import { period, queryModelFilter, type DefaultBounds } from "./data"
import { moveDays, presets } from "./filters"
import { QueryPeriod } from "./query-period"

type Props = {
  query: URLSearchParams
  page: number
  names: Map<string, string>
  /** The service accounts by name, as last read. */
  services: { id: string; name: string }[]
  defaultBounds: DefaultBounds
  /** Counts up when the refresh button of the page was used. */
  refresh: number
  onRows?: (rows: BillingEntry[]) => void
  /** Called while the report or the budget pools are reading, for the refresh button of the page. */
  onBusy?: (busy: boolean) => void
  write: (values: Record<string, string>, state?: Record<string, unknown>) => void
  open: (id: string) => void
}

export function BillingView({
  query,
  page,
  names,
  services,
  defaultBounds,
  refresh,
  onRows,
  onBusy,
  write,
  open,
}: Props) {
  const { t, locale } = useI18n()
  const time = useTime()

  const path = billingQueryPath(query, { defaultBounds, page })
  const report = usePortal<BillingReport>(path, 0, validBillingReport)
  const entitlements = usePortal<Entitlements>("/admin/api/entitlements", 0, validEntitlements)
  // Only for the names of the groups. Without an answer their IDs stand in words.
  const pools = usePortal<{ pools: BudgetPool[] }>("/admin/api/budget-pools", 0, validBudgetPools)
  const { groupName } = useGroupNames(useLastGood(pools)?.pools)

  useRefresh(refresh, () => { report.reload(); pools.reload() })
  useReadBusy(onBusy, report.loading || !!report.refreshing || pools.loading || !!pools.refreshing)

  const data = useLastGood(report)
  const updating = !!data && report.loading
  React.useEffect(() => {
    onRows?.(data?.requests ?? [])
  }, [data, onRows])

  // Records can leave the selection while its last page is open.
  const lastPage = Math.max(0, Math.ceil((data?.count ?? 0) / BILLING_PAGE_SIZE) - 1)
  React.useEffect(() => {
    if (report.data && !report.loading && page > lastPage) write({ page: pageValue(lastPage) })
  }, [lastPage, page, report.data, report.loading, write])

  const update = React.useCallback((values: Record<string, string>) => {
    write({ page: "", ...values })
  }, [write])

  useZoneChange((before) => {
    const moved = moveDays(query, Date.now(), before, time.zone)
    if (moved) update(moved)
  }, true)

  const billingGroupValue = query.get("unallocated") === "true" ? UNALLOCATED_VALUE : (query.get("billing_group_id") ?? "")
  const userValue = query.get("user") ?? ""
  const runValue = query.get("run_id") ?? ""
  const stateValue = query.get("billing_state") ?? ""
  const testsExcluded = query.get("tests") === "exclude"
  const testsValue = testsExcluded ? "exclude" : ""

  const groupIds = React.useMemo(() => {
    const ids = new Set<string>()
    for (const g of entitlements.data?.groups ?? []) if (isAssignableBillingGroup(g.name)) ids.add(g.name)
    for (const key of Object.keys(data?.by_group ?? {})) if (key) ids.add(key)
    if (billingGroupValue && billingGroupValue !== UNALLOCATED_VALUE) ids.add(billingGroupValue)
    return [...ids].sort((a, b) => groupName(a).localeCompare(groupName(b), locale))
  }, [entitlements.data, data, billingGroupValue, groupName, locale])

  const serviceNames = React.useMemo(() => new Map(services.map((s) => [s.id, s.name])), [services])

  const senderOptions = React.useMemo(() => {
    const people = [...names].filter(([id]) => id).map(([value, label]) => ({ value, label }))
    const sa = services.map((s) => ({ value: s.id, ...serviceAccountText(s.id, s, t) }))
    return [...people, ...sa]
  }, [names, services, t])

  const fields: FilterField[] = [
    {
      id: "team",
      kind: "choice",
      label: t("billing.group"),
      value: billingGroupValue,
      options: [
        ...groupIds.map((id) => ({ value: id, label: groupName(id) })),
        { value: UNALLOCATED_VALUE, label: t("billing.unallocated") },
      ],
    },
    {
      id: "user",
      kind: "choice",
      label: t("overview.members.person"),
      value: userValue,
      options: senderOptions,
    },
    {
      id: "billing_state",
      kind: "choice",
      label: t("billing.colState"),
      value: stateValue,
      options: BILLING_STATES.map((value) => ({ value, label: t(stateLabelKey(value)) })),
    },
    {
      id: "tests",
      kind: "choice",
      label: t("billing.tests"),
      value: testsValue,
      none: t("billing.testsIncluded"),
      options: [{ value: "exclude", label: t("billing.testsExcluded") }],
    },
    // Keep a drill-down visible, removable and identical in the CSV.
    ...["subscription", "funding", "model"].flatMap((id) => {
      const value = id === "model" ? queryModelFilter(query) : query.get(id)
      if (!value) return []
      const receipt = data?.requests.find(r => r.funding?.subscription_id === value)?.funding
      const label = id === "model" ? value : receipt ? fundingName(receipt, t)
        : value.startsWith("sub_") ? value.slice(4, 12) : fundingName({ mode: value }, t)
      return [{ id, kind: "choice" as const, label: t(id === "model" ? "status.model" : id === "subscription" ? "vendors.fundSubscription" : "vendors.fundSource"),
        value, options: [{ value, label, full: value }] }]
    }),
    // Only a row or a link sets the task.
    ...runValue ? [{ id: "run_id", kind: "choice" as const, label: t("billing.task"), value: runValue, options: [{ value: runValue, label: shortSessionId(runValue), full: runValue }], mono: true }] : [],
  ]

  function handleFilterChange(id: string, value: string) {
    if (id === "team") {
      if (value === UNALLOCATED_VALUE) update({ unallocated: "true", billing_group_id: "" })
      else update({ unallocated: "", billing_group_id: value })
      return
    }
    if (id === "model") update({ model: value, capability: "" })
    else update({ [id]: value })
  }

  function clearFilters() {
    update({ billing_group_id: "", unallocated: "", user: "", run_id: "", billing_state: "", tests: "", subscription: "", funding: "", model: "", capability: "" })
  }

  const savedPeriod = period(query)
  const zoneLabel = time.zoneNames(
    [savedPeriod?.from ?? Date.parse(defaultBounds.from), (savedPeriod?.to ?? Date.parse(defaultBounds.to)) - 1]
      .filter((at) => Number.isFinite(at)),
  )

  // By name, with Unallocated last. Amounts in several currencies have no order.
  const groupRows = React.useMemo(() => {
    if (!data) return []
    return Object.entries(data.by_group).sort(([aKey], [bKey]) => {
      if (aKey === "" && bKey !== "") return 1
      if (bKey === "" && aKey !== "") return -1
      return groupName(aKey).localeCompare(groupName(bKey), locale)
    })
  }, [data, groupName, locale])

  const hasFilters = fields.some(field => field.value)
  const displayGroup = (id: string) => (id ? groupName(id) : t("billing.unallocated"))

  return (
    <div data-testid="billing-view" className="space-y-5 wrap-anywhere">
      <div className="space-y-2.5">
        <ListFilters
          fields={fields}
          change={handleFilterChange}
          clear={clearFilters}
          period={<QueryPeriod query={query} update={update} options={["all", ...presets]} standard={DEFAULT_BILLING_RANGE} />}
          plain={t("traces.showAny")}
          action={data ? (data.count === 1 ? t("traces.showOne") : t("traces.show", data.count.toLocaleString("en-US"))) : t("traces.showAny")}
        />
        <p data-testid="billing-scope" className="text-xs text-muted-foreground">
          {t("billing.scope", zoneLabel, t(testsExcluded ? "billing.scopeTestsOut" : "billing.scopeTestsIn"))}
          {stateValue && data && !updating && !report.error && <> {t("billing.csvScope")}</>}
        </p>
      </div>

      {!path ? (
        <p role="alert" className="text-destructive">{t("traces.invalidDates")}</p>
      ) : report.loading && !data ? (
        <PortalLoading />
      ) : report.error ? (
        <PortalErrorView error={report.error} retry={report.reload} />
      ) : data && (
        <div data-state={data.count > 0 ? "ready" : "empty"} aria-busy={updating} className="relative space-y-6 aria-busy:opacity-60">
          {updating && <PortalRefreshing />}
          <BillingSummary
            data={data}
            billingState={stateValue}
            onSelectState={(next) => handleFilterChange("billing_state", next)}
          />
          {data.count === 0 ? (
            <PortalEmpty
              testId="billing-empty"
              title={t(hasFilters ? "billing.emptyFiltered" : "billing.empty")}
              description={t("billing.emptyHint")}
            >
              {hasFilters && <Button variant="outline" onClick={clearFilters}>{t("filters.clear")}</Button>}
            </PortalEmpty>
          ) : (
            <>
              <BillingGroupsTable
                rows={groupRows}
                billingGroupValue={billingGroupValue}
                displayGroup={displayGroup}
                onSelectGroup={(next) => handleFilterChange("team", next)}
              />
              <BillingRequestsTable
                requests={data.requests}
                count={data.count}
                page={page}
                names={names}
                services={serviceNames}
                displayGroup={displayGroup}
                onFilterTask={(runId) => update({ run_id: runId })}
                onOpenRequest={open}
                onPage={(value) => write({ page: pageValue(value) })}
              />
            </>
          )}
        </div>
      )}
    </div>
  )
}
