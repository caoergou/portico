import { DownloadIcon, ShieldCheckIcon, TriangleAlertIcon } from "lucide-react"
import { useI18n } from "@/i18n"
import { currencyCode, formatMoney } from "@/lib/currency"
import { useTime } from "@/lib/time-zone"
import { Button } from "@/components/ui/button"

const periods = {
  hour: "vendors.feeHour", day: "vendors.feeDay", week: "vendors.feeWeek",
  month: "vendors.feeMonth", year: "vendors.feeYear", term: "vendors.feeTerm",
} as const
const reasons = {
  preset_unavailable: "plugins.blocked",
  incompatible_accounts: "vendors.accountIncompatible",
  unverified: "vendors.subUnverified", expired: "vendors.subAgreementExpired",
  outside_agreement: "vendors.subNotCovered", extra_cost: "vendors.subExtraCost",
  automation_conflict: "vendors.subConflict", changed: "vendors.subAgreementChanged",
} as const

type ReviewScope = { binding: string; targets: { endpoint: string; upstream: string; protocol: string }[] }
type Agreement = {
  product: string; region: string; terms_url: string; reviewed: string; expires_at: string
  use: "organization_members" | "organization_members_and_services"
  plan_fee?: { micros: number; currency: string; period: keyof typeof periods }
}
export type AgreementReview = {
  provider_plugin?: { id: string; origin: string; digest: string; activation: number; version: string }
  review_scope?: ReviewScope; agreement?: Agreement; blocked?: keyof typeof reasons; changed_agreement?: boolean
}

export function validAgreement(value: AgreementReview & { can_approve: boolean }) {
  const { agreement, blocked, review_scope: scope } = value
  if (blocked && !Object.hasOwn(reasons, blocked)) return false
  if (scope && (!/^sub_[0-9a-f]{32}$/.test(scope.binding) || !Array.isArray(scope.targets) ||
    !scope.targets.every(t => [t?.endpoint, t?.upstream, t?.protocol].every(f => typeof f === "string")))) return false
  if (value.can_approve && (blocked || !agreement || !scope)) return false
  const plugin = value.provider_plugin
  if (plugin && (!scope || !/^[a-z][a-z0-9-]{0,63}\.[a-z][a-z0-9-]{0,63}$/.test(plugin.id) ||
    !/^[0-9]{1,5}\.[0-9]{1,5}\.[0-9]{1,5}$/.test(plugin.version) || !/^[a-f0-9]{64}$/.test(plugin.origin) ||
    !/^[a-f0-9]{64}$/.test(plugin.digest) || !Number.isSafeInteger(plugin.activation) || plugin.activation < 1)) return false
  if (!agreement) return true
  const fee = agreement.plan_fee
  return [agreement.product, agreement.region, agreement.reviewed].every(v => typeof v === "string" && v.length > 0) &&
    (agreement.use === "organization_members" || agreement.use === "organization_members_and_services") &&
    /^https:\/\//i.test(agreement.terms_url) && Number.isFinite(Date.parse(agreement.expires_at)) &&
    (!fee || (Number.isSafeInteger(fee.micros) && fee.micros >= 0 && currencyCode(fee.currency) && Object.hasOwn(periods, fee.period)))
}

// Only send the exact binding and destinations to the operator. Conditions
// of use and charging must be filled from the provider agreement.
export function requestForm(scope: ReviewScope, terms = "", plugin?: AgreementReview["provider_plugin"]) {
  return {
    schema: 1, binding: scope.binding,
    ...(plugin ? { provider_plugin: {
      id: plugin.id, origin: plugin.origin, digest: plugin.digest, version: plugin.version, activation: plugin.activation,
    } } : {}),
    targets: scope.targets.map(({ endpoint, upstream, protocol }) => ({ endpoint, upstream, protocol })),
    product: "", region: "", terms_url: terms, reviewed: "", expires_at: "",
    use: "", overage: "", automatic_purchase: "", balance_debit: "",
  }
}

function download(scope: ReviewScope, terms?: string, plugin?: AgreementReview["provider_plugin"]) {
  const data = JSON.stringify(requestForm(scope, terms, plugin), null, 2)
  const url = URL.createObjectURL(new Blob([data], { type: "application/json" }))
  const link = document.createElement("a")
  link.href = url
  link.download = scope.binding + ".json"
  link.click()
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}

export function ContractNotice({ preview, terms, compact }: { preview: AgreementReview; terms?: string; compact?: boolean }) {
  const { t } = useI18n()
  const { agreement, blocked, review_scope: scope } = preview
  const time = useTime()
  const fee = agreement?.plan_fee
  const unavailable = blocked === "preset_unavailable" && !preview.provider_plugin
  if (blocked) return <div className="space-y-2">
    <p role="status" className="flex gap-2 font-medium text-warning">
      <TriangleAlertIcon className="mt-0.5 size-4 shrink-0" aria-hidden />
      {t(blocked === "preset_unavailable" && !unavailable ? "vendors.subUnverified" : reasons[blocked])}
    </p>
    {preview.provider_plugin && !compact && <p className="text-sm wrap-anywhere">
      {t("nav.plugins")} · {preview.provider_plugin.id} · {preview.provider_plugin.version}
    </p>}
    {unavailable && !compact &&
      <a className="inline-flex min-h-11 items-center text-primary underline" href="/plugins?kind=provider&subtype=subscription">{t("nav.plugins")}</a>}
    {!unavailable && !compact && scope && blocked !== "automation_conflict" &&
      <Button type="button" variant="outline" onClick={() => download(scope, terms, preview.provider_plugin)}><DownloadIcon aria-hidden />{t("vendors.subDownload")}</Button>}
  </div>
  if (compact) return preview.changed_agreement ? <p className="text-warning">{t("vendors.subAgreementChanged")}</p> : null
  if (!agreement) return null
  return <div className="space-y-1">
    <div className="flex flex-wrap items-center gap-x-2">
      <ShieldCheckIcon className="size-4 text-muted-foreground" aria-hidden />
      <span className="font-medium">{agreement.product} · {agreement.region}</span>
      <span className="ms-auto text-sm tabular-nums">{fee
        ? <>{formatMoney(fee.micros / 1e6, fee.currency)} / {t(periods[fee.period])}</>
        : t("vendors.subUnknownFee")}</span>
    </div>
    <div className="flex flex-wrap gap-x-2 text-xs text-muted-foreground">
      <a href={agreement.terms_url} target="_blank" rel="noopener noreferrer" className="text-primary underline">{t("vendors.subTerms")}</a>
      <span>{t("vendors.subReviewDate", agreement.reviewed, time.date(Date.parse(agreement.expires_at)))}</span>
    </div>
    {preview.provider_plugin && <p className="text-sm wrap-anywhere">
      {t("nav.plugins")} · {preview.provider_plugin.id} · {preview.provider_plugin.version}
    </p>}
    <p className="text-sm">{t(agreement.use === "organization_members" ? "vendors.subMemberAPI" : "vendors.subTeamAPI")}</p>
    <p className="text-xs text-muted-foreground">{t("vendors.subNoExtras")}</p>
  </div>
}
