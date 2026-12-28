import * as React from "react"

import { Heading } from "@/components/heading"
import { PortalErrorView, PortalLoading } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { useI18n } from "@/i18n"
import { displayCurrency } from "@/lib/currency"
import { PortalError, portalJSON, useDebounced, usePortal } from "@/lib/portal"
import { useRefresh } from "@/lib/use-refresh"
import { LIMITS_CHANGED } from "./actions"
import {
  decimal, everyoneWrite, formPeriods, limitsInDisplay, sameLimits, validEveryoneEffect, validQuota,
  type EveryoneEffect, type Period, type Quota,
} from "./data"
import { EffectText, LimitClockAndCurrency, LimitConfirmDialog, useFocusBack, useNewest } from "./limit-shared"

const path = "/admin/api/limits/everyone"
/** `arriving` is set after a link to this editor, which then takes the focus once it is there. */
export function EveryoneLimit({ refresh, limitsZone, arriving, arrived }: { refresh?: number; limitsZone?: string; arriving?: boolean; arrived?: () => void }) {
  const { data: read, error, reload } = usePortal<Quota>(path, 0, validQuota)
  const [data, keep] = useNewest(read)
  const current = usePortal<EveryoneEffect>(path + "/preview", 0, validEveryoneEffect)
  useRefresh(refresh, () => { reload(); current.reload() })
  const [saved, setSaved] = React.useState(false)
  if (!data) return error ? <PortalErrorView error={error} retry={reload} /> : <PortalLoading />
  return (
    <Editor
      limitsZone={limitsZone}
      data={data}
      readError={error}
      keep={keep}
      arriving={arriving}
      arrived={arrived}
      current={current.data}
      currentError={current.error}
      saved={saved}
      setSaved={setSaved}
      reload={() => { reload(); current.reload() }}
    />
  )
}

type PendingConfirm = { body: Quota; effect: EveryoneEffect }

function Editor({ limitsZone, data, readError, keep, arriving, arrived, current, currentError, saved, setSaved, reload }: {
  limitsZone?: string
  data: Quota
  readError: Error | null
  keep: (data: Quota) => void
  arriving?: boolean
  arrived?: () => void
  current?: EveryoneEffect
  currentError?: unknown
  saved: boolean
  setSaved: (v: boolean) => void
  reload: () => void
}) {
  const { t } = useI18n()
  const currency = displayCurrency()
  const shown = React.useMemo(() => limitsInDisplay(data), [data])
  const amount = (period: Period) => decimal(shown.limits.find((l) => l.period === period && l.currency === currency)?.amount)
  const [edits, setEdits] = React.useState<Partial<Record<Period, string>>>({})
  const [more, setMore] = React.useState(() => shown.limits.some((l) => l.period !== "monthly"))
  const [confirming, setConfirming] = React.useState<PendingConfirm>()
  const [busy, setBusy] = React.useState(false)
  // Someone else saved first: this version cannot be saved over.
  const [stale, setStale] = React.useState<number>()
  const conflict = stale !== undefined && data.revision <= stale
  const form = React.useRef<HTMLFormElement>(null)
  useFocusBack(form, busy, !!confirming)
  const [error, setError] = React.useState<unknown>()
  const body = everyoneWrite(data, edits)
  const invalid = !body
  const changed = !body || !sameLimits(body, shown)
  const input = JSON.stringify(edits)
  const settled = useDebounced(input, 300) === input
  const previewPath = settled && body && changed && !conflict
    ? path + "/preview?limits=" + encodeURIComponent(JSON.stringify(body.limits))
    : null
  const preview = usePortal<EveryoneEffect>(previewPath, 0, validEveryoneEffect)
  const storedCurrencies = data.limits.filter((l) => !l.unlimited).map((l) => l.currency)

  React.useEffect(() => {
    if (!arriving) return
    arrived?.()
    const now = document.activeElement
    if (now && now !== document.body) return
    form.current?.querySelector<HTMLElement>("input")?.focus()
    form.current?.closest("section")?.scrollIntoView?.({ block: "nearest" })
  }, [arriving, arrived])

  function change(period: Period, value: string) {
    setEdits({ ...edits, [period]: value })
    setConfirming(undefined)
    setSaved(false)
    setError(undefined)
  }
  async function saveSnapshot(snapshot: Quota) {
    if (busy) return
    setBusy(true)
    setError(undefined)
    try {
      const result = await portalJSON<Quota>(path, { method: "PUT", body: snapshot, validate: (r) => validQuota(r) && r.revision > snapshot.revision })
      setConfirming(undefined)
      setEdits({})
      keep(result)
      setSaved(true)
      reload()
      window.dispatchEvent(new Event(LIMITS_CHANGED))
    } catch (err) {
      if (err instanceof PortalError && err.status === 409) {
        setConfirming(undefined)
        setStale(snapshot.revision)
      } else {
        setError(err)
      }
    } finally {
      setBusy(false)
    }
  }
  function submit(e: React.FormEvent) {
    e.preventDefault()
    if (busy || conflict || !body || !changed || !preview.data) return
    if (preview.data.newly_refused > 0) {
      setError(undefined)
      setConfirming({ body, effect: preview.data })
      return
    }
    void saveSnapshot(body)
  }
  function loadCurrent() {
    setConfirming(undefined)
    setError(undefined)
    reload()
  }

  const field = (period: Period) => (
    <label key={period} className="flex items-center gap-2">
      <span className="text-muted-foreground">{t(`people.${period}`)}</span>
      <Input
        className="w-28 tabular-nums"
        inputMode="decimal"
        name={`everyone-${period}`}
        value={edits[period] ?? amount(period)}
        placeholder={t("people.notSet")}
        disabled={busy}
        aria-invalid={invalid || undefined}
        aria-describedby={invalid ? "everyone-invalid" : undefined}
        onChange={(e) => change(period, e.currentTarget.value)}
      />
      <span>{currency}</span>
    </label>
  )
  const services = current?.service_accounts_without_limit ?? []
  const refusedCount = confirming?.effect.newly_refused ?? 0

  return (
    <section className="space-y-3" data-testid="everyone-limit" aria-labelledby="everyone-title">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0 space-y-1">
          <Heading level={2} id="everyone-title">{t("people.everyoneTitle")}</Heading>
          <p className="text-xs text-muted-foreground">{t("people.everyoneHint")}</p>
          <LimitClockAndCurrency inputCurrency={currency} storedCurrencies={storedCurrencies} limitsZone={limitsZone} />
        </div>
        <form ref={form} onSubmit={submit} noValidate className="flex flex-wrap items-center gap-x-4 gap-y-2">
          {field("monthly")}
          {more ? formPeriods.filter((p) => p !== "monthly").map(field) : (
            <Button type="button" variant="link" className="px-0" aria-expanded={false} onClick={() => setMore(true)}>{t("people.everyoneMore")}</Button>
          )}
          <Button type="submit" disabled={busy || conflict || !body || !changed || !preview.data} data-testid="everyone-save">{t("people.everyoneSave")}</Button>
        </form>
      </div>
      {invalid && <p id="everyone-invalid" role="alert" className="text-xs text-destructive">{t("people.everyoneInvalid")}</p>}
      {saved && !changed && <p role="status" className="text-xs text-success">{t("people.saved")}</p>}
      {conflict ? (
        <div role="alert" className="space-y-2 rounded-lg bg-warning-soft p-3 text-sm" data-testid="everyone-conflict">
          <p>{t("people.previewConflict")}</p>
          {readError && <PortalErrorView error={readError} />}
          <Button type="button" variant="outline" onClick={loadCurrent}>{t("people.previewReload")}</Button>
        </div>
      ) : changed && !invalid ? (
        <div role="status" className="space-y-2 border-s-2 border-primary ps-3 text-sm" data-testid="everyone-preview">
          {preview.data ? <EffectText effect={preview.data} limitsZone={limitsZone} />
            : preview.error ? <PortalErrorView error={preview.error} retry={preview.reload} />
              : <p className="text-muted-foreground">{t("member.checking")}</p>}
        </div>
      ) : null}
      {!confirming && error != null && <PortalErrorView error={error} retry={() => { setError(undefined); reload() }} />}
      {/* The amounts above stay when a later read fails, so it has to be said. A conflict says it itself. */}
      {(currentError != null || (readError && !conflict)) && <PortalErrorView error={currentError ?? readError} retry={reload} />}
      {services.length > 0 && (
        <p className="text-xs text-muted-foreground" data-testid="unlimited-services">
          {t("people.everyoneServices", services.map((s) => s.name || s.id).join(" · "))}
        </p>
      )}
      <LimitConfirmDialog
        open={!!confirming}
        title={t("people.confirmBlockTitle")}
        description={refusedCount === 1 ? t("people.confirmBlockEveryoneOne") : t("people.confirmBlockEveryone", refusedCount)}
        busy={busy}
        error={error}
        onConfirm={() => { if (confirming) void saveSnapshot(confirming.body) }}
        onCancel={() => { setConfirming(undefined); setError(undefined) }}
      >
        {confirming && <EffectText effect={confirming.effect} limitsZone={limitsZone} />}
      </LimitConfirmDialog>
    </section>
  )
}
