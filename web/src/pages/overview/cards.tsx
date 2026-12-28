import * as React from "react"
import { Heading } from "@/components/heading"
import { HairlineBar } from "@/components/hairline-bar"
import { StatusDot } from "@/components/status-dot"
import { Button } from "@/components/ui/button"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { MonthStart } from "@/components/time"
import { useI18n } from "@/i18n"
import { hasAmount, money, moneySum } from "@/lib/currency"
import { namedZone, UTC } from "@/lib/time"
import { useTime } from "@/lib/time-zone"
import { providerSummary } from "@/lib/pending"
import { cn } from "@/lib/utils"
import type { MemberLimit } from "../people/data"
import { limitVerdict, periodNow } from "../people/meter"
import { alertGroups, impactText, type AlertItem } from "../status/data"
import { PausedAccount } from "../status/paused-account"
import { HealthLine } from "../status/verdict"
import {
  confirmedInCurrency,
  confirmedUSD,
  formatCount,
  formatPercent,
  formatUSD,
  groupLabel,
  hasOtherCurrency,
  LINK,
  memberMonthlyLimits,
  recordsPath,
  spanDays,
  type Account,
  type FlowStats,
  type Group,
  type MonthOf,
  type Overview,
  type Person,
  type Range,
  type Routes,
} from "./overview-data"

const TOP_MEMBERS_SHOWN = 5

function OverviewAlert({ alert, more }: { alert: AlertItem; more: number }) {
  const { t, locale } = useI18n()
  const stateKey =
    alert.state === "cooldown"
      ? "overview.status.cooldown"
      : alert.state === "credential_paused"
        ? "overview.status.paused"
        : alert.state === "disabled"
          ? "overview.status.provider_paused"
          : "overview.status.attention"
  return (
    <>
      <StatusDot tone={alert.members_affected ? "danger" : "warn"}
        label={<b className="font-semibold">{alert.name} · {alert.model}</b>} />
      <span className="text-muted-foreground">
        {t("overview.status.state", t(stateKey), impactText(alert, t).join(" · "))}
      </span>
      {more > 0 && <span className="text-muted-foreground">{t("overview.status.more", formatCount(more, locale))}</span>}
      <a href={`/vendors?connection=${encodeURIComponent(alert.connection)}`} className={LINK}>{t("overview.status.view_account")}</a>
    </>
  )
}

function OverviewAlerts({ alerts }: { alerts: AlertItem[] }) {
  const { t, locale } = useI18n()
  const [expanded, setExpanded] = React.useState(false)
  const groups = alertGroups(alerts)
  if (!groups.some(([a]) => a.state === "credential_paused")) {
    return <OverviewAlert alert={alerts[0]} more={alerts.length - 1} />
  }
  return (
    <>
      {(expanded ? groups : groups.slice(0, 1)).map((group, i) => group.length > 1
        ? <PausedAccount key={`paused:${group[0].connection}`} alerts={group} />
        : <div key={i} className="flex flex-wrap items-center gap-x-2 gap-y-1 wrap-anywhere">
          <OverviewAlert alert={group[0]} more={0} />
        </div>)}
      {groups.length > 1 && <Button type="button" data-testid="more-overview-alerts" variant="link" size="sm"
        aria-expanded={expanded} onClick={() => setExpanded(!expanded)}>
        {expanded ? t("status.fewer_alerts") : t("status.all_alerts", formatCount(groups.length, locale))}
      </Button>}
    </>
  )
}

// One compact line replaces stacked banners: route health alongside actionable inbox shortcut.
// Every alert comes from the gateway with its impact; the page decides none.
export function StatusLine({
  overview,
  flows,
  accounts,
  routes,
  inboxCount = 0,
  inboxUnknown = false,
}: {
  overview?: Overview
  flows: FlowStats
  accounts?: Account[] | null
  routes?: Routes
  inboxCount?: number
  /** Part of the pending work could not be counted, so inboxCount is incomplete. */
  inboxUnknown?: boolean
}) {
  const { t, locale } = useI18n()
  const { noProviders, noRoutes, untested } = providerSummary(flows.health_verdict, accounts, routes)
  const noneTested = untested && flows.health_verdict?.state === "insufficient_samples" &&
    flows.health_verdict.providers.every(p => p.state === "untested")
  // The verdict is about now. A period with many failures gets no green line either.
  const failed = overview?.failure_level === "degraded" || overview?.failure_level === "warning"
  return (
    <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border px-3.5 py-2 text-sm">
      <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
        {flows.alerts.length > 0 ? (
          <OverviewAlerts alerts={flows.alerts} />
        ) : noProviders ? (
          <>
            <StatusDot tone="muted" label={t("overview.status.no_providers")} />
            <a href="/vendors/new" className={LINK}>{t("models.newAccount")}</a>
          </>
        ) : noRoutes ? (
          <>
            <StatusDot tone="muted" label={t("overview.status.no_models")} />
            <a href="/vendors" className={LINK}>{t("overview.status.publish_models")}</a>
          </>
        ) : (
          noneTested ? null : <HealthLine verdict={flows.health_verdict} healthy={failed ? <>
            <StatusDot tone="muted" label={t("health.now", formatPercent(overview.error_rate, locale))} />
            <a href={recordsPath({ status: "failure", from: overview.from, to: overview.to })} className={`${LINK} text-xs`}>{t("health.view_failed")}</a>
          </> : <a href="/status" className="inline-flex items-center underline-offset-4 hover:underline">
            <StatusDot tone="ok" label={t(untested ? "setup.testedHealthy" : "overview.status.ok")} />
          </a>} />
        )}
        {untested && <a href="/status" className={LINK}>{t(noneTested ? "setup.noneTested" : "setup.someUntested")}</a>}
      </div>
      {inboxCount > 0 && (
        <a href="/inbox" className={`${LINK} shrink-0 text-xs`}>
          {inboxCount === 1 ? t("inbox.banner_one") : t("inbox.banner", formatCount(inboxCount, locale))}
        </a>
      )}
      {inboxUnknown && <a href="/inbox" className={`${LINK} shrink-0 text-xs`}>{t("inbox.banner_unknown")}</a>}
    </div>
  )
}

export function SpendCard({ overview, range }: { overview: Overview; flows?: FlowStats; range: Range }) {
  const { t, locale } = useI18n()
  const span = spanDays(range)
  const total = confirmedUSD(overview.cost, overview.pending_cost_rows)
  const period = { from: range.from, to: range.to }
  const unknown = overview.pending_cost_rows
  return (
    <section className="space-y-3 lg:col-span-3">
      <div>
        <Heading level={2}>
          {t(unknown > 0 ? "overview.spend.title_confirmed" : "overview.spend.title")}
        </Heading>
        <div className="mt-1 text-kpi-hero font-semibold tabular-nums">{total === null ? t("overview.amount_unknown") : formatUSD(total)}</div>
        {unknown > 0 && (
          // Without an origin the list leaves out tests, as this count does.
          <a href={"/traces?" + new URLSearchParams({ cost: "unknown", ...period })} data-testid="overview-pending-cost-drilldown" className={`${LINK} text-xs`}>
            {total === null ? t(unknown === 1 ? "overview.one_pending_cost" : "overview.pending_cost", formatCount(unknown, locale))
              : unknown === 1 ? t("overview.one_more_unknown") : t("overview.more_unknown", formatCount(unknown, locale))}
          </a>
        )}
        {hasAmount(overview.test_cost) && <p className="text-xs text-muted-foreground tabular-nums">{t("overview.spend.tests", moneySum(overview.test_cost))}</p>}
      </div>
      <div className="grid grid-cols-3 gap-x-3 gap-y-2.5 text-sm">
        <Stat label={t("overview.spend.calls")} value={formatCount(overview.calls, locale)} href={overview.calls > 0 ? recordsPath(period) : undefined} />
        <Stat
          label={t("overview.spend.errors")}
          value={formatCount(overview.errors, locale)}
          href={overview.errors > 0 ? recordsPath({ status: "failure", ...period }) : undefined}
          testId={overview.errors > 0 ? "overview-errors-drilldown" : undefined}
        />
        <Stat
          label={t("overview.spend.error_rate")}
          value={overview.calls > 0 ? formatPercent(overview.error_rate, locale) : "—"}
          tone={overview.failure_level === "degraded" ? "bad" : overview.failure_level === "warning" ? "warn" : undefined}
        />
        <Stat label={t("overview.spend.active")} value={formatCount(overview.active_people, locale)} />
        <Stat label={t("overview.spend.daily")} value={total === null ? "—" : formatUSD(total / span)} />
        <p className="text-muted-foreground col-span-3 text-xs">
          {t("overview.spend.span", formatCount(span, locale))}
          {!overview.budget?.month_start && <> · {t("overview.spend.budget_note")}</>}
        </p>
        {hasOtherCurrency(overview.cost) && <p className="text-muted-foreground col-span-3 text-xs">{t("overview.spend.other_currency")}</p>}
      </div>
    </section>
  )
}

export function Stat({
  label,
  value,
  tone,
  href,
  testId,
}: {
  label: string
  value: string
  tone?: "bad" | "warn"
  href?: string
  testId?: string
}) {
  return (
    <div>
      <div className="text-muted-foreground text-xs">{label}</div>
      {href ? (
        // The area to tap grows downwards, so that the figure stays level with those beside it.
        <a href={href} data-testid={testId} className={`${LINK} text-base font-semibold tabular-nums max-sm:items-start`}>
          {value}
        </a>
      ) : (
        <div className={cn("text-base font-semibold tabular-nums", tone === "bad" ? "text-destructive" : tone && "text-warning")}>{value}</div>
      )}
    </div>
  )
}

type Note = { text: string; tone: string }

/** A limit in the words of Members, with the period and who shares it. Nothing while it is fine. */
function limitNote(t: ReturnType<typeof useI18n>["t"], l: MemberLimit, adminGroup: string): Note[] {
  const { word, tone } = l.state === "unknown" ? { word: t("people.usedUnknown"), tone: "text-warning" } : limitVerdict(t, l)
  if (!word) return []
  const shared = l.layer === "group_pool" && t("overview.members.shared_by", l.label || groupLabel(l.group ?? "", adminGroup))
  return [{ text: [word, t(periodNow[l.period]), shared].filter(Boolean).join(" · "), tone }]
}

export function MembersCard({
  overview,
  people,
  months,
  monthZone = UTC,
  groups,
  showAll,
  onShowAll,
}: {
  overview: Overview
  /** The directory: names of groups and saved limits. It comes with another read. */
  people: Person[] | null
  /** What the gateway says about this month, also while the directory is not there. */
  months: Map<string, MonthOf>
  /** The zone whose month the budgets count. */
  monthZone?: string
  groups: Group[] | null
  showAll: boolean
  onShowAll: () => void
}) {
  const { t, locale } = useI18n()
  const { utc } = useTime()
  const rows = overview.by_person
  const shown = showAll ? rows : rows.slice(0, TOP_MEMBERS_SHOWN)
  const top = Math.max(0, ...rows.map((person) => confirmedUSD(person.cost, person.pending_cost_rows) ?? 0))
  const directory = people && groups ? new Map(people.map((person) => [person.user, person])) : null
  const limits = people && groups ? memberMonthlyLimits(people, groups) : null
  const adminGroup = t("overview.flow.admin_group")
  const zone = namedZone(monthZone)
  return (
    <section className="space-y-3">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0">
          <Heading level={2}>{t("overview.members.title")}</Heading>
          <p className="text-xs text-muted-foreground">{t(showAll ? "overview.members.subtitle" : "overview.members.top_subtitle")}</p>
          <MonthStart at={overview.budget?.month_start} budgets />
        </div>
        <a href="/people" className={`${LINK} text-xs`}>{t("overview.members.view_all_people")}</a>
      </div>
      <div>
        {people?.length === 0 ? (
          <p className="text-muted-foreground text-sm">
            {t("overview.members.none")}
            <> · </>
            <a className={LINK} href="/settings">
              {t("nav.settings")}
            </a>
          </p>
        ) : rows.length === 0 ? (
          <p className="text-muted-foreground text-sm">{t("overview.members.empty")}</p>
        ) : (
          <>
            <Table className="table-fixed">
              <TableHeader>
                <TableRow>
                  <TableHead>{t("overview.members.person")}</TableHead>
                  <TableHead className="w-20 text-right">{t("overview.members.calls")}</TableHead>
                  <TableHead className="w-28 text-right max-sm:pr-0">{t("overview.members.spend")}</TableHead>
                  <TableHead className="hidden w-52 text-right sm:table-cell">{utc && zone === UTC ? t("overview.members.budget") : t("time.in_zone", t("overview.members.budget"), zone)}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {shown.map((person) => {
                  const usd = confirmedUSD(person.cost, person.pending_cost_rows)
                  const listed = directory?.get(person.user), judged = months.get(person.user)
                  const entry: Partial<Person> | undefined = listed || judged ? { ...listed, ...judged } : undefined
                  // The gateway puts the limit that is closest to being reached first, as in
                  // Members. The saved limits stand in only until its verdict is there.
                  const applied = entry?.limits ?? []
                  const own = applied.find((l) => l.layer !== "group_pool" && l.period === "monthly")
                  const saved = entry?.limit_state === undefined ? limits?.get(person.user) : undefined
                  const limitVal = own ? own.limit / 1e6 : saved?.limit ?? null
                  const limitCurrency = own?.currency ?? saved?.currency ?? "USD"
                  const paused = entry?.limit_state === "paused" || limitVal === 0
                  const month = entry ? confirmedInCurrency(entry.spent, entry.pending_cost_rows ?? 0, limitCurrency) : null
                  const shared = applied.find((l) => l.layer === "group_pool")
                  const unread = saved?.unknown || !applied.length && entry?.limit_state === "unknown"
                  // What refuses requests now is said alone: beside it, a monthly limit that
                  // does not refuse has no color. Otherwise the limit that decides is named.
                  const refusing = applied.filter((l) => l.state === "reached")
                  const told = (refusing.length ? refusing : applied.slice(0, 1)).filter((l) => l !== own)
                  const quiet = refusing.length > 0 && own?.state !== "reached"
                  const ownNote = own && !quiet ? limitNote(t, own, adminGroup) : []
                  const others = told.flatMap((l) => limitNote(t, l, adminGroup))
                    .filter((n, i, all) => n.text !== ownNote[0]?.text && all.findIndex((m) => m.text === n.text) === i)
                  const notes: Note[] = unread ? [{ text: t("people.limitUnknown"), tone: "text-warning" }]
                    : paused ? [{ text: t("people.pausedSpend"), tone: "font-semibold text-destructive" }] : [...ownNote, ...others]
                  // The gateway says how full the limit is, held money included, as in Members.
                  const verdict = own && own.used_percent !== null ? { pct: own.used_percent, ...limitVerdict(t, own) } : null
                  // The part of this month that does not count, when the amount above holds it.
                  const ofIt = month !== null ? confirmedInCurrency(own?.not_counted, 0, limitCurrency) : null
                  const groupNames = entry?.groups ?? []
                  const share = top > 0 && usd !== null ? Math.min(100, Math.max(0, (usd / top) * 100)) : 0
                  return (
                    <TableRow key={person.user}>
                      <TableCell className="min-w-0 whitespace-normal">
                        <a className={cn(LINK, "block truncate font-semibold")} href={recordsPath({ user: person.user, from: overview.from, to: overview.to })}>
                          {person.name || person.user}
                        </a>
                        {entry?.groups_unknown ? (
                          <div className="truncate text-xs text-warning">{t("people.groupsUnknown")}</div>
                        ) : directory && groupNames.length > 0 && (
                          <div className="truncate text-xs text-muted-foreground" title={groupNames.map((name) => groupLabel(name, adminGroup)).join(" · ")}>
                            {groupLabel(groupNames[0], adminGroup)}
                            {groupNames.length > 1 && <span> +{groupNames.length - 1}</span>}
                          </div>
                        )}
                        {/* A phone has no room for the last column, but it says what is wrong. */}
                        {notes.map(({ text, tone }) => <div key={text} className={cn("text-xs break-keep wrap-anywhere sm:hidden", tone)}>{text}</div>)}
                      </TableCell>
                      <TableCell className="text-right tabular-nums">{formatCount(person.calls, locale)}</TableCell>
                      <TableCell className="text-right tabular-nums max-sm:pr-0">
                        <span className="font-semibold">{usd === null ? t("overview.amount_unknown") : formatUSD(usd)}</span>
                        {share > 0 && !verdict && (
                          <HairlineBar pct={share} tone="primary" className="mt-1 ml-auto w-20 sm:hidden" />
                        )}
                      </TableCell>
                      <TableCell className="hidden text-right whitespace-normal sm:table-cell">
                        <div className="flex flex-col items-end gap-1.5 text-xs">
                          {!unread && !paused && (limitVal !== null && limitVal > 0 ? <div className="flex flex-col items-end gap-1.5 tabular-nums">
                            <span className="text-muted-foreground">
                              {month !== null ? money(month, limitCurrency) : t("overview.amount_unknown")} / {money(limitVal, limitCurrency)}{quiet && verdict && ` · ${verdict.percent}`}
                            </span>
                            {verdict && !quiet && <>
                              <HairlineBar pct={verdict.pct} tone={verdict.bar} className="w-28" />
                              <span className={verdict.tone}>{[verdict.percent, ownNote[0]?.text].filter(Boolean).join(" ")}</span>
                            </>}
                            {own && !verdict && <span className={quiet ? "text-muted-foreground" : "text-warning"}>{t("people.usedUnknown")}</span>}
                            {!!own?.held && <span className="text-muted-foreground">{t("people.alsoHeld", money(own.held / 1e6, own.currency))}</span>}
                            {hasAmount(own?.not_counted) && <span className="text-muted-foreground">
                              {ofIt !== null ? t("people.ofItNotCounted", money(ofIt, limitCurrency)) : t("people.notCounted", moneySum(own.not_counted))}
                            </span>}
                          </div> : shared && !(others.length && told.includes(shared)) ? (
                            <span className="wrap-anywhere text-muted-foreground">{t("overview.members.shared_by", shared.label || groupLabel(shared.group ?? "", adminGroup))}</span>
                          ) : !others.length && <span className="text-muted-foreground">—</span>)}
                          {(unread || paused ? notes : others).map(({ text, tone }) => <span key={text} className={cn("break-keep wrap-anywhere", tone)}>{text}</span>)}
                        </div>
                      </TableCell>
                    </TableRow>
                  )
                })}
              </TableBody>
            </Table>
            {!showAll && rows.length > TOP_MEMBERS_SHOWN && (
              <Button variant="outline" className="mt-3" onClick={onShowAll}>
                {t("overview.members.show_all", formatCount(rows.length, locale))}
              </Button>
            )}
          </>
        )}
      </div>
    </section>
  )
}
