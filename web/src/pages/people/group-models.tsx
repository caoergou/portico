import * as React from "react"

import { CountFilter } from "@/components/filters"
import { PortalEmpty, PortalErrorView, PortalLoading, SearchBox, errorKey } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { useI18n } from "@/i18n"
import { PortalError, portalJSON } from "@/lib/portal"
import { cn } from "@/lib/utils"
import type { Directory } from "../models/data"
import { FamilySection, SummaryHead, SummaryRow, familiesOf, inReadingOrder, modelType, toggled, type ListedModel } from "../models/model-list"
import { MODEL_TYPES } from "../vendors/mainstream"
import type { Entitlements, GroupAccess } from "./data"

type GroupModel = ListedModel & { access_id: string; locked: boolean }

/** One read of what the groups may use and of what the models are, so that counts, families and locks agree. */
export type ModelAccess = { access: Entitlements; dir?: Directory }

/** The models that say something about a group or a member: every model it can be given, and those the configuration file gives it. */
export function groupModels({ access: { configured_models }, dir }: ModelAccess, access: Pick<GroupAccess, "models" | "configured">) {
  const may = new Set(access.models), locked = new Set(access.configured)
  // The gateway names a model of a connected provider "managed/<name>", one of the configuration file by its ID.
  const known = new Map<string, ListedModel>(Object.values(dir?.model_summaries ?? {}).map((s) => ["managed/" + s.public_model, s]))
  for (const m of configured_models ?? []) if (may.has(m.public_model)) known.set(m.public_model, { ...m, configured: true })
  // The directory can miss a model that is allowed. Its price is then not known.
  for (const id of may) if (!known.has(id)) known.set(id, { public_model: id.replace(/^managed\//, "") })
  const listed: GroupModel[] = inReadingOrder([...known].map(([id, m]) => ({ ...m, access_id: id, locked: locked.has(id) })))
  return { listed, allowed: listed.filter((m) => may.has(m.access_id)) }
}

/** What lets a group use models that do not exist yet, in words. */
export function laterModels(a: GroupAccess, t: ReturnType<typeof useI18n>["t"]) {
  if (a.all_models) return []
  return [...a.providers.map((p) => p.id === "managed" ? t("people.managedModels") : t("people.from", p.name || p.id, t("people.models"))),
    ...(a.patterns.length ? [t("people.matching", a.patterns.map((v) => v.replace(/^managed\//, "")).join(" · "))] : [])]
}

function openPage(page: string) {
  window.history.pushState(null, "", page)
  window.dispatchEvent(new PopStateEvent("popstate"))
}

/** Why nothing was saved. After a conflict it also says whether the list is current. */
function refusal(error: unknown, outdated: boolean, unread: boolean) {
  if (!(error instanceof PortalError)) return "portal.error"
  if (error.status === 409 && outdated) return unread ? "people.accessChangedUnread" : "people.accessChangedReading"
  return error.status === 409 ? "people.accessChanged" : error.kind === "configured_model" ? "people.modelLocked"
    : error.kind === "unknown_model" ? "people.modelGone" : errorKey(error)
}

const searchID = "tool:web-search"
const FILTERS = ["all", "allowed", "blocked"] as const
type Filter = (typeof FILTERS)[number]

/** Asks before unsaved ticks are lost. True means that it took over. */
export type LeaveGuard = React.RefObject<((leave: () => void) => boolean) | null>

export function GroupModels({ group, read, error, groupName, guardRef, reload }: {
  group: string
  /** The latest read. A failed one keeps the last. */
  read?: ModelAccess
  error?: Error | null
  groupName: (id: string) => string
  guardRef: LeaveGuard
  reload: () => void
}) {
  const { t } = useI18n()
  const readRef = React.useRef(read)
  React.useEffect(() => { readRef.current = read }, [read])
  const [drafts, setEdits] = React.useState<ReadonlyMap<string, boolean>>(new Map())
  // What this panel saved counts only until the next read, which may hold a later change by someone else.
  const [saved, setSaved] = React.useState<{ over?: Entitlements; values: ReadonlyMap<string, boolean>; revision: string }>()
  // The access that a conflict proved to be out of date.
  const [outdated, setOutdated] = React.useState<Entitlements>()
  const [result, setResult] = React.useState<{ saved: number } | { error: unknown }>()
  const [busy, setBusy] = React.useState(false)
  const [query, setQuery] = React.useState("")
  const term = React.useDeferredValue(query.trim().toLowerCase())
  const [type, setType] = React.useState<"all" | ReturnType<typeof modelType>>("all")
  // A filter keeps the rows it had when it was chosen, so a tick never removes one.
  const [filter, setFilter] = React.useState<{ by: Filter; allowed: ReadonlySet<string> }>({ by: "all", allowed: new Set() })
  const [folded, setFolded] = React.useState<ReadonlySet<string>>(new Set())
  const [leaving, setLeaving] = React.useState<() => void>()
  const mine = read?.access.groups.find((g) => g.name === group)?.access
  const { models, allows } = React.useMemo(() => {
    if (!read || !mine) return { models: [], allows: undefined }
    const { listed, allowed } = groupModels(read, mine)
    return { models: listed, allows: new Set(allowed.map((m) => m.access_id)) }
  }, [read, mine])
  const families = React.useMemo(() => familiesOf(models), [models])
  const own = saved?.over === read?.access ? saved : undefined
  const before = (s: GroupModel) => own?.values.get(s.access_id) ?? allows?.has(s.access_id) ?? false
  // A later read can already hold what an edit asks for, or lock the model.
  const edits = new Map(models.flatMap((s) => {
    const want = drafts.get(s.access_id)
    return want === undefined || s.locked || want === before(s) ? [] : [[s.access_id, want] as const]
  }))
  const searchBefore = own?.values.get(searchID) ?? mine?.web_search
  const searchDraft = drafts.get(searchID)
  if (searchBefore !== undefined && !mine?.search_configured && searchDraft !== undefined && searchDraft !== searchBefore) edits.set(searchID, searchDraft)
  const changes = edits.size
  const stale = !!read && read.access === outdated

  React.useEffect(() => {
    guardRef.current = (leave) => {
      if (busy) return true
      if (!changes) return false
      setLeaving(() => leave)
      return true
    }
    return () => { guardRef.current = null }
  }, [guardRef, busy, changes])

  if (!mine || !allows) return <div className="p-4">{error || read ? <PortalErrorView error={error} retry={reload} /> : <PortalLoading />}</div>
  if (!models.length && searchBefore === undefined) return <div className="p-4"><PortalEmpty title={t("people.noModelsYet")} /></div>

  const ticked = (s: GroupModel) => s.locked || (edits.get(s.access_id) ?? before(s))
  const allowed = new Set(models.filter(ticked).map((s) => s.access_id))
  const added = [...edits].filter(([id, want]) => want && id !== searchID).length
  const removed = [...edits].filter(([id, want]) => !want && id !== searchID).length

  const types = [...MODEL_TYPES, "unknown" as const].map((kind) => ({ kind, count: models.filter((s) => modelType(s) === kind).length })).filter((x) => x.count)
  const shown = (s: GroupModel, family: string) =>
    (!term || [s.public_model, s.display_name, s.family, family].some((v) => v?.toLowerCase().includes(term)))
    && (type === "all" || modelType(s) === type)
    && (filter.by === "all" || filter.allowed.has(s.access_id) === (filter.by === "allowed"))
  const sections = families.map((f) => {
    const label = f.label || t("vendors.otherFamilies")
    const members = models.filter((s) => f.ids.has(s.public_model))
    // The header speaks of the whole family, whichever rows are listed.
    return { key: f.key, label, count: `${members.filter(ticked).length} / ${members.length}`, rows: members.filter((s) => shown(s, f.label)) }
  }).filter((f) => f.rows.length)

  function tick(rows: GroupModel[], want: boolean) {
    const next = new Map(edits)
    for (const s of rows) {
      if (want === before(s)) next.delete(s.access_id)
      else next.set(s.access_id, want)
    }
    setEdits(next)
    setResult(undefined)
  }
  function choose(by: string) {
    // Choosing the active filter again brings its rows up to date.
    setFilter({ by: (FILTERS.find((f) => f === by) ?? filter.by), allowed })
  }
  function search(value: string) {
    setQuery(value)
    setFolded(new Set())
  }
  function clearFilters() {
    search("")
    setType("all")
    choose("all")
  }
  function discard() {
    setEdits(new Map())
    setResult(undefined)
  }
  async function save() {
    if (busy || stale || !mine || !edits.size) return
    const pick = (want: boolean) => [...edits].filter(([id, v]) => id !== searchID && v === want).map(([id]) => id)
    setBusy(true)
    setResult(undefined)
    try {
      const { revision } = await portalJSON<{ revision: string }>(`/admin/api/groups/${encodeURIComponent(group)}/models`, {
        method: "PUT", body: { revision: own?.revision ?? mine.revision, add: pick(true), remove: pick(false), web_search: edits.get(searchID) }, validate: (r) => typeof r?.revision === "string",
      })
      setSaved({ over: readRef.current?.access, values: new Map([...own?.values ?? [], ...edits]), revision })
      setEdits(new Map())
      setResult({ saved: edits.size })
    } catch (e) {
      // The ticks stay for another try, on top of what the next read shows.
      setResult({ error: e })
      if (e instanceof PortalError && e.status === 409) setOutdated(readRef.current?.access)
    }
    setBusy(false)
    reload()
  }

  const pending = [
    added && removed ? t("people.modelsAddedRemoved", added, removed) : added ? t("people.modelsAdded", added) : removed ? t("people.modelsRemoved", removed) : "",
    edits.has(searchID) ? t(edits.get(searchID) ? "people.searchAdd" : "people.searchRemove") : "",
  ].filter(Boolean).join(" · ") || t("people.noChanges")
  const later = laterModels(mine, t)
  const counts = { all: models.length, allowed: allowed.size, blocked: models.length - allowed.size }
  const labels = { all: t("status.all"), allowed: t("people.allowed"), blocked: t("people.notAllowed") }

  return <>
    <div className="space-y-2 p-4 pb-2">
      {searchBefore !== undefined && <label className={cn("flex min-h-11 items-start gap-3 border-b pb-2", !mine.search_configured && "cursor-pointer")}>
        <input type="checkbox" className="mt-0.5 size-4 shrink-0 accent-primary" aria-label={t("people.webSearch")}
          checked={edits.get(searchID) ?? searchBefore} disabled={busy || mine.search_configured}
          onChange={(e) => { setEdits(new Map(edits).set(searchID, e.target.checked)); setResult(undefined) }} />
        <span className="text-sm font-medium">{t("people.webSearch")}
          <span className="block text-xs font-normal text-muted-foreground">{t(mine.search_configured ? "people.searchLocked" : "people.searchScope")}</span>
          {mine.search_available === false && <span className="block text-xs font-normal text-warning">{t("people.noSearchVendor")}</span>}
        </span>
      </label>}
      {models.length > 0 && <><div className="flex flex-wrap items-center gap-2">
        <SearchBox fill value={query} onChange={search} label={t("people.searchModels")} />
        {types.length > 1 && <Select value={type} onValueChange={(v) => setType(v as typeof type)}>
          <SelectTrigger prefix={t("vendors.type")} data-testid="group-model-types"><SelectValue /></SelectTrigger>
          <SelectContent>
            <SelectItem value="all">{t("vendors.typeAll")}</SelectItem>
            {types.map(({ kind, count }) => <SelectItem key={kind} value={kind}>{kind === "unknown" ? t("models.typeUnknown") : t(`vendors.type.${kind}`)} ({count})</SelectItem>)}
          </SelectContent>
        </Select>}
      </div>
      <div className="flex flex-wrap items-end justify-between gap-x-4 gap-y-2">
        <CountFilter value={filter.by} choose={choose} options={FILTERS.map((by) => ({ id: by, label: labels[by], count: String(counts[by]) }))} />
        <SummaryHead className="pe-4" />
      </div></>}
      {later.length > 0 && <p className="text-xs text-muted-foreground">{t("people.includes", later.join(" · "))}</p>}
      {error && <PortalErrorView error={error} retry={reload} />}
    </div>
    <div className="mx-1.5 min-h-0 grow scroll-pt-10 overflow-y-auto border-y" data-testid="group-model-list">
      {sections.map(({ key, label, count, rows }) => {
        const open = rows.filter((s) => !s.locked)
        const on = rows.filter(ticked).length
        const all = on === rows.length
        return <FamilySection key={key} label={label} count={count} open={!folded.has(key)} fold={() => setFolded(toggled(folded, key))}
          box={<label className="flex min-h-9 cursor-pointer items-center ps-2.5 pe-3 max-sm:min-h-11">
            <input type="checkbox" className="size-4 accent-primary" data-family={key} aria-label={t("people.tickFamily", label, rows.length)}
              checked={all} disabled={busy || !open.length} ref={(el) => { if (el) el.indeterminate = on > 0 && !all }}
              onChange={() => tick(open, open.some((s) => !ticked(s)))} />
          </label>}>
          {rows.map((s) => {
            const locked = s.locked, on = ticked(s)
            const others = read!.access.groups.filter((g) => !g.admin && g.name !== group && g.access?.models.includes(s.access_id)).map((g) => groupName(g.name))
            return <SummaryRow key={s.access_id} model={s}
              leave={(e, page) => { if (guardRef.current?.(() => openPage(page))) e.preventDefault() }}
              pick={{ checked: on, highlight: on && !locked, tickable: !locked && !busy, disabled: locked || busy, toggle: () => tick([s], !on) }}
              notes={locked && <span className="text-xs text-muted-foreground">{t("models.configLocked")}</span>}
              details={others.length > 0 && <span className="block text-xs text-muted-foreground">{t("people.alsoAllowed", others.join(" · "))}</span>} />
          })}
        </FamilySection>
      })}
      {!sections.length && <div className="px-4"><PortalEmpty title={t(models.length ? "vendors.noMatchingModels" : "people.noModelsYet")}>
        {models.length > 0 && <Button type="button" variant="outline" onClick={clearFilters}>{t("vendors.clearFilter")}</Button>}
      </PortalEmpty></div>}
    </div>
    <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2 p-4" data-testid="group-model-bar">
      <div role="status" className="min-w-0 flex-1 tabular-nums">
        {result && ("error" in result
          ? <PortalErrorView error={result.error} message={t("people.notSaved", t(refusal(result.error, stale, !!error)))} />
          : <p className="text-success">{t("people.modelsSaved", result.saved)}</p>)}
        {busy ? <p>{t("people.modelsSaving")}</p>
          : (edits.size > 0 || !result) && <p className={edits.size ? "" : "text-muted-foreground"}>{pending}</p>}
      </div>
      <div className="ms-auto flex shrink-0 items-center gap-2">
        <Button type="button" variant="outline" disabled={busy || !edits.size} onClick={discard}>{t("people.discard")}</Button>
        <Button type="button" disabled={busy || stale || !edits.size} onClick={save}>{t("people.saveModels")}</Button>
      </div>
    </div>
    <Dialog open={!!leaving} onOpenChange={(open) => { if (!open) setLeaving(undefined) }}>
      <DialogContent showCloseButton={false}>
        <DialogHeader>
          <DialogTitle>{t("people.leaveTitle")}</DialogTitle>
          <DialogDescription>{t("people.leaveNote", pending)}</DialogDescription>
        </DialogHeader>
        <DialogFooter>
          <Button type="button" variant="outline" onClick={() => setLeaving(undefined)}>{t("people.keepEditing")}</Button>
          <Button type="button" variant="destructive" onClick={() => { setLeaving(undefined); discard(); leaving?.() }}>{t("people.discard")}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  </>
}
