import { useState } from "react"
import { CallerSources } from "./caller-sources"
import { StatusDot } from "@/components/status-dot"
import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import { hasAmount, moneySum } from "@/lib/currency"
import { useTime } from "@/lib/time-zone"
import { cn } from "@/lib/utils"
import { formatCount, LINK } from "../overview/overview-data"
import { formatPoolMicros, groupLimits, validServiceReview, type MemberLimit, type Service } from "./data"
import { LastRefusal, limitVerdict } from "./meter"
import { formatPeopleGroupLabel } from "./service-writes"

type Translate = ReturnType<typeof useI18n>["t"]

const groupOf = (t: Translate, l: MemberLimit) =>
  l.label || (l.group && formatPeopleGroupLabel(l.group, t("overview.flow.admin_group"), t("people.defaultGroup")))

/** The limit that stops the account or soon will, in the words of the list of members. */
function closeLimit(t: Translate, l?: MemberLimit): React.ReactNode {
  if (l?.state === "paused") return t("people.pausedSpend")
  if (l?.state !== "reached" && l?.state !== "near") return ""
  const { percent, word } = limitVerdict(t, l)
  const group = groupOf(t, l)
  const verdict = [percent, word].filter(Boolean).join(" ")
  return l.layer === "group_pool" && l.group ? <><a className={cn(LINK, "relative z-10")} href={groupLimits(l.group, "pool")}>{t("people.sharedLimitOf", group || l.group)}</a> · {verdict}</> : verdict
}

function ServiceLimit({ limit: l }: { limit: MemberLimit }) {
  const { t } = useI18n()
  const group = groupOf(t, l)
  const shared = l.layer === "group_pool"
  const source = l.layer === "person" ? t("people.fromPersonal")
    : group ? t(shared ? "people.fromShared" : "people.fromGroup", group)
    : t(shared ? "people.poolTitle" : "people.eachMember")
  const href = l.group && groupLimits(l.group, shared ? "pool" : "limits")
  const { word, tone } = limitVerdict(t, l)
  const amount = l.state === "paused" ? t("people.pausedSpend") : formatPoolMicros(l.limit, l.currency)
  return <li className="flex flex-wrap items-center gap-x-3">
    {href ? <a className={LINK} href={href}>{source}</a> : source}
    <span className="text-foreground">{t(`people.${l.period}`)} · {amount}</span>
    {l.remaining == null ? <span className="text-warning">{t("people.serviceLeftUnknown")}</span>
      : <span>{t(shared ? "people.serviceSharedLeft" : "member.left", formatPoolMicros(l.remaining, l.currency))}</span>}
    {word && <span className={tone}>{word}</span>}
  </li>
}

/** The same facts in the inbox and the list. Only the list uses a shorter, relative time. */
export function ServiceSummary({ review, now }: Pick<Service, "review"> & { now?: number }) {
  const { t, locale } = useI18n()
  const time = useTime()
  if (!validServiceReview(review)) return <span role="status" className="text-xs text-warning">{t("people.serviceReviewUnknown")}</span>
  const { calls, spent, unknown_costs, last_request_at, last_refusal, limit_state } = review
  const close = closeLimit(t, review.limits[0])
  const total = !unknown_costs ? moneySum(spent) : hasAmount(spent) ? t("people.known", moneySum(spent)) : ""
  const usage = [
    t("people.serviceMonth", formatCount(calls, locale)), total,
    unknown_costs && t("people.unpricedMore", formatCount(unknown_costs, locale)),
    calls > 0 && t("people.serviceScope"),
  ].filter(Boolean).join(" · ")
  return <>
    <span className="tabular-nums">{usage}</span>
    <span title={last_request_at ? time.minute(last_request_at) : undefined}>{last_request_at ? t("people.lastRequest") + " " +
      (now == null ? time.minute(last_request_at) : time.age(last_request_at, now)) : t("people.serviceNoRequest")}</span>
    {/* The row is one large button; its links lie above it. */}
    <LastRefusal refusal={last_refusal} className="relative z-10" />
    {close && <StatusDot tone={limit_state === "near" ? "warn" : "danger"} className={cn("tabular-nums", limit_state === "near" ? "text-warning" : "text-destructive")} label={close} />}
    {(limit_state === "none" || limit_state === "exempt") &&
      <StatusDot tone="warn" className="font-medium text-warning" label={t("people.serviceNoCap")} />}
    {limit_state === "unknown" && <span className="text-warning">{t("people.limitUnknown")}</span>}
  </>
}

/** In the account list the summary stays in the row when its controls are closed. */
export function ServiceReviewInfo({ account, reload, linked, detailsOnly }: {
  account: Pick<Service, "id" | "review">; reload: () => void; linked?: boolean; detailsOnly?: boolean
}) {
  const { t } = useI18n()
  const time = useTime()
  const { id, review } = account
  const [opened, setOpened] = useState(!!linked)
  const links = <div className="flex flex-wrap items-center gap-x-4">
    <a className={LINK} href={"/traces?" + new URLSearchParams({ user: id, range: "all" })}>{t("nav.traces")}</a>
    <a className={LINK} href={"/changes?" + new URLSearchParams({ target: "service_account", q: id })}>{t("nav.changes")}</a>
  </div>
  const retry = <Button type="button" variant="link" onClick={reload}>{t("shell.retry")}</Button>
  const summary = !detailsOnly && <ServiceSummary review={review} />
  if (!validServiceReview(review)) return <div className="flex flex-wrap items-center gap-x-3 text-xs">
    {summary}{retry}{links}
  </div>

  const { limits, limit_state, billing_group } = review
  return <div className="text-xs text-muted-foreground tabular-nums wrap-anywhere">
    {summary && <div className="flex flex-wrap items-center gap-x-4 gap-y-1">{summary}{limit_state === "unknown" && retry}</div>}
    <details open={linked || undefined} onToggle={(e) => setOpened(e.currentTarget.open)}>
      <summary data-testid={"sa-usage-" + id} className={detailsOnly ? "text-sm font-medium text-foreground" : "w-fit text-primary hover:underline"}>
        {t(detailsOnly ? "people.serviceUsageDetails" : "people.serviceDetails")}
      </summary>
      <div className="space-y-1 pb-2">
        {detailsOnly && limit_state === "unknown" && retry}
        {!!limits.length && <ul>{limits.map((l, i) => <ServiceLimit key={i} limit={l} />)}</ul>}
        {limit_state === "none" && <a className={LINK} href="/people?groups">{t("people.groups")}</a>}
        <p>{t("people.serviceDefault")}</p>
        <p>{billing_group ? t("people.serviceBilling", billing_group.name) : t("people.serviceUnassigned")} · {t("people.serviceBillingOnly")}</p>
        <p>{t("people.serviceSince", time.minute(review.month_start))}</p>
        {opened && review.month_end && <CallerSources user={id} from={review.month_start} to={review.month_end} />}
        {links}
      </div>
    </details>
  </div>
}
