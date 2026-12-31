import * as React from "react"
import { usePageLeave } from "@/lib/use-page-leave"
import { useDraft } from "./use-draft"

import { copyText, useCopyFeedback } from "@/components/copy-id"
import { PanelFooter } from "@/components/side-panel"
import { Heading } from "@/components/heading"
import { focusWriteError, PortalErrorView, PortalLoading } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { useI18n } from "@/i18n"
import { useTime } from "@/lib/time-zone"
import { displayCurrency, formatMoney, inDisplay, money } from "@/lib/currency"
import { PortalError, portalJSON, useDebounced, usePortal } from "@/lib/portal"
import { deriveGroupId, formatPeopleGroupLabel } from "./service-writes"
import {
  amountsWrite, decimal, formPeriods, hasZeroAmountInput, limitsInDisplay, poolInDisplay, linkURL, poolWrite, sameLimits, presetForMonthly, presetsForCurrency, validBudgetPool, validBudgetPoolPreview, validHolds, validLimitEffect, validPausable,
  type BudgetPool, type BudgetPoolPreview, type BudgetPoolWrite, type BudgetPreset, type Group, type Hold, type LimitEffect, type ListedHold, type PausableQuota, type Period, type Quota,
} from "./data"
import { EachMember, EffectText, LimitClockAndCurrency, LimitConfirmDialog, useFocusBack, useNewest } from "./limit-shared"
import { laterModels } from "./group-models"

type Write<T> = {
  path: string; label: string; /** Its full name, where a list has several with the same label. */ name?: string; prompt?: string; method?: "POST" | "PUT" | "DELETE"; body?: unknown
  validate: (value: T) => boolean; done: (value: T) => void; reload?: () => void; lock?: (busy: boolean) => void
  primary?: boolean; destructive?: boolean; disabled?: boolean
  cancelOnHideRef?: React.RefObject<AbortController | null>
}

export function Action<T>({ path, label, name, prompt, method = "POST", body = {}, validate, done, reload, lock, primary, destructive, disabled, cancelOnHideRef }: Write<T>) {
  const { t } = useI18n()
  const [confirm, ask] = React.useState(false)
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState<unknown>()
  const [saved, setSaved] = React.useState(false)
  const triggerRef = React.useRef<HTMLButtonElement>(null)
  // A reload can remove the row after the dialog has already returned focus to its button.
  const afterClose = React.useRef<(() => void) | null>(null)
  React.useEffect(() => {
    function clear(event: FocusEvent) {
      if (event.target !== triggerRef.current) afterClose.current = null
    }
    document.addEventListener("focusin", clear, true)
    return () => document.removeEventListener("focusin", clear, true)
  }, [])
  React.useEffect(() => () => {
    const fallback = afterClose.current
    afterClose.current = null
    if (fallback && (document.activeElement === document.body || !document.activeElement)) fallback()
  }, [])
  usePageLeave(path.startsWith("/portal/") ? "account" : "people", busy && confirm ? go => {
    if (window.confirm(t("people.leaveSaving"))) go()
  } : undefined, "dialog")
  const blocked409 = error instanceof PortalError && error.status === 409 && !!reload
  function focusFallback() {
    const panel = document.querySelector<HTMLElement>('[data-slot="sheet-content"][data-state="open"]')
    if (panel?.isConnected) {
      const control = panel.querySelector<HTMLElement>(
        'button:not(:disabled), a[href], input:not(:disabled), select:not(:disabled), textarea:not(:disabled), [tabindex]:not([tabindex="-1"])',
      )
      ;(control ?? panel).focus({ preventScroll: true })
      return
    }
    document.getElementById("main")?.focus({ preventScroll: true })
  }
  function returnAfterClose() {
    const active = document.activeElement as HTMLElement | null
    const free = !active || active === document.body || !active.isConnected
    const trigger = triggerRef.current
    if (trigger?.isConnected) {
      if (!free && active !== trigger) return
      afterClose.current = focusFallback
      trigger.focus()
      return
    }
    if (free) focusFallback()
  }
  function openConfirm() {
    if (busy) return
    afterClose.current = null
    setSaved(false)
    setError(undefined)
    ask(true)
  }
  function closeConfirm() {
    if (busy) return
    ask(false)
    setError(undefined)
  }
  async function execute() {
    if (busy || disabled || blocked409) return
    const controller = cancelOnHideRef ? new AbortController() : undefined
    if (cancelOnHideRef && controller) cancelOnHideRef.current = controller
    setBusy(true); lock?.(true); setError(undefined)
    try {
      const result = await portalJSON<T>(path, { method, body, validate, signal: controller?.signal })
      if (controller?.signal.aborted) return
      ask(false)
      done(result)
      setSaved(true)
    } catch (e) { if (!controller?.signal.aborted) setError(e) }
    finally {
      if (cancelOnHideRef && cancelOnHideRef.current === controller) cancelOnHideRef.current = null
      setBusy(false); lock?.(false)
    }
  }
  return <>
    {prompt && (
      <Dialog open={confirm} onOpenChange={(open) => { if (!open) closeConfirm() }}>
        <DialogContent
          data-testid="action-confirm-dialog"
          showCloseButton={!busy}
          closeLabel={t("keys.close")}
          onCloseAutoFocus={(e) => {
            e.preventDefault()
            returnAfterClose()
          }}
        >
          <DialogHeader>
            <DialogTitle>{name ?? label}</DialogTitle>
            <DialogDescription>{prompt}</DialogDescription>
          </DialogHeader>
          {error != null && <PortalErrorView ref={focusWriteError} error={error} retry={reload ? () => { closeConfirm(); reload() } : undefined} />}
          <DialogFooter className="flex-row flex-wrap justify-end">
            <Button type="button" variant="outline" disabled={busy} onClick={closeConfirm}>{t("overview.pending.cancel")}</Button>
            <Button
              type="button"
              data-testid="action-confirm-submit"
              variant={destructive ? "destructive" : "default"}
              disabled={busy || disabled || blocked409}
              aria-label={name}
              onClick={execute}
            >{label}</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    )}
    <div className="flex min-w-0 flex-wrap items-center gap-2">
      <Button
        ref={triggerRef}
        type="button"
        variant={destructive ? "destructive" : primary ? "default" : "outline"}
        disabled={busy || disabled || (!prompt && blocked409)}
        aria-haspopup={prompt ? "dialog" : undefined}
        aria-label={name}
        onClick={prompt ? openConfirm : execute}
      >{label}</Button>
      {saved && <p role="status" className="text-success">{t("people.saved")}</p>}
      {!prompt && error != null && <PortalErrorView error={error} retry={reload} />}
    </div>
  </>
}

export const LIMITS_CHANGED = "tollarch:limits-changed"

/** Shortcuts that set the monthly limit only, marked when the form matches one. */
function presetButtons({
  t, currency, monthly, busy, onSelect,
}: {
  t: ReturnType<typeof useI18n>["t"]
  currency: string
  /** The current monthly value, or null when it is unknown. */
  monthly: string | null
  busy: boolean
  onSelect: (preset: BudgetPreset) => void
}) {
  const presets = presetsForCurrency(currency)
  const chosen = monthly === null ? undefined : presetForMonthly(presets, monthly)
  return (
    <div className="flex flex-wrap items-center gap-1.5" aria-label={t("people.presetsLabel")}>
      <span className="text-xs text-muted-foreground">{t("people.presetsLabel")}</span>
      {presets.map((preset) => (
        <Button
          key={preset.id}
          type="button"
          variant="outline"
          size="sm"
          aria-pressed={chosen?.id === preset.id}
          className="aria-pressed:border-primary aria-pressed:bg-primary/10 aria-pressed:text-primary dark:aria-pressed:border-primary dark:aria-pressed:bg-primary/10"
          data-testid={`budget-preset-${preset.id}`}
          disabled={busy}
          onClick={() => onSelect(preset)}
        >
          {preset.monthlyUSD !== null ? t("people.presetMonthly", preset.label ?? `$${preset.monthlyUSD}`) : t("people.presetUnlimited")}
        </Button>
      ))}
    </div>
  )
}

/** The default of a group for each of its members. */
export function Limits({ path, limitsZone, updated, onDirtyChange }: { path: string; group: Group; limitsZone?: string; updated?: () => void; onDirtyChange?: (dirty: boolean) => void }) {
  const { data: read, error, reload } = usePortal<PausableQuota>(path, 0, validPausable)
  const [data, keep] = useNewest(read)
  const [status, setStatus] = React.useState<"review" | "saved">()
  if (!data) return error ? <PortalErrorView error={error} retry={reload} /> : <PortalLoading />
  return (
    <LimitsEditor
      data={data}
      readError={error}
      keep={keep}
      path={path}
      limitsZone={limitsZone}
      status={status}
      setStatus={setStatus}
      reload={reload}
      updated={updated}
      onDirtyChange={onDirtyChange}
    />
  )
}

function LimitsEditor({
  data: saved,
  readError,
  keep,
  path,
  limitsZone,
  status,
  setStatus,
  reload,
  updated,
  onDirtyChange,
}: {
  data: PausableQuota
  readError: Error | null
  keep: (data: PausableQuota) => void
  path: string
  limitsZone?: string
  status?: "review" | "saved"
  setStatus: (s: "review" | "saved" | undefined) => void
  reload: () => void
  updated?: () => void
  onDirtyChange?: (dirty: boolean) => void
}) {
  const { t } = useI18n()
  // An old pause did not keep the limits, so the ones shown must be saved before spending resumes.
  const unknown = saved.limits === null
  const data = React.useMemo<Quota>(() => ({ revision: saved.revision, limits: saved.limits ?? [] }), [saved])
  // Limits are entered in the display currency. A saved limit in another currency
  // is shown and rewritten at the configured rate; one without a rate is kept as is.
  const currency = displayCurrency()
  const shown = React.useMemo(() => limitsInDisplay(data), [data])
  const [edits, edit] = React.useState<Record<string, string>>({})
  const [busy, lock] = React.useState(false)
  // Someone else saved first: this version cannot be saved over.
  const [stale, setStale] = React.useState<number>()
  const conflict = stale !== undefined && saved.revision <= stale
  const form = React.useRef<HTMLFormElement>(null)
  const [error, setError] = React.useState<unknown>()
  const [confirming, setConfirming] = React.useState<{ body: Quota; effect: LimitEffect }>()
  useFocusBack(form, busy, !!confirming)

  const zeroTyped = hasZeroAmountInput(Object.values(edits))
  const body = amountsWrite(shown, currency, edits)
  const hasChanges = !body || unknown || !sameLimits(body, shown)
  const storedCurrencies = data.limits.filter((l) => !l.unlimited).map((l) => l.currency)
  const input = JSON.stringify(edits)
  const settled = useDebounced(input, 300) === input
  // While spending is paused, other limits reach nobody before it resumes.
  const checks = !saved.paused
  const preview = usePortal<LimitEffect>(checks && settled && body && hasChanges && !conflict
    ? path + "/preview?limits=" + encodeURIComponent(JSON.stringify(body.limits)) : null, 0, validLimitEffect)
  const ready = !busy && !conflict && !!body && hasChanges && (!checks || !!preview.data)

  React.useEffect(() => {
    onDirtyChange?.(unknown ? Object.keys(edits).length > 0 : hasChanges)
  }, [hasChanges, unknown, edits, onDirtyChange])

  function changed(result: PausableQuota) {
    keep(result)
    setStatus("saved")
    updated?.()
    window.dispatchEvent(new Event(LIMITS_CHANGED))
  }
  function savedAmount(period: Period, cur = currency) {
    const found = shown.limits.find((l) => l.period === period && l.currency === cur && l.amount > 0)
    return decimal(found?.amount)
  }
  function change(period: Period, value: string) {
    const key = period + currency
    const savedVal = savedAmount(period)
    const trimmed = value.trim()
    const next = { ...edits, [key]: trimmed }
    if (trimmed === savedVal) delete next[key]
    edit(next)
    setConfirming(undefined)
    setError(undefined)
    setStatus(undefined)
  }
  function applyPreset(preset: BudgetPreset) {
    const key = "monthly" + currency
    const next = { ...edits }
    if (preset.monthly === savedAmount("monthly")) delete next[key]
    else next[key] = preset.monthly
    edit(next)
    setConfirming(undefined)
    setError(undefined)
    setStatus(undefined)
  }
  async function saveSnapshot(snapshot: Quota) {
    if (busy) return
    lock(true)
    setError(undefined)
    try {
      const result = await portalJSON<PausableQuota>(path, {
        method: "PUT",
        body: snapshot,
        validate: (r) => validPausable(r) && r.revision > snapshot.revision,
      })
      setConfirming(undefined)
      edit({})
      onDirtyChange?.(false)
      changed(result)
    } catch (err) {
      if (err instanceof PortalError && err.status === 409) {
        setConfirming(undefined)
        setStale(snapshot.revision)
      } else {
        setError(err)
      }
    } finally {
      lock(false)
    }
  }
  function submit(e: React.FormEvent) {
    e.preventDefault()
    if (!ready || !body) return
    if (checks && preview.data && preview.data.newly_refused > 0) {
      setError(undefined)
      setConfirming({ body, effect: preview.data })
      return
    }
    void saveSnapshot(body)
  }
  function loadCurrent() {
    setConfirming(undefined)
    setError(undefined)
    setStatus("review")
    reload()
  }
  return (
    <form ref={form} onSubmit={submit} noValidate className="space-y-3" data-testid="group-limits-editor">
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="min-w-0 flex-1 space-y-1">
          <Heading level={3}>{t("people.eachMember")}</Heading>
          <p className="text-xs text-muted-foreground">
            {t("people.groupHint")}
          </p>
          <LimitClockAndCurrency inputCurrency={currency} storedCurrencies={storedCurrencies} limitsZone={limitsZone} />
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <Action
            key={saved.revision}
            path={path + "/pause"}
            method="PUT"
            body={{ revision: saved.revision, paused: !saved.paused }}
            label={t(saved.paused ? "people.resumeSpend" : "people.pauseSpend")}
            destructive={!saved.paused}
            prompt={saved.paused ? undefined : t("people.pauseGroupPrompt")}
            lock={lock}
            disabled={busy || unknown}
            validate={(r: PausableQuota) => validPausable(r) && r.paused === !saved.paused && r.revision > saved.revision}
            done={changed}
            reload={() => { setStatus("review"); reload() }}
          />
        </div>
      </div>
      {presetButtons({
        t, currency, busy,
        monthly: edits["monthly" + currency] ?? (unknown ? null : savedAmount("monthly")),
        onSelect: applyPreset,
      })}
      {saved.paused && (
        <p role="status" className="rounded-md border border-destructive/30 bg-destructive/10 p-2.5 text-xs text-destructive">
          {t(unknown ? "people.pausedUnknown" : "people.pausedHint")}
        </p>
      )}
      <fieldset disabled={busy} className="grid min-w-0 grid-cols-1 gap-2 md:grid-cols-3">
        {formPeriods.map((period) => {
          const key = period + currency
          const amount = savedAmount(period)
          const value = edits[key] ?? amount
          const currentText = unknown
            ? t("people.earlierUnknown")
            : amount
              ? formatMoney(Number(amount), currency)
              : t("people.none")
          return (
            <label key={period} className="min-w-0 text-xs">
              {t(`people.${period}`)} · {currency}
              <Input
                className="my-1 tabular-nums"
                inputMode="decimal"
                name={key}
                value={value}
                placeholder={t("people.unlimitedPlaceholder")}
                onChange={(e) => change(period, e.currentTarget.value)}
              />
              <span className="text-muted-foreground">{t("people.current", currentText)}</span>
            </label>
          )
        })}
      </fieldset>
      {zeroTyped ? (
        <p role="alert" className="text-xs text-destructive">{t("people.zeroDisallowed")}</p>
      ) : !body ? (
        <p role="alert" className="text-xs text-destructive">{t("people.limitHint")}</p>
      ) : null}
      {conflict ? (
        <div role="alert" className="space-y-2 rounded-lg bg-warning-soft p-3 text-sm" data-testid="group-limits-conflict">
          <p>{t("people.previewConflict")}</p>
          {readError && <PortalErrorView error={readError} />}
          <Button type="button" variant="outline" onClick={loadCurrent}>{t("people.previewReload")}</Button>
        </div>
      ) : checks && hasChanges && body ? (
        <div role="status" className="space-y-2 border-s-2 border-primary ps-3 text-sm" data-testid="group-limits-preview">
          {preview.data ? <EffectText group effect={preview.data} limitsZone={limitsZone} />
            : preview.error ? <PortalErrorView error={preview.error} retry={preview.reload} />
              : <p className="text-muted-foreground">{t("member.checking")}</p>}
        </div>
      ) : null}
      {status && !conflict && <p role="status" className="text-xs text-success">{t(`people.${status}`)}</p>}
      {!confirming && error != null && <PortalErrorView error={error} retry={loadCurrent} />}
      <Button type="submit" disabled={!ready} data-testid="group-limits-save">
        {t("people.save")}
      </Button>
      <LimitConfirmDialog
        open={!!confirming}
        title={t("people.confirmBlockTitle")}
        description={confirming?.effect.newly_refused === 1 ? t("people.confirmBlockGroupOne") : t("people.confirmBlockGroup", confirming?.effect.newly_refused ?? 0)}
        busy={busy}
        error={error}
        onConfirm={() => { if (confirming) void saveSnapshot(confirming.body) }}
        onCancel={() => { setConfirming(undefined); setError(undefined) }}
      >
        {confirming && <EffectText group effect={confirming.effect} limitsZone={limitsZone} />}
      </LimitConfirmDialog>
    </form>
  )
}

type PoolConfirm = {
  body: BudgetPoolWrite
  lines: string[]
  title: string
  description: string
  confirmLabel?: string
  /** Extra sentence when a blocking change also removes a limit. */
  removal?: string
}

export function SharedPoolLimits({
  group,
  displayName,
  pool,
  limitsZone,
  loading,
  error,
  updated,
  onDirtyChange,
}: {
  group: Group
  displayName: string
  pool?: BudgetPool
  limitsZone?: string
  loading?: boolean
  error?: Error | null
  updated: () => void
  onDirtyChange?: (dirty: boolean) => void
}) {
  const { t } = useI18n()
  const savedEnabled = pool?.shared_pool_enabled ?? false
  const hasSavedPool = Boolean(
    pool && (pool.shared_pool_enabled || pool.shared_pool_daily_micros > 0 || pool.shared_pool_weekly_micros > 0 || pool.shared_pool_monthly_micros > 0),
  )
  // The pool is entered in the display currency; a saved pool in another currency
  // is shown and rewritten at the configured rate.
  const shown = React.useMemo(() => (pool && hasSavedPool ? poolInDisplay(pool) : pool), [pool, hasSavedPool])
  const currency = hasSavedPool ? (shown?.shared_pool_currency || "USD") : displayCurrency()
  const storedCurrencies = pool?.shared_pool_currency ? [pool.shared_pool_currency] : []
  // A deep link can open the panel before the saved pool arrives.
  const [enabledDraft, setEnabled] = React.useState<boolean>()
  const enabled = enabledDraft ?? savedEnabled
  const [edits, setEdits] = React.useState<Partial<Record<Period, string>>>({})
  const [busy, lock] = React.useState(false)
  const [status, setStatus] = React.useState<"review" | "saved">()
  const revision = pool?.revision ?? 0
  // Someone else saved first: this version cannot be saved over.
  const [stale, setStale] = React.useState<number>()
  const conflict = revision === stale
  const [saveError, setSaveError] = React.useState<unknown>()
  const form = React.useRef<HTMLFormElement>(null)
  const [confirming, setConfirming] = React.useState<PoolConfirm>()
  const focusBack = useFocusBack(form, busy, !!confirming, !!loading || !!error)
  const body = poolWrite(pool?.name || displayName, enabled, edits, shown, currency)
  const hasEdits = enabled !== savedEnabled || Object.keys(edits).length > 0

  const input = JSON.stringify([enabled, edits])
  const settled = useDebounced(input, 300) === input
  // A shared limit that is off refuses nobody.
  const checks = enabled && hasEdits && !!body
  const path = "/admin/api/budget-pools/" + encodeURIComponent(group.name)
  const preview = usePortal<BudgetPoolPreview>(checks && settled && !loading && !error && !conflict
    ? path + "/preview?pool=" + encodeURIComponent(JSON.stringify(body)) : null, 0, validBudgetPoolPreview)
  const ready = !busy && !conflict && !!body && hasEdits && (!checks || !!preview.data)

  React.useEffect(() => {
    // Without the saved limit there is nothing to compare with, so the last answer stays.
    if (!loading && !error) onDirtyChange?.(hasEdits)
  }, [loading, error, hasEdits, onDirtyChange])
  React.useEffect(() => () => onDirtyChange?.(false), [onDirtyChange])

  // Keep drafts mounted through a retry. Only a successful read can mean no pool.
  if (loading) return <PortalLoading />
  if (error) return <PortalErrorView error={error} retry={updated} />
  const savedFor = (period: Period) => {
    const micros = period === "daily" ? shown?.shared_pool_daily_micros
      : period === "weekly" ? shown?.shared_pool_weekly_micros
        : shown?.shared_pool_monthly_micros
    return micros && micros > 0 ? decimal(micros) : ""
  }
  // The gateway adds up what counts now, in the currency of the new amounts, and judges them.
  const rows = !preview.data ? [] : formPeriods.flatMap((period): { period: Period; state?: string; text: string }[] => {
    const { [`shared_pool_${period}_micros` as const]: cap, [`spent_${period}_micros` as const]: spent, [`held_${period}_micros` as const]: held, [`${period}_state` as const]: state } = preview.data!
    if (cap <= 0) return []
    const label = t(`people.${period}`), limit = formatMoney(cap / 1_000_000, currency)
    if (spent === undefined || held === undefined) return [{ period, state: "unknown", text: t("people.poolPeriodUnknown", label, limit) }]
    return [{ period, state, text: t(state === "reached" ? "people.poolPeriodBlocked" : "people.poolPeriodOk", label, formatMoney((spent + held) / 1_000_000, currency), limit) }]
  })
  // Turning the limit off, clearing a period or emptying its field removes what was saved.
  const savedCaps: Record<Period, number> = {
    daily: shown?.shared_pool_daily_micros ?? 0,
    weekly: shown?.shared_pool_weekly_micros ?? 0,
    monthly: shown?.shared_pool_monthly_micros ?? 0,
  }
  const proposedCaps: Record<Period, number> = {
    daily: body?.shared_pool_daily_micros ?? 0,
    weekly: body?.shared_pool_weekly_micros ?? 0,
    monthly: body?.shared_pool_monthly_micros ?? 0,
  }
  const removedPeriods = formPeriods.filter((period) => savedCaps[period] > 0 && proposedCaps[period] === 0)
  const turningOff = savedEnabled && !enabled && formPeriods.some((period) => savedCaps[period] > 0)
  const removal = !body ? null
    : turningOff ? {
      title: t("people.confirmPoolOffTitle"),
      description: t("people.confirmPoolOff"),
      action: t("people.confirmPoolOffAction"),
    }
      : !removedPeriods.length ? null
        : !formPeriods.some((period) => proposedCaps[period] > 0) ? {
          title: t("people.confirmPoolRemoveTitle"),
          description: t("people.confirmPoolRemove"),
          action: t("people.confirmPoolRemoveAction"),
        }
          : removedPeriods.length === 1 ? {
            title: t("people.confirmPoolRemoveOneTitle", t(`people.${removedPeriods[0]}`)),
            description: t("people.confirmPoolRemoveOne", t(`people.${removedPeriods[0]}`)),
            action: t("people.confirmPoolRemovePartialAction"),
          }
            : {
              title: t("people.confirmPoolRemoveManyTitle"),
              description: t("people.confirmPoolRemoveMany"),
              action: t("people.confirmPoolRemovePartialAction"),
            }
  const saveReason = ready || conflict || status ? ""
    : busy ? t("people.poolSaving")
      : !hasEdits ? t("people.noChanges")
        : ""

  function change(period: Period, value: string) {
    const base = savedFor(period)
    const trimmed = value.trim()
    const next = { ...edits, [period]: trimmed }
    if (trimmed === base) delete next[period]
    setEdits(next)
    if (trimmed !== "" && trimmed !== "0" && !enabled && !savedEnabled) setEnabled(true)
    setConfirming(undefined)
    setSaveError(undefined)
    setStatus(undefined)
  }
  function applyPreset(preset: BudgetPreset) {
    const next = { ...edits }
    if (preset.monthly === savedFor("monthly")) delete next.monthly
    else next.monthly = preset.monthly
    setEdits(next)
    if (preset.monthlyUSD !== null) setEnabled(true)
    setConfirming(undefined)
    setSaveError(undefined)
    setStatus(undefined)
  }
  async function saveSnapshot(snapshot: BudgetPoolWrite) {
    if (busy) return
    lock(true)
    setSaveError(undefined)
    try {
      await portalJSON<BudgetPool>(path, {
        method: "PUT",
        body: snapshot,
        validate: (r) => validBudgetPool(r) && r.group_id === group.name,
      })
      setConfirming(undefined)
      setEnabled(undefined)
      setEdits({})
      setStatus("saved")
      onDirtyChange?.(false)
      updated()
    } catch (err) {
      if (err instanceof PortalError && err.status === 409) {
        setConfirming(undefined)
        setStale(snapshot.revision)
      } else {
        setSaveError(err)
      }
    } finally {
      lock(false)
    }
  }
  function submit(e: React.FormEvent) {
    e.preventDefault()
    if (!ready || !body) return
    const write = { ...body, revision }
    if (checks && preview.data?.blocks) {
      setSaveError(undefined)
      setConfirming({
        body: write,
        lines: rows.filter((r) => r.state === "reached").map((r) => r.text),
        title: t("people.confirmBlockTitle"),
        description: t("people.confirmBlockPool"),
        removal: removal?.description,
      })
      return
    }
    if (removal) {
      setSaveError(undefined)
      setConfirming({ body: write, lines: [], title: removal.title, description: removal.description, confirmLabel: removal.action })
      return
    }
    void saveSnapshot(write)
  }
  function loadCurrent() {
    setConfirming(undefined)
    setSaveError(undefined)
    setStatus("review")
    focusBack()
    updated()
  }
  return (
    <form ref={form} onSubmit={submit} noValidate className="space-y-4" data-testid="shared-pool-editor">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="space-y-1">
          <Heading level={3}>{t("people.poolTitle")}</Heading>
          <p className="text-xs text-muted-foreground">{t("people.poolHint")}</p>
          <LimitClockAndCurrency inputCurrency={currency} storedCurrencies={storedCurrencies} limitsZone={limitsZone} />
        </div>
        <label className="inline-flex min-h-11 cursor-pointer items-center gap-2 text-sm">
          <input type="checkbox" className="size-4 accent-primary" checked={enabled} disabled={busy}
            onChange={e => { setEnabled(e.target.checked); setConfirming(undefined); setSaveError(undefined); setStatus(undefined) }} />
          {t("people.poolEnable")}
        </label>
      </div>
      {presetButtons({
        t, currency, busy,
        monthly: edits.monthly ?? savedFor("monthly"),
        onSelect: applyPreset,
      })}
      <fieldset disabled={busy} className="grid min-w-0 grid-cols-1 gap-2 md:grid-cols-3">
        {formPeriods.map((period) => {
          const base = savedFor(period)
          const value = edits[period] ?? base
          return (
            <label key={period} className="min-w-0 text-xs">
              {t(`people.${period}`)} · {currency}
              <Input
                className="my-1 tabular-nums"
                inputMode="decimal"
                name={`pool-${period}`}
                value={value}
                placeholder={t("people.none")}
                onChange={(e) => change(period, e.currentTarget.value)}
              />
              <span className="text-muted-foreground">
                {t("people.current", base ? formatMoney(Number(base), currency) : t("people.none"))}
              </span>
            </label>
          )
        })}
      </fieldset>
      <p className="text-xs text-muted-foreground">{t("people.poolEmpty")}</p>
      {hasZeroAmountInput(Object.values(edits)) ? (
        <p role="alert" className="text-xs text-destructive">{t("people.poolZeroDisallowed")}</p>
      ) : !body ? (
        <p role="alert" className="text-xs text-destructive">{t("people.limitHint")}</p>
      ) : null}
      {removal && !conflict && (
        <p role="status" className="text-xs text-warning" data-testid="shared-pool-removal">{removal.description}</p>
      )}
      {conflict ? (
        <div role="alert" className="space-y-2 rounded-lg bg-warning-soft p-3 text-sm" data-testid="shared-pool-conflict">
          <p>{t("people.previewConflict")}</p>
          <Button type="button" variant="outline" onClick={loadCurrent}>{t("people.previewReload")}</Button>
        </div>
      ) : checks && !(preview.data && !rows.length) && (
        <div role="status" className="space-y-1 border-s-2 border-primary ps-3 text-xs tabular-nums" data-testid="shared-pool-preview">
          {rows.map((r) => (
            <p key={r.period} className={r.state === "reached" ? "font-semibold text-destructive" : r.state === "unknown" ? "text-warning" : "text-muted-foreground"}>
              {r.text}
            </p>
          ))}
          {rows.some((r) => r.state === "unknown") && <p className="text-warning">{t("people.previewUsageUnknown")}</p>}
          {!preview.data && (preview.error ? <PortalErrorView error={preview.error} retry={preview.reload} />
            : <p className="text-muted-foreground">{t("member.checking")}</p>)}
        </div>
      )}
      {status && !conflict && <p role="status" className="text-xs text-success">{t(`people.${status}`)}</p>}
      {saveReason && <p role="status" className="text-xs text-muted-foreground" data-testid="shared-pool-save-reason">{saveReason}</p>}
      {!confirming && saveError != null && <PortalErrorView error={saveError} retry={loadCurrent} />}
      <Button type="submit" disabled={!ready} data-testid="shared-pool-save">
        {t("people.poolSave")}
      </Button>
      <LimitConfirmDialog
        open={!!confirming}
        title={confirming?.title ?? t("people.confirmBlockTitle")}
        description={confirming?.description ?? t("people.confirmBlockPool")}
        busy={busy}
        error={saveError}
        confirmLabel={confirming?.confirmLabel}
        onConfirm={() => { if (confirming) void saveSnapshot(confirming.body) }}
        onCancel={() => { setConfirming(undefined); setSaveError(undefined) }}
      >
        {confirming && (confirming.removal || confirming.lines.length > 0) ? (
          <>
            {confirming.removal && <p className="font-semibold text-destructive">{confirming.removal}</p>}
            {confirming.lines.map((line) => <p key={line} className="font-semibold text-destructive tabular-nums">{line}</p>)}
          </>
        ) : null}
      </LimitConfirmDialog>
    </form>
  )
}

/** Money set aside for requests that are running or ended without a known cost. */
export function Holds({ path, onReleased }: { path: string; onReleased?: () => void }) {
  const { t } = useI18n()
  const time = useTime().full
  const { data, error, loading, reload } = usePortal<{ holds: ListedHold[] }>(path, 0, validHolds)
  if (loading) return null
  if (!data) return <PortalErrorView error={error} retry={reload} />
  const total = (holds: ListedHold[]) => {
    const sums: Record<string, number> = {}
    for (const h of holds) sums[h.currency] = (sums[h.currency] ?? 0) + h.amount
    return Object.entries(inDisplay(sums)).map(([code, micros]) => formatMoney(micros / 1_000_000, code)).join(" + ")
  }
  const running = data.holds.filter((h) => h.state === "running")
  const unconfirmed = data.holds.filter((h) => h.state === "unconfirmed")
  const list = <ul className="divide-y">
    {unconfirmed.map((h) => <li key={h.request_id} className="space-y-2 py-3">
      <p>{[time(h.started_at), h.model].filter(Boolean).join(" · ")}</p>
      <p className="text-xs text-muted-foreground">{t("people.heldUntil", money(h.amount / 1_000_000, h.currency), time(h.held_until))}</p>
      <div className="flex flex-wrap items-center gap-3">
        <Action path={path + "/" + encodeURIComponent(h.request_id)} method="DELETE" label={t("people.release")} destructive
          prompt={t("people.releaseNote")} validate={(r: { released: Hold }) => r?.released?.request_id === h.request_id}
          done={() => { reload(); onReleased?.() }} reload={reload} />
        <a className="inline-flex items-center text-primary hover:underline max-md:min-h-11"
          href={"/traces?" + new URLSearchParams({ id: h.request_id })}>{t("people.requestRecord")}</a>
      </div>
    </li>)}
  </ul>
  return <>
    {running.length > 0 && <p className="text-xs text-muted-foreground" data-testid="holds-running">{t("people.heldRunning", total(running))}</p>}
    {unconfirmed.length > 0 && <section data-testid="holds-unconfirmed">
      <Heading level={3}>{unconfirmed.length === 1 ? t("people.heldOne") : t("people.heldUnconfirmed", unconfirmed.length, total(unconfirmed))}</Heading>
      {list}
    </section>}
  </>
}

export function CreateGroupForm({
  onDirtyChange,
  groups,
  onCreated,
  cancel,
}: {
  groups: readonly Group[]
  /** `here` is false when the reader left the form while it was saved. */
  onCreated: (here: boolean) => void
  onDirtyChange: (dirty: boolean | "saving") => void
  cancel: () => void
}) {
  const formId = React.useId()
  const { t } = useI18n()
  const [groupName, setGroupName] = React.useState("")
  const [busy, setBusy] = React.useState(false)
  const [validationKey, setValidationKey] = React.useState<"people.groupInvalid" | "people.groupExists">()
  const [error, setError] = React.useState<unknown>()

  React.useLayoutEffect(() => { onDirtyChange(busy ? "saving" : !!groupName) }, [busy, groupName, onDirtyChange])

  const draft = useDraft()
  async function submit(e: React.FormEvent<HTMLFormElement>) {
    e.preventDefault()
    if (busy) return
    const current = draft()
    const trimmed = groupName.trim()
    const id = deriveGroupId(trimmed)
    if (!id) {
      setValidationKey("people.groupInvalid")
      return
    }
    if (groups.some((g) => g.name.toLowerCase() === id.toLowerCase())) {
      setValidationKey("people.groupExists")
      return
    }
    setBusy(true)
    setValidationKey(undefined)
    setError(undefined)
    try {
      await portalJSON<BudgetPool>("/admin/api/budget-pools/" + encodeURIComponent(id), {
        method: "PUT",
        body: { name: trimmed },
        validate: (r) => validBudgetPool(r) && r.group_id === id,
      })
      const here = current()
      if (here) setGroupName("")
      onCreated(here)
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  return (
    <form id={formId} onSubmit={submit} data-testid="create-group-form">
      <fieldset disabled={busy} className="flex min-w-0 flex-col gap-3">
        <label className="space-y-1 text-sm">
          <span>{t("people.groupNameLabel")}</span>
          <Input
            name="group_name"
            data-testid="create-group-name"
            value={groupName}
            maxLength={64}
            placeholder={t("people.groupNamePlaceholder")}
            onChange={(e) => {
              setGroupName(e.currentTarget.value)
              setValidationKey(undefined)
            }}
            required
          />
        </label>
        {validationKey && <p role="alert" className="text-xs text-destructive">{t(validationKey)}</p>}
        <p className="text-xs text-muted-foreground">{t("people.groupStartsEmpty")}</p>
        {error != null && <PortalErrorView ref={focusWriteError} error={error} />}
      </fieldset>
      <PanelFooter>
        <div className="flex flex-wrap items-center gap-2">
          <Button type="submit" form={formId} disabled={busy || !groupName.trim()} data-testid="create-group-submit">{t("people.groupCreateSubmit")}</Button>
          <Button type="button" disabled={busy} variant="outline" onClick={cancel}>{t("overview.pending.cancel")}</Button>
        </div>
      </PanelFooter>
    </form>
  )
}

type LinkResult = { url: string; expires_at: string }
export function AccountLink({
  onDirtyChange,
  confirming,
  groups = [],
  groupNames,
  reset,
  close,
  limitsZone,
  reloadAccess,
}: {
  groups?: Group[]
  groupNames?: ReadonlyMap<string, string>
  /** Creates a password reset link at this address instead of an invitation. */
  reset?: string
  /** Keep the link in memory, out of the dialog, until the user decides. */
  confirming?: boolean
  onDirtyChange?: (dirty: boolean | "link" | "saving") => void
  close?: () => void
  limitsZone?: string
  reloadAccess?: () => void
}) {
  const formId = React.useId()
  const Footer = onDirtyChange ? PanelFooter : React.Fragment
  const { t } = useI18n()
  const time = useTime()
  const [link, reveal] = React.useState<LinkResult & { copied?: boolean; recipient?: string }>()
  const { state: copyFeedback, copy: copyLink, markCopied, reset: resetCopy } = useCopyFeedback()
  const state = copyFeedback === "copied" ? "copied" : copyFeedback === "failed" ? "manual" : "copy"
  const [busy, lock] = React.useState(false)
  const [limitsDirty, setLimitsDirty] = React.useState(false)
  const [error, setError] = React.useState<unknown>()
  const pending = React.useRef<AbortController | null>(null)
  React.useEffect(() => {
    function clear() { pending.current?.abort(); reveal(undefined); resetCopy() }
    window.addEventListener("pagehide", clear)
    document.addEventListener("visibilitychange", clear)
    return () => {
      pending.current?.abort()
      window.removeEventListener("pagehide", clear)
      document.removeEventListener("visibilitychange", clear)
    }
  }, [resetCopy])
  const flow = reset ? "reset" : "accept"
  const valid = (value: LinkResult) => !!linkURL(value?.url, flow) && Number.isFinite(Date.parse(value?.expires_at))
  const show = (value: LinkResult & { copied?: boolean; recipient?: string }) => {
    if (document.hidden) return
    setFields({ email: "", name: "" })
    setGroup("")
    setLimitsDirty(false)
    reveal(value)
  }
  const memberGroups = groups.filter((g) => !g.admin)
  const [chosen, setGroup] = React.useState("")
  const group = chosen || (memberGroups.length === 1 ? memberGroups[0].name : "")
  const [fields, setFields] = React.useState({ email: "", name: "" })
  const dirty = link ? !link.copied && "link" : !!(fields.email || fields.name || (chosen && memberGroups.length > 1) || limitsDirty)
  React.useLayoutEffect(() => { onDirtyChange?.(busy ? "saving" : dirty) }, [busy, dirty, onDirtyChange])
  async function invite(e: React.FormEvent<HTMLFormElement>) {
    e.preventDefault()
    if (busy) return
    const form = new FormData(e.currentTarget)
    const email = String(form.get("email") ?? "").trim()
    const name = String(form.get("name") ?? "").trim()
    const body = name ? { email, group, name } : { email, group }
    const controller = new AbortController()
    pending.current = controller
    lock(true); setError(undefined)
    try {
      const result = await portalJSON<LinkResult>("/admin/api/invites", { body, method: "POST", validate: valid, signal: controller.signal })
      if (!controller.signal.aborted) {
        const url = linkURL(result.url, flow)
        const label = formatPeopleGroupLabel(group, t("overview.flow.admin_group"), t("people.defaultGroup"), groupNames)
        // Show the single-use link before waiting on clipboard access, so a stalled browser cannot hide it.
        show({ ...result, copied: false, recipient: [name, email, label].filter(Boolean).join(" · ") })
        lock(false)
        const copied = await copyText(url)
        if (copied && !controller.signal.aborted) {
          markCopied()
          reveal(current => current?.url === result.url ? { ...current, copied: true } : current)
        }
      }
    } catch (err) { if (!controller.signal.aborted) setError(err) }
    finally { lock(false) }
  }
  if (reset && confirming) return null
  if (link) return <div className="space-y-3" role="status">
    {link.recipient && <p className="font-medium wrap-anywhere">{link.recipient}</p>}
    {link.recipient && <p>{t("people.inviteOnce")}</p>}
    <p>{t("people.private", time.minute(link.expires_at))}</p>
    <code className="block wrap-anywhere select-all">{linkURL(link.url, flow)}</code>
    <div className="flex flex-wrap gap-2">
      <Button autoFocus data-copy-link variant={link.copied ? "outline" : "default"} onClick={async () => { if (await copyLink(linkURL(link.url, flow))) reveal((current) => current === link ? { ...link, copied: true } : current) }}>{t(`people.${state}`)}</Button>
      <Button variant={link.copied ? "default" : "outline"} onClick={() => {
        if (!onDirtyChange) { reveal(undefined); resetCopy() }
        close?.()
      }}>{t("keys.close")}</Button>
    </div>
  </div>
  if (reset) return <Action cancelOnHideRef={pending} path={reset} label={t("people.reset")} primary validate={valid} done={show} />
  const selectedGroup = memberGroups.find((item) => item.name === group)
  return <>
    <form id={formId} onSubmit={invite}>
      <fieldset disabled={busy} className="flex min-w-0 flex-col gap-3">
        <label>{t("people.email")}<Input type="email" name="email" value={fields.email} onChange={(e) => setFields({ ...fields, email: e.currentTarget.value })} maxLength={254} required /></label>
        <label>{t("people.inviteName")}<Input name="name" value={fields.name} onChange={(e) => setFields({ ...fields, name: e.currentTarget.value })} maxLength={120} placeholder={t("people.inviteNamePlaceholder")} /></label>
        <label>{t("overview.members.group")}
          <Select value={group} onValueChange={(next) => { if (next !== group && !limitsDirty) setGroup(next) }} disabled={busy || limitsDirty}>
            <SelectTrigger className="w-full" aria-label={t("overview.members.group")}><SelectValue placeholder={t("people.chooseGroup")} /></SelectTrigger>
            <SelectContent>
              {memberGroups.map((g) => <SelectItem key={g.name} value={g.name}>{formatPeopleGroupLabel(g.name, t("overview.flow.admin_group"), t("people.defaultGroup"), groupNames)}</SelectItem>)}
            </SelectContent>
          </Select>
        </label>
        {error != null && <PortalErrorView ref={focusWriteError} error={error} />}
      </fieldset>
      <Footer>
        <div className="flex flex-wrap items-center gap-2">
          <Button type="submit" form={formId} disabled={busy || !group || limitsDirty}>{t("people.create")}</Button>
          {close && <Button type="button" disabled={busy} variant="outline" onClick={close}>{t("overview.pending.cancel")}</Button>}
        </div>
      </Footer>
    </form>
    {selectedGroup && <InviteGroupAccess key={selectedGroup.name} group={selectedGroup} limitsZone={limitsZone} reloadAccess={reloadAccess} onDirtyChange={setLimitsDirty} />}
  </>
}

function InviteGroupAccess({ group, limitsZone, reloadAccess, onDirtyChange }: {
  group: Group
  limitsZone?: string
  reloadAccess?: () => void
  onDirtyChange?: (dirty: boolean) => void
}) {
  const { t } = useI18n()
  const limitsId = React.useId()
  const [editing, setEditing] = React.useState(false)
  const [dirty, setDirty] = React.useState(false)
  const access = group.access
  const later = access && !access.all_models ? laterModels(access, t).join(" · ") : ""
  const models = !access ? t("people.modelsUnread")
    : access.all_models ? t("people.models")
      : access.models.length === 1 ? t("people.modelCountOne")
        : access.models.length ? t("people.modelCount", access.models.length)
          : later || t("people.noModels")
  React.useEffect(() => () => onDirtyChange?.(false), [onDirtyChange])
  const changeDirty = React.useCallback((next: boolean) => {
    setDirty(next)
    onDirtyChange?.(next)
  }, [onDirtyChange])
  return <section className="space-y-2 rounded-lg border p-3 text-sm" data-testid="invite-group-access">
    <div className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1">
      <span className="text-muted-foreground">{t("people.groupModels")}</span>
      <span data-testid="invite-group-models">{models}</span>
    </div>
    {later && !!access?.models.length && <p className="text-xs text-muted-foreground">{t("people.includes", later)}</p>}
    <div className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1">
      <span className="text-muted-foreground">{t("people.eachMember")}</span>
      <div data-testid="invite-group-limit" className="text-end"><EachMember limits={group.member_limits} /></div>
    </div>
    <Button type="button" variant="outline" size="sm" aria-expanded={editing} aria-controls={editing ? limitsId : undefined} disabled={editing && dirty}
      onClick={() => setEditing((open) => !open)}>{t(editing ? "people.inviteLimitHide" : "people.inviteLimitEdit")}</Button>
    {editing && <div id={limitsId} className="border-t pt-2" data-testid="invite-group-limits">
      <Limits path={"/admin/api/limits/groups/" + encodeURIComponent(group.name)} group={group} limitsZone={limitsZone}
        updated={reloadAccess} onDirtyChange={changeDirty} />
    </div>}
  </section>
}
