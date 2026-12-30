import * as React from "react"
import { DownloadIcon, RefreshCwIcon } from "lucide-react"
import { Heading } from "@/components/heading"
import { PortalErrorView, PortalLoading, PortalRefreshing } from "@/components/portal"
import { StatusDot } from "@/components/status-dot"
import { NativeSelect } from "@/components/ui/native-select"
import { Button } from "@/components/ui/button"
import { Switch } from "@/components/ui/switch"
import { useI18n } from "@/i18n"
import { dayOf, minuteTime, UTC } from "@/lib/time"
import { useTime } from "@/lib/time-zone"
import { Input } from "@/components/ui/input"
import { currencyCode, setDisplayCurrency } from "@/lib/currency"
import { Badge } from "@/components/ui/badge"
import { demoMessage, originRefusal, PortalError, portalFetch, portalJSON } from "@/lib/portal"
import { demoVersion } from "@/lib/demo-version"
import { cn } from "@/lib/utils"
import { download, signInMethods, useSetting, validVisibility, type Visibility } from "./data"
import { SaveBar, type PendingLine } from "./save-bar"

// One domain of the tab. The name and what to know stand on the left, the settings on the right.
function Group({ title, hint, hintId, refreshing, children }: { title: string; hint: string; hintId?: string; refreshing?: boolean; children: React.ReactNode }) {
  return (
    <section aria-busy={refreshing} className="relative grid gap-x-8 gap-y-4 lg:grid-cols-3">
      {refreshing && <PortalRefreshing />}
      <div>
        <Heading level={2}>{title}</Heading>
        <p id={hintId} className="mt-1 text-sm text-muted-foreground">{hint}</p>
      </div>
      <div className="min-w-0 lg:col-span-2">{children}</div>
    </section>
  )
}

// Every row has its name and its value on the same two edges.
const rowClass = "grid gap-x-4 gap-y-1.5 border-b py-3 first:pt-0 last:border-b-0 last:pb-0 md:grid-cols-3 md:items-baseline"
const valueClass = "min-w-0 wrap-anywhere md:col-span-2"

function Row({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <div className={rowClass}>
      <dt className="font-semibold">{title}</dt>
      <dd className={valueClass}>{children}</dd>
    </div>
  )
}

const visibilityPath = "/admin/api/settings/member-visibility"
const catalogStatusPath = "/admin/api/catalog"
const catalogSyncPath = "/admin/api/catalog/sync"

type CatalogStatus = {
  available?: boolean
  providers?: number
  models?: number
  source?: string
  embedded?: boolean
  snapshot_captured_at?: string
  loaded_at?: string
  stale?: boolean
  proxy?: string
  proxy_profiles?: string[]
  proxy_labels?: Record<string, string>
  sync_enabled?: boolean
  sync_failed_at?: string
}

// 远程目录展示 loaded_at，缺失或无效时回退到 snapshot_captured_at 的日期（该日期由快照自带，不随时区变化）。
// 内置快照的 loaded_at 只是网关的启动时间，因此由调用方省略。
export function formatCatalogTime(zone: string, loadedAt?: string, snapshotCapturedAt?: string): string {
  return (loadedAt && minuteTime(loadedAt, zone)) || (snapshotCapturedAt ? dayOf(snapshotCapturedAt, UTC) : "")
}

function validCatalogStatus(v: CatalogStatus): boolean {
  return !!v && typeof v === "object" && (
    v.available === false || (typeof v.providers === "number" && typeof v.models === "number")
  )
}

export function catalogSyncFailureKey(type: unknown, code?: unknown) {
  const reason = demoMessage(code)
  if (reason) return reason
  if (type === "catalog_proxy_unavailable") return "settings.catalogProxyUnavailable"
  if (type === "catalog_proxy_save_failed") return "settings.catalogProxySaveFailed"
  return "settings.catalogSyncFailed"
}

export function ModelCatalogSection({ initial, reload }: { initial: CatalogStatus; reload: () => void }) {
  const { t, locale } = useI18n()
  const { zone } = useTime()
  const [status, setStatus] = React.useState<CatalogStatus>(initial)
  const [proxy, setProxy] = React.useState(() => initial.proxy || "system")
  const [busy, setBusy] = React.useState(false)
  const [notice, setNotice] = React.useState<"synced" | PortalError | { key: ReturnType<typeof catalogSyncFailureKey>; id?: string }>()
  // A new answer updates the row. A proxy that was chosen and not used yet stays.
  const [read, setRead] = React.useState(initial)
  if (initial !== read) {
    setRead(initial)
    setStatus(initial)
    setNotice(undefined)
    // status, not read: a sync saves its proxy without a new read.
    if (proxy === (status.proxy || "system")) setProxy(initial.proxy || "system")
  }

  const profiles = [...new Set(["system", "direct", ...(status.proxy_profiles ?? []), proxy].filter(Boolean))]
  const labelFor = (p: string) =>
    status.proxy_labels?.[p] ?? (p === "system" ? t("settings.catalogSystemProxy") : p === "direct" ? t("settings.direct") : p)

  async function syncNow() {
    if (busy) return
    setBusy(true)
    setNotice(undefined)
    try {
      const res = await portalFetch(catalogSyncPath, {
        method: "POST",
        headers: { Accept: "application/json", "Content-Type": "application/json" },
        body: JSON.stringify({ proxy }),
      })
      const refusal = originRefusal(res)
      if (refusal) return setNotice(refusal)
      const payload = await res.json().catch(() => null)
      if (res.ok && payload && validCatalogStatus(payload)) {
        setStatus(payload)
        setNotice("synced")
      } else {
        if (payload?.status && validCatalogStatus(payload.status)) setStatus(payload.status)
        setNotice({ key: catalogSyncFailureKey(payload?.error?.type, payload?.error?.code), id: res.headers.get("X-Tollarch-Request-Id") ?? "" })
      }
    } catch {
      setNotice({ key: "settings.catalogSyncFailed" })
    } finally {
      setBusy(false)
    }
  }

  const summary = status.providers === undefined || status.models === undefined ? t("settings.unknown")
    : t("settings.catalogSummary", status.providers.toLocaleString(locale), status.models.toLocaleString(locale))
  const isRemote = status.embedded === false
  const capturedDate = formatCatalogTime(zone, isRemote ? status.loaded_at : undefined, status.snapshot_captured_at)
  const failedAt = status.sync_failed_at ? minuteTime(status.sync_failed_at, zone) : ""

  return (
    <dl data-testid="settings-model-catalog">
      <Row title={t("settings.catalogCurrent")}>
        <p>{summary}</p>
        <p data-testid="catalog-date" className="mt-1 text-muted-foreground">
          {t(isRemote ? "settings.catalogSourceRemote" : "settings.catalogSourceEmbedded")}
          {capturedDate ? ` · ${t("settings.catalogCapturedAt", capturedDate)}` : ""}
        </p>
        {status.available === false && (
          <Button type="button" variant="outline" className="mt-2" onClick={reload}>{t("settings.catalogRefresh")}</Button>
        )}
      </Row>
      {status.available !== false && status.sync_enabled !== undefined && (
        <Row title={t("settings.catalogUpdates")}>
          <div data-testid="catalog-updates">
            <StatusDot tone={!status.sync_enabled || failedAt ? "warn" : "ok"} className={status.sync_enabled && !failedAt ? undefined : "text-warning"}
              label={!status.sync_enabled ? t("settings.catalogUpdatesOff") : failedAt ? t("settings.catalogUpdateFailedAt", failedAt) : t("settings.catalogUpdatesOn")} />
            {!status.sync_enabled && !demoVersion && <p className="mt-1 text-muted-foreground">{t("settings.catalogUpdatesOffHint")}</p>}
          </div>
        </Row>
      )}
      <Row title={t("settings.catalogProxy")}>
        <div className="flex flex-wrap items-center gap-2">
          <NativeSelect
            aria-label={t("settings.catalogProxy")}
            data-testid="catalog-sync-proxy"
            className="w-44"
            value={proxy}
            disabled={busy}
            onChange={e => { setProxy(e.currentTarget.value); setNotice(undefined) }}
          >
            {profiles.map(p => <option key={p} value={p}>{labelFor(p)}</option>)}
          </NativeSelect>
          <Button
            type="button"
            variant="outline"
            data-testid="catalog-sync-button"
            disabled={busy}
            onClick={syncNow}
          >
            <RefreshCwIcon className={busy ? "animate-spin" : undefined} />
            {t(busy ? "settings.catalogSyncing" : "settings.catalogSyncNow")}
          </Button>
          {notice === "synced" && (
            <span role="status" className="text-sm text-success">{t("settings.catalogSynced")}</span>
          )}
          {notice instanceof PortalError ? <PortalErrorView error={notice} /> : notice && notice !== "synced" && (
            <span role="alert" className="text-sm text-warning wrap-anywhere">
              {t(notice.key)}
              {notice.id && <span className="block font-mono text-xs text-muted-foreground">{t("shell.request_id", notice.id)}</span>}
            </span>
          )}
        </div>
      </Row>
    </dl>
  )
}

function VisibilitySwitch({ initial, reload }: { initial: Visibility; reload: () => void }) {
  const { t } = useI18n()
  const [value, setValue] = React.useState(initial)
  const [busy, setBusy] = React.useState(false)
  const [saved, setSaved] = React.useState(false)
  const [error, setError] = React.useState<unknown>()
  // A new answer replaces the row and its error, also when the revision is the same.
  const [read, setRead] = React.useState(initial)
  if (initial !== read) {
    setRead(initial)
    setValue(initial)
    setError(undefined)
  }

  React.useEffect(() => {
    if (!saved) return
    const timer = window.setTimeout(() => setSaved(false), 3000)
    return () => window.clearTimeout(timer)
  }, [saved])

  async function save() {
    if (busy || error) return
    setBusy(true)
    setSaved(false)
    try {
      setValue(await portalJSON<Visibility>(visibilityPath, {
        method: "PUT", body: { revision: value.revision, show_providers: !value.show_providers },
        validate: validVisibility,
      }))
      setSaved(true)
    } catch (error) {
      setError(error)
    } finally {
      setBusy(false)
    }
  }
  return (
    <>
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
        <Switch className="max-md:after:-inset-y-3.5" checked={busy ? !value.show_providers : value.show_providers}
          aria-label={t("settings.visibility")} aria-describedby="visibility-info"
          aria-busy={busy} aria-disabled={busy || undefined} disabled={!!error} onCheckedChange={save} />
        <span role="status" className={cn("text-sm", saved ? "text-success" : "text-muted-foreground")}>
          {busy ? t("models.saving") : saved ? t("settings.visibilitySaved") : ""}
        </span>
      </div>
      {!!error && <PortalErrorView error={error} retry={reload} />}
    </>
  )
}

export function Exports() {
  const { t } = useI18n()
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState<unknown>()
  const [saved, setSaved] = React.useState(false)
  async function save(path: string, name: string) {
    if (busy) return
    setBusy(true)
    setError(undefined)
    setSaved(false)
    try {
      await download(path, name)
      setSaved(true)
    } catch (e) {
      setError(e)
    } finally {
      setBusy(false)
    }
  }
  return (
    <div className="flex flex-wrap items-center gap-2">
      <Button variant="outline" disabled={busy} onClick={() => save("/admin/api/usage/export.csv", "tollarch-billing.csv")}>
        <DownloadIcon />{t("settings.billing")}
      </Button>
      <Button variant="outline" disabled={busy} onClick={() => save("/admin/api/audit.csv?origin=all", "tollarch-requests.csv")}>
        <DownloadIcon />{t("settings.audit")}
      </Button>
      {saved && <span role="status">{t("settings.download")}</span>}
      {!!error && <PortalErrorView error={error} />}
    </div>
  )
}

export const SUPPORTED_CURRENCIES = ["USD", "CNY", "EUR", "GBP", "JPY", "HKD", "SGD"] as const

// Reference units per 1 USD prefilled when switching to a currency with no saved rate,
// so the field never displays a bare placeholder number that fails validation on save.
export const DEFAULT_UNITS_PER_USD: Partial<Record<(typeof SUPPORTED_CURRENCIES)[number], string>> = {
  CNY: "7.2",
  EUR: "0.92",
  GBP: "0.79",
  JPY: "150",
  HKD: "7.8",
  SGD: "1.34",
}

export function defaultUnitsPerUSD(code: string): string | undefined {
  return DEFAULT_UNITS_PER_USD[code as (typeof SUPPORTED_CURRENCIES)[number]]
}

export function resolveRateOnSelect(
  current: Record<string, string>,
  autoFilled: ReadonlySet<string>,
  prevDisplay: string,
  nextDisplay: string,
): { rates: Record<string, string>; autoFilled: Set<string> } {
  const nextRates = { ...current }
  const nextAuto = new Set(autoFilled)
  if (prevDisplay !== "USD" && prevDisplay !== nextDisplay && nextAuto.has(prevDisplay)) {
    nextRates[prevDisplay] = ""
    nextAuto.delete(prevDisplay)
  }
  if (nextDisplay !== "USD") {
    const existing = (nextRates[nextDisplay] ?? "").trim()
    const fallback = defaultUnitsPerUSD(nextDisplay)
    if (!existing && fallback) {
      nextRates[nextDisplay] = fallback
      nextAuto.add(nextDisplay)
    } else if (!(nextDisplay in nextRates)) {
      nextRates[nextDisplay] = ""
    }
  }
  return { rates: nextRates, autoFilled: nextAuto }
}

const currencyPath = "/admin/api/limits/settings"
type CurrencySettings = {
  revision: number
  settings: { timezone: string; exchange_rates: Record<string, number>; display_currency: string }
}
function validCurrency(v: CurrencySettings) {
  const s = v?.settings
  return Number.isSafeInteger(v?.revision) && v.revision >= 0 && typeof s?.timezone === "string"
    && currencyCode(s.display_currency) && !!s.exchange_rates && typeof s.exchange_rates === "object"
    && Object.entries(s.exchange_rates).every(([c, r]) => currencyCode(c) && Number.isFinite(r) && r > 0)
}

// Positive decimals only; blank removes the rate.
export function rateValue(text: string) {
  const t = text.trim()
  if (!t) return undefined
  const n = Number(t)
  return /^\d+(?:\.\d+)?$/.test(t) && Number.isFinite(n) && n > 0 ? n : null
}

export function formatUnitsPerUSD(usdPerUnit: number | undefined) {
  if (usdPerUnit == null || !Number.isFinite(usdPerUnit) || usdPerUnit <= 0) return ""
  const units = Number((1 / usdPerUnit).toPrecision(12))
  const fixed = units >= 1e-4 ? units.toFixed(6).replace(/\.?0+$/, "") : units.toFixed(10).replace(/\.?0+$/, "")
  return fixed && Number(fixed) > 0 ? fixed : String(units)
}

function formatReciprocal(usdPerUnit: number) {
  return usdPerUnit >= 1e-4 ? usdPerUnit.toFixed(6).replace(/\.?0+$/, "") : usdPerUnit.toPrecision(4)
}

export function invalidRateFocusTarget(
  parsed: readonly (readonly [string, number | null | undefined])[],
  display: string,
  usable: readonly string[],
): string | undefined {
  const badCode = parsed.find(([, r]) => r === null)?.[0]
  if (badCode) return badCode
  if (!usable.includes(display) && display !== "USD") return display
  return undefined
}

/** What was typed and is not saved, with the settings it started from. */
export type CurrencyDraft = { base: CurrencySettings; display: string; rates: Record<string, string>; autoFilled: Set<string> }

const savedUnits = ({ settings }: CurrencySettings): Record<string, string> =>
  Object.fromEntries(Object.entries(settings.exchange_rates).map(([c, r]) => [c, formatUnitsPerUSD(r)]))

/** The form as it opens on saved settings. */
export function startCurrency(saved: CurrencySettings): CurrencyDraft {
  const initialUnits = savedUnits(saved)
  const baseCodes = [...new Set([
    "CNY",
    ...Object.keys(saved.settings.exchange_rates),
    ...(saved.settings.display_currency !== "USD" ? [saved.settings.display_currency] : []),
  ])]
  const initRates: Record<string, string> = {}
  const initAuto = new Set<string>()
  for (const c of baseCodes) {
    if (initialUnits[c]) {
      initRates[c] = initialUnits[c]
    } else if (c === saved.settings.display_currency && c !== "USD" && defaultUnitsPerUSD(c)) {
      initRates[c] = defaultUnitsPerUSD(c)!
      initAuto.add(c)
    } else {
      initRates[c] = ""
    }
  }
  return { base: saved, display: saved.settings.display_currency, rates: initRates, autoFilled: initAuto }
}

const typed = (draft: CurrencyDraft, code: string) => (draft.rates[code] ?? "").trim()

/** The codes whose rate differs from the form as it opened. */
function editedRates(draft: CurrencyDraft) {
  const start = startCurrency(draft.base)
  return [...new Set([...Object.keys(start.rates), ...Object.keys(draft.rates)])].filter((c) => typed(draft, c) !== typed(start, c))
}

const currencyEdited = (draft: CurrencyDraft) =>
  draft.display !== draft.base.settings.display_currency || editedRates(draft).length > 0

/**
 * The changed fields only, on top of newer settings. Undefined when nothing is
 * left to save. A suggested rate is no change of the administrator, so a rate
 * that somebody saved takes its place.
 */
export function rebaseCurrency(draft: CurrencyDraft, latest: CurrencySettings): CurrencyDraft | undefined {
  const next = startCurrency(latest)
  if (draft.display !== draft.base.settings.display_currency) next.display = draft.display
  for (const c of editedRates(draft)) {
    if (draft.autoFilled.has(c) && latest.settings.exchange_rates[c]) continue
    next.rates[c] = draft.rates[c] ?? ""
    if (draft.autoFilled.has(c)) next.autoFilled.add(c)
    else next.autoFilled.delete(c)
  }
  return currencyEdited(next) ? next : undefined
}

// The page holds the draft, so that it outlives a change of tab.
export function Currency({ saved: read, reload, done, setDone, draft: draftProp, onDraft }: {
  saved: CurrencySettings; reload: () => void; done: boolean; setDone: (v: boolean) => void
  draft?: CurrencyDraft; onDraft?: (draft: CurrencyDraft | undefined) => void
}) {
  const { t } = useI18n()
  const [ownDraft, setOwnDraft] = React.useState<CurrencyDraft>()
  const draft = onDraft ? draftProp : ownDraft
  const setDraft = onDraft ?? setOwnDraft
  // The answer to a save counts until a read is as new.
  const [written, setWritten] = React.useState<CurrencySettings>()
  const saved = written && written.revision > read.revision ? written : read
  const start = React.useMemo(() => startCurrency(saved), [saved])
  const { rates, autoFilled, display } = draft ?? start
  // Someone else saved since the first edit.
  const conflict = !!draft && draft.base.revision !== saved.revision
  // Until that is settled the form shows only the own changes, so that a rate
  // that the other person added does not look like one that is removed here.
  const against = conflict ? draft.base : saved
  const initialUnits = React.useMemo(() => savedUnits(against), [against])
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState<unknown>()
  const [bad, setBad] = React.useState(false)
  // A new answer at the same revision ends the error of a failed save and keeps the draft.
  const [seen, setSeen] = React.useState(read)
  if (read !== seen) {
    setSeen(read)
    setError(undefined)
  }
  const rateInputs = React.useRef<Record<string, HTMLInputElement | null>>({})

  // 只展示常驻 CNY、已保存币种、当前选中币种和用户手动填过非空值的币种，
  // 切换下拉框路过的临时币种会在切走后自动收起。
  const shownCodes = React.useMemo(
    () =>
      [...new Set([
        "CNY",
        ...Object.keys(against.settings.exchange_rates),
        ...(display !== "USD" ? [display] : []),
        ...Object.keys(rates).filter((c) => (rates[c] ?? "").trim() !== "" && !autoFilled.has(c)),
      ])].sort(),
    [against.settings.exchange_rates, display, rates, autoFilled],
  )

  const parsed = shownCodes.map((c) => {
    const raw = rates[c] ?? ""
    const units = rateValue(raw)
    if (units == null) return [c, units] as const
    const wire = raw.trim() === initialUnits[c] && against.settings.exchange_rates[c] > 0
      ? against.settings.exchange_rates[c]
      : 1 / units
    return [c, Number.isFinite(wire) && wire > 0 ? wire : null] as const
  })
  const hasInvalidSyntax = parsed.some(([, r]) => r === null)
  const wireMap = Object.fromEntries(parsed.filter(([, r]) => typeof r === "number" && r > 0) as [string, number][])
  const usable = ["USD", ...Object.keys(wireMap)]
  const needsDisplayRate = display !== "USD" && !usable.includes(display)
  const displayChoices = [...new Set([...SUPPORTED_CURRENCIES, ...Object.keys(against.settings.exchange_rates), display])]
  const isDirty = display !== against.settings.display_currency
    || shownCodes.some((c) => (rates[c] ?? "").trim() !== (initialUnits[c] ?? "").trim())

  function edit(next: Partial<CurrencyDraft>) {
    const changed = { ...(draft ?? start), ...next }
    // While a conflict is open, only the two buttons end the draft.
    setDraft(conflict || currencyEdited(changed) ? changed : undefined)
    setBad(false)
    setDone(false)
  }

  function selectDisplayCurrency(next: string) {
    edit({ display: next, ...resolveRateOnSelect(rates, autoFilled, display, next) })
  }

  function discard() {
    setDraft(undefined)
    setBad(false)
    setError(undefined)
  }

  // Names each change. A rate that is not valid yet is named by the error below.
  const lines: PendingLine[] = []
  if (display !== against.settings.display_currency) lines.push({ text: t("settings.currencyShown", display, against.settings.display_currency) })
  const changedRates = shownCodes.filter((c) => (rates[c] ?? "").trim() !== (initialUnits[c] ?? "").trim())
  for (const c of changedRates) {
    if (wireMap[c] > 0) lines.push({ text: initialUnits[c] ? t("settings.rateChanged", rates[c].trim(), c, initialUnits[c]) : t("settings.rateAdded", rates[c].trim(), c) })
    else if (!(rates[c] ?? "").trim() && c !== display) lines.push({ text: t("settings.rateRemoved", c), loss: true })
  }
  const count = changedRates.length + (display !== against.settings.display_currency ? 1 : 0)
  const savedNow = [t("settings.currencyNow", saved.settings.display_currency),
    ...Object.entries(savedUnits(saved)).sort().map(([c, units]) => `1 USD = ${units} ${c}`)].join(" · ")

  async function save(e: React.FormEvent) {
    e.preventDefault()
    if (busy || conflict || !isDirty) return
    if (hasInvalidSyntax || !usable.includes(display)) {
      setBad(true)
      const target = invalidRateFocusTarget(parsed, display, usable)
      if (target) rateInputs.current[target]?.focus?.()
      return
    }
    setBusy(true)
    setError(undefined)
    setDone(false)
    try {
      const next = await portalJSON<CurrencySettings>(currencyPath, {
        method: "PUT", validate: (v) => validCurrency(v) && v.revision > saved.revision,
        body: { revision: saved.revision, settings: { timezone: saved.settings.timezone, exchange_rates: wireMap, display_currency: display } },
      })
      setDisplayCurrency({ display: next.settings.display_currency, rates: next.settings.exchange_rates })
      setWritten(next)
      setDraft(undefined)
      setDone(true)
      reload()
    } catch (e) {
      setError(e)
      // The newer settings show what changed, beside the draft.
      if (e instanceof PortalError && e.status === 409) reload()
    } finally {
      setBusy(false)
    }
  }
  return (
    <form onSubmit={save} className="space-y-4">
      <fieldset disabled={busy} className="min-w-0">
        <label className={rowClass}>
          <span className="flex flex-wrap items-center gap-x-2 gap-y-1 font-semibold">
            {t("settings.displayCurrency")}
            {display !== against.settings.display_currency && <Badge variant="warning">{t("settings.kind.unsaved")}</Badge>}
          </span>
          <span className={valueClass}>
            <NativeSelect name="display_currency" className="w-44" value={display}
              onChange={(e) => selectDisplayCurrency(e.currentTarget.value)}>
              {displayChoices.map((c) => <option key={c} value={c}>{c}</option>)}
            </NativeSelect>
          </span>
        </label>
        {shownCodes.map((c) => {
          const defaultRate = defaultUnitsPerUSD(c)
          return (
            <label key={c} className={rowClass}>
              <span className="flex flex-wrap items-center gap-x-2 gap-y-1 font-semibold">
                {t("settings.rate", c)}
                {draft && changedRates.includes(c) && <Badge variant="warning">{t("settings.kind.unsaved")}</Badge>}
              </span>
              <span className={cn("flex flex-wrap items-center gap-x-3 gap-y-1", valueClass)}>
                <Input
                  ref={(el) => { rateInputs.current[c] = el }}
                  className={cn("w-44 tabular-nums", needsDisplayRate && c === display && "border-primary")}
                  inputMode="decimal"
                  name={"rate-" + c}
                  value={rates[c] ?? ""}
                  placeholder={defaultRate ? t("settings.ratePlaceholder", defaultRate) : undefined}
                  onChange={(e) => edit({
                    rates: { ...rates, [c]: e.currentTarget.value },
                    autoFilled: new Set([...autoFilled].filter((code) => code !== c)),
                  })}
                />
                <span className="text-muted-foreground tabular-nums">
                  {wireMap[c] > 0 ? t("settings.rateReciprocal", c, formatReciprocal(wireMap[c])) : !typed({ base: saved, display, rates, autoFilled }, c) && t("settings.rateNone", c)}
                </span>
                {autoFilled.has(c) && <span className="basis-full text-muted-foreground">{t("settings.rateDefaultHint")}</span>}
              </span>
            </label>
          )
        })}
      </fieldset>
      {needsDisplayRate && !bad && (
        <p role="status" className="text-sm text-primary">{t("settings.rateRequired", display)}</p>
      )}
      {bad && (
        <p role="alert" className="text-destructive">
          {hasInvalidSyntax ? t("settings.badRate") : t("settings.rateRequired", display)}
        </p>
      )}
      {conflict && (
        <div role="alert" className="space-y-1 rounded-lg bg-warning-soft p-3 text-sm" data-testid="currency-conflict">
          <p>{t("settings.currencyConflict")}</p>
          <p className="text-muted-foreground">{savedNow}</p>
        </div>
      )}
      {!!error && !conflict && <PortalErrorView error={error} retry={reload} />}
      <SaveBar testId="currency-save" count={draft ? count : 0} lines={draft ? lines : []} open={!!draft} busy={busy} disabled={!isDirty || conflict}
        label={t("settings.save")} saved={done ? t("settings.currencySaved") : undefined} onDiscard={discard}>
        {conflict && <Button type="button" variant="outline" disabled={busy} onClick={() => setDraft(rebaseCurrency(draft, saved))}>{t("settings.keepChanges")}</Button>}
      </SaveBar>
    </form>
  )
}

export function Instance({ currencyDraft, onCurrencyDraft }: {
  currencyDraft?: CurrencyDraft; onCurrencyDraft?: (draft: CurrencyDraft | undefined) => void
} = {}) {
  const { t } = useI18n()
  const me = useSetting<{ public_url?: string }>("/portal/api/me")
  const auth = useSetting<{ methods?: string[] }>("/auth/info")
  const show = useSetting<Visibility>(visibilityPath, validVisibility)
  const currency = useSetting<CurrencySettings>(currencyPath, validCurrency)
  const catalog = useSetting<CatalogStatus>(catalogStatusPath, validCatalogStatus)
  const [currencySaved, setCurrencySaved] = React.useState(false)
  const methods = signInMethods(auth.data?.methods)
  return (
    <div className="space-y-12">
      <Group title={t("settings.environment")} hint={t("settings.environmentHint")} refreshing={me.refreshing || auth.refreshing}>
        <dl>
          <Row title={t("settings.url")}>
            {me.loading && !me.data ? <PortalLoading /> : me.error ? <PortalErrorView error={me.error} retry={me.reload} />
              : <code>{me.data?.public_url || window.location.origin}</code>}
            {!demoVersion && <p className="mt-1 text-muted-foreground">{t("settings.urlSource")}</p>}
          </Row>
          <Row title={t("settings.methods")}>
            {auth.loading && !auth.data ? <PortalLoading /> : auth.error ? <PortalErrorView error={auth.error} retry={auth.reload} />
              : methods?.length ? methods.map(k => t(`settings.${k}`)).join(" · ") : t(methods ? "settings.none" : "settings.unknown")}
            {!demoVersion && <p className="mt-1 text-muted-foreground">{t("settings.methodsSource")}</p>}
          </Row>
        </dl>
      </Group>
      <Group title={t("settings.visibilityTitle")} hint={t("settings.hint")} hintId="visibility-info" refreshing={show.refreshing}>
        {show.loading && !show.data && <PortalLoading />}
        {show.error && <PortalErrorView error={show.error} retry={show.reload} />}
        {show.data && <dl><Row title={t("settings.visibility")}><VisibilitySwitch initial={show.data} reload={show.reload} /></Row></dl>}
      </Group>
      <Group title={t("settings.currency")} hint={t("settings.rateHint")} refreshing={currency.refreshing}>
        {currency.loading && !currency.data && <PortalLoading />}
        {currency.error && <PortalErrorView error={currency.error} retry={currency.reload} />}
        {currency.data && <Currency saved={currency.data} reload={currency.reload}
          done={currencySaved} setDone={setCurrencySaved} draft={currencyDraft} onDraft={onCurrencyDraft} />}
      </Group>
      <Group title={t("settings.catalog")} hint={t("settings.catalogHint")} refreshing={catalog.refreshing}>
        {catalog.loading && !catalog.data && <PortalLoading />}
        {catalog.error && <PortalErrorView error={catalog.error} retry={catalog.reload} />}
        {catalog.data && <ModelCatalogSection initial={catalog.data} reload={catalog.reload} />}
      </Group>
      <Group title={t("settings.exports")} hint={t("settings.exportsHint")}><Exports /></Group>
    </div>
  )
}
