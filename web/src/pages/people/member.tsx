import * as React from "react"
import { ArrowLeft } from "lucide-react"

import { BillingGroupField, type BillingGroupWork } from "@/components/billing-group-field"
import { Row } from "@/components/facts"
import { Heading } from "@/components/heading"
import { PortalEmpty, PortalErrorView, PortalLoading, PortalPage } from "@/components/portal"
import { usePageLeave } from "@/lib/use-page-leave"
import { usePanelAddress } from "@/components/side-panel"
import { StatusDot } from "@/components/status-dot"
import { MonthStart, Time, useNow } from "@/components/time"
import { Button } from "@/components/ui/button"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { useI18n } from "@/i18n"
import { inboxReturnFrom, keepInboxReturn } from "@/lib/inbox-return"
import { SessionContext, useLastGood, usePortal } from "@/lib/portal"
import { namedZone } from "@/lib/time"
import { cn } from "@/lib/utils"
import { GrantRow, groupSource, Keys, MemberGroups } from "./access"
import { Holds } from "./actions"
import { leftList, memberIn, useAddress } from "./address"
import { ChangeLimit, limitLines, missingRates, periodLimit, phrase, useLimitDiscard } from "./change-limit"
import {
  amountPair, belowName, formatPoolMicros, formPeriods, groupLimits, validBudgetPools, validEntitlements, validKeys, validMemberAccess, validPeople, validServices,
  type BudgetPool, type Entitlements, type Group, type Key, type MemberAccess, type MemberLimit, type People, type Person, type Service,
} from "./data"
import { laterModels } from "./group-models"
import { MemberMenu, PauseAction, RestoreAction, type ResetGuard } from "./member-menu"
import { MemberModels } from "./member-models"
import { CallerSources } from "./caller-sources"
import { limitVerdict, MemberUsage, MissingCosts, spentText, TestCost } from "./meter"
import { SidePanel } from "./panel"
import { memberLimitsPath, policyPath, validPolicy, type Level, type LevelName, type MemberPolicy, type PolicyPeriod } from "./policy"
import { useGroupNames, type GroupName } from "./service-writes"
import { SignIns, useSignIns } from "./sign-ins"

const linkClass = "inline-flex items-center text-primary underline-offset-4 hover:underline"

/** What one level says about a period. The level that decides is bold, and one that is passed over is struck. */
function LevelCell({ level, name, row, noGroup, groupName }: { level: Level; name: LevelName; row: PolicyPeriod; noGroup?: boolean; groupName: GroupName }) {
  const { t } = useI18n()
  const applies = row.source === name
  // An older version did not keep the personal limits it paused; a group is unknown when it could not be read.
  if (level.status === "unknown") return <span className="text-warning">{t(name === "person" ? "member.notKnown" : "member.unread")}</span>
  if (level.status === "none") return <span className="text-muted-foreground">{t(name === "person" ? "member.noPersonal" : noGroup ? "people.notInGroup" : "people.none")}</span>
  if (level.status === "unlimited") return <span className="font-semibold">{t("member.chooseNone")}</span>
  return level.limits.map((l) => {
    const amount = level.status === "paused" && l.amount === 0 ? t("member.pausedLevel") : formatPoolMicros(l.amount, l.currency)
    return <span key={l.currency} className="block">
      <span className={applies ? "font-semibold" : row.source === "unknown" ? undefined : "text-muted-foreground line-through"}>{amount}</span>
      {!applies && row.source !== "unknown" && <span className="sr-only">{t("member.notUsed")}</span>}
      {l.group && <span className="text-xs text-muted-foreground"> {groupName(l.group)}</span>}
    </span>
  })
}

function Levels({ user, policy, groupName }: { user: string; policy: MemberPolicy; groupName: GroupName }) {
  const { t } = useI18n()
  const inEffect = t(policy.paused ? "member.afterResume" : "member.inEffect")
  const heads = [t("people.fromPersonal"), t("member.groupEach"), t("member.everyoneEach")]
  const noGroup = !policy.groups.length && !policy.groups_unknown
  const label = (text: string) => <span aria-hidden className="max-w-2/3 shrink-0 text-xs text-muted-foreground @4xl:hidden">{text}</span>
  return (
    <div className="@container"><Table role="table" className="tabular-nums @max-4xl:block" data-testid="limit-levels">
      <TableHeader role="rowgroup" className="@max-4xl:sr-only"><TableRow role="row">
        {[t("member.period"), ...heads].map((text) => <TableHead key={text} role="columnheader">{text}</TableHead>)}
        <TableHead role="columnheader" className="text-right">{inEffect}</TableHead>
      </TableRow></TableHeader>
      <TableBody role="rowgroup" className="@max-4xl:block">{formPeriods.map((period) => {
        const row = policy.periods.find((p) => p.period === period)!
        const line = "@max-4xl:order-1 @max-4xl:flex @max-4xl:w-full @max-4xl:items-baseline @max-4xl:justify-between @max-4xl:gap-4 @max-4xl:px-0 @max-4xl:py-0.5"
        const cells = [["person", row.personal], ["group", row.group], ["everyone", row.everyone]] as const
        return <TableRow key={period} role="row" className="hover:bg-transparent *:align-baseline *:whitespace-normal @max-4xl:flex @max-4xl:flex-wrap @max-4xl:items-baseline @max-4xl:py-2">
          <TableCell role="cell" className="@max-4xl:flex-1 @max-4xl:p-0 @max-4xl:font-semibold">{t(`people.${period}`)}</TableCell>
          {cells.map(([name, level], i) => <TableCell key={name} role="cell" className={line}>
            {label(heads[i])}<span className="@max-4xl:text-right"><LevelCell level={level} name={name} row={row} noGroup={name === "group" && noGroup} groupName={groupName} /></span>
          </TableCell>)}
          <TableCell role="cell" className="text-right @max-4xl:p-0">
            <span className="sr-only @4xl:hidden">{inEffect} </span>
            <span className={row.source === "unknown" ? "text-warning" : row.in_effect.length ? "font-semibold" : "text-muted-foreground"}>{periodLimit(t, policy, period)}</span>
            {row.in_effect.filter((l) => l.state !== "paused").map((l) => <Use key={l.currency} user={user} limit={l} />)}
          </TableCell>
        </TableRow>
      })}</TableBody>
    </Table></div>
  )
}

/** What was used of a limit, as one small line. */
function Use({ user, limit: l }: { user: string; limit: MemberLimit }) {
  const { t } = useI18n()
  const { percent, word, tone } = limitVerdict(t, l)
  return <>
    {l.spent === null || l.held === null ? <span className="block text-xs text-warning">{t("people.usedUnknown")}</span>
      : <span className={cn("block text-xs", tone)}>{[t("member.used", formatPoolMicros(l.spent + l.held, l.currency)), percent, word].filter(Boolean).join(" · ")}</span>}
    {l.unpriced_requests > 0 && <span className="block text-xs text-muted-foreground"><MissingCosts user={user} limit={l} /></span>}
  </>
}

/** The shared group limits, which apply beside the member's own. */
function Shared({ user, rows, groups, groupName }: { user: string; rows: MemberLimit[] | null; groups: Group[]; groupName: GroupName }) {
  const { t } = useI18n()
  if (!rows) return <Row label={t("member.alsoLimited")} testId="shared-limits"><p className="text-warning">{t("member.sharedUnread")}</p></Row>
  if (!rows.length) return null
  return <Row label={t("member.alsoLimited")} testId="shared-limits">
    <ul className="min-w-0 flex-1 space-y-3">{[...new Set(rows.map((l) => l.group ?? ""))].map((id) => {
      const group = groups.find((g) => g.name === id)
      return <li key={id} className="flex flex-wrap items-baseline justify-between gap-x-4">
        <div className="min-w-0 tabular-nums">
          <p>{t("member.sharedLimit", groupName(id))}<span className="text-muted-foreground"> · {!group || group.members_unknown ? t("member.togetherUnknown") : group.members.length === 1 ? t("member.togetherOne") : t("member.together", group.members.length)}</span></p>
          {formPeriods.flatMap((period) => rows.filter((l) => l.group === id && l.period === period)).map((l) => <p key={l.period} className="text-muted-foreground">
            {l.spent === null || l.held === null ? <>{phrase(t(`people.${l.period}`), t("people.limitOf", formatPoolMicros(l.limit, l.currency)))} · <span className="text-warning">{t("people.usedUnknown")}</span></>
              : phrase(t(`people.${l.period}`), amountPair(l.spent + l.held, l.limit, l.currency))}
            {limitVerdict(t, l).word && <span className={limitVerdict(t, l).tone}> {limitVerdict(t, l).word}</span>}
            {l.unpriced_requests > 0 && <> · <MissingCosts user={user} limit={l} /></>}
          </p>)}
        </div>
        <a className={linkClass} href={groupLimits(id, "pool")} aria-label={t("member.viewGroupOf", groupName(id))}>{t("member.viewGroup")}</a>
      </li>
    })}</ul>
  </Row>
}

const each = { monthly: "member.eachMonthly", weekly: "member.eachWeekly", daily: "member.eachDaily" } as const

/** What limits a member who is in no group, level by level as the gateway decided it. */
function withoutGroup(t: ReturnType<typeof useI18n>["t"], policy: MemberPolicy) {
  const decided = policy.periods.filter((p) => p.in_effect.length)
  if (policy.periods.some((p) => p.source === "unknown")) return t("member.limitsNotKnown")
  if (!decided.length) return t(policy.periods.some((p) => p.source === "person") ? "member.noGroupFree" : "member.noGroupNothing")
  const lines = decided.map((p) => t("member.limitFrom", phrase(t(`people.${p.period}`), periodLimit(t, policy, p.period)), t(p.source === "person" ? "people.fromPersonal" : "people.everyoneTitle"))).join(" · ")
  return t(policy.paused ? "member.returns" : "member.noGroupLimits", lines)
}

/** The member's groups, how they joined and what each gives. */
function MemberGroupList({ person: p, policy, groups, groupName }: { person: Person; policy?: MemberPolicy; groups: Group[]; groupName: GroupName }) {
  const { t } = useI18n()
  // Both facts are the gateway's answer for the group, not derived from its grants.
  function gives(g: Group) {
    const a = g.access, n = a?.models.length
    const models = !a ? t("people.modelsUnread") : a.all_models ? t("people.models") : !n ? laterModels(a, t).join(" · ") || t("member.noModels") : n === 1 ? t("member.modelCountOne") : t("member.modelCount", n)
    const own = g.member_limits?.filter((l) => l.layer === "group")
    const limits = !own ? [t("people.limitUnknown")] : own.some((l) => l.amount === 0) ? [t("member.defaultPaused")]
      : formPeriods.flatMap((period) => own.filter((l) => l.period === period)).map((l) => t(each[l.period], formatPoolMicros(l.amount, l.currency)))
    return t("member.gives", [models, ...(limits.length ? limits : [t("member.noDefault")])].join(" · "))
  }
  return <div className="min-w-0 flex-1 space-y-2 wrap-anywhere">
    {(p.groups ?? []).map((id) => {
      const group = groups.find((g) => g.name === id)
      const joined = groupSource(t, p, id)
      return <div key={id}>
        <p><a href={groupLimits(id, "limits")} className={cn(linkClass, "font-semibold")}>{groupName(id)}</a>{joined && <span className="text-xs text-muted-foreground"> {joined}</span>}</p>
        {group && <p className="text-xs text-muted-foreground tabular-nums">{gives(group)}</p>}
      </div>
    })}
    {p.groups_unknown ? <div>
      <StatusDot tone="warn" className="text-warning" label={t("people.groupsUnknown")} />
      <p className="text-xs text-muted-foreground">{t("people.groupsUnknownHint")}</p>
    </div> : !p.groups?.length && <div>
      <p>{t("people.notInGroup")}</p>
      {policy && <p className="text-xs text-muted-foreground tabular-nums">{withoutGroup(t, policy)}</p>}
    </div>}
  </div>
}

type Session = { principal: { user: string } }
const validSession = (s: Session) => typeof s?.principal?.user === "string"
const validAuth = (a: { password?: boolean }) => !!a && typeof a === "object" && (a.password === undefined || typeof a.password === "boolean")

export function MemberPage({ user }: { user: string }) {
  const { t } = useI18n()
  const session = React.useContext(SessionContext)
  const people = usePortal<People>("/admin/api/people", 0, validPeople)
  // Keep an open member page and any unsaved billing group choice mounted when a later reload fails.
  const [retained, setRetained] = React.useState<{ session: typeof session; data: People }>()
  if (people.data && (people.data !== retained?.data || session !== retained.session)) {
    setRetained({ session, data: people.data })
  }
  const list = people.data ?? (retained?.session === session ? retained?.data : undefined)
  const person = list?.people.find((p) => p.user === user)
  const { search } = useAddress()
  const inboxBack = inboxReturnFrom(search)
  const back = <a className={linkClass} href={inboxBack ?? leftList.path}><ArrowLeft aria-hidden className="me-1.5 size-4" />{t(inboxBack ? "inbox.back" : "nav.people")}</a>
  if (person) return <Page key={user} person={person} everyone={list!.people} back={back} monthStart={list!.month_start} period={list!.usage_period} peopleError={people.error} reloadPeople={people.reload} />
  return <PortalPage testId="member-page" title={t("nav.people")}>
    {people.loading || people.refreshing ? <PortalLoading /> : people.error ? <PortalErrorView error={people.error} retry={people.reload} />
      : <PortalEmpty testId="member-missing" title={t("member.missing")}>{back}</PortalEmpty>}
  </PortalPage>
}

function Page({ person: p, everyone, back, monthStart, period, peopleError, reloadPeople }: { person: Person; everyone: Person[]; back: React.ReactNode; monthStart?: string; period?: People["usage_period"]; peopleError?: Error | null; reloadPeople: () => void }) {
  const { t } = useI18n()
  const now = useNow()
  const access = usePortal<Entitlements>("/admin/api/entitlements", 0, validEntitlements)
  const pools = usePortal<{ pools: BudgetPool[] }>("/admin/api/budget-pools", 0, validBudgetPools)
  const self = usePortal<Session>("/portal/api/me", 0, validSession)
  const auth = usePortal<{ password?: boolean }>("/auth/info", 0, validAuth)
  const read = usePortal<MemberPolicy>(policyPath(p.user), 0, validPolicy)
  const keysPath = "/admin/api/people/" + encodeURIComponent(p.user) + "/keys"
  const keys = usePortal<{ keys: Key[] }>(keysPath, 0, validKeys)
  const services = usePortal<{ service_accounts: Service[] }>("/admin/api/service-accounts", 0, validServices)
  const ownedServices = React.useMemo(
    () => (services.data?.service_accounts ?? []).filter((s) => !s.disabled && s.owner === p.user),
    [services.data, p.user],
  )
  // A new read replaces the limits on screen when it arrives, not before.
  const policy = useLastGood(read)
  // The directory can be cached. Use the policy snapshot for the same limit
  // in the meter and the table, keeping the gateway's choice of closest limit.
  const closest = p.limits?.[0]
  const current = closest && policy?.periods.find(row => row.period === closest.period)?.in_effect.find(
    l => l.layer === closest.layer && l.currency === closest.currency && l.group === closest.group,
  )
  const usable = usePortal<MemberAccess>("/admin/api/people/" + encodeURIComponent(p.user) + "/models", 0, validMemberAccess)
  const models = useLastGood(usable)
  const signIns = useSignIns(p.user)
  const pageRef = React.useRef<HTMLDivElement>(null)
  const triggers = React.useRef<Record<string, HTMLButtonElement | null>>({})
  const { pathname, search } = useAddress()
  const [savingGroups, setSavingGroups] = React.useState(false)
  const [billing, setBilling] = React.useState<BillingGroupWork>()
  const [reset, setReset] = React.useState<ResetGuard>()
  // The panels of this page open over the field and keep its choice.
  const leavesMember = React.useCallback((url: URL | Location) => memberIn(url.pathname) !== p.user, [p.user])
  const askSaving = savingGroups ? (go: () => void) => { if (window.confirm(t("people.leaveSaving"))) go() } : undefined
  // Only one guard can hold a navigation. Leaving the member can lose both
  // the billing choice and a reset link. Switching panels loses only the link.
  const askBilling = billing?.busy || billing?.dirty ? (go: () => void) => {
    if (!window.confirm(t(billing.busy ? "people.leaveSaving" : "people.leaveTitle"))) return
    if (reset) reset.ask(go)
    else go()
  } : undefined
  usePageLeave("people", askSaving, "panel")
  usePageLeave("people", askBilling, leavesMember)
  usePageLeave("people", reset?.ask, askBilling ? url => !leavesMember(url) && (url.pathname !== pathname || url.search !== search) : "dialog")
  const discard = useLimitDiscard()
  const memberPanel = usePanelAddress("panel", { search, scroller: pageRef, ready: !access.loading && !read.loading && !keys.loading, ask: askSaving ?? discard.ask })
  const panel = memberPanel.id === "limit" || memberPanel.id === "groups" ? memberPanel.id : undefined
  const closeMemberPanel = memberPanel.close
  React.useEffect(() => {
    if (memberPanel.id && !panel) closeMemberPanel()
  }, [memberPanel.id, panel, closeMemberPanel])
  const [notice, setNotice] = React.useState("")
  const groups = access.data?.groups ?? noGroups
  const grants = React.useMemo(() => access.data?.grants.filter((g) => g.user === p.user) ?? [], [access.data, p.user])
  const { names, groupName } = useGroupNames(pools.data?.pools)
  const peopleNames = React.useMemo(() => new Map(everyone.map((x) => [x.user, x.name || x.email || x.user])), [everyone])
  const name = p.name || p.user
  const zone = policy && namedZone(policy.timezone)
  const reloadLimits = () => { read.reload(); reloadPeople() }

  return (
    <PortalPage ref={pageRef} testId="member-page" title={name} actions={<>
      <Button asChild variant="outline"><a href={"/traces?" + new URLSearchParams({ user: p.user, range: "all" })}>{t("overview.flow.view")}</a></Button>
      <MemberMenu
        person={p}
        policy={policy}
        self={self.data?.principal.user}
        password={auth.data?.password === true}
        onResetGuard={setReset}
        ownedServices={services.data ? ownedServices : undefined}
        servicesLoading={services.loading}
        servicesError={services.error}
        reloadServices={services.reload}
        reloadPolicy={read.reload}
        done={(act) => { reloadLimits(); keys.reload(); usable.reload(); signIns.reload(); if (act === "offboard" || act === "restore") services.reload(); setNotice(t("people.saved")) }}
      />
    </>}>
      <div className="space-y-8">
        <div className="space-y-3">
          <div>
            {back}
            <p data-testid="member-identity" className="mt-1 text-muted-foreground wrap-anywhere">
              {[belowName(p), p.admin && t("member.admin"), t(p.disabled ? "overview.state.disabled" : "people.active"), p.joined && t(howJoined[p.joined])].filter(Boolean).join(" · ")}
              {p.added_at && <> · {t("member.added")} <Time form="relative" value={p.added_at} /></>}
            </p>
          </div>
          {peopleError && <PortalErrorView error={peopleError} retry={reloadPeople} />}
          {/* Without these reads the menu leaves out actions, so it says why. */}
          {self.error && <PortalErrorView message={t("member.menuIncomplete")} error={self.error} retry={self.reload} />}
          {auth.error && <PortalErrorView message={t("member.menuIncomplete")} error={auth.error} retry={auth.reload} />}
          <p role="status" className={notice ? "text-success" : "sr-only"}>{notice}</p>
          {p.disabled && <Notice tone="muted" testId="member-disabled" text={t("member.disabled")}>
            {self.data && self.data.principal.user !== p.user && <RestoreAction user={p.user} prompt={t("people.restoreNote", name)} done={() => { reloadLimits(); usable.reload() }} />}
          </Notice>}
          {policy?.paused && <Notice tone="bad" testId="member-paused" text={t("member.paused")} note={policy.limits ? t("member.returns", limitLines(t, policy)) : t("member.pausedReview")}>
            {policy.limits ? <PauseAction user={p.user} revision={policy.revision} pause={false} done={reloadLimits} reload={read.reload} />
              : <Button ref={(el) => { triggers.current.review = el }} variant="outline" aria-haspopup="dialog" onClick={() => memberPanel.select("limit", "review")}>{t("member.review")}</Button>}
          </Notice>}
        </div>

        <section className="space-y-3" data-testid="member-limits">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <Heading level={2}>{zone ? t("time.in_zone", t("member.limits"), zone) : t("member.limits")}</Heading>
            <Button ref={(el) => { triggers.current.limit = el }} variant={panel ? "outline" : "default"} aria-haspopup="dialog" onClick={() => memberPanel.select("limit", "limit")}>{t("member.change")}</Button>
          </div>
          {!policy?.paused && <MemberUsage person={current ? { ...p, limits: [current] } : p} large groupName={groupName} />}
          {/* The meter counts held money, another period or a whole group. This is the person's own month. */}
          {(!!p.limits?.length || policy?.paused) && <p className="text-muted-foreground tabular-nums" data-testid="member-spent">{t("member.ownSpent", spentText(t, p))}</p>}
          <TestCost person={p} />
          <MonthStart at={monthStart} />
          {period && <CallerSources user={p.user} {...period} />}
          {policy ? <>
            <Levels user={p.user} policy={policy} groupName={groupName} />
            <div className="text-xs text-muted-foreground">
              <p>{t("member.order")}</p>
              {policy.groups.length > 1 && <p>{t("member.highest")}</p>}
              <p>{t("member.keyLimits")}</p>
            </div>
            {policy.missing_exchange_rates.length > 0 && <p className="text-warning">{missingRates(t, policy)} <a href={keepInboxReturn("/settings")} className={linkClass}>{t("member.setRate")}</a></p>}
            <div className="border-t empty:hidden"><Shared user={p.user} rows={policy.shared} groups={groups} groupName={groupName} /></div>
          </> : read.error ? <PortalErrorView error={read.error} retry={read.reload} /> : <PortalLoading />}
          <Holds path={memberLimitsPath(p.user) + "/holds"} onReleased={reloadLimits} />
        </section>

        <section>
          <Heading level={2} className="border-b pb-2">{t("member.access")}</Heading>
          {access.loading ? <PortalLoading /> : access.data ? (
            <Row label={t("member.group")} testId="member-groups">
              <MemberGroupList person={p} policy={policy} groups={groups} groupName={groupName} />
              <Button ref={(el) => { triggers.current.groups = el }} variant="link" className="-my-2 px-0" aria-haspopup="dialog" aria-label={t("member.manageGroups")} onClick={() => memberPanel.select("groups", "groups")}>{t("member.manage")}</Button>
            </Row>
          ) : <PortalErrorView error={access.error} retry={access.reload} />}
          {/* Not part of the answer above: a failed read of the groups must not take an unsaved choice away. */}
          {!access.loading && <Row label={t("billing.assignLabel")} testId="member-billing-group">
            <BillingGroupField callerId={p.user} groups={access.data?.groups} groupName={groupName}
              // The list of members has no revision. These writes move the one of the account.
              accountRevision={JSON.stringify([p.disabled, p.groups])} onWork={setBilling} />
          </Row>}
          {access.data && <>
            <Row label={t("member.models")}>{models ? <MemberModels person={p} access={models} entitlements={access.data} groupName={groupName} />
              : usable.error ? <PortalErrorView error={usable.error} retry={usable.reload} /> : <p className="text-muted-foreground">{t("shell.loading")}</p>}</Row>
            <Row label={t("member.extra")} testId="member-grants">
              {grants.length ? <div className="-my-3 min-w-0 flex-1 divide-y">{grants.map((g) =>
                <GrantRow key={g.revision} grant={g} name={name} peopleNames={peopleNames} reload={() => { access.reload(); usable.reload() }} />)}</div>
                : <p className="text-muted-foreground">{t("member.none")}</p>}
            </Row>
          </>}
        </section>

        <section data-testid="member-keys">
          <Heading level={2} className="border-b pb-2">{t("people.keys")}</Heading>
          <div className="divide-y border-b *:py-3">
            {p.config_keys?.map((key) => <p key={key}>{t("people.config", key)}</p>)}
            {keys.loading ? <PortalLoading /> : keys.data ? (keys.data.keys.length > 0 || !p.config_keys?.length) && <Keys keys={keys.data.keys} path={keysPath} now={now} reload={() => { keys.reload(); signIns.reload() }} />
              : <PortalErrorView error={keys.error} retry={keys.reload} />}
          </div>
        </section>

        <SignIns user={p.user} read={signIns} revoked={keys.reload} name={name}
          everywhere={p.disabled || !self.data ? undefined : self.data.principal.user === p.user ? "others" : "all"} />
      </div>

      <ChangeLimit
        user={panel === "limit" ? p.user : undefined}
        name={name}
        groupName={groupName}
        saved={() => { reloadLimits(); setNotice(t("people.saved")) }}
        close={memberPanel.close}
        discard={discard}
        returnFocus={() => (memberPanel.trigger === "review" && triggers.current.review?.isConnected ? triggers.current.review : triggers.current.limit)}
      />
      <SidePanel
        open={panel === "groups"}
        close={() => { if (!savingGroups) memberPanel.select("") }}
        title={t("member.groupsOf", name)}
        description={belowName(p)}
        returnFocus={() => triggers.current.groups}
      >
        <div className="min-h-0 overflow-y-auto p-4 wrap-anywhere">
          {panel === "groups" && (access.loading ? <PortalLoading /> : access.error ? <PortalErrorView error={access.error} retry={access.reload} />
            : <MemberGroups onSaving={setSavingGroups} person={p} self={self.data?.principal.user} groups={groups} groupNames={names} onChanged={() => { access.reload(); pools.reload(); usable.reload(); reloadLimits() }} />)}
        </div>
      </SidePanel>
    </PortalPage>
  )
}

const noGroups: Group[] = []
const howJoined = { config: "member.fromConfig", local_account: "member.fromLocal", single_sign_on: "member.fromSignIn" } as const

/** A state of the whole member, above everything else, with the way out of it. */
function Notice({ tone, text, note, testId, children }: { tone: "bad" | "muted"; text: string; note?: string; testId: string; children: React.ReactNode }) {
  return <div data-testid={testId} className={cn("flex flex-wrap items-center justify-between gap-x-6 gap-y-2 rounded-lg p-3", tone === "bad" ? "bg-destructive-soft" : "bg-muted")}>
    <div className="min-w-0 flex-1 basis-60">
      <p className={cn("font-semibold", tone === "bad" && "text-destructive")}>{text}</p>
      {note && <p className="tabular-nums">{note}</p>}
    </div>
    {children}
  </div>
}
