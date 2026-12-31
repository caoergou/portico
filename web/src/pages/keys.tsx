import { useEffect, useReducer, useRef, useState } from "react"
import { KeyRound, MoreHorizontal, Plus } from "lucide-react"

import { Heading } from "@/components/heading"
import { IPPlace } from "@/components/ip-place"
import { focusWriteError, Pager, PortalEmpty, PortalErrorView, PortalLoading, PortalPage, SearchBox } from "@/components/portal"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { useI18n } from "@/i18n"
import { clientName, namesClient } from "@/lib/client-name"
import { displayCurrency, formatMoney, money } from "@/lib/currency"
import { Time, useNow, useRecentZone } from "@/components/time"
import { useTime } from "@/lib/time-zone"
import { hasPortalKey, PortalError, portalJSON, setPortalKey, useDebounced, useLastGood, usePortal } from "@/lib/portal"
import type { PageProps } from "@/pages"
import { ClientIcon, type Client } from "./reference/clients"
import { eventCost } from "./status/data"
import { useRefresh } from "@/lib/use-refresh"
import { useWrite } from "./tools/use-write"
import { CreateKeyDialog } from "./keys/create"
import {
  keyName,
  masked,
  uniqueKeyName,
  validKeys,
  validOwner,
  validPath,
  type Key,
  type KeyCreatePayload,
  type KeyMonth,
  type Owner,
  type Profile,
} from "./keys/data"
import { Resources } from "./keys/tools"
import { ManagedServices, type ServiceRequestState } from "./keys/managed-services"

type Issuance = { id?: string; revoked: Set<string> }

const keysPath = "/portal/api/keys"
const authMode = (data: { session_keys: boolean }) => typeof data?.session_keys === "boolean"

const LAST_CLIENT_MAP: Record<string, Client> = {
  claude: "claude",
  "claude-code": "claude",
  codex: "codex",
  cursor: "cursor",
  gemini: "gemini-cli",
  "gemini-cli": "gemini-cli",
  opencode: "opencode",
  pi: "pi",
  "pi-coding-agent": "pi",
  dsh: "dsh",
  "deepseek-harness": "dsh",
  curl: "curl",
  "anthropic-sdk": "curl",
  "openai-sdk": "curl",
  "gemini-sdk": "curl",
}

function ClientLabel({ name }: { name: string }) {
  const { t } = useI18n()
  const client = LAST_CLIENT_MAP[name.toLowerCase()]
  return (
    <span className="inline-flex items-center gap-1">
      {client && <ClientIcon client={client} />}
      <span>{clientName(name, t)}</span>
    </span>
  )
}

// The limits set on a key, or an explicit "No limit" so an empty cell is never ambiguous.
export function KeyLimits({ item, now }: { item: Key; now: number }) {
  const { t } = useI18n()
  const time = useTime()
  if (item.limits_unreadable) return <span className="text-destructive">{t("keys.limits_unreadable")}</span>
  const hasBudget = item.sub_budget_micros != null
  const models = item.allowed_models ?? []
  const hasExpiry = !!item.expires_at
  const expired = hasExpiry && Date.parse(item.expires_at!) <= now
  const hasIp = !!item.ip_allowlist_cidr?.trim()
  if (!hasBudget && !models.length && !hasExpiry && !hasIp) return <span className="text-muted-foreground">{t("keys.no_limit")}</span>
  return (
    <div className="flex flex-wrap items-center gap-1.5">
      {hasBudget && (
        <Badge variant="outline" className="tabular-nums">
          {t("keys.badge_budget", money(item.sub_budget_micros! / 1_000_000, item.sub_budget_currency || "USD"))}
        </Badge>
      )}
      {models.slice(0, 3).map((modelId) => (
        <Badge key={modelId} variant="outline" className="font-mono text-xs">
          {modelId}
        </Badge>
      ))}
      {models.length > 3 && (
        <Badge variant="outline" title={models.slice(3).join(", ")}>
          +{models.length - 3}
        </Badge>
      )}
      {hasExpiry && (
        <Badge variant="outline" className={expired ? "border-destructive/40 text-destructive" : "tabular-nums"}>
          {expired ? t("keys.badge_expired") : t("keys.badge_expires", time.minute(item.expires_at!))}
        </Badge>
      )}
      {hasIp && (
        <Badge variant="outline" title={item.ip_allowlist_cidr!}>
          {t("keys.badge_ip")}
        </Badge>
      )}
    </div>
  )
}

function LastUse({ item, now }: { item: Key; now: number }) {
  const { t } = useI18n()
  if (!item.last_used) return <span className="text-muted-foreground">{t("keys.never")}</span>
  return (
    <span className="inline-flex flex-wrap items-center gap-x-1.5 gap-y-0.5">
      <Time form="relative" value={item.last_used} now={now} zone="md:hidden" />
      {namesClient(item.last_client) && <><span aria-hidden className="text-muted-foreground">·</span><ClientLabel name={item.last_client} /></>}
      {item.last_used_ip && <><span aria-hidden className="text-muted-foreground">·</span><span className="font-mono text-xs">{item.last_used_ip}</span></>}
      <IPPlace value={item.last_used_ip_location} className="basis-full text-muted-foreground" />
    </span>
  )
}

// The gateway's month figures. Unknown cost is named, never shown as zero.
export function MonthUse({ month }: { month?: KeyMonth }) {
  const { t, locale } = useI18n()
  if (!month) return <span className="text-muted-foreground">{t("keys.month_unknown")}</span>
  if (!month.calls) return <span className="text-muted-foreground">{t("keys.month_none")}</span>
  const cost = month.cost.USD == null ? month.cost : { USD: month.cost.USD, ...month.cost }
  // Counted as on My usage: requests without a known cost are named, never zero.
  const unknown = ([["keys.unpriced", month.unpriced_rows], ["keys.pending_cost", month.pending_cost_rows]] as const)
    .flatMap(([key, n]) => n ? [t(key, n.toLocaleString(locale))] : []).join(" + ")
  const spend = eventCost({ cost, pending: !!unknown }, unknown, formatMoney(0, displayCurrency()))
  return (
    <span className="tabular-nums">
      {month.calls === 1 ? t("keys.month_call_one") : t("keys.month_calls", month.calls.toLocaleString(locale))}
      <span aria-hidden className="text-muted-foreground"> · </span>
      {spend}
    </span>
  )
}

export function RevokeConfirm({
  target,
  current,
  pending,
  error,
  onCancel,
  onConfirm,
}: {
  target: Key
  current?: string
  pending: boolean
  error: unknown
  onCancel: () => void
  onConfirm: () => void
}) {
  const { t } = useI18n()
  return (
    <div
      data-slot="sheet-content"
      role="region"
      aria-label={t("keys.confirm", target.name)}
      className="mt-2 flex flex-wrap items-center justify-between gap-3 rounded-lg border border-destructive/30 bg-destructive-soft px-3 py-2.5 text-sm"
    >
      <div className="min-w-0 space-y-1">
        <div className="flex flex-wrap items-center gap-2">
          <span className="font-semibold">{t("keys.confirm", target.name)}</span>
          <code className="text-xs">{masked(target.prefix)}</code>
        </div>
        <p className="text-xs text-muted-foreground">
          {t("keys.destructive")} {target.id === current && t("keys.signout")}
        </p>
        {!!error && <PortalErrorView ref={focusWriteError} error={error} />}
      </div>
      <div className="flex shrink-0 items-center gap-2">
        <Button type="button" variant="outline" disabled={pending} onClick={onCancel}>
          {t("keys.cancel")}
        </Button>
        <Button type="button" variant="destructive" disabled={pending} onClick={onConfirm}>
          {t(pending ? "keys.deleting" : "keys.revoke")}
        </Button>
      </div>
    </div>
  )
}

const usagePath = (key: Key) => "/usage?" + new URLSearchParams({ key: key.id, range: "month" })

function KeyRows({
  keys,
  now,
  current,
  target,
  revokePending,
  revokeError,
  select,
  replace,
  cancelRevoke,
  confirmRevoke,
  search,
  highlightKeyId,
  verified,
}: {
  search: string
  highlightKeyId?: string
  keys: Key[]
  now: number
  current?: string
  target?: Key
  revokePending: boolean
  revokeError: unknown
  replace?: (key: Key, opener: HTMLButtonElement) => void
  select: (key: Key, opener: HTMLButtonElement) => void
  cancelRevoke: () => void
  confirmRevoke: () => void
  /** Writes need the profile that was read now, not the last one. */
  verified: boolean
}) {
  const { t } = useI18n()
  const recentZone = useRecentZone(now)
  const [term, setTerm] = useState(search)
  const [page, setPage] = useState(() => {
    if (!highlightKeyId) return 0
    const idx = keys.findIndex((k) => k.id === highlightKeyId)
    return idx >= 0 ? Math.floor(idx / 50) : 0
  })
  const query = useDebounced(term.trim().toLowerCase())
  const filtered = keys.filter((k) => [k.name, masked(k.prefix), k.last_client, k.last_client && clientName(k.last_client, t), k.last_used_ip].some((s) => s?.toLowerCase().includes(query)))
  const index = Math.min(page, Math.max(0, Math.ceil(filtered.length / 50) - 1))
  const visibleRows = filtered.slice(index * 50, index * 50 + 50)
  const list = useRef<HTMLTableSectionElement>(null)
  const highlightedRow = useRef<HTMLTableRowElement | null>(null)
  useEffect(() => {
    if (!highlightKeyId) return
    highlightedRow.current?.scrollIntoView?.({ block: "nearest" })
  }, [highlightKeyId, index])
  const targetOutsideSlice = target && !visibleRows.some((k) => k.id === target.id)
  const confirm = target && (
    <RevokeConfirm
      target={target}
      current={current}
      pending={revokePending}
      error={revokeError}
      onCancel={cancelRevoke}
      onConfirm={confirmRevoke}
    />
  )
  const missingHighlight = !!highlightKeyId && !keys.some((k) => k.id === highlightKeyId)
  return (
    <div className="space-y-3">
      {missingHighlight && (
        <p role="status" data-testid="keys-highlight-missing" className="text-sm text-muted-foreground">
          {t("keys.highlight_missing")}
        </p>
      )}
      {(keys.length > 1 || term) && <SearchBox value={term} label={t("keys.filter")} onChange={(v) => { setTerm(v); setPage(0) }} />}
      {keys.length > 0 && !filtered.length && <p>{t("keys.none")}</p>}
      {targetOutsideSlice && confirm}
      {visibleRows.length > 0 && (
        <Table className="table-fixed">
          <TableHeader>
            <TableRow>
              <TableHead className="w-full md:w-1/4">{t("keys.col_name")}</TableHead>
              <TableHead className="hidden md:table-cell md:w-1/4">{t("time.in_zone", t("keys.col_used"), recentZone)}</TableHead>
              <TableHead className="hidden md:table-cell md:w-1/5">{t("keys.col_month")}</TableHead>
              <TableHead className="hidden md:table-cell md:w-1/5">{t("keys.col_limits")}</TableHead>
              <TableHead className="w-14 text-end md:w-24"><span className="sr-only">{t("keys.col_actions")}</span></TableHead>
            </TableRow>
          </TableHeader>
          <TableBody ref={list}>
            {visibleRows.map((key, i) => {
              const confirming = target?.id === key.id
              return (
                <KeyRow key={key.id} item={key} now={now} current={current} highlighted={!!highlightKeyId && key.id === highlightKeyId} rowRef={highlightKeyId && key.id === highlightKeyId ? highlightedRow : undefined} confirming={confirming} confirm={confirming && confirm} actions={verified}
                  onReplace={replace && verified && !key.limits_unreadable && (!key.expires_at || Date.parse(key.expires_at) > now) ? el => replace(key, el) : undefined}
                  onRevoke={(el) => select(key, el)}
                  onArrow={(down) => list.current?.querySelectorAll<HTMLButtonElement>("button[data-revoke-opener]")[i + (down ? 1 : -1)]?.focus()} />
              )
            })}
          </TableBody>
        </Table>
      )}
      <Pager page={index} size={50} total={filtered.length} onPage={setPage} />
    </div>
  )
}

function KeyRow({ item, now, current, highlighted, rowRef, confirming, confirm, actions, onRevoke, onReplace, onArrow }: {
  item: Key
  now: number
  current?: string
  highlighted?: boolean
  rowRef?: React.RefObject<HTMLTableRowElement | null>
  confirming: boolean
  confirm: React.ReactNode
  actions: boolean
  onReplace?: (opener: HTMLButtonElement) => void
  onRevoke: (opener: HTMLButtonElement) => void
  onArrow: (down: boolean) => void
}) {
  const { t } = useI18n()
  const trigger = useRef<HTMLButtonElement>(null)
  return (
    <>
      <TableRow
        ref={rowRef}
        data-testid="personal-key"
        data-key-id={item.id}
        data-highlighted={highlighted ? "true" : undefined}
        aria-current={highlighted || undefined}
        className={highlighted ? "align-top bg-sidebar-accent" : "align-top"}
      >
        <TableCell className="py-3 whitespace-normal wrap-anywhere">
          <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
            <KeyRound aria-hidden className="size-4 shrink-0 text-muted-foreground" />
            <a href={usagePath(item)} aria-label={t("keys.view_requests", item.name)}
              className="font-semibold text-foreground underline-offset-4 hover:underline max-md:inline-flex max-md:min-h-11 max-md:items-center">
              {item.name}
            </a>
          </div>
          <div className="mt-0.5 flex flex-wrap items-center gap-x-2 text-xs text-muted-foreground">
            <code>{masked(item.prefix)}</code>
            {item.id === current && <span className="text-success">{t("keys.current")}</span>}
          </div>
          <dl className="mt-2 grid gap-1 text-xs *:flex *:flex-wrap *:justify-between *:gap-x-2 md:hidden">
            <div><dt className="text-muted-foreground">{t("keys.col_used")}</dt><dd><LastUse item={item} now={now} /></dd></div>
            <div><dt className="text-muted-foreground">{t("keys.col_month")}</dt><dd><MonthUse month={item.month} /></dd></div>
            <div><dt className="text-muted-foreground">{t("keys.col_limits")}</dt><dd><KeyLimits item={item} now={now} /></dd></div>
          </dl>
        </TableCell>
        <TableCell className="hidden py-3 text-xs whitespace-normal wrap-anywhere md:table-cell"><LastUse item={item} now={now} /></TableCell>
        <TableCell className="hidden py-3 text-xs whitespace-normal md:table-cell"><MonthUse month={item.month} /></TableCell>
        <TableCell className="hidden py-3 text-xs whitespace-normal md:table-cell"><KeyLimits item={item} now={now} /></TableCell>
        <TableCell className="py-2 text-end">
          {actions && !confirming && (
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button ref={trigger} variant="ghost" size="icon" aria-label={t("keys.actions", item.name)}
                  data-revoke-opener onKeyDown={(e) => {
                    if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return
                    e.preventDefault()
                    onArrow(e.key === "ArrowDown")
                  }}>
                  <MoreHorizontal />
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end">
                {onReplace && <DropdownMenuItem onSelect={() => trigger.current && onReplace(trigger.current)}>
                  {t("keys.replace")}
                </DropdownMenuItem>}
                <DropdownMenuItem variant="destructive" aria-label={t("keys.revoke") + " " + item.name + " " + masked(item.prefix)}
                  onSelect={() => trigger.current && onRevoke(trigger.current)}>
                  {t("keys.revoke")}
                </DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
          )}
        </TableCell>
      </TableRow>
      {confirming && (
        <TableRow className="hover:bg-transparent">
          <TableCell colSpan={5} className="pt-0 whitespace-normal">{confirm}</TableCell>
        </TableRow>
      )}
    </>
  )
}

function PersonalKeys({ refresh, owner, verified, search, highlightKeyId, creating, setCreating, onCount, createButton }: {
  /** Counts up when the page is refreshed. */
  refresh: number
  owner: Owner
  /** The profile has been read for this view; without it writes stay closed. */
  verified: boolean
  search: string
  highlightKeyId?: string
  createButton: React.RefObject<HTMLButtonElement | null>
  creating: boolean
  setCreating: (open: boolean) => void
  onCount: (count: number | undefined) => void
}) {
  const { t } = useI18n()
  const time = useTime()
  const bearer = hasPortalKey()
  const mode = usePortal<{ session_keys: boolean }>(bearer ? "/auth/info" : null, 0, authMode)
  const allowed = !bearer || mode.data?.session_keys === false
  const list = usePortal<{ keys: Key[] }>(allowed ? keysPath : null, 0, validKeys)
  useRefresh(refresh, list.reload)
  const now = useNow()
  const create = useWrite<{ text: string; id: string } | undefined>()
  // A list refresh can expose a new row before the POST body arrives. Track
  // successful revocations until we know which ID belongs to this receipt.
  const issuance = useRef<Issuance | null>(null)
  const revoke = useWrite()
  const [deleted, setDeleted] = useState(false)
  const deletedNotice = useRef<HTMLParagraphElement>(null)
  useEffect(() => { if (deleted) deletedNotice.current?.focus() }, [deleted])
  const [replacement, setReplacement] = useState<Key>()
  const [target, setTarget] = useState<Key>()
  const opener = useRef<HTMLButtonElement>(null)
  // A temporary profile failure closes every write path at once and drops
  // one-time key material and pending writes. Recovery needs a fresh profile.
  if (!verified) {
    if (create.value || create.pending || create.error) create.clear()
    if (revoke.pending || revoke.error) revoke.clear()
    if (target) setTarget(undefined)
    if (replacement) setReplacement(undefined)
    if (deleted) setDeleted(false)
  }
  const current = bearer ? owner.key_id : undefined
  const keys = list.data?.keys
  const count = allowed ? keys?.length : undefined

  useEffect(() => { onCount(count) }, [count, onCount])

  function issue(body: KeyCreatePayload | { prefix: string; grace_hours: number }) {
    if (!keys || create.value || !allowed) return
    setDeleted(false)
    create.run(async (signal) => {
      const receipt: Issuance = { revoked: new Set() }
      issuance.current = receipt
      const path = replacement ? keysPath + "/" + encodeURIComponent(replacement.id) + "/replace" : keysPath
      const issued = await portalJSON<{ key: string; meta: { id: string } }>(path, {
        method: "POST",
        signal,
        body,
        validate: (value) => typeof value?.key === "string" && !!value.key.trim() && validPath(value.meta?.id) &&
          (!replacement || value.meta.id === replacement.id),
      })
      receipt.id = issued.meta.id
      return receipt.revoked.has(receipt.id) ? undefined : { text: issued.key, id: receipt.id }
    }, () => list.reload())
  }

  function closeDialog() {
    create.clear()
    setReplacement(undefined)
    setCreating(false)
  }

  function remove() {
    if (!target || !allowed) return
    revoke.run((signal) => portalJSON(keysPath + "/" + encodeURIComponent(target.id), {
      method: "DELETE", signal, validate: (value) => value === undefined,
    }), () => {
      const receipt = issuance.current
      if (target.id === receipt?.id || target.id === current) create.clear()
      else if (create.pending && receipt && !receipt.id) receipt.revoked.add(target.id)
      setTarget(undefined)
      if (current === target.id) {
        setPortalKey("")
        window.location.reload()
        return
      }
      setDeleted(true)
      list.reload()
    })
  }

  function cancelRevoke() {
    if (revoke.pending) return
    setTarget(undefined)
    revoke.clear()
    requestAnimationFrame(() => opener.current?.isConnected && opener.current.focus())
  }

  if (mode.loading) return <PortalLoading />
  if (mode.error) return <PortalErrorView error={mode.error} retry={mode.reload} />
  if (!allowed) return <PortalEmpty title={t("keys.session")} />
  const state = list.loading ? "loading" : list.error ? "error" : keys?.length ? "ready" : "empty"
  const suggestedName = uniqueKeyName(keyName(navigator.userAgent, new Date(), time.zone), keys?.map((k) => k.name) ?? [])
  return (
    <section data-state={state} className="space-y-4">
      {keys && keys.length > 0 && (
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-2 text-muted-foreground">
            <p>{t("keys.intro")}</p>
            <span className="text-xs tabular-nums">{keys.length === 1 ? t("keys.single") : t("keys.count_summary", keys.length)}</span>
          </div>
        </div>
      )}
      <CreateKeyDialog
        open={creating && verified && !!(keys || create.value || create.pending || create.error)}
        replacement={replacement}
        onReplace={hours => replacement && issue({ prefix: replacement.prefix, grace_hours: hours })}
        suggestedName={suggestedName}
        pending={Boolean(create.pending)}
        error={create.error}
        issued={create.value}
        user={owner.user}
        returnFocus={replacement ? opener : createButton}
        onClose={closeDialog}
        onCreate={issue}
      />
      {deleted && <p ref={deletedNotice} tabIndex={-1} role="status" className="text-success outline-none focus-visible:ring-2 focus-visible:ring-ring">{t("keys.deleted")}</p>}
      {bearer && owner.key_name && keys && !keys.some((k) => k.id === current) &&
        <p>{owner.key_name} · {t("keys.current")}</p>}
      {list.loading ? <PortalLoading /> : list.error ? <PortalErrorView error={list.error} retry={list.reload} /> :
        !keys!.length && !target ? (
          <div data-state="empty" className="flex flex-col items-center gap-3 py-16 text-center">
            <KeyRound aria-hidden className="size-6 text-muted-foreground" />
            <Heading level={2}>{t("keys.empty")}</Heading>
            <p className="max-w-120 text-muted-foreground">{t("keys.empty_hint")}</p>
            {verified && <Button ref={createButton} onClick={() => setCreating(true)}><Plus />{t("keys.new")}</Button>}
          </div>
        ) : (
          <KeyRows
            search={search}
            highlightKeyId={highlightKeyId}
            keys={keys!}
            now={now}
            current={current}
            target={target}
            revokePending={Boolean(revoke.pending)}
            revokeError={revoke.error}
            verified={verified}
            replace={bearer ? undefined : (key, el) => {
              opener.current = el
              setReplacement(key)
              setCreating(true)
            }}
            select={(key, el) => {
              opener.current = el
              setDeleted(false)
              revoke.clear()
              setTarget(key)
            }}
            cancelRevoke={cancelRevoke}
            confirmRevoke={remove}
          />
        )}
    </section>
  )
}

export default function KeysPage({ hash }: PageProps) {
  const { t } = useI18n()
  const profile = usePortal<Profile>("/portal/api/me", 0, validOwner)
  // Only the last verified profile survives a temporary failure, and a 401 or
  // 403 clears it at once so an ended session never keeps the page open. Never
  // use this name to authorize a read or a write.
  const lost = profile.error instanceof PortalError && [401, 403].includes(profile.error.status)
  const shownProfile = useLastGood({ data: profile.data, error: lost ? profile.error : null })
  const draftOwner = shownProfile?.principal.user
  const params = new URLSearchParams(hash.split("?")[1])
  // The tool in the address is that of a panel. The keys above stay as they are.
  const showTools = params.has("open")
  // Coordinate a single page leave question without sharing either input.
  const [trial, setTrial] = useState(false)
  const [request, setRequest] = useState<ServiceRequestState>()
  const own = new URLSearchParams(params)
  own.delete("open")
  const scroller = useRef<HTMLDivElement>(null)
  const highlightKeyId = params.get("key") ?? ""
  const newKeyRequested = params.get("new") === "1"
  const [creating, setCreating] = useState(newKeyRequested)
  const [count, setCount] = useState<number>()
  const createButton = useRef<HTMLButtonElement>(null)
  const [turn, refresh] = useReducer((n: number) => n + 1, 0)
  // The quick action links here with ?new=1, also when the page is already open.
  const [seenHash, setSeenHash] = useState(hash)
  if (seenHash !== hash) {
    setSeenHash(hash)
    if (newKeyRequested) setCreating(true)
  }
  // A temporary profile failure closes an open create dialog with the rest of
  // the one-time key material. A later profile read does not reopen it.
  if (profile.error && shownProfile && creating) setCreating(false)
  return (
    <PortalPage ref={scroller} title={t("nav.member-tools")} testId="keys-page"
      refresh={{ onClick: () => { profile.reload(); refresh() } }}
      actions={<>
        {profile.data && !!count && <Button ref={createButton} onClick={() => setCreating(true)}><Plus />{t("keys.new")}</Button>}
      </>}>
      <div className="space-y-6 wrap-anywhere">
        {profile.error && !shownProfile ? <PortalErrorView error={profile.error} retry={profile.reload} /> :
          shownProfile ? <>
            {profile.error && <PortalErrorView error={profile.error} retry={profile.reload} message={t("usage.stale")} />}
            <PersonalKeys key={JSON.stringify([shownProfile.principal.user, own.toString()])} refresh={turn} owner={shownProfile.principal} verified={!!profile.data} search={params.get("q") ?? ""} highlightKeyId={highlightKeyId} creating={creating} setCreating={setCreating} onCount={setCount} createButton={createButton} />
          </> : <PortalLoading />}
        {draftOwner && !hasPortalKey() && <div hidden={!profile.data}>
          <ManagedServices key={draftOwner} refresh={turn} unavailable={!profile.data}
            trial={showTools && trial} onRequest={setRequest} />
        </div>}
        {showTools && draftOwner && <Resources key={draftOwner} page="member-tools" search={params.toString()} scroller={scroller}
          profile={profile.data} refresh={profile.reload} request={request} onTrial={setTrial} />}
      </div>
    </PortalPage>
  )
}
