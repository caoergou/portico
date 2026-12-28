import * as React from "react"

import { PortalErrorView } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import { hasPortalKey, usePortal } from "@/lib/portal"
import { cn } from "@/lib/utils"
import { slotsPath, validSlots, type Slot } from "./slot-data"

function RemovalWarning({ groups, slots, model }: { groups?: string[] | null; slots?: Slot[]; model: string }) {
  const { t, locale } = useI18n()
  const list = new Intl.ListFormat(locale)
  const affected = slots?.filter(s => s.primary_model === model || s.fallback_models?.includes(model)).map(s => s.name) ?? []
  // A long list scrolls, so that the buttons below it stay on a phone.
  const long = affected.length > 8
  return <>
    {groups && <p className="mt-1 text-warning">
      {groups.length > 0 && <span className="block">{t("models.removeGroups", list.format(groups))}</span>}
      {t("models.removeGrants")}
    </p>}
    {affected.length > 0 && <div data-fixed-names="" className="mt-1 text-warning">
      <p tabIndex={long ? 0 : undefined} className={cn(long && "max-h-32 overflow-y-auto")}>{t("models.removeSlotWarning", list.format(affected))}</p>
      <a className="inline-flex items-center underline underline-offset-4 max-md:min-h-11" href="/models?tab=aliases">{t("models.repointSlotsFirst")}</a>
    </div>}
  </>
}

type Question = { label: string; busy: boolean; run: () => void; cancel: () => void; size?: "sm"; autoFocus?: boolean; testId?: string }

export function Confirm({ children, label, busy, run, cancel, size, autoFocus, testId }: Question & { children: React.ReactNode }) {
  const { t } = useI18n()
  return (
    <div role="alert" data-confirm="" className="mt-3 flex flex-wrap items-center gap-2 text-sm">
      <div className="min-w-0 flex-1 basis-60 wrap-anywhere max-sm:basis-full">{children}</div>
      <Button variant="outline" size={size} data-cancel="" autoFocus={autoFocus} onClick={cancel}>{t("models.cancel")}</Button>
      <Button variant="destructive" size={size} data-testid={testId} disabled={busy} onClick={run}>{label}</Button>
    </div>
  )
}

/** Asks before a provider is removed from a model. Without another provider the fixed names of the model
 * stop working, so they have to be known before the answer. Only a person who signed in with a key
 * can answer without them: the gateway never lists them for a key, and a refused read would end the session. */
export function ConfirmRemoval({ model, provider, groups, others, busy, ...question }: Omit<Question, "label"> & {
  model: string; provider: string; groups?: string[] | null
  /** Whether the directory shows another provider. Groups to revoke mean that there is none. */
  others: boolean
}) {
  const { t } = useI18n()
  const last = !others || groups != null
  // A delayed read is never a shared one, so every question gets a new answer.
  const unlisted = last && hasPortalKey()
  const slots = usePortal(last && !unlisted ? slotsPath : null, 1, validSlots)
  return <Confirm {...question} label={t("models.removeRow")} busy={busy || (last && !unlisted && !slots.data)}>
    <p>{t("models.removeCheck", model, provider)}</p>
    <RemovalWarning groups={groups} model={model} slots={slots.data?.slots} />
    {unlisted && <p className="mt-1 text-warning">{t("models.removeSlotsKey")}</p>}
    {slots.loading && <p role="status" className="mt-1 text-muted-foreground">{t("models.removeSlotsReading")}</p>}
    {slots.error && <PortalErrorView error={slots.error} message={t("models.removeSlotsUnread")} retry={slots.reload} />}
  </Confirm>
}
