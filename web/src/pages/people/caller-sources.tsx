import { PortalErrorView, PortalLoading } from "@/components/portal"
import { useI18n } from "@/i18n"
import { usePortal } from "@/lib/portal"
import { validRequests, type RequestList } from "../traces/data"
import { FundingSummary } from "../traces/funding"

// Use the gateway's start of the spending month. Keep the same instants
// when the reader opens a segment, including across time zone changes.
export function callerSources(user: string, from: string, to: string) {
  const scope = { user, from, to }
  return {
    path: "/admin/api/audit?" + new URLSearchParams({ ...scope, limit: "1", include_config: "0" }),
    records: (funding: string) => "/traces?" + new URLSearchParams({ ...scope, funding }),
  }
}

export function CallerSources({ user, from, to }: { user: string; from: string; to: string }) {
  const { t } = useI18n()
  const { path, records } = callerSources(user, from, to)
  const { data, error, reload, loading } = usePortal<RequestList>(path, 0, validRequests)
  if (loading) return <PortalLoading />
  if (!data || error) return <section className="space-y-2">
    <p className="text-sm font-medium">{t("vendors.fundMonth")}</p>
    <PortalErrorView error={error} retry={reload} />
  </section>
  return <FundingSummary monthly items={data.funding ?? []} matched={data.matched} subscriptionEstimate={data.subscription_estimate}
    selected="" select={(id) => window.location.assign(records(id))} />
}
