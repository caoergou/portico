import * as React from "react"

import { StatusDot } from "@/components/status-dot"
import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import { countdown } from "@/lib/time"
import { causeKey, formatCount, LINK, recordsPath } from "../overview/overview-data"
import { alertProvider, fixedNameImpact, type Alert } from "./data"
import { routeState, StateDot, stateText } from "./verdict"

const VISIBLE_MODELS = 2

// One account to repair. Each model keeps its own outcome, including the
// fixed names that switched to a backup while direct requests fail.
export function PausedAccount({ alerts, elapsed }: { alerts: Alert[]; elapsed?: number }) {
  const { t, locale } = useI18n()
  const [expanded, setExpanded] = React.useState(false)
  const first = alerts[0]
  const { name, reason } = first
  const state = routeState(first.state)
  const commonReason = reason && alerts.every(a => a.reason === reason) ? reason : ""
  const pause = alerts.reduce((seconds, a) => Math.max(seconds, a.remaining_seconds || 0), 0)
  const remaining = Math.max(0, pause - (elapsed ?? 0))
  const failing = alerts.filter(a => a.direct_fails).length
  const shown = expanded ? alerts : alerts.slice(0, VISIBLE_MODELS)
  const href = alertProvider(first)

  return (
    <div className="min-w-0 w-full space-y-1.5 wrap-anywhere" data-testid="paused-account">
      <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2">
        <div className="flex flex-wrap items-center gap-x-2">
          <b className="font-semibold">{name || t("status.account")}</b>
          <StateDot state={state}>
            {stateText(t, state)}
            {commonReason && ` · ${t(causeKey(commonReason, true))}`}
          </StateDot>
          {elapsed !== undefined && pause > 0 && (
            <span className="tabular-nums text-warning" data-remaining={remaining}>
              {t("status.pause_remaining", countdown(remaining))}
            </span>
          )}
        </div>
        {elapsed !== undefined
          ? <Button asChild variant="outline" size="sm"><a href={href}>{t("status.troubleshoot")}</a></Button>
          : <a href={href} className={`${LINK} text-xs`}>{t("status.troubleshoot")}</a>}
      </div>
      {!expanded && alerts.length > VISIBLE_MODELS && failing > 0 && <p className="text-xs text-muted-foreground">
        {failing === 1 ? t("status.one_model_affected") : t("status.models_affected", formatCount(failing, locale))}
      </p>}
      <ul className="space-y-1">
        {shown.map(a => (
          <li key={a.model} className="flex flex-wrap items-center gap-x-3 text-xs">
            <StatusDot tone={a.members_affected ? "danger" : "warn"}
              label={<code className="font-mono">{a.model}</code>} />
            <span className={a.direct_fails ? "text-destructive" : "text-muted-foreground"}>
              {t(a.direct_fails ? "status.direct_failure" : "status.standby")}
            </span>
            {!commonReason && a.reason && <span className="text-muted-foreground">{t(causeKey(a.reason, true))}</span>}
            {a.fixed_names.length > 0 && <span className="text-muted-foreground">{fixedNameImpact(a, t).join(" · ")}</span>}
            {elapsed !== undefined && <a data-testid="status-alert-traces" href={recordsPath({ status: "error", model: a.model })}
              className={`${LINK} md:ml-auto`}>{t("status.view_errors")}</a>}
          </li>
        ))}
      </ul>
      {alerts.length > VISIBLE_MODELS && <Button type="button" variant="link" size="sm" data-testid="more-alert-models"
        aria-expanded={expanded} onClick={() => setExpanded(!expanded)}>
        {expanded ? t("status.fewer_models") : t("status.all_models", formatCount(alerts.length, locale))}
      </Button>}
    </div>
  )
}
