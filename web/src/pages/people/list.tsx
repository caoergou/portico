import * as React from "react"

import { CountFilter, ListFilters, type FilterField } from "@/components/filters"
import { Pager, PortalEmpty, SearchBox } from "@/components/portal"
import { StatusDot } from "@/components/status-dot"
import { MonthStart, Time, useNow, useRecentZone } from "@/components/time"
import { Button } from "@/components/ui/button"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { useIsMobile } from "@/hooks/use-mobile"
import { useI18n } from "@/i18n"
import { clientName, namesClient } from "@/lib/client-name"
import { usePanelAddress } from "@/components/side-panel"
import { keepInboxReturn } from "@/lib/inbox-return"
import { useLastGood, usePortal } from "@/lib/portal"
import { memberPath } from "@/lib/routes"
import { namedZone, UTC } from "@/lib/time"
import { useTime } from "@/lib/time-zone"
import { opensRow } from "@/lib/rows"
import { leftList, listPath, openPath, readView, useAddress, type ListView } from "./address"
import { belowName, directory, validQuota, type Group, type Person, type Quota } from "./data"
import { ChangeLimit, useLimitDiscard } from "./change-limit"
import { blockedReason, everyoneSummaryText } from "./limit-shared"
import { LastRefusal, MemberUsage, spentText, TestCost } from "./meter"
import type { GroupName } from "./service-writes"

const size = 50

/** The filters of the list, which live in the address. */
function useListView() {
  const address = useAddress().search
  const view = React.useMemo(() => readView(address), [address])
  const change = React.useCallback((next: Partial<ListView>) =>
    openPath(keepInboxReturn(listPath({ ...readView(window.location.search), page: 0, ...next })), true), [])
  // Defer filtering the rows, never the address a user may reload or share.
  const q = React.useDeferredValue(view.q)
  return { address, view: { ...view, q }, change, typed: view.q, search: (value: string) => change({ q: value }) }
}

// The first group, and how many more there are.
function Groups({ person: p, groupName }: { person: Person; groupName: GroupName }) {
  const { t } = useI18n()
  const names = (p.groups ?? []).map(groupName)
  return <>
    {names.length > 0 && <span title={names.join(" · ")}>{names[0]}{names.length > 1 && <span className="text-muted-foreground"> +{names.length - 1}<span className="sr-only"> {names.slice(1).join(" · ")}</span></span>}</span>}
    {p.groups_unknown ? <span className="block text-xs text-warning">{t("people.groupsUnknown")}</span>
      : !names.length && <span className="text-muted-foreground">{t("people.notInGroup")}</span>}
  </>
}

// A narrow list stacks each row, so its table roles are stated: changing display drops them.
function MemberRow({ person: p, now, groups, groupName, showBlockedReason, change }: {
  person: Person
  now: number
  groups: boolean
  groupName: GroupName
  showBlockedReason?: boolean
  change: () => void
}) {
  const { t } = useI18n()
  const name = p.name || p.user
  const reason = showBlockedReason ? blockedReason(t, p, groupName) : ""
  return (
    <TableRow role="row" data-row={p.user} className="*:whitespace-normal @max-4xl:flex @max-4xl:flex-wrap @max-4xl:items-center" onClick={(e) => { if (opensRow(e)) openPath(keepInboxReturn(memberPath(p.user))) }}>
      <TableCell role="cell" className="group/person min-w-0 @max-4xl:flex-1">
        <a data-row-main="" href={keepInboxReturn(memberPath(p.user))} data-member={p.user}
          className="flex max-w-full items-center rounded-sm font-semibold text-primary underline-offset-4 outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring"
          onKeyDown={(e) => {
            if (!["ArrowUp", "ArrowDown"].includes(e.key)) return
            e.preventDefault()
            const all = [...e.currentTarget.closest("tbody")!.querySelectorAll<HTMLElement>("[data-member]")]
            all[all.indexOf(e.currentTarget) + (e.key === "ArrowDown" ? 1 : -1)]?.focus()
          }}><span data-row-title="" className="truncate">{name}</span></a>
        <p title={belowName(p)} className="truncate text-xs text-muted-foreground group-focus-within/person:wrap-anywhere group-focus-within/person:whitespace-normal max-md:-mt-2">{belowName(p)}</p>
        {reason && <p className="text-xs font-semibold text-destructive" data-testid={`blocked-reason-${p.user}`}>{reason}</p>}
        {p.disabled && <StatusDot tone="muted" hollow className="text-xs text-muted-foreground" label={t("overview.state.disabled")} />}
      </TableCell>
      {groups && <TableCell role="cell" className="wrap-anywhere @max-4xl:order-3 @max-4xl:min-w-0 @max-4xl:flex-1 @max-4xl:pt-0 @max-4xl:pb-3.5 @max-4xl:pl-0 @max-4xl:text-xs">
        <Groups person={p} groupName={groupName} />
      </TableCell>}
      <TableCell role="cell" className="tabular-nums @max-4xl:order-2 @max-4xl:flex @max-4xl:w-full @max-4xl:items-baseline @max-4xl:justify-between @max-4xl:gap-4 @max-4xl:px-0 @max-4xl:pt-0 @4xl:text-right" data-testid={`member-spent-${p.user}`}>
        <span aria-hidden className="shrink-0 text-xs text-muted-foreground @4xl:hidden">{t("people.spentColumn")}</span>
        <div className="min-w-0 @max-4xl:text-right"><p className="font-semibold">{spentText(t, p)}</p><TestCost person={p} /></div>
      </TableCell>
      <TableCell role="cell" className="@max-4xl:order-2 @max-4xl:w-full @max-4xl:px-0 @max-4xl:pt-0 @4xl:ps-6" data-testid={`member-usage-${p.user}`}>
        <span aria-hidden className="text-xs text-muted-foreground @4xl:hidden">{t("people.limitColumn")}</span>
        <MemberUsage person={p} groupName={groupName} />
      </TableCell>
      <TableCell role="cell" className="text-muted-foreground @max-4xl:order-4 @max-4xl:pt-0 @max-4xl:pr-0 @max-4xl:pb-3.5 @max-4xl:text-xs @4xl:ps-4">
        <span className="sr-only @4xl:hidden">{t("people.lastRequest")} </span>
        {p.last_seen ? <Time form="relative" value={p.last_seen} now={now} zone="@4xl:hidden" className="max-md:after:right-0 max-md:after:-left-6" /> : t("people.neverUsed")}
        {p.last_refusal ? <LastRefusal refusal={p.last_refusal} className="@4xl:flex @max-4xl:ms-2" />
          : namesClient(p.last_client) && <span className="block text-xs @max-4xl:hidden">{clientName(p.last_client, t)}</span>}
      </TableCell>
      <TableCell role="cell" className="text-right @max-4xl:order-1">
        <Button variant="outline" size="sm" aria-haspopup="dialog" aria-label={t("member.changeFor", name)} data-change-limit={p.user} onClick={change}>{t("member.change")}</Button>
      </TableCell>
    </TableRow>
  )
}

/** The default for everyone in one line, with the way to its editor. */
function EveryoneDefault({ set, edit }: { set: boolean | undefined; edit: () => void }) {
  const { t } = useI18n()
  const read = usePortal<Quota>(set ? "/admin/api/limits/everyone" : null, 0, validQuota)
  const data = useLastGood(read)
  const unread = set === undefined || !!read.error
  // Until the amounts are read, nothing is said about them.
  const line = unread ? t("people.everyoneDefaultUnknown") : !set ? t("people.everyoneDefaultNone")
    : data && (everyoneSummaryText(t, data) ? t("people.everyoneDefaultSummary", everyoneSummaryText(t, data)) : t("people.everyoneDefaultNone"))
  return <>
    {line && <span className={unread ? "text-xs text-warning" : "text-xs text-muted-foreground"} data-testid="people-everyone-summary">{line}</span>}
    <Button variant="link" className="h-auto px-0" onClick={edit}>{t(set === false ? "people.setEveryone" : "people.everyoneDefaultEdit")}</Button>
  </>
}

/** Every member with their group, what they spent, their closest limit, and a way to change it. */
export function Members({ people, monthZone: zoneName = UTC, monthStart, everyoneLimitSet, groups, groupName, ssoAutoJoinNotice, page: scroller, openGroups }: {
  people: Person[]
  /** The zone whose month counts what was spent. */
  monthZone?: string
  /** When this month started, if that was not on its first day. */
  monthStart?: string
  everyoneLimitSet?: boolean
  groups: Group[]
  groupName: GroupName
  ssoAutoJoinNotice?: string
  /** What scrolls: the page around the list. */
  page: React.RefObject<HTMLDivElement | null>
  openGroups: () => void
}) {
  const { t } = useI18n()
  const { address, view, change, typed, search } = useListView()
  const { utc } = useTime()
  const now = useNow()
  const recentZone = useRecentZone(now)
  const discard = useLimitDiscard()
  const query = new URLSearchParams(address)
  const otherTask = query.has("panel") || query.has("budget")
  const limitPanel = usePanelAddress("limit", { search: otherTask ? "" : address, scroller, ask: discard.ask })
  const editing = limitPanel.id ? people.find((p) => p.user === limitPanel.id) : undefined
  const closeLimit = limitPanel.close
  React.useEffect(() => {
    if (limitPanel.id && !editing) closeLimit()
  }, [limitPanel.id, editing, closeLimit])
  const [savedNotice, setSavedNotice] = React.useState("")
  const monthZone = namedZone(zoneName)
  const spentColumn = t("time.in_zone", t("people.spentColumn"), monthZone)
  const top = React.useRef<HTMLDivElement>(null)
  const filtered = React.useMemo(() => directory(people, view.group, view.q, groupName), [people, view.group, view.q, groupName])
  const groupNames = React.useMemo(
    () => [...new Set([...groups.map((g) => g.name), ...people.flatMap((p) => p.groups ?? [])])].sort(),
    [groups, people],
  )
  // One group for everybody tells nothing.
  const [first] = people
  const groupColumn = people.some((p) => p.groups_unknown || p.groups?.length !== 1 || p.groups[0] !== first.groups?.[0])
  const limited = (...states: Person["limit_state"][]) => filtered.filter((p) => !p.disabled && states.includes(p.limit_state))
  const blockedRows = limited("paused", "reached")
  const unknownLimitCount = filtered.filter((p) => !p.disabled && p.limit_state === "unknown").length
  const segments = new Map([
    ["all", { label: t("status.all"), rows: filtered }],
    ["blocked", { label: t("people.blocked"), rows: blockedRows }],
    ["near", { label: t("people.nearOrReached"), rows: limited("near", "reached") }],
    ["unlimited", { label: t("people.unlimited"), rows: limited("none", "exempt") }],
    ["unused", { label: utc && monthZone === UTC ? t("people.unused") : t("time.in_zone", t("people.unused"), monthZone), rows: filtered.filter((p) => !p.calls) }],
    ["disabled", { label: t("overview.state.disabled"), rows: filtered.filter((p) => p.disabled) }],
  ])
  const segment = segments.has(view.show) ? view.show : "all"
  const rows = segments.get(segment)!.rows
  const index = Math.min(view.page, Math.max(0, Math.ceil(rows.length / size) - 1))
  const uncovered = everyoneLimitSet === false ? people.filter((p) => !p.disabled && p.limit_state === "none").length : 0
  const phone = useIsMobile()
  const options = [...segments].map(([id, item]) => ({ id, label: item.label, count: String(item.rows.length) }))
  const fields: FilterField[] = []
  if (phone) {
    // The sheet uses the empty value for All so it never shows up as an active filter.
    const [all, ...states] = options
    fields.push({
      id: "show", kind: "choice", label: t("people.status"), value: segment === "all" ? "" : segment,
      none: `${all.label} · ${all.count}`,
      options: states.map(({ id, label, count }) => ({ value: id, label, note: count })),
    })
  }
  if (groupNames.length || view.group) fields.push({
    id: "group", kind: "choice", label: t("overview.members.group"), value: view.group,
    options: groupNames.map((g) => ({ value: g, label: groupName(g) })),
  })

  // Back shows the list as it was left, with the focus on the member that was opened.
  React.useEffect(() => {
    const { path, scroll, member } = leftList
    leftList.member = ""
    if (member && path === listPath(readView(window.location.search)) && scroller.current) {
      top.current?.querySelector<HTMLElement>(`[data-member="${CSS.escape(member)}"]`)?.focus({ preventScroll: true })
      scroller.current.scrollTo?.({ top: scroll })
    }
  }, [scroller])
  const leave = (e: React.SyntheticEvent) => {
    leftList.path = listPath(readView(window.location.search))
    leftList.scroll = scroller.current?.scrollTop ?? 0
    leftList.member = (e.target as Element).closest("tr")?.getAttribute("data-row") ?? ""
  }

  return <section ref={top} className="scroll-mt-20 space-y-3 max-md:space-y-2" data-state={people.length ? "ready" : "empty"}>
    <ListFilters
      search={<SearchBox fill label={t(phone ? "people.searchShort" : "people.search")} value={typed} onChange={search} />}
      lead={!phone && <CountFilter value={segment} choose={(show) => change({ show })} options={options} />}
      fields={fields}
      change={(id, value) => change(id === "show" ? { show: value } : { group: value })}
      clear={() => change(phone ? { show: "", group: "" } : { group: "" })}
    />
    <p role="status" data-testid="people-limit-saved" className={savedNotice ? "text-sm text-success" : "sr-only"}>{savedNotice}</p>
    {segment === "blocked" && unknownLimitCount > 0 && (
      <p role="status" className="text-xs text-warning" data-testid="people-blocked-unknown">
        {unknownLimitCount === 1 ? t("people.blockedUnknownWarningOne") : t("people.blockedUnknownWarning", unknownLimitCount)}
      </p>
    )}
    {people.length > 0 && <p className="flex flex-wrap items-center gap-x-3" data-testid={uncovered > 0 ? "people-no-limit" : "people-everyone-default"}>
      {uncovered > 0 && <StatusDot tone="warn" className="text-warning" label={uncovered === 1 ? t("people.unlimitedCountOne") : t("people.unlimitedCount", uncovered)} />}
      <EveryoneDefault set={everyoneLimitSet} edit={openGroups} />
    </p>}
    {ssoAutoJoinNotice && <p className="text-xs text-muted-foreground" data-testid="people-sso-hint">{ssoAutoJoinNotice}</p>}
    <MonthStart at={monthStart} />
    {!rows.length ? <PortalEmpty title={segment === "blocked" ? (unknownLimitCount > 0 ? (unknownLimitCount === 1 ? t("people.blockedUnknownWarningOne") : t("people.blockedUnknownWarning", unknownLimitCount)) : t("people.blockedNone")) : people.length ? t("people.unavailable") : t("overview.members.none")} /> :
      <div className="@container" onClickCapture={leave}>
        {/* A stacked list has no column headers, so the month names its zone above it. */}
        <p aria-hidden className="text-xs text-muted-foreground @4xl:hidden">{spentColumn}</p>
        <Table role="table" className="table-fixed tabular-nums @max-4xl:block">
          <TableHeader role="rowgroup" className="@max-4xl:sr-only"><TableRow role="row">
            <TableHead role="columnheader">{t("overview.members.person")}</TableHead>
            {groupColumn && <TableHead role="columnheader" className="w-1/8">{t("member.group")}</TableHead>}
            <TableHead role="columnheader" className="w-1/6 whitespace-normal @4xl:text-right">{spentColumn}</TableHead>
            <TableHead role="columnheader" className="w-1/4 @4xl:ps-6">{t("people.limitColumn")}</TableHead>
            <TableHead role="columnheader" className="w-1/7 whitespace-normal @4xl:ps-4">{t("time.in_zone", t("people.lastRequest"), recentZone)}</TableHead>
            <TableHead role="columnheader" className="w-32"><span className="sr-only">{t("member.change")}</span></TableHead>
          </TableRow></TableHeader>
          <TableBody role="rowgroup" className="@max-4xl:block">{rows.slice(index * size, (index + 1) * size).map((p) =>
            <MemberRow key={p.user} person={p} now={now} groups={groupColumn} groupName={groupName} showBlockedReason={segment === "blocked"} change={() => { setSavedNotice(""); limitPanel.select(p.user) }} />)}</TableBody>
        </Table>
      </div>}
    <Pager total={rows.length} page={index} size={size} onPage={(value) => { change({ page: value }); top.current?.scrollIntoView() }} />
    <ChangeLimit
      user={editing?.user}
      name={editing ? editing.name || editing.user : ""}
      groupName={groupName}
      limitsZone={zoneName}
      saved={() => setSavedNotice(t("people.saved"))}
      close={limitPanel.close}
      discard={discard}
      returnFocus={(id) => top.current?.querySelector<HTMLElement>(`[data-change-limit="${CSS.escape(id)}"]`)}
    />
  </section>
}
