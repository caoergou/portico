import * as React from "react"
import { ScrollTextIcon } from "lucide-react"

import { Heading } from "@/components/heading"
import { ListFilters } from "@/components/filters"
import { PeriodMenu } from "@/components/period-menu"
import { Pager, PortalEmpty, PortalErrorView, PortalLoading, SearchBox } from "@/components/portal"
import { neighbors, SidePanel, usePanelRows, type Panel } from "@/components/side-panel"
import { Button } from "@/components/ui/button"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { LOCALES, useI18n } from "@/i18n"
import * as auditTexts from "@/i18n/audit"
import { opensRow } from "@/lib/rows"
import { addDays, startOfDay } from "@/lib/time"
import { useTime } from "@/lib/time-zone"
import { en } from "@/i18n/en"
import type { usePortal } from "@/lib/portal"
import { CopyID } from "@/components/copy-id"
import { ruleTitle } from "@/lib/guardrail-rules"
import { formatUnitsPerUSD } from "../settings/instance"

export const auditPageSize = 50
const shownLines = 3

// How many days of the selected zone a period has; the last one is today.
const periodDays = { today: 1, "7d": 7, "30d": 30 } as const
export type AuditPeriod = "all" | keyof typeof periodDays

export type AuditFilters = {
  search: string
  action: string
  targetKind: string
  period: AuditPeriod
  page: number
}

export const defaultAuditFilters: AuditFilters = {
  search: "",
  action: "",
  targetKind: "",
  period: "all",
  page: 0,
}

type Translate = ReturnType<typeof useI18n>["t"]
type LabelGroup = "action" | "kind" | "field" | "method" | "failure"

// The texts that a row shows in place of a recorded code, and what the gateway calls them.
const rowTexts: [RegExp, string][] = [
  [/^audit\.((?:action|kind|field|failure|summary|status)\..+|enabled|disabled|on|off|unknown|replaced)$/, "$1"],
  [/^audit\.(route\.)set_(primary|backup)$/, "$1$2"],
  [/^vendors\.(billing)Short(\..+)$/, "$1$2"],
  [/^settings\.(guardrail)Badge(\..+)$/, "$1$2"],
  [/^guardrail\.(rule\..+)$/, "$1"],
  [/^people\.noLimit$/, "unlimited"],
  [/^people\.serviceUnassigned$/, "billing_group.unassigned"],
  [/^devices\.unknown$/, "device.unknown"],
]

/** The keys of the texts that contain the search, in any language that is
 * loaded. The gateway filters but has no texts, so the page sends these with
 * the search. */
export function searchedLabels(search: string): string[] {
  const term = search.trim().toLocaleLowerCase()
  if (!term) return []
  const found = [...Object.values(auditTexts), ...Object.values(LOCALES)].flatMap((texts) => Object.entries(texts))
    .filter(([, text]) => text.toLocaleLowerCase().includes(term))
    .flatMap(([key]) => rowTexts.filter(([pattern]) => pattern.test(key)).map(([pattern, name]) => key.replace(pattern, name)))
  return [...new Set(found)]
}

/** One option per text. Its value lists every code that has the text. */
export function labelOptions(t: Translate, group: LabelGroup, locale: string) {
  const prefix = `audit.${group}.`
  const byText = new Map<string, string[]>()
  for (const key of Object.keys(en)) {
    if (!key.startsWith(prefix)) continue
    const text = t(key as keyof typeof en)
    byText.set(text, [...byText.get(text) ?? [], key.slice(prefix.length)])
  }
  return [...byText].map(([text, codes]) => ({ text, value: codes.join(",") })).sort((a, b) => a.text.localeCompare(b.text, locale))
}

/** `today` is the present day of the selected zone. */
export function buildConfigAuditPath(filters: Partial<AuditFilters>, today: string, zone: string): string {
  const params = new URLSearchParams({ kind: "config", limit: String(auditPageSize), offset: String(Math.max(0, filters.page ?? 0) * auditPageSize) })
  const search = filters.search?.trim()
  if (search) {
    params.set("q", search)
    const labels = new Set(searchedLabels(search))
    // Every event has an action label. Its optional summary can only add a
    // match if the action itself did not match. Keep the request below 8 KiB.
    for (const label of labels) {
      if (label.startsWith("action.")) labels.delete("summary." + label.slice("action.".length))
    }
    if (labels.size) params.set("q_labels", [...labels].join(" "))
  }
  if (filters.action) params.set("label", filters.action)
  if (filters.targetKind) params.set("target_kind", filters.targetKind)
  const period = filters.period ?? "all"
  if (period !== "all") params.set("from", new Date(startOfDay(addDays(today, 1 - periodDays[period]), zone)).toISOString())
  return `/admin/api/audit?${params.toString()}`
}

export type AuditChange = { subject?: string; field: string; from?: string; to?: string; replaced?: boolean }

export type ConfigAuditEvent = {
  id?: string
  request_id?: string
  actor: string
  /** Present names, which the gateway looks up. target_person is set only when the record has no name. */
  actor_name?: string
  target_person?: string
  auth_method?: string
  action: string
  /** The action to show, when it is more precise than the recorded one. */
  label?: string
  target_kind?: string
  target_id?: string
  changed_fields?: string[]
  summary?: string
  detail?: string
  target_name?: string
  failure?: string
  changes?: AuditChange[]
  more_changes?: number
  created_at?: string
  timestamp?: string
}

export type ConfigAuditResponse = {
  events?: ConfigAuditEvent[]
  config_events?: ConfigAuditEvent[]
  rows?: ConfigAuditEvent[]
  matched?: number
  config_matched?: number
  total?: number
  limit?: number
  offset?: number
}

const optionalStr = (v: unknown) => v === undefined || typeof v === "string"
const validChange = (c: AuditChange) => !!c && typeof c.field === "string"
  && [c.subject, c.from, c.to].every(optionalStr) && (c.replaced === undefined || typeof c.replaced === "boolean")

export function validConfigAuditEvent(e: unknown): e is ConfigAuditEvent {
  if (!e || typeof e !== "object") return false
  const row = e as ConfigAuditEvent
  const time = row.created_at ?? row.timestamp
  return typeof row.actor === "string"
    && typeof row.action === "string"
    && typeof time === "string"
    && [row.id, row.request_id, row.actor_name, row.target_person, row.label, row.auth_method, row.target_kind, row.target_id, row.summary, row.detail, row.target_name, row.failure].every(optionalStr)
    && (row.changes === undefined || (Array.isArray(row.changes) && row.changes.every(validChange)))
    && (row.more_changes === undefined || Number.isInteger(row.more_changes))
    && (row.changed_fields === undefined || (Array.isArray(row.changed_fields) && row.changed_fields.every(f => typeof f === "string")))
}

export function extractAuditEvents(data?: ConfigAuditResponse): ConfigAuditEvent[] {
  if (!data || typeof data !== "object") return []
  if (Array.isArray(data.events)) return data.events
  if (Array.isArray(data.config_events)) return data.config_events
  if (Array.isArray(data.rows)) return data.rows
  return []
}

export function extractAuditTotal(data?: ConfigAuditResponse): number {
  if (!data || typeof data !== "object") return 0
  if (typeof data.total === "number" && Number.isFinite(data.total)) return data.total
  if (typeof data.matched === "number" && Number.isFinite(data.matched)) return data.matched
  if (typeof data.config_matched === "number" && Number.isFinite(data.config_matched)) return data.config_matched
  return extractAuditEvents(data).length
}

export function validConfigAudit(data?: ConfigAuditResponse): data is ConfigAuditResponse {
  if (!data || typeof data !== "object") return false
  const list = Array.isArray(data.events) ? data.events
    : Array.isArray(data.config_events) ? data.config_events
      : Array.isArray(data.rows) ? data.rows : null
  return list !== null && list.every(validConfigAuditEvent)
}

// A name this version does not know stays visible as recorded.
function label(t: Translate, group: LabelGroup, name: string) {
  const key = `audit.${group}.${name}`
  return key in en ? t(key as keyof typeof en) : name
}

const shownAction = (e: ConfigAuditEvent) => e.label || e.action
export const auditAction = (t: Translate, e: ConfigAuditEvent) => label(t, "action", shownAction(e))
export const auditKind = (t: Translate, e: ConfigAuditEvent) => e.target_kind ? label(t, "kind", e.target_kind) : ""
export const auditActor = (e: ConfigAuditEvent) => e.actor_name || e.actor

// The prefix of a capability, at its start or after the name of a member. The
// same letters inside an address or a chosen name are left alone.
export function cleanAuditLabel(raw: string): string {
  return raw.replace(/(^|[\s,])(?:model:managed\/|model:|managed\/)/g, "$1").trim()
}

export function looksLikeInternalId(raw: string): boolean {
  const s = raw.trim()
  if (!s) return false
  if (/^\d+$/.test(s)) return true
  const seg = (n: number) => `(?:[0-9a-f]{${n}})`
  const uuid = new RegExp(`^${seg(8)}-${seg(4)}-${seg(4)}-${seg(4)}-${seg(12)}$`, "i")
  if (uuid.test(s)) return true
  if (/^[0-9a-f]{16,}$/i.test(s)) return true
  if (/^(?:dep|conn|key|svc|req|usr|tok|cli|code)[_-][0-9a-zA-Z_-]{4,}$/.test(s)) return true
  return false
}

// Defensive redaction so no full API key or bearer secret can ever reach screen.
function redactSecret(raw: string): string {
  return raw
    .replace(/\b((?:tla|ptc)_[a-zA-Z0-9_-]{8})[a-zA-Z0-9_-]{8,}\b/g, "$1…")
    .replace(/\b(sk-(?:[a-zA-Z0-9_-]{6}))[a-zA-Z0-9_-]{10,}\b/g, "$1…")
}

const namedKinds = new Set(["group", "model", "model_slot", "grant"])
const peopleKinds = new Set(["person", "principal", "member"])

// A recorded name is shown as recorded: people choose names that look like an
// ID, such as "code-review-bot". Only an ID that stands in for a missing name is
// left out; the details have it.
export function auditTarget(e: ConfigAuditEvent, t?: Translate): string {
  const fallback = t ? t("audit.target_unrecorded") : ""
  if (e.target_name) return e.target_kind === "grant" ? cleanAuditLabel(e.target_name) : e.target_name
  if (!e.target_id || !e.target_kind) return ""
  if (e.target_kind === "grant" && e.target_id.includes("/")) {
    const slash = e.target_id.indexOf("/")
    const userPart = e.target_id.slice(0, slash)
    const capPart = cleanAuditLabel(e.target_id.slice(slash + 1))
    const resolvedUser = e.target_person || (looksLikeInternalId(userPart) ? "" : userPart)
    if (resolvedUser && capPart) return `${resolvedUser} · ${capPart}`
    if (capPart) return fallback ? `${fallback} · ${capPart}` : capPart
    return resolvedUser || fallback
  }
  if (e.target_kind === "service_account" && e.target_person) return e.target_person
  if (peopleKinds.has(e.target_kind)) {
    if (e.target_person) return e.target_person
    return looksLikeInternalId(e.target_id) ? fallback : e.target_id
  }
  if (namedKinds.has(e.target_kind)) {
    const cleaned = cleanAuditLabel(e.target_id)
    return looksLikeInternalId(cleaned) ? fallback : cleaned
  }
  return ""
}

// A damaged guardrail policy can be replaced although nobody can read it.
const guardrailFields = new Set(["guardrail_action", "enable_secrets", "enable_pii", "exempt_private_channel", "custom_patterns", "min_score"])

const onlyNewValue = new Set([
  "members_added", "members_removed", "models_added", "models_removed",
  "new_models", "retired_models", "route_added", "quota_exempt",
  "key_created", "key_revoked", "keys_revoked", "grant_revoked", "until",
  "session_version", "connect_codes", "system",
])

const statusFields = new Set(["status", "session_version", "connect_codes"])

function formatRouteRankChange(t: Translate, subject: string | undefined, fromRank?: number, toRank?: number) {
  const withSubject = (text: string) => [subject, text].filter(Boolean).join(" · ")
  if (toRank === 1) {
    return withSubject(fromRank && fromRank !== 1 ? t("audit.route.set_primary_from", fromRank) : t("audit.route.set_primary"))
  }
  if (toRank && toRank >= 2) {
    return withSubject(fromRank && fromRank !== toRank ? t("audit.route.set_backup_from", fromRank, toRank) : t("audit.route.backup", toRank))
  }
  return withSubject(t("audit.route.set_backup"))
}

function parseAuditRates(raw?: string): Map<string, number> | null {
  if (!raw?.trim()) return new Map()
  const out = new Map<string, number>()
  for (const part of raw.split(",")) {
    const trimmed = part.trim()
    if (!trimmed) continue
    const match = /^([A-Z]{3})\s+([0-9]+(?:\.[0-9]+)?)$/.exec(trimmed)
    if (!match) return null
    const rate = Number(match[2])
    if (!Number.isFinite(rate) || rate <= 0) return null
    out.set(match[1], rate)
  }
  return out
}

// 审计里存储的 exchange_rates 是「1 单位币种折合多少 USD」的浮点原值，
// 这里转回与设置页一致的「1 USD = X 币种」并只展示实际发生变化的币种。
function formatExchangeRateDiff(t: Translate, from?: string, to?: string): string | null {
  const before = parseAuditRates(from)
  const after = parseAuditRates(to)
  if (!before || !after) return null
  const codes = [...new Set([...before.keys(), ...after.keys()])].sort()
  const parts: string[] = []
  for (const code of codes) {
    const oldVal = before.get(code)
    const newVal = after.get(code)
    if (oldVal === newVal) continue
    if (oldVal == null && newVal != null) {
      parts.push(t("audit.rate.added", code, formatUnitsPerUSD(newVal)))
    } else if (oldVal != null && newVal == null) {
      parts.push(t("audit.rate.removed", code))
    } else if (oldVal != null && newVal != null) {
      parts.push(t("audit.rate.changed", code, formatUnitsPerUSD(oldVal), formatUnitsPerUSD(newVal)))
    }
  }
  return parts.length > 0 ? parts.join(" · ") : null
}

export function auditChangeText(t: Translate, change: AuditChange, isCreate = false) {
  if (change.field === "exchange_rates") {
    const formatted = formatExchangeRateDiff(t, change.from, change.to)
    if (formatted) {
      const field = [change.subject, label(t, "field", change.field)].filter(Boolean).join(" · ")
      return t("audit.set", field, formatted)
    }
  }
  if (change.field === "route_rank") {
    const fromRank = change.from ? Number(change.from) : undefined
    const toRank = change.to ? Number(change.to) : undefined
    return formatRouteRankChange(t, change.subject, Number.isInteger(fromRank) ? fromRank : undefined, Number.isInteger(toRank) ? toRank : undefined)
  }
  if (change.field === "priority") {
    const fromNum = Number(change.from ?? 0)
    const toNum = Number(change.to ?? 0)
    if (Number.isFinite(fromNum) && Number.isFinite(toNum) && fromNum !== toNum) {
      const actionText = toNum > fromNum ? t("audit.route.set_primary") : t("audit.route.set_backup")
      return [change.subject, actionText].filter(Boolean).join(" · ")
    }
  }
  const field = change.field === "guardrail_kind" ? ruleTitle(change.subject ?? "", t)
    : [change.subject, label(t, "field", change.field)].filter(Boolean).join(" · ")
  if (change.replaced) return t("audit.replaced", field)
  const value = (v?: string) => {
    if (!v) {
      if (change.field === "preferred_currency") return t("vendors.preferredCurrencyAuto")
      if (change.field === "primary_billing_group_id") return t("people.serviceUnassigned")
      return t("audit.none")
    }
    if (change.field === "cost_factor_bps") return String(Number(v) / 10000)
    const billing = `vendors.billingShort.${v}`
    if (change.field === "billing_mode" && billing in en) return t(billing as keyof typeof en)
    if (v === "unlimited" && change.field.startsWith("limit_")) return t("people.noLimit")
    if (v === "unknown" && change.field === "browser_session") return t("devices.unknown")
    if (v === "unknown" && guardrailFields.has(change.field)) return t("audit.unknown")
    if (v === "true") return t(change.field === "enabled" ? "audit.enabled" : "audit.on")
    if (v === "false") return t(change.field === "enabled" ? "audit.disabled" : "audit.off")
    const mode = `settings.guardrailBadge.${v}`
    if (change.field === "guardrail_action" && mode in en) return t(mode as keyof typeof en)
    const statusKey = `audit.status.${v}`
    if (statusFields.has(change.field) && statusKey in en) return t(statusKey as keyof typeof en)
    return redactSecret(cleanAuditLabel(v))
  }
  const singleValue = onlyNewValue.has(change.field) || (isCreate && !change.from)
  return t("audit.set", field, singleValue ? value(change.to) : `${value(change.from)} → ${value(change.to)}`)
}

// What a record says beside its action. The texts of audit.summary are for
// records without a changed field; a test finds an action that has none.
export function auditLines(t: Translate, e: ConfigAuditEvent): string[] {
  if (e.failure) return [t("audit.failed", label(t, "failure", e.failure))]
  if (e.changes?.length) {
    const isCreate = e.action.endsWith(".create")
    return e.changes.map((c) => auditChangeText(t, c, isCreate))
  }
  const summaryKey = `audit.summary.${shownAction(e)}`
  const recordsFields = e.action.endsWith(".update") || e.action === "connection.sync"
  return [t(!recordsFields && summaryKey in en ? summaryKey as keyof typeof en : "audit.unrecorded")]
}

export type AuditQuery = ReturnType<typeof usePortal<ConfigAuditResponse>>

export function AuditLogSection({
  audit,
  filters: state,
  onFiltersChange,
  panel,
}: {
  audit: AuditQuery
  filters: AuditFilters
  onFiltersChange: (next: AuditFilters) => void
  panel: Panel
}) {
  const { t, locale } = useI18n()
  const time = useTime()
  const update = (patch: Partial<AuditFilters>) => onFiltersChange({ ...state, ...patch })
  const top = React.useRef<HTMLElement>(null)

  // The gateway filters and pages, so a filter covers every record.
  const visible = React.useMemo(() => extractAuditEvents(audit.data), [audit.data])
  const actionOptions = React.useMemo(() => labelOptions(t, "action", locale), [t, locale])
  const targetOptions = React.useMemo(() => labelOptions(t, "kind", locale), [t, locale])
  // Older and newer changes stand on other pages, so the steps end with this one.
  const ids = visible.flatMap((e) => e.id || [])
  const rows = usePanelRows(ids, panel)
  const open = visible.find((e) => e.id && e.id === panel.id)
  const when = (e: ConfigAuditEvent) => e.created_at ?? e.timestamp ?? ""
  const totalCount = extractAuditTotal(audit.data)
  const pageIndex = Math.min(state.page, Math.max(0, Math.ceil(totalCount / auditPageSize) - 1))
  const hasFilters = !!(state.search.trim() || state.action || state.targetKind || state.period !== "all")

  return (
    <section ref={top} className="@container space-y-4" data-testid="settings-audit-section">
      <ListFilters
        search={<SearchBox fill label={t("settings.auditSearch")} value={state.search} onChange={(v) => update({ search: v, page: 0 })} />}
        period={<PeriodMenu value={state.period} options={["all", "today", "7d", "30d"]} choose={(period) => update({ period, page: 0 })} />}
        fields={[
          { id: "action", kind: "choice", label: t("settings.auditAction"), value: state.action, options: actionOptions.map((o) => ({ value: o.value, label: o.text })) },
          { id: "targetKind", kind: "choice", label: t("settings.auditTarget"), value: state.targetKind, options: targetOptions.map((o) => ({ value: o.value, label: o.text })) },
        ]}
        change={(id, value) => update({ [id]: value, page: 0 })}
        clear={() => update({ action: "", targetKind: "", page: 0 })}
        aside={totalCount > 0 && t("settings.auditCount", visible.length, totalCount)}
      />

      {audit.loading ? (
        <PortalLoading />
      ) : audit.error ? (
        <PortalErrorView error={audit.error} retry={audit.reload} />
      ) : !visible.length && !hasFilters ? (
        <PortalEmpty
          testId="changes-empty"
          icon={<ScrollTextIcon className="size-8 text-muted-foreground" />}
          title={t("settings.auditEmpty")}
          description={t("settings.auditEmptyDesc")}
        />
      ) : !visible.length ? (
        <PortalEmpty
          testId="changes-no-match"
          icon={<ScrollTextIcon className="size-8 text-muted-foreground" />}
          title={t("settings.auditNoMatch")}
        />
      ) : (
        <>
          <Table role="table" className="table-fixed tabular-nums @max-4xl:block">
            <TableHeader role="rowgroup" className="@max-4xl:sr-only">
              <TableRow role="row">
                <TableHead role="columnheader" className="hidden w-44 @4xl:table-cell">{t("settings.auditWhen", time.zoneNames(visible.map(when)))}</TableHead>
                <TableHead role="columnheader" className="hidden w-32 @4xl:table-cell">{t("settings.auditActor")}</TableHead>
                <TableHead role="columnheader" className="w-48">{t("settings.auditAction")}</TableHead>
                <TableHead role="columnheader" className="hidden w-56 @4xl:table-cell">{t("settings.auditTarget")}</TableHead>
                <TableHead role="columnheader">{t("settings.auditDetail")}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody role="rowgroup" className="@max-4xl:block">
              {visible.map((row, idx) => {
                const actor = auditActor(row)
                const kind = auditKind(t, row)
                const name = auditTarget(row, t)
                const lines = auditLines(t, row)
                const hidden = Math.max(0, lines.length - shownLines) + (row.more_changes ?? 0)
                return (
                  <TableRow
                    key={row.id || `${row.created_at ?? row.timestamp}-${idx}`}
                    role="row"
                    data-change-id={row.id}
                    data-state={row === open ? "selected" : undefined}
                    className={`@max-4xl:flex @max-4xl:flex-wrap @max-4xl:items-start ${row === open ? "bg-sidebar-accent!" : ""}`}
                    onClick={(e) => { if (row.id && opensRow(e)) panel.select(row.id) }}
                  >
                    <TableCell role="cell" className="hidden align-top text-xs text-muted-foreground whitespace-normal @4xl:table-cell">{time.list(when(row))}</TableCell>
                    <TableCell role="cell" className="hidden align-top whitespace-normal wrap-anywhere @4xl:table-cell">{actor}</TableCell>
                    <TableCell role="cell" className="align-top whitespace-normal wrap-anywhere @max-4xl:min-w-0 @max-4xl:flex-1 @max-4xl:pl-0">
                      {row.id ? <Button type="button" variant="link" data-row-main="" {...rows.row(row.id)}
                        aria-label={[auditAction(t, row), name || kind, actor, time.full(when(row))].filter(Boolean).join(" · ")}
                        className="h-auto min-h-0! max-w-full justify-start border-0 p-0 text-start font-medium whitespace-normal text-foreground hover:no-underline">
                        <span data-row-title="">{auditAction(t, row)}</span>
                      </Button> : <span className="font-medium">{auditAction(t, row)}</span>}
                      <span className="mt-0.5 block text-xs text-muted-foreground @4xl:hidden">{name || kind}</span>
                      <span className="mt-0.5 block text-xs text-muted-foreground @4xl:hidden">{actor} · <span className="whitespace-nowrap">{time.full(when(row))}</span></span>
                    </TableCell>
                    <TableCell role="cell" className="hidden align-top whitespace-normal wrap-anywhere @4xl:table-cell">
                      {name || kind || "—"}
                      {name && kind && <span className="block text-xs text-muted-foreground">{kind}</span>}
                    </TableCell>
                    <TableCell role="cell" className={`align-top whitespace-normal wrap-anywhere @max-4xl:order-last @max-4xl:w-full @max-4xl:px-0 @max-4xl:pt-0 @max-4xl:pb-3 ${row.failure ? "text-destructive" : ""}`}>
                      {lines.slice(0, shownLines).map((line, i) => <span key={i} className="block">{line}</span>)}
                      {hidden > 0 && <span className="text-xs text-muted-foreground">{t("audit.more", hidden)}</span>}
                    </TableCell>
                  </TableRow>
                )
              })}
            </TableBody>
          </Table>
          <Pager
            page={pageIndex}
            total={totalCount}
            size={auditPageSize}
            onPage={(next) => { update({ page: next }); top.current?.scrollIntoView() }}
          />
        </>
      )}

      <SidePanel panel={panel} kind="record" title={open ? auditAction(t, open) : t("audit.detail")}
        description={open ? `${auditActor(open)} · ${time.full(when(open))}` : t("audit.detail")}
        returnFocus={rows.find}
        navigation={neighbors(ids, panel.id, t("audit.prev"), t("audit.next"))}>
        {open ? <>
          <p className="mb-5 text-muted-foreground">{auditActor(open)} · {time.full(when(open))}</p>
          <AuditRecord event={open} target={[auditKind(t, open), auditTarget(open, t)].filter(Boolean).join(" · ")} />
        </> : audit.loading ? <PortalLoading />
          : audit.error ? <PortalErrorView error={audit.error} retry={audit.reload} />
            : <PortalEmpty title={t("audit.missing")} description={t("audit.missingHint")} />}
      </SidePanel>
    </section>
  )
}

export function AuditRecord({ event, target }: { event: ConfigAuditEvent; target: string }) {
  const { t } = useI18n()
  const lines = auditLines(t, event)
  const showRawTarget = !!event.target_id && !event.target_name && looksLikeInternalId(event.target_id)
  const facts: [string, React.ReactNode][] = [
    [t("settings.auditTarget"), target],
    [t("audit.raw_target"), showRawTarget && <CopyID key={event.target_id} id={event.target_id!} copyLabel={t("audit.copy_target")} manualLabel={t("audit.manual_target")} />],
    [t("audit.method"), event.auth_method && label(t, "method", event.auth_method)],
    [t("audit.request"), event.request_id && <CopyID key={event.request_id} id={event.request_id} />],
  ]
  return (
    <div className="space-y-5">
      {lines.length > 0 && (
        <div className="space-y-2">
          <Heading level={3}>{t("audit.changes")}</Heading>
          <ul className={event.failure ? "divide-y rounded-lg border border-destructive/30 px-3 text-destructive" : "divide-y rounded-lg border px-3"}>
            {lines.map((line, i) => <li key={i} className="py-2">{line}</li>)}
          </ul>
          {!!event.more_changes && <p className="text-xs text-muted-foreground">{t("audit.more", event.more_changes)}</p>}
        </div>
      )}
      <dl className="grid grid-cols-3 items-center gap-x-4 gap-y-2.5">
        {facts.filter(([, value]) => value).map(([name, value]) => (
          <React.Fragment key={name}>
            <dt className="text-muted-foreground">{name}</dt>
            <dd className="col-span-2 flex min-w-0 items-center justify-start">{value}</dd>
          </React.Fragment>
        ))}
      </dl>
    </div>
  )
}
