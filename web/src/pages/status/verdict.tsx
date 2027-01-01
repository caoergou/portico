import { StatusDot, type StatusTone } from "@/components/status-dot"
import { useI18n } from "@/i18n"
import { useTime } from "@/lib/time-zone"
import { cn } from "@/lib/utils"
import { causeKey, formatCount, formatPercent, isCredentialErrorState, LINK } from "../overview/overview-data"
import { impactText, type Alert } from "./data"
import { failuresPath, type CallFigures, type HealthVerdict, type Period, type ProviderHealth, type ProviderState } from "./health"

const tones: Record<ProviderState, StatusTone> = {
  working: "ok", warning: "warn", degraded: "danger", failing: "danger", credential_error: "danger", cooldown: "warn", untested: "muted", disabled: "muted", unknown: "muted",
}
const colors: Record<StatusTone, string> = { ok: "text-success", danger: "text-destructive", warn: "text-warning", muted: "text-muted-foreground" }

export const stateText = (t: ReturnType<typeof useI18n>["t"], state: ProviderState) =>
  state === "cooldown" || state === "credential_error" ? t(`overview.state.${state}`) : t(`models.s_${state}`)

export function StateDot({ state, children }: { state: ProviderState; children?: React.ReactNode }) {
  const { t } = useI18n()
  return <StatusDot tone={tones[state]} hollow={state === "disabled"} className={colors[tones[state]]} label={children ?? stateText(t, state)} />
}

/** The state of one route in the words of a provider, by the rule of the gateway (accountState in health_verdict.go).
 * Only a route that no request reaches is asked for, so a state that this version does not know is no good news. */
export const routeState = (state?: string): ProviderState =>
  state === "cooldown" || state === "disabled" ? state : state === "failed" || isCredentialErrorState(state) ? "credential_error" : "failing"

const shownReasons = ["balance_exhausted", "key_invalid", "model_not_found", "region_refused", "overloaded", "rate_limited"]

/** What an alert means: which provider is in which state, then who answers in its place or what fails.
 * A disabled route says it was turned off in provider settings; the provider's verdict names the whole account when every model is off. */
export function AlertText({ alert, left, provider }: { alert: Alert; /** The rest of a cooldown. */ left?: React.ReactNode; /** The provider's verdict, which carries whether all of its models are off. */ provider?: ProviderHealth }) {
  const { t, locale } = useI18n()
  const time = useTime()
  const disabledSince = alert.state === "disabled"
    ? provider?.state === "disabled" ? provider.disabled_at : alert.disabled_at
    : undefined
  const since = disabledSince && time.minute(disabledSince)
  return <div className="min-w-0 space-y-0.5">
    <p className="flex flex-wrap items-center gap-x-2">
      <b className="font-semibold">{alert.name || t("status.account")}</b>
      <StateDot state={routeState(alert.state)}>
        {stateText(t, routeState(alert.state))}
        {alert.reason && shownReasons.includes(alert.reason) && ` · ${t(causeKey(alert.reason, true))}`}
        {left}
      </StateDot>
    </p>
    <p className={cn(alert.members_affected && "font-semibold text-destructive")}>{impactText(alert, t, locale).join(" · ")}</p>
    {alert.state === "disabled" && <p className="text-xs text-muted-foreground">
      {t(provider?.state === "disabled" ? "status.disabled.provider" : "status.disabled.route")}
      {since && <span className="block">{t("status.disabled.since", since)}</span>}
    </p>}
  </div>
}

/** The state of a provider. Without a verdict it is unknown, never working. */
export function ProviderDot({ health }: { health?: ProviderHealth }) {
  const { t } = useI18n()
  const time = useTime()
  if (!health) return <StateDot state="unknown" />
  const { state, failing, models, cooldown_until: until } = health
  return <StateDot state={state}>
    {state === "failing" && models > 1 ? t("vendors.modelsFailing", failing, models) : stateText(t, state)}
    {until && " · " + t("status.providers.cooldown_until", time.minute(until))}
  </StateDot>
}

/** How many of the latest requests failed, with a link to them. `model` narrows
 * them to one model of the account, and `name` says which one it is. */
export function RecentFailures({ period, figures, account, model, name }: {
  period?: Period; figures?: CallFigures; account?: string; model?: string; name?: string
}) {
  const { t, locale } = useI18n()
  if (!period || !figures?.failures) return null
  const text = t(name ? "health.model_failures" : account ? "health.failures" : "health.all_failures",
    formatCount(figures.failures, locale), formatCount(figures.requests, locale), formatPercent(figures.failure_rate, locale), name ?? "")
  return <a data-failures={figures.failures} href={failuresPath(period, { ...(account && { account }), ...(model && { provider_model: model }) })}
    onClick={(e) => e.stopPropagation()} className={`${LINK} text-xs wrap-anywhere tabular-nums`}>{text}</a>
}

/** What failed at a provider: at the model that decides its state, else at all its models. */
export function ProviderFailures({ period, health }: { period?: Period; health?: ProviderHealth }) {
  const worst = health?.worst_model
  return <RecentFailures period={period} figures={worst ?? health} account={health?.connection} model={worst?.upstream_model} name={worst?.model} />
}

/** All providers in one line. `healthy` stands there while none needs a look. */
export function HealthLine({ verdict, healthy }: { verdict?: HealthVerdict; healthy: React.ReactNode }) {
  const { t, locale } = useI18n()
  const muted = (text: string) => <StatusDot tone="muted" label={<b className="font-semibold">{text}</b>} />
  if (!verdict || verdict.state === "unknown") return muted(t("health.unknown"))
  if (verdict.state === "healthy") return healthy
  const all = { ...verdict, requests: verdict.provider_requests, failures: verdict.provider_failures }
  if (verdict.state === "insufficient_samples") return <>{muted(t("health.few", formatCount(all.requests, locale)))}<RecentFailures period={verdict} figures={all} /></>
  const [worst] = verdict.providers
  const needy = verdict.providers.filter((p) => tones[p.state] === "danger" || tones[p.state] === "warn").length
  // Below the smallest number of requests of one provider, the gateway judges all of them together.
  if (!needy) return <>
    {verdict.state !== "unreachable" && <StateDot state={verdict.state} />}
    <RecentFailures period={verdict} figures={all} />
    <TopCause of={all} />
  </>
  return <>
    <b className="font-semibold wrap-anywhere">{worst.from_config ? worst.name
      : <a href={"/vendors/" + encodeURIComponent(worst.connection)} className="underline-offset-4 hover:underline">{worst.name}</a>}</b>
    <ProviderDot health={worst} />
    <ProviderFailures period={verdict} health={worst} />
    <TopCause of={worst.worst_model ?? worst} />
    {needy > 1 && <span className="text-muted-foreground">{t("overview.status.more", formatCount(needy - 1, locale))}</span>}
  </>
}

function TopCause({ of: { top_cause: cause } }: { of: CallFigures }) {
  const { t } = useI18n()
  return cause && <span className="text-xs text-muted-foreground">{t("health.top_cause", t(causeKey(cause, true)))}</span>
}
