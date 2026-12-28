import { useI18n } from "@/i18n"

export type GuardrailAlertData = {
  /** "unusable": stored but damaged. "unreadable": nobody knows what is stored. */
  state: string
  enforced: string
  /** Requests are refused by a process other than the one that answered. */
  other_process?: boolean
}

export const validGuardrailAlert = (alert?: GuardrailAlertData) =>
  alert === undefined || (typeof alert?.state === "string" && typeof alert.enforced === "string")

/** Says that the guardrail policy is not in order, what that does to requests, and what to do. */
export function GuardrailAlert({ alert }: { alert?: GuardrailAlertData }) {
  const { t } = useI18n()
  if (!alert) return null
  const damaged = alert.state === "unusable"
  const effect = alert.other_process ? "Elsewhere" : alert.enforced === "blocked" ? "Blocked" : "Previous"
  return (
    <div role="alert" data-testid="guardrail-alert" className="flex flex-wrap items-center justify-between gap-x-6 gap-y-2 rounded-lg border border-destructive/40 bg-destructive-soft px-4 py-3 text-sm">
      <div className="min-w-0 flex-1 basis-72 space-y-0.5">
        <p className="font-semibold text-destructive">{t(damaged ? "settings.guardDamaged" : "settings.guardUnread")}</p>
        <p className="text-foreground">{t(`settings.${damaged ? "guardDamaged" : "guardUnread"}${effect}`)}</p>
      </div>
      {/* Only a damaged policy can be repaired on a page. */}
      {damaged && <a href="/settings?tab=guardrails" className="inline-flex items-center font-semibold text-primary underline-offset-4 hover:underline">{t("settings.guardRepairTitle")}</a>}
    </div>
  )
}

/** Short notice for screens other than Inbox so guardrail failures remain visible without repeating the full alert. */
export function GuardrailNotice({ alert }: { alert?: GuardrailAlertData }) {
  const { t } = useI18n()
  if (!alert) return null
  const damaged = alert.state === "unusable"
  return (
    <p role="alert" data-testid="guardrail-notice" className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm">
      <span className="font-semibold text-destructive">{t(damaged ? "settings.guardDamaged" : "settings.guardUnread")}</span>
      <a href="/inbox" className="inline-flex min-h-6 items-center font-medium text-primary underline-offset-4 hover:underline max-sm:min-h-11">{t("inbox.open")}</a>
    </p>
  )
}
