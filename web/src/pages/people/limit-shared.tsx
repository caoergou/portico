import * as React from "react"

import { PortalErrorView } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { useI18n } from "@/i18n"
import { money } from "@/lib/currency"
import { dayText, namedZone } from "@/lib/time"
import { useTime } from "@/lib/time-zone"
import { formPeriods, formatPoolMicros, type AffectedMember, type Group, type LimitEffect, type Period, type Person, type Quota } from "./data"
import type { GroupName } from "./service-writes"

type Translate = ReturnType<typeof useI18n>["t"]

/** The newest version of a document. It stays while a newer one is read, so a draft on top of it stays too. */
export function useNewest<T extends { revision: number }>(data?: T): [T | undefined, (data: T) => void] {
  const [kept, keep] = React.useState<T>()
  const newer = !!data && (!kept || data.revision > kept.revision)
  if (newer) keep(data)
  return [newer ? data : kept, keep]
}

/** While a save runs, its button and the fields are off, which drops the focus. Afterwards it goes back into the form,
 * or once the form is back, when the saved values are read again in its place (away). The answer asks for the same
 * before a read that no save started. */
export function useFocusBack(form: React.RefObject<HTMLFormElement | null>, busy: boolean, asking: boolean, away = false) {
  const saving = React.useRef(false)
  React.useEffect(() => {
    if (busy) { saving.current = true; return }
    if (!saving.current || away) return
    saving.current = false
    const now = document.activeElement
    // A panel takes the focus itself when the focused field goes away.
    const lost = !now || now === document.body || now.matches(":disabled") || now.getAttribute("role") === "dialog"
    if (!asking && lost) form.current?.querySelector<HTMLElement>("input:not(:disabled)")?.focus()
  }, [form, busy, asking, away])
  return () => { saving.current = true }
}

/** These dialogs have no trigger of their own, so they remember what had the focus. */
export function useOpener() {
  const opener = React.useRef<{ from: HTMLElement | null; form?: Element | null; panel?: HTMLElement | null }>({ from: null })
  return {
    keep: () => {
      const active = document.activeElement as HTMLElement | null
      const from = active === document.body ? null : active
      const panel = from?.closest<HTMLElement>('[role="dialog"]') ?? document.querySelector<HTMLElement>('[data-slot="sheet-content"][data-state="open"]')
      opener.current = { from, form: from?.closest("form"), panel }
    },
    restore: (e: Event) => {
      e.preventDefault()
      const { from, form, panel } = opener.current
      const back = from?.isConnected && !from.matches(":disabled") && from !== panel ? from
        : form?.isConnected ? form.querySelector<HTMLElement>("input:not(:disabled)") : null
      if (back) back.focus()
      else if (panel?.isConnected) (panel.querySelector<HTMLElement>("[data-copy-link]") ?? panel).focus()
    },
  }
}

const shownMembers = 5

const limitText = (t: Translate, l: Quota["limits"][number]) =>
  l.amount === 0 ? t("people.pausedSpend") : money(l.amount / 1_000_000, l.currency)

/** The amount each member gets, as the gateway decided it: the group's own, and the default for everyone in the other periods. */
export function EachMember({ limits }: { limits: Group["member_limits"] }) {
  const { t } = useI18n()
  if (!limits) return <p className="text-warning">{t("people.limitUnknown")}</p>
  const of = (layer: string) => formPeriods.flatMap((period) => limits.filter((l) => l.layer === layer && l.period === period))
  const own = of("group")
  // One amount of zero refuses everything, whatever the other periods say.
  if (own.some((l) => l.amount === 0)) return <p>{t("people.pausedSpend")}</p>
  return <>
    {own.map((l) => <div key={l.period + l.currency} className="flex flex-wrap items-baseline gap-x-1.5">
      <span className="tabular-nums">{limitText(t, l)}</span>
      <span className="text-xs text-muted-foreground">{t(`people.${l.period}`)}</span>
    </div>)}
    {!limits.length && <p className="text-muted-foreground">{t("people.none")}</p>}
    {of("everyone").map((l) => <p key={l.period + l.currency} className="text-xs text-muted-foreground tabular-nums">
      {t("people.everyoneApplies", t(`people.${l.period}`), limitText(t, l))}
    </p>)}
  </>
}

export function usedText(t: Translate, m: Pick<AffectedMember, "period" | "currency" | "used">) {
  if (m.used === undefined || !m.period || !m.currency) return ""
  const key = m.period === "daily" ? "people.usedDaily" : m.period === "weekly" ? "people.usedWeekly" : "people.usedMonthly"
  return t(key, money(m.used / 1_000_000, m.currency))
}

/** What saving would change, computed by the gateway. */
export function EffectText({ effect, limitsZone, group }: { effect: LimitEffect; limitsZone?: string; /** The limits of a group also cover service accounts. */ group?: boolean }) {
  const { t } = useI18n()
  const time = useTime()
  const rest = effect.affected - Math.min(effect.members.length, shownMembers)
  return (
    <div className="space-y-2" data-testid={group ? "group-effect" : "everyone-effect"}>
      <p>
        {effect.affected === 0 ? t("people.everyoneNobody")
          : effect.affected === 1 ? t(group ? "people.groupAffectedOne" : "people.everyoneAffectedOne")
            : t(group ? "people.groupAffected" : "people.everyoneAffected", effect.affected)}
        {effect.unlimited > 0 && " " + t("people.everyoneUnlimited", effect.unlimited)}
      </p>
      {effect.refused > 0 && <p className="font-semibold text-destructive">{t("people.everyoneRefused", effect.refused)}</p>}
      {effect.affected > 0 && (
        <ul className="space-y-1 text-xs text-muted-foreground tabular-nums">
          {effect.members.slice(0, shownMembers).map((m) => (
            <li key={m.user}>
              <span className="text-foreground">{m.name || m.user}</span>
              {usedText(t, m) && " · " + usedText(t, m)}
              {m.refused && <span className="text-destructive"> · {t("people.everyoneWillStop")}</span>}
            </li>
          ))}
          {rest > 0 && <li>{t("people.everyoneRest", rest)}</li>}
          {limitsZone && limitsZone !== time.zoneName() && effect.members.some((m) => usedText(t, m)) && <li>{t("time.zone", limitsZone)}</li>}
        </ul>
      )}
      {effect.unknown > 0 && <p className="text-xs text-warning">{t("people.everyoneUnknown", effect.unknown)}</p>}
    </div>
  )
}

/** Centered confirmation dialog shown only when lowering a limit would block active usage. */
export function LimitConfirmDialog({
  open,
  title,
  description,
  children,
  error,
  busy,
  confirmLabel,
  cancelLabel,
  onConfirm,
  onCancel,
}: {
  open: boolean
  title: string
  description: string
  children?: React.ReactNode
  error?: unknown
  busy: boolean
  confirmLabel?: string
  cancelLabel?: string
  onConfirm: () => void
  onCancel: () => void
}) {
  const { t } = useI18n()
  const cancel = React.useRef<HTMLButtonElement>(null)
  const { keep, restore } = useOpener()
  // The buttons were off while the save ran, which drops the focus.
  React.useEffect(() => { if (open && !busy && error != null) cancel.current?.focus() }, [open, busy, error])
  return (
    <Dialog open={open} onOpenChange={(next) => { if (!next && !busy) onCancel() }}>
      <DialogContent showCloseButton={!busy} className="max-w-md" closeLabel={t("keys.close")} onOpenAutoFocus={keep} onCloseAutoFocus={restore} data-testid="limit-confirm-dialog">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{description}</DialogDescription>
        </DialogHeader>
        {children && <div className="space-y-2 text-sm">{children}</div>}
        {error != null && <PortalErrorView error={error} />}
        <DialogFooter>
          <Button ref={cancel} type="button" variant="outline" disabled={busy} onClick={onCancel}>
            {cancelLabel ?? t("overview.pending.cancel")}
          </Button>
          <Button type="button" variant="destructive" disabled={busy} onClick={onConfirm} data-testid="limit-confirm-submit">
            {confirmLabel ?? t("people.confirmBlockAction")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/** Centered dialog asking before discarding unsaved limit edits. */
export function DiscardDraftDialog({
  open,
  onKeep,
  onDiscard,
  saving,
}: {
  saving?: boolean
  open: boolean
  onKeep: () => void
  onDiscard: () => void
}) {
  const { t } = useI18n()
  const { keep, restore } = useOpener()
  return (
    <Dialog open={open} onOpenChange={(next) => { if (!next) onKeep() }}>
      <DialogContent className="max-w-md" closeLabel={t("keys.close")} onOpenAutoFocus={keep} onCloseAutoFocus={restore} data-testid="limit-discard-dialog">
        <DialogHeader>
          <DialogTitle>{t(saving ? "people.leaveSaving" : "people.leaveTitle")}</DialogTitle>
          <DialogDescription>{saving ? t("people.savingNote") : t("people.leaveNote", t("people.leaveLimitNote"))}</DialogDescription>
        </DialogHeader>
        <DialogFooter>
          <Button type="button" variant="outline" onClick={onKeep}>
            {t(saving ? "people.stay" : "people.keepEditing")}
          </Button>
          <Button type="button" variant="destructive" onClick={onDiscard} data-testid="limit-discard-confirm">
            {t(saving ? "people.leave" : "people.discard")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/** Explicit input currency, original stored currencies when different, conversion note, and reset clock. */
export function LimitClockAndCurrency({
  inputCurrency,
  storedCurrencies,
  limitsZone,
  resets = [],
}: {
  inputCurrency: string
  storedCurrencies: readonly string[]
  limitsZone?: string
  /** The next reset of each period that has a limit. */
  resets?: readonly { period: Period; at: string }[]
}) {
  const { t, locale } = useI18n()
  const uniqueStored = [...new Set(storedCurrencies.filter((c) => /^[A-Z]{3}$/.test(c)))]
  const differs = uniqueStored.some((c) => c !== inputCurrency)
  const zoneLabel = limitsZone ? namedZone(limitsZone) : ""
  const time = useTime()
  const next = resets.map(({ period, at }) => {
    const day = time.day(at)
    if (!day) return ""
    const stamp = t("people.resetTime", dayText(day, locale, "short"), time.row(at).slice(0, 5), time.zoneName(at))
    return (resets.length > 1 ? t(`people.${period}`) + " · " : "") + t("people.resetAt", stamp)
  }).filter(Boolean).join(" · ")
  return (
    <div className="space-y-0.5 text-xs text-muted-foreground" data-testid="limit-clock-currency">
      <p>
        {[
          t("people.currencyInput", inputCurrency),
          differs ? t("people.currencyStored", uniqueStored.join(" · ")) : "",
          zoneLabel ? t("people.resetZone", zoneLabel) : "",
        ].filter(Boolean).join(" · ")}
      </p>
      {differs && <p>{t("people.currencyConversion")}</p>}
      {next && <p className="tabular-nums">{next}</p>}
    </div>
  )
}

/** One-line primary reason why a member cannot spend now, read from the gateway's sorted limits. */
export function blockedReason(t: Translate, person: Person, groupName: GroupName): string {
  const reason = blockedBy(t, person, groupName)
  const row = person.limits?.find((l) => l.state === "reached")
  // Without the amounts held for requests, this limit would still have room.
  if (person.limit_state !== "reached" || !row?.held || row.spent == null || row.spent >= row.limit) return reason
  return t("people.blockedHeld", reason, formatPoolMicros(row.held, row.currency))
}

function blockedBy(t: Translate, person: Person, groupName: GroupName): string {
  const top = person.limits?.find((l) => l.state === "paused" || l.state === "reached") ?? person.limits?.[0]
  if (person.limit_state === "paused" || top?.state === "paused") {
    if (top?.layer === "person") return t("people.blockedPersonPaused")
    if (top?.layer === "group" && top.group) return t("people.blockedGroupPaused", groupName(top.group))
    return t("people.blockedOtherPaused")
  }
  if (person.limit_state === "reached" || top?.state === "reached") {
    if (top?.layer === "group_pool" && top.group) return t("people.blockedSharedReached", groupName(top.group))
    if (top?.layer === "person") return t("people.blockedPersonReached")
    if (top?.layer === "group" && top.group) return t("people.blockedGroupReached", groupName(top.group))
    if (top?.layer === "everyone") return t("people.blockedEveryoneReached")
    return t("people.blockedOtherReached")
  }
  return ""
}

/** One-line summary of the present Everyone default limits, or empty when none are set. */
export function everyoneSummaryText(t: Translate, quota?: Quota): string {
  if (!quota || !quota.limits.length) return ""
  const active = formPeriods.flatMap((period) =>
    quota.limits.filter((l) => l.period === period && !l.unlimited),
  )
  if (!active.length) return ""
  return active.map((l) => `${t(`people.${l.period}`)} ${formatPoolMicros(l.amount, l.currency)}`).join(" · ")
}
