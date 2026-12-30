import * as React from "react"

import { ListFilters, type FilterField } from "@/components/filters"
import { PortalErrorView, SearchBox } from "@/components/portal"
import { serviceAccountText, type ServiceAccount } from "@/components/service-account"
import { useI18n } from "@/i18n"
import { clientName } from "@/lib/client-name"
import { usePortal } from "@/lib/portal"
import { causeKey } from "../overview/overview-data"
import { DEFAULT_TRACES_RANGE, isExactRequestId, queryModelFilter, typeName, type RequestList } from "./data"
import { statusText } from "./detail"
import { clientChoices, costOptions, filterChoices, presets, validCatalog, type Catalog } from "./filters"
import { QueryPeriod } from "./query-period"

const periods = ["all", ...presets] as const

type Change = (values: Record<string, string>) => void

export function FilterBar({ query, names, services = [], choices, search, ip, matched, onSearch, onSubmitExact, update }: {
  query: URLSearchParams
  names: Map<string, string>
  /** The service accounts to offer. */
  services?: { id: string; name: string }[]
  choices?: RequestList["choices"]
  search: string
  /** The gateway's answer to the address in effect. */
  ip: { checking: boolean; refused: boolean; retry?: () => void; shown: (on: boolean) => void }
  /** How many requests match, once it is known. */
  matched?: number
  onSearch: (v: string) => void
  onSubmitExact: (id: string) => void
  update: Change
}) {
  const { t } = useI18n()
  // The sidebar already reads this directory through the session cache.
  const catalog = usePortal<Catalog>("/admin/api/connections", 0, validCatalog)
  const { models, accounts } = React.useMemo(() => filterChoices(choices, catalog.data), [choices, catalog.data])
  const options = (items: ReadonlyMap<string, string>) => [...items].filter(([id]) => id).map(([value, label]) => ({ value, label }))
  const get = (key: string) => query.get(key) ?? ""
  // The gateway says who the account in the filter is now; the directory may be older or miss it.
  const asked = choices?.service_account?.id === get("user") ? choices?.service_account : undefined
  const accountsNow: (ServiceAccount & { id: string })[] = [...services.filter((s) => s.id !== asked?.id), ...(asked ? [asked] : [])]
  const senders = [...options(names), ...accountsNow.map((s) => ({ value: s.id, ...serviceAccountText(s.id, s, t) }))]
  // Keep a saved type visible and removable even if the current period has no tools.
  const types = new Set(choices?.types)
  if (get("type")) types.add(get("type"))
  // Model links add precise filters. Keep them visible and removable even
  // after a rename or when no matching request remains in the new period.
  const measures = new Map([
    ["total", t("vendors.totalTime")], ["streaming", t("models.activityStreaming")], ["non_stream", t("models.activityPlain")],
    ["median_cost", t("models.activityMedian")],
    ["spend", t("models.activityBill")], ["cache", t("models.activityCached")],
  ])
  const attemptName = accounts.get(get("attempt_account"))
  const linked: FilterField[] = [
    { id: "resolved_model", kind: "choice", label: t("models.activityRoute"), value: get("resolved_model"), options: [], mono: true },
    { id: "attempt_account", kind: "choice", label: t("models.activityAttempt"), value: get("attempt_account"),
      options: [{ value: get("attempt_account"), label: attemptName && attemptName !== get("attempt_account") ? attemptName : t("status.unknown") }] },
    { id: "sample", kind: "choice", label: t("models.activityMeasure"), value: get("sample"), options: options(measures) },
    { id: "cause", kind: "choice", label: t("models.activityReason"), value: get("cause"),
      options: [{ value: get("cause"), label: t(causeKey(get("cause"), true)) }] },
  ]
  const fields: FilterField[] = [
    ...linked.filter(field => field.value),
    ...types.size ? [{ id: "type", kind: "choice" as const, label: t("traces.type"), value: get("type"),
      options: [...types].map((value) => ({ value, label: typeName(value, t) })) }] : [],
    { id: "status", kind: "choice", label: t("traces.result"), value: get("status"), options: [...["ok", "error", "denied", "unknown", "pending"].map((value) => ({ value, label: statusText(value, t) })),
      ...(["failure", "provider_failure", "unsent"] as const).map((value) => ({ value, label: t(`traces.${value}`) })),
      // Only a link sets these, from the numbers of one model.
      ...(["answered", "unanswered", "canceled", "rejected"] as const).filter((value) => value === get("status"))
        .map((value) => ({ value, label: t(value === "canceled" ? "request.canceled" : `traces.${value}`) }))] },
    { id: "cost", kind: "choice", label: t("usage.cost"), value: get("cost"), options: costOptions(get("cost"), t) },
    { id: "user", kind: "choice", label: t("overview.members.person"), value: get("user"), options: senders },
    { id: "model", kind: "choice", label: t("status.model"), value: queryModelFilter(query), options: options(models), mono: true },
    { id: "account", kind: "choice", label: t("traces.account"), value: get("account"), options: options(accounts) },
    // Only a link sets it, from the failures of one model.
    ...get("provider_model") ? [{ id: "provider_model", kind: "choice" as const, label: t("traces.provider_model"), value: get("provider_model"), options: [], mono: true }] : [],
    { id: "client", kind: "choice", label: t("request.client"), value: get("client"), options: options(clientChoices(choices?.clients, query.get("client"), (id) => clientName(id, t))) },
    { id: "origin", kind: "choice", label: t("traces.origin"), value: get("origin"), none: t("traces.origin.none"), options: (["client", "trial", "test", "all"] as const).map((value) => ({ value, label: t(`traces.origin.${value}`) })) },
    { id: "ip", kind: "text", label: t("request.ip"), value: get("ip"), placeholder: t("traces.ipExample"), error: ip.refused ? t("traces.ipInvalid") : undefined, checking: ip.checking, retry: ip.retry, shown: ip.shown },
    { id: "multiple", kind: "flag", label: t("traces.multiple"), value: get("multiple") === "1" ? "1" : "", on: t("traces.multipleOn") },
  ]
  const scope = get("attempt_account") ? t("models.activityScope")
    : get("status") === "provider_failure" ? t("traces.providerFailureScope") : ""
  // Search and period have their own way back, so they stay.
  const shared = {
    fields,
    change: (id: string, value: string) => update(id === "model" ? { model: value, capability: "" } : { [id]: value }),
    clear: () => update(Object.fromEntries([...fields.map((f) => f.id), "capability"].map((id) => [id, ""]))),
  }
  return (
    <div className="space-y-2.5">
      {scope && <p className="text-xs text-muted-foreground">{scope}</p>}
      <ListFilters {...shared} period={<QueryPeriod query={query} update={update} options={periods} standard={DEFAULT_TRACES_RANGE} />}
        search={<form onSubmit={(e) => {
          e.preventDefault()
          const term = search.trim()
          if (isExactRequestId(term)) onSubmitExact(term)
        }}>
          <SearchBox fill label={t("traces.search")} value={search} onChange={onSearch} />
          {isExactRequestId(search.trim()) && <p className="mt-2 text-xs text-muted-foreground">{t("traces.idHint")}</p>}
        </form>}
        plain={t("traces.showAny")} action={matched === undefined ? t("traces.showAny") : matched === 1 ? t("traces.showOne") : t("traces.show", matched.toLocaleString("en-US"))} />
      {catalog.error && <PortalErrorView error={catalog.error} retry={catalog.reload} />}
    </div>
  )
}
