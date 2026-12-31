import * as React from "react"
import { X } from "lucide-react"

import { Heading } from "@/components/heading"
import { HairlineBar } from "@/components/hairline-bar"
import { PortalEmpty, PortalErrorView } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { Sheet, SheetClose, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { useI18n } from "@/i18n"
import { money } from "@/lib/currency"
import { cn } from "@/lib/utils"
import { usePortal } from "@/lib/portal"
import { selectOnArrow } from "@/lib/select-on-arrow"
import { usePageLeave } from "@/lib/use-page-leave"
import { FamilyCount } from "../models/model-list"
import { Grants } from "./access"
import { Limits, SharedPoolLimits } from "./actions"
import {
  amountPair, formPeriods, formatPoolMicros, groupPoolMeters, permissionLabel,
  type BudgetPool, type Entitlements, type Group, type People, type PoolMeter, type Quota,
} from "./data"
import { GroupModels, groupModels, laterModels, type LeaveGuard, type ModelAccess } from "./group-models"
import { DiscardDraftDialog } from "./limit-shared"
import { SharedLimitUse } from "./shared-use"
import { formatPeopleGroupLabel, isVisibleBuiltInGroup } from "./service-writes"

const budgetModes = ["limits", "pool"] as const
export type BudgetMode = (typeof budgetModes)[number]
export type BudgetTarget = { kind: "budget"; group: Group; mode: BudgetMode }
export type ModelTarget = { kind: "models"; group: Group }
export type GroupTarget = BudgetTarget | ModelTarget

export function isGroupTarget(value: unknown): value is GroupTarget {
  return !!value && typeof value === "object" && "kind" in value && (value.kind === "budget" || value.kind === "models")
}

// Rounded down like the gateway's own percentage: 99.9% used is not 100%.
function formatPctText(pct: number) {
  return `${Math.floor(pct)}%`
}

/** What the gateway lets a group use: the number of models now, their families, and what covers later models too. */
function ModelsCell({ group: g, name, read, open }: { group: Group; name: string; read: ModelAccess; open: () => void }) {
  const { t } = useI18n()
  const a = g.access
  const later = a ? laterModels(a, t).join(" · ") : ""
  const n = a?.models.length
  const text = !a ? t("people.modelsUnread") : a.all_models ? t("people.models") : !n ? later || t("people.noModels")
    : n === 1 ? t("people.modelCountOne") : t("people.modelCount", n)
  const models = a && read.dir && groupModels(read, a)
  const line = "min-w-0 text-xs text-muted-foreground @max-4xl:basis-full @4xl:truncate"
  return <>
    {g.admin ? <p className="font-semibold max-md:leading-11">{text}</p>
      : <Button type="button" variant="link" className="h-auto max-w-full justify-start border-0 p-0 text-start whitespace-normal" aria-haspopup="dialog"
        aria-label={t("people.openModels", name, text)} data-testid={`group-models-${g.name}`} onClick={open}>{text}</Button>}
    {models && <div className="min-w-0 @max-4xl:flex-1"><FamilyCount models={models.allowed} all={models.listed} /></div>}
    {!!n && later && <p className={line} title={later}>{t("people.includes", later)}</p>}
    {!!a?.other.length && <p className="text-xs text-muted-foreground @max-4xl:basis-full">{t("people.otherPermissions", a.other.map((v) => permissionLabel(v, t)).join(" · "))}</p>}
  </>
}

const limitText = (t: ReturnType<typeof useI18n>["t"], l: Quota["limits"][number]) =>
  l.amount === 0 ? t("people.pausedSpend") : money(l.amount / 1_000_000, l.currency)

/** The amount each member gets, as the gateway decided it: the group's own, and the default for everyone in the other periods. */
function EachMember({ limits }: { limits: Group["member_limits"] }) {
  const { t } = useI18n()
  if (!limits) return <p className="text-warning">{t("people.limitUnknown")}</p>
  const of = (layer: string) => formPeriods.flatMap((period) => limits.filter((l) => l.layer === layer && l.period === period))
  const own = of("group")
  // One amount of zero refuses everything, whatever the other periods say.
  if (own.some((l) => l.amount === 0)) return <p>{t("people.pausedSpend")}</p>
  return <>
    {own.map((l) => <div key={l.period + l.currency} className="flex flex-wrap items-baseline gap-x-1.5">
      <span className="tabular-nums">{limitText(t, l)}</span>
      <span className="text-xs text-muted-foreground">{t(`people.${l.period}`)}</span>
    </div>)}
    {!limits.length && <p className="text-muted-foreground">{t("people.none")}</p>}
    {of("everyone").map((l) => <p key={l.period + l.currency} className="text-xs text-muted-foreground tabular-nums">
      {t("people.everyoneApplies", t(`people.${l.period}`), limitText(t, l))}
    </p>)}
  </>
}

function GroupMeter({ meter: m, currency }: { meter: PoolMeter; currency?: string }) {
  const { t } = useI18n()
  const amounts = m.known ? amountPair(m.usedMicros, m.capMicros, currency) : t("people.limitOf", formatPoolMicros(m.capMicros, currency))
  const word = m.tone === "destructive" ? t("people.reached") : m.tone === "warning" ? t("people.nearLimit") : ""
  const used = m.known ? [formatPctText(m.pct), word].filter(Boolean).join(" ") : t("people.usedUnknown")
  const tone = !m.known ? "text-warning" : m.tone === "destructive" ? "text-destructive" : m.tone === "warning" ? "text-warning" : ""
  const period = t(`people.${m.period}`)
  return <div className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1 tabular-nums">
    <p>{amounts}</p>
    {m.known && <HairlineBar pct={m.pct} tone={m.tone === "success" ? "primary" : m.tone} label={[t("people.poolTitle"), period, amounts, used].join(" · ")}
      className="h-1.5 basis-full bg-border @max-4xl:order-last" />}
    <p className="text-xs text-muted-foreground">{period} · <span className={tone}>{used}</span></p>
  </div>
}

const risk = { destructive: 3, warning: 2, success: 1 } as const

export function GroupsSection({ groups, read, readError, reloadRead, grants, pools, groupNames, peopleNames, limitsZone, open, showMembers, reloadAccess }: {
  groups: Group[]
  read: ModelAccess
  readError?: Error | null
  reloadRead: () => void
  grants: Entitlements["grants"]
  pools: ReturnType<typeof usePortal<{ pools: BudgetPool[] }>>
  groupNames: Map<string, string>
  peopleNames: Map<string, string>
  limitsZone?: string
  open: (target: GroupTarget) => void
  showMembers: (group: string) => void
  reloadAccess: () => void
}) {
  const { t } = useI18n()
  const entries = React.useMemo(() => {
    const byGroup = new Map((pools.data?.pools ?? []).map((p) => [p.group_id, p]))
    return groups.filter((g) => isVisibleBuiltInGroup(g, groups)).map((g) => {
      const pool = byGroup.get(g.name)
      const meters = groupPoolMeters(pool).sort((a, b) => formPeriods.indexOf(a.period) - formPeriods.indexOf(b.period))
      const maxPct = meters.length ? Math.max(...meters.map((m) => m.pct)) : -1
      return { g, pool, meters, maxPct }
    }).sort((a, b) => {
      const riskOf = (e: typeof a) => Math.max(0, ...e.meters.map((m) => risk[m.tone]))
      if (riskOf(a) !== riskOf(b)) return riskOf(b) - riskOf(a)
      if (b.maxPct !== a.maxPct) return b.maxPct - a.maxPct
      return (a.g.admin ? 1 : 0) - (b.g.admin ? 1 : 0) || a.g.name.localeCompare(b.g.name)
    })
  }, [groups, pools.data])

  const adminLabel = t("people.admin")
  const inZone = (text: string) => limitsZone ? t("time.in_zone", text, limitsZone) : text
  // Without columns a limit has its name in front of it.
  const label = (text: string) => <span className="text-xs text-muted-foreground @4xl:hidden">{text}</span>

  return (
    <section data-state="ready">
      <Heading level={2} className="mb-2">{t("overview.members.group")}</Heading>
      {(readError || pools.error) && <PortalErrorView error={readError ?? pools.error} retry={() => { if (readError) reloadRead(); if (pools.error) pools.reload() }} />}
      {!entries.length && !grants.length && <PortalEmpty title={t("people.unavailable")} />}
      {entries.length > 0 && <div className="@container">
        {/* Without column headers the limits name their zone once, above the list. */}
        <p aria-hidden className="text-xs text-muted-foreground @4xl:hidden">{inZone(t("people.limits"))}</p>
        <Table role="table" className="table-fixed @max-4xl:block">
        <TableHeader role="rowgroup" className="@max-4xl:hidden"><TableRow role="row" className="hover:bg-transparent">
          <TableHead role="columnheader" className="w-1/6">{t("overview.members.group")}</TableHead>
          <TableHead role="columnheader" className="w-20 text-end">{t("people.members")}</TableHead>
          <TableHead role="columnheader">{t("people.groupModels")}</TableHead>
          <TableHead role="columnheader" className="w-1/6">{inZone(t("people.eachMember"))}</TableHead>
          <TableHead role="columnheader" className="w-1/5">{inZone(t("people.poolTitle"))}</TableHead>
          <TableHead role="columnheader" className="w-24"><span className="sr-only">{t("people.budgetButton")}</span></TableHead>
        </TableRow></TableHeader>
        <TableBody role="rowgroup" className="@max-4xl:block">{entries.map(({ g, pool, meters }) => {
          const title = groupNames.get(g.name) || pool?.name?.trim()
            || formatPeopleGroupLabel(g.name, t("overview.flow.admin_group"), t("people.defaultGroup"), groupNames)
          const name = title + (g.admin && !title.includes(adminLabel) ? " · " + adminLabel : "")
          const origin = [g.joined_by?.length ? t("people.groupJoinedBy", g.joined_by.join(" · ")) : "", g.source === "config" ? t("people.groupFromConfig") : ""].filter(Boolean)
          const inLine = "@max-4xl:flex @max-4xl:basis-full @max-4xl:flex-wrap @max-4xl:items-baseline @max-4xl:gap-x-2"
          return (
            <TableRow key={g.name} role="row" data-group={g.name}
              className="hover:bg-transparent has-aria-expanded:bg-transparent @max-4xl:flex @max-4xl:flex-wrap @max-4xl:items-center @max-4xl:gap-x-3 @max-4xl:gap-y-1 @max-4xl:py-2 *:whitespace-normal *:wrap-anywhere @max-4xl:*:p-0 @4xl:*:py-3">
              <TableCell role="cell" className="min-w-0 @max-4xl:flex-1">
                <Button type="button" variant="link" className="h-auto max-w-full justify-start border-0 p-0 text-start whitespace-normal" aria-label={t("people.showMembers", name)}
                  onClick={() => showMembers(g.name)}>{name}</Button>
                {origin.length > 0 && <p className="text-xs text-muted-foreground" data-testid={`group-origin-${g.name}`}>{origin.join(" · ")}</p>}
                {!!g.members_unknown && <p className="text-xs text-warning">{t("people.membersUnknown", g.members_unknown)}</p>}
              </TableCell>
              <TableCell role="cell" className="text-end tabular-nums">
                <p className="max-md:leading-11">
                  <span className="@max-4xl:hidden">{t("people.headcount", g.members.length)}</span>
                  <span className="@4xl:hidden">{g.members.length === 1 ? t("people.one") : t("people.count", g.members.length)}</span>
                </p>
              </TableCell>
              <TableCell role="cell" className={cn(inLine, "@max-4xl:order-1")}>
                <ModelsCell group={g} name={name} read={read} open={() => open({ kind: "models", group: g })} />
              </TableCell>
              <TableCell role="cell" className={cn(inLine, "@max-4xl:order-2", g.member_limits && !g.member_limits.length && "@max-4xl:hidden")} data-testid={`group-each-${g.name}`}>
                {label(t("people.eachMember"))}
                <EachMember limits={g.member_limits} />
              </TableCell>
              <TableCell role="cell" className={cn("@max-4xl:order-3 @max-4xl:basis-full", !pools.error && !meters.length && "@max-4xl:hidden")} data-testid={`group-pool-${g.name}`}>
                {label(t("people.poolTitle"))}
                {pools.error ? <p className="text-warning">{t("people.limitUnknown")}</p>
                  : meters.length ? <div className="space-y-3">{meters.map((m) => <GroupMeter key={m.period} meter={m} currency={pool?.shared_pool_currency} />)}</div>
                    : <p className="text-muted-foreground">{t("people.none")}</p>}
              </TableCell>
              <TableCell role="cell" className="text-end">
                <Button variant="outline" size="sm" aria-haspopup="dialog" aria-label={t("people.setLimitsOf", name)} data-testid={`group-budget-${g.name}`}
                  onClick={() => open({ kind: "budget", group: g, mode: "limits" })}>{t("people.budgetButton")}</Button>
              </TableCell>
            </TableRow>
          )
        })}</TableBody>
      </Table></div>}
      {grants.length > 0 && (
        <div className="pt-6"><Grants grants={grants} reload={reloadAccess} peopleNames={peopleNames} /></div>
      )}
    </section>
  )
}

const modeText = {
  limits: ["people.eachMember", "people.eachMemberNote"],
  pool: ["people.poolTitle", "people.poolNote"],
} as const

/** The panel of a group: its models, or its two kinds of limit. */
export function GroupPanel({ target, name, groupName, read, readError, reloadRead, pools, people, limitsZone, show, close, restoreFocus, reloadAccess, reloadPools }: {
  target?: GroupTarget
  name: (g: Group) => string
  groupName: (id: string) => string
  read?: ModelAccess
  readError?: Error | null
  reloadRead: () => void
  pools: ReturnType<typeof usePortal<{ pools: BudgetPool[] }>>
  people?: People
  limitsZone?: string
  show: (target: GroupTarget) => void
  close: () => void
  restoreFocus: () => void
  reloadAccess: () => void
  reloadPools: () => void
}) {
  const { t } = useI18n()
  const guardRef: LeaveGuard = React.useRef(null)
  const [poolDirty, setPoolDirty] = React.useState(false)
  const [limitsDirty, setLimitsDirty] = React.useState(false)
  const [pending, setPending] = React.useState<(() => void) | null>(null)
  const dirty = poolDirty || limitsDirty
  const ask = React.useCallback((go: () => void) => { setPending(() => go) }, [])
  // Any address change closes this panel, so the draft must ask before it.
  usePageLeave("people", dirty ? ask : undefined, "dialog")
  if (pending && !dirty) setPending(null)
  // The panel keeps its content while it slides out.
  const [last, keep] = React.useState(target)
  if (target && target !== last) {
    keep(target)
    setPending(null)
  }
  const shown = target ?? last
  const models = shown?.kind === "models"
  const pool = pools.data?.pools.find((p) => p.group_id === shown?.group.name)
  function change(mode: string) {
    const next = budgetModes.find((m) => m === mode)
    if (next && shown?.kind === "budget") show({ ...shown, mode: next })
  }
  function handleOpenChange(open: boolean) {
    if (open) return
    if (models) {
      if (!guardRef.current?.(close)) close()
      return
    }
    if (dirty) {
      setPending(() => close)
      return
    }
    close()
  }
  return (
    <>
      <Sheet open={!!target} onOpenChange={handleOpenChange}>
        {shown && <SheetContent showCloseButton={false} className={models ? "w-full! gap-0 md:max-w-3xl!" : "w-full! gap-0 md:max-w-lg!"}
          onCloseAutoFocus={(e) => { e.preventDefault(); restoreFocus() }}>
          <SheetHeader className="relative border-b pe-14 wrap-anywhere">
            <SheetTitle>{t(models ? "people.groupModelsTitle" : "people.setLimitsOf", name(shown.group))}</SheetTitle>
            <SheetDescription>
              {models ? t("people.groupModelsHint") : t(shown.group.members.length === 1 ? "people.one" : "people.count", shown.group.members.length)}
            </SheetDescription>
            <SheetClose asChild><Button variant="ghost" size="icon" className="absolute end-3 top-3" aria-label={t("status.close")}><X /></Button></SheetClose>
          </SheetHeader>
          {shown.kind === "models" ? <GroupModels key={shown.group.name} group={shown.group.name} read={read} error={readError}
            groupName={groupName} guardRef={guardRef} reload={reloadRead} />
            : <div className="min-h-0 space-y-4 overflow-y-auto p-4 wrap-anywhere">
              <ToggleGroup type="single" variant="outline" value={shown.mode} onValueChange={change} aria-label={t("people.limits")} className="w-full items-stretch"
                onKeyDown={(e) => selectOnArrow(e.currentTarget, budgetModes, shown.mode, e.key, change)}>
                {budgetModes.map((mode) => <ToggleGroupItem key={mode} value={mode} data-testid={`budget-mode-${mode}`} className="h-auto flex-1 flex-col gap-0 py-2 whitespace-normal">
                  <span className="font-semibold">{t(modeText[mode][0])}</span>
                  <span className="text-xs font-normal">{t(modeText[mode][1])}</span>
                </ToggleGroupItem>)}
              </ToggleGroup>
              <p className="text-xs text-muted-foreground">{t("people.bothApply")}</p>
              {/* Both stay mounted, so a look at the other limit does not drop typed amounts. */}
              <div key={"pool:" + shown.group.name} hidden={shown.mode !== "pool"} className="space-y-4">
                {shown.mode === "pool" && pool?.shared_pool_enabled && <SharedLimitUse key={pool.revision} group={pool.group_id} people={people?.people ?? []} accounts={people?.service_accounts} />}
                <SharedPoolLimits group={shown.group} displayName={name(shown.group)}
                  pool={pool}
                  limitsZone={limitsZone}
                  loading={pools.loading || pools.refreshing || (!pools.data && !pools.error)} error={pools.error} updated={reloadPools}
                  onDirtyChange={setPoolDirty} />
              </div>
              <div key={"limits:" + shown.group.name} hidden={shown.mode !== "limits"}>
                <Limits path={"/admin/api/limits/groups/" + encodeURIComponent(shown.group.name)} group={shown.group}
                  limitsZone={limitsZone} updated={reloadAccess}
                  onDirtyChange={setLimitsDirty} />
              </div>
            </div>}
        </SheetContent>}
      </Sheet>
      <DiscardDraftDialog
        open={pending !== null}
        onKeep={() => setPending(null)}
        onDiscard={() => {
          const go = pending
          setPoolDirty(false)
          setLimitsDirty(false)
          setPending(null)
          go?.()
        }}
      />
    </>
  )
}
