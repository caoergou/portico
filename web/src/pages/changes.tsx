import * as React from "react"

import { PortalPage } from "@/components/portal"
import { usePanelAddress } from "@/components/side-panel"
import { useI18n } from "@/i18n"
import { pageValue, useListQuery } from "@/lib/list-query"
import { useDebounced, usePortal } from "@/lib/portal"
import { useTime } from "@/lib/time-zone"
import {
  AuditLogSection,
  auditPageSize,
  buildConfigAuditPath,
  extractAuditTotal,
  validConfigAudit,
  type AuditFilters,
  type ConfigAuditResponse,
} from "./changes/audit"

// Change history: who changed providers, models, members, limits and guardrails.
export default function Changes() {
  const { t } = useI18n()
  const { params, page, write } = useListQuery("/changes")
  const action = params.get("action") ?? ""
  const targetKind = params.get("target") ?? ""
  const range = params.get("period")
  const period = range === "today" || range === "7d" || range === "30d" ? range : "all"
  const filters: AuditFilters = { search: params.get("q") ?? "", action, targetKind, period, page }
  const setFilters = (next: AuditFilters) => write({
    q: next.search, action: next.action, target: next.targetKind,
    period: next.period === "all" ? "" : next.period, page: pageValue(next.page),
  })
  const debouncedSearch = useDebounced(filters.search)
  const time = useTime()
  const today = time.today()
  const path = React.useMemo(
    () => buildConfigAuditPath({ search: debouncedSearch, action, targetKind, period, page }, today, time.zone),
    [debouncedSearch, action, targetKind, period, page, today, time.zone],
  )
  const audit = usePortal<ConfigAuditResponse>(path, 0, validConfigAudit)
  const scroller = React.useRef<HTMLDivElement>(null)
  const panel = usePanelAddress("change", { scroller, ready: !!audit.data })
  // A saved page can disappear as events age out of a rolling period.
  React.useEffect(() => {
    if (!audit.data || audit.refreshing || filters.search !== debouncedSearch) return
    const last = Math.max(0, Math.ceil(extractAuditTotal(audit.data) / auditPageSize) - 1)
    if (page > last) write({ page: pageValue(last) })
  }, [audit.data, audit.refreshing, debouncedSearch, filters.search, page, write])
  return (
    <PortalPage
      ref={scroller}
      title={t("nav.changes")}
      description={t("settings.auditHint")}
      testId="changes-page"
      refresh={{ busy: audit.loading, onClick: audit.reload }}
    >
      <AuditLogSection audit={audit} filters={filters} onFiltersChange={setFilters} panel={panel} />
    </PortalPage>
  )
}
