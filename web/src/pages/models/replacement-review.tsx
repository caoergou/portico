import { useEffect, useRef, useState } from "react"
import { ChevronDown } from "lucide-react"
import { Heading } from "@/components/heading"
import { PortalEmpty, PortalErrorView, PortalLoading } from "@/components/portal"
import { ServiceAccountName } from "@/components/service-account"
import { StatusDot } from "@/components/status-dot"
import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import { useRefresh } from "@/lib/use-refresh"
import { clientName } from "@/lib/client-name"
import { INLINE_LINK } from "@/lib/inline-link"
import { PortalError } from "@/lib/portal"
import { modelPath } from "./changes"
import { MissingRate, SavedPrice } from "./facts"
import { RemovedTargets, SubscriptionImpact, UnpricedTarget } from "./slot-review"
import { completePrice } from "./validation"
import { checks, reasons, reviewChange, type Plan, type Review, type Target } from "./replacement"
import { subscriptionImpact, type SlotChangePreview } from "./slot-binding"
import { saveSlot, type Slot } from "./slot-data"

function Order({ title, targets }: { title: string; targets: Target[] }) {
  const { t, locale } = useI18n()
  return <section className="min-w-0 space-y-1">
    <Heading level={3}>{title}</Heading>
    <ol className="divide-y border-y">
      {targets.map((target, i) => <li key={target.model} className="space-y-1 py-2">
        <div className="flex flex-wrap items-baseline gap-x-2">
          <span className="text-muted-foreground">{i ? t("models.roleFallback", i) : t("models.primary")}</span>
          <code className="font-semibold">{target.model}</code>
          {!target.ready && <span className="text-warning">{t("replacement.unavailable")}</span>}
          {target.exempt && <span className="text-warning">{t("replacement.exempt")}</span>}
        </div>
        {target.routes.map(r => <div key={r.id} className="flex flex-wrap items-center gap-x-2 tabular-nums">
          <StatusDot tone={r.ready ? "ok" : "warn"} label={<>{r.name || t("models.unknown")} <span className={r.ready ? "sr-only" : "text-warning"}>
            {t(r.ready ? "replacement.available" : "replacement.unavailable")}</span></>} />
          <span className="text-muted-foreground">{r.context ? t("models.contextShort", r.context.toLocaleString(locale)) : t("models.contextUnknown")}</span>
          <span className={completePrice(r.price) ? "ms-auto" : "ms-auto text-warning"}><SavedPrice price={r.price ?? null} /></span>
        </div>)}
        <p className="text-muted-foreground">{target.groups.length
          ? t("replacement.groups", new Intl.ListFormat(locale).format(target.groups)) : t("replacement.noGroups")}</p>
      </li>)}
    </ol>
  </section>
}

function Callers({ traffic }: { traffic: Review["traffic"] }) {
  const { t, locale } = useI18n()
  const { members, services, callers } = traffic
  const direct = callers.filter(c => c.raw)
  const row = (c: typeof callers[number], index: number) => <li key={index} className="flex flex-wrap items-baseline gap-x-2">
    {c.service ? <ServiceAccountName id="" account={{ name: c.name }} /> : c.name || t("models.unknown")}
    <span className="text-muted-foreground">{clientName(c.client, t) || t("models.unknown")}</span>
    {c.raw && <code>{c.raw}</code>}
    <span className="ms-auto tabular-nums">{t("vendors.requests", c.requests.toLocaleString(locale))}</span>
  </li>
  return <div className="max-w-lg space-y-1">
    {members || services ? <details className="group">
      <summary className="flex min-h-9 w-fit cursor-pointer flex-wrap items-center gap-x-2 max-md:min-h-11">
        <ChevronDown aria-hidden className="size-4 group-open:rotate-180" />
        <span className="text-sm font-semibold">{t(members === 1 ? "replacement.member" : "replacement.members", members)}
          {" · "}{t(services === 1 ? "replacement.service" : "replacement.services", services)}</span>
        <span className="text-muted-foreground">{t("models.last30Days")}</span>
      </summary>
      <ul className="max-h-64 space-y-1 overflow-y-auto pb-2">{callers.filter(c => !c.raw).map(row)}</ul>
    </details> : <PortalEmpty className="py-0" title={t("replacement.noActivity")} />}
    {direct.length > 0 && <div>
      <p className="text-warning">{t("replacement.raw")}</p>
      <ul className="max-h-40 space-y-1 overflow-y-auto">{direct.map(row)}</ul>
    </div>}
  </div>
}

function Evidence({ review: r, rollback }: { review: Review; rollback?: boolean }) {
  const { t, locale } = useI18n()
  const { failures, last_failure } = r.traffic
  const unavailable = rollback && !r.reasons.includes("subscription") && r.proposed.find(target => !target.ready)
  const [before, after] = rollback ? [r.proposed, r.current] : [r.current, r.proposed]
  const primary = before[0].model === after[0].model ? after[0].model : before[0].model + " → " + after[0].model
  const fallback = (order: Target[]) => order.slice(1).map(target => target.model).join(", ") || t("models.noFallbackChain")
  const untested = (["tools", "streaming"] as const).some(k =>
    r.checks[k] === "unknown" && (r.allowed || r.reasons.includes(k)))
  return <>
    <div className="space-y-1 sm:hidden">
      <code className="text-sm font-semibold">{primary}</code>
      {fallback(before) !== fallback(after) && <p className="text-muted-foreground">
        {t("models.fallbacksLabel")} <code>{fallback(before)} → {fallback(after)}</code>
      </p>}
    </div>
    {rollback && <p role="status" className={failures ? "text-warning" : undefined}>
      {t("replacement.failures", failures)}{" "}
      {last_failure && <a className={INLINE_LINK} href={"/traces?id=" + encodeURIComponent(last_failure)}>{t("replacement.latest", last_failure)}</a>}
    </p>}
    {!r.allowed && <div role="alert" className="space-y-1 text-sm text-destructive">
      <p className="font-semibold">{t(rollback ? "replacement.noRestore" : "replacement.blocked")}</p>
      {unavailable ? <p>{t("replacement.gone", unavailable.model, r.current[0].model)}{" "}
        <a className={INLINE_LINK} href="/vendors">{t("replacement.checkProviders")}</a></p> :
        r.reasons.map(reason => <p key={reason}>{reason === "tools" && r.checks.tools === "incompatible" ?
          t("replacement.toolsFailed") : t(`replacement.why.${reasons.find(k => k === reason) ?? "other"}`)}</p>)}
    </div>}
    <Callers traffic={r.traffic} />
    <dl className="flex flex-wrap gap-x-5 gap-y-2">
      {checks.map(check => {
        const value = r.checks[check]
        return <div key={check}>
          <dt className="text-muted-foreground">{t(`replacement.${check}`)}</dt>
          <dd className={value === "incompatible" ? "text-destructive" : value === "unknown" ? "text-warning" : undefined}>{t(`replacement.${value}`)}</dd>
        </div>
      })}
    </dl>
    <div className="space-y-1">
      <p className="text-muted-foreground">{t("models.prices")} {t("models.unit")}{r.max_input > 0 && " · " + t("replacement.observed", r.max_input.toLocaleString(locale))}</p>
      <div className="grid gap-x-6 gap-y-3 sm:grid-cols-2">
        <Order title={t("replacement.current")} targets={r.current} />
        <Order title={t(rollback ? "replacement.previous" : "replacement.proposed")} targets={r.proposed} />
      </div>
    </div>
    <RemovedTargets current={r.current.map(target => target.model)} proposed={r.proposed.map(target => target.model)} />
    {untested && !unavailable && <div className="flex flex-wrap items-center gap-x-4">
      <span>{t("replacement.test", t("models.testFeatures"))}</span>
      {r.proposed.filter(target => target.routes.length).map(({ model }) => <a key={model} href={modelPath(model)} className={INLINE_LINK}>{model}</a>)}
    </div>}
    <div className="space-y-1 text-muted-foreground">
      <p>{t("replacement.readOnly")}</p>
      {(r.current.length > 1 || r.proposed.length > 1) && <p>{t("replacement.fallback")}</p>}
    </div>
  </>
}

type Props = {
  original: Slot
  subscriptionModels?: string[]
  preview: SlotChangePreview
  busy: boolean
  locked?: boolean
  turn?: number
  setBusy: (busy: boolean) => void
  saved: (receipt: Slot) => void
  close: (stale: boolean) => void
  reload: (rollback: boolean) => void
  secondary?: boolean
  reopen?: true
}

/** Each confirmation consumes its review. Refreshing only reads, including after an uncertain write. */
export function ReplacementReview({ original, subscriptionModels, preview, busy, locked, turn, setBusy, saved, close, reload, secondary, reopen }: Props) {
  const { t } = useI18n()
  const [plan, setPlan] = useState<Plan>(() => ({
    current: original, rollback: reopen, primary_model: preview.nextPrimary, fallback_models: preview.preservedFallbacks,
  }))
  const [answer, setAnswer] = useState<Review | Error>()
  const [accepted, setAccepted] = useState<Record<string, boolean>>({})
  const unknown = answer && !(answer instanceof Error) && answer.allowed ? checks.filter(k => answer.checks[k] === "unknown") : []
  const confirmed = unknown.every(k => accepted[k])
  const [restored, setRestored] = useState(false)
  const region = useRef<HTMLDivElement>(null)
  const { current, primary_model, fallback_models, rollback } = plan
  const title = t(restored ? "replacement.restored" : reopen ? "replacement.lastChangeTitle" : rollback ? "replacement.saved" : "vendors.slotReviewReplaceTitle", original.name)

  useEffect(() => {
    region.current?.focus()
  }, [current, restored])

  useEffect(() => {
    if (restored) return
    const control = new AbortController()
    const receive = (value: Review | Error) => { if (!control.signal.aborted) setAnswer(value) }
    reviewChange(plan, control.signal).then(receive, err => receive(err instanceof Error ? err : new PortalError(0, "")))
    return () => control.abort()
  }, [plan, restored])

  const stale = answer instanceof PortalError && answer.status === 409
  function refresh() {
    if (stale) {
      reload(!!rollback)
      return
    }
    setAccepted({})
    setAnswer(undefined)
    setPlan({ ...plan })
  }

  useRefresh(turn, () => {
    if (!busy && !restored) refresh()
  })

  async function confirm() {
    if (busy || locked || !answer || answer instanceof Error || !answer.allowed || !confirmed) return
    setBusy(true)
    try {
      const receipt = await saveSlot(current.name, current.revision, primary_model, fallback_models, {
        token: answer.token, rollback, acknowledged: unknown.length ? unknown : undefined,
      })
      setAccepted({})
      setAnswer(undefined)
      if (rollback) setRestored(true)
      else setPlan({ current: receipt, primary_model: original.primary_model, fallback_models: original.fallback_models ?? [], rollback: true })
      saved(receipt)
    } catch (error) {
      setAnswer(error instanceof Error ? error : new PortalError(0, ""))
      region.current?.focus()
    } finally {
      setBusy(false)
    }
  }

  return <div ref={region} tabIndex={-1} role="region" aria-label={title} data-testid="slot-binding-review"
    className="scroll-mt-32 space-y-3 text-xs wrap-anywhere outline-none">
    <Heading level={2}>{title}</Heading>
    {!restored && (!answer ? <PortalLoading /> : answer instanceof Error ?
      <PortalErrorView error={answer} message={stale ? t("replacement.stale") : undefined} retry={refresh} /> :
      <Evidence review={answer} rollback={rollback} />)}
    {!restored && answer && !(answer instanceof Error) && answer.allowed && (
      <SubscriptionImpact impact={subscriptionImpact(
        answer.current.map(target => target.model), answer.proposed.map(target => target.model), subscriptionModels,
      )} />
    )}
    {!rollback && answer && !(answer instanceof Error) && <>
      <UnpricedTarget effect={preview.unpricedEffect} />
      <MissingRate currency={preview.missingRate} />
    </>}
    {unknown.length > 0 && <fieldset disabled={busy || locked}>
      <legend className="font-semibold">{t("replacement.ack")}</legend>
      <div className="flex flex-wrap gap-x-5">
        {unknown.map(k => <label key={k} className="flex min-h-9 items-center gap-2 max-sm:min-h-11">
          <input type="checkbox" className="size-4 shrink-0 accent-primary" data-testid={`slot-ack-${k}`}
            checked={!!accepted[k]} onChange={e => setAccepted({ ...accepted, [k]: e.target.checked })} />
          {t(`replacement.${k}`)}
        </label>)}
      </div>
    </fieldset>}
    <div className="flex flex-wrap items-center gap-2">
      {answer && !(answer instanceof Error) && answer.allowed && <Button type="button" variant={secondary || rollback ? "outline" : "default"}
        data-testid={rollback ? "slot-confirm-rollback" : "slot-confirm-bind"} disabled={busy || locked || !confirmed} onClick={confirm}>
        {t(busy ? "models.saving" : rollback ? "replacement.restore" : "replacement.apply")}
      </Button>}
      <Button type="button" variant="ghost" disabled={busy} data-testid="slot-cancel-bind" onClick={() => close(stale)}>
        {t(rollback ? "models.close" : "models.cancel")}
      </Button>
    </div>
  </div>
}
