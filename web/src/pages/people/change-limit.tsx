import * as React from "react"
import { useDraft } from "./use-draft"
import { Plus } from "lucide-react"

import { PortalErrorView, PortalLoading } from "@/components/portal"
import { RadioOption } from "@/components/radio-option"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { useI18n } from "@/i18n"
import { displayCurrency } from "@/lib/currency"
import { keepInboxReturn } from "@/lib/inbox-return"
import { PortalError, portalJSON, useDebounced, useLastGood, usePortal } from "@/lib/portal"
import { LIMITS_CHANGED } from "./actions"
import { formatPoolMicros, formPeriods, groupLimits, sameLimits, validPausable, type MemberLimit, type PausableQuota, type Period } from "./data"
import { DiscardDraftDialog, LimitClockAndCurrency, LimitConfirmDialog, useFocusBack } from "./limit-shared"
import { limitVerdict } from "./meter"
import { LINK } from "../overview/overview-data"
import { usePageLeave } from "@/lib/use-page-leave"
import { SidePanel } from "./panel"
import type { GroupName } from "./service-writes"
import {
  choiceOf, fieldText, keptLimits, limitsFor, memberLimitsPath, policyPath, validPolicy,
  type Choice, type Edits, type MemberPolicy, type StoredLimit,
} from "./policy"

type Translate = ReturnType<typeof useI18n>["t"]

/** What limits a period: the amounts in effect, no limit, or that it is not known. */
export function periodLimit(t: Translate, policy: MemberPolicy, period: Period) {
  const row = policy.periods.find((p) => p.period === period)!
  if (row.source === "unknown") return t("member.notKnown")
  if (row.in_effect.some((l) => l.state === "paused")) return t("member.pausedLevel")
  // Several amounts all apply; they are never added up.
  const amounts = row.in_effect.map((l) => formatPoolMicros(l.limit, l.currency))
  return amounts.length ? amounts.reduce((some, one) => t("member.and", some, one)) : t("people.unlimited")
}

/** The level that decides a period, when it is not the member's own limit. */
function inheritedFrom(t: Translate, policy: MemberPolicy, period: Period, groupName: GroupName) {
  const row = policy.periods.find((p) => p.period === period)!
  if (row.source === "everyone") return t("people.everyoneTitle")
  return row.source === "group" ? [...new Set(row.in_effect.map((l) => groupName(l.group ?? "")))].join(" · ") : ""
}

// Chinese joins its own characters without a space.
export const phrase = (first: string, then: string) => first + (/^[ -~]/.test(then) ? " " : "") + then

const left = (t: Translate, l: MemberLimit) => l.remaining == null ? t("people.usedUnknown") : t("member.left", formatPoolMicros(l.remaining, l.currency))

/** Every limit that would apply, one line per period. */
export function limitLines(t: Translate, policy: MemberPolicy) {
  const none = t("people.unlimited")
  const lines = formPeriods.map((period) => [t(`people.${period}`), periodLimit(t, policy, period)]).filter(([, limit]) => limit !== none)
  return lines.length ? lines.map(([period, limit]) => phrase(period, limit)).join(" · ") : none
}

/** What the currencies without an exchange rate mean for this member. */
export const missingRates = (t: Translate, policy: MemberPolicy) =>
  [t("member.noRate", policy.missing_exchange_rates.join(" · ")), ...(policy.periods.some((p) => p.not_compared) ? [t("member.notCompared")] : [])].reduce(phrase)

function Result({ now, was, groupName }: { now: MemberPolicy; was: MemberPolicy; groupName: GroupName }) {
  const { t } = useI18n()
  const pools = [...new Set((now.shared ?? []).map((l) => l.group ?? ""))]
  return <>
    {formPeriods.map((period) => {
      const next = periodLimit(t, now, period), before = periodLimit(t, was, period)
      if (period !== "monthly" && next === before && next === t("people.unlimited")) return null
      const limit = phrase(t(`people.${period}`), next)
      const source = inheritedFrom(t, now, period, groupName)
      const rows = now.periods.find((p) => p.period === period)!.in_effect
      return <div key={period}>
        <p className="font-semibold">{next === before ? t("member.resultSame", limit) : t("member.resultWas", limit, before)}</p>
        {(source || rows.length > 0) && <p className="text-xs text-muted-foreground">{[source && t("member.from", source), ...rows.filter((l) => l.state !== "paused").map((l) => left(t, l))].filter(Boolean).join(" · ")}</p>}
      </div>
    })}
    {pools.map((group) => <p key={group} className="text-xs text-muted-foreground">
      {t("member.sharedLeft", groupName(group), formPeriods.flatMap((period) => now.shared!.filter((l) => l.group === group && l.period === period)).map((l) => phrase(t(`people.${l.period}`), left(t, l))).join(" · "))}
    </p>)}
    {now.shared === null && <p className="text-xs text-warning">{t("member.sharedUnread")}</p>}
    {now.missing_exchange_rates.length > 0 && <p className="text-xs text-warning">{missingRates(t, now)}</p>}
    {/* While spending is paused every request is refused, whatever is saved here. */}
    {!now.paused && now.next_request_refused && <p className="font-semibold text-destructive" data-testid="will-refuse">{t("member.willRefuse")}</p>}
    {!now.paused && now.next_request_refused === null && <p className="text-xs text-warning">{t("member.maybeRefuse")}</p>}
  </>
}

/** Why the gateway refused the limits. A limit without an exchange rate has a way out. */
function Refused({ error, retry }: { error: unknown; retry?: () => void }) {
  const { t } = useI18n()
  if (!(error instanceof PortalError) || error.param !== "currency") return <PortalErrorView error={error} retry={retry} />
  return <>
    <PortalErrorView error={error} message={t("member.rateRefused")} />
    <a href={keepInboxReturn("/settings")} className="inline-flex items-center text-primary underline-offset-4 hover:underline">{t("member.setRate")}</a>
  </>
}

type FormProps = { user: string; groupName: GroupName; limitsZone?: string; saved?: () => void; close: () => void; cancel?: () => void; onUsed: (text: string) => void; onDirtyChange?: (dirty: boolean | "saving") => void }

type PendingConfirm = { revision: number; limits: StoredLimit[]; preview: MemberPolicy }

function Form({ user, groupName, limitsZone, saved: done, close, cancel = close, onUsed, onDirtyChange }: FormProps) {
  const { t } = useI18n()
  const draft = useDraft()
  const read = usePortal<MemberPolicy>(policyPath(user), 0, validPolicy)
  // What stays in force without personal limits is the gateway's answer to an empty list.
  const inherited = usePortal<MemberPolicy>(policyPath(user, []), 0, validPolicy)
  // The form stays while a changed policy is read again.
  const saved = useLastGood(read)
  const [picked, setPicked] = React.useState<Choice>()
  const [edits, setEdits] = React.useState<Edits>({})
  const [more, setMore] = React.useState(false)
  const [busy, setBusy] = React.useState(false)
  const [conflict, setConflict] = React.useState(false)
  const [reviewed, setReviewed] = React.useState(false)
  const [error, setError] = React.useState<unknown>()
  const [confirming, setConfirming] = React.useState<PendingConfirm>()
  const form = React.useRef<HTMLFormElement>(null)
  useFocusBack(form, busy, !!confirming)
  // The form may arrive after the panel has already taken focus.
  const ready = !!saved
  React.useLayoutEffect(() => {
    if (ready && form.current?.closest?.('[role="dialog"]') === document.activeElement) {
      form.current?.querySelector<HTMLInputElement>("input:checked, input:not(:disabled)")?.focus()
    }
  }, [ready])

  const stored = saved?.limits ?? []
  // After a pause that did not keep the limits, nothing is chosen for the administrator.
  const choice = picked ?? (saved?.limits ? choiceOf(saved.limits) : undefined)
  const next = choice && limitsFor(choice, stored, edits)
  const wanted = next && "limits" in next ? next.limits : undefined
  const unchanged = !choice || (!!wanted && !!saved?.limits && sameLimits({ revision: 0, limits: wanted }, { revision: 0, limits: saved.limits }))
  const asked = wanted && !unchanged ? policyPath(user, wanted) : null
  const input = JSON.stringify([choice, edits])
  const settled = useDebounced(input, 300) === input
  const preview = usePortal<MemberPolicy>(settled ? asked : null, 0, validPolicy)
  const problem = settled && next && "problem" in next ? next : undefined
  const changedElsewhere = conflict || (!!preview.data && !!saved && preview.data.revision !== saved.revision)

  React.useLayoutEffect(() => {
    onDirtyChange?.(busy ? "saving" : !!saved && !unchanged)
  }, [busy, saved, unchanged, onDirtyChange])

  const month = (preview.data ?? saved)?.periods.find((p) => p.period === "monthly")?.in_effect[0]
  const total = !month ? "" : month.spent === null || month.held === null ? t("member.usedMonthUnknown")
    : t("member.usedMonth", formatPoolMicros(month.spent + month.held, month.currency))
  const used = month?.unpriced_requests && month.spent != null && month.held != null ? t("people.known", total) : total
  React.useEffect(() => { onUsed(used) }, [used, onUsed])

  function chooseOption(value: Choice) {
    setPicked(value)
    setConfirming(undefined)
    setError(undefined)
  }
  function updateEdit(period: Period, value: string) {
    setEdits({ ...edits, [period]: value })
    setConfirming(undefined)
    setError(undefined)
  }

  if (!saved) return <div className="p-4">{read.loading ? <PortalLoading /> : <PortalErrorView error={read.error} retry={read.reload} />}</div>

  async function saveSnapshot(revision: number, limits: StoredLimit[]) {
    if (busy) return
    const current = draft()
    setBusy(true)
    setError(undefined)
    try {
      await portalJSON<PausableQuota>(memberLimitsPath(user), {
        method: "PUT", body: { revision, limits },
        validate: (r) => validPausable(r) && r.revision > revision,
      })
      window.dispatchEvent(new Event(LIMITS_CHANGED))
      if (!current()) return
      setConfirming(undefined)
      onDirtyChange?.(false)
      done?.()
      close()
    } catch (err) {
      if (err instanceof PortalError && err.status === 409) {
        setConfirming(undefined)
        setConflict(true)
      } else setError(err)
      setBusy(false)
    }
  }
  function submit(e: React.FormEvent) {
    e.preventDefault()
    if (busy || !preview.data || changedElsewhere || !wanted) return
    if (!preview.data.paused && preview.data.next_request_refused === true && saved!.next_request_refused !== true) {
      setError(undefined)
      setConfirming({ revision: saved!.revision, limits: wanted, preview: preview.data })
      return
    }
    void saveSnapshot(saved!.revision, wanted)
  }
  function loadCurrent() {
    setConflict(false)
    setConfirming(undefined)
    setReviewed(true)
    read.reload()
    inherited.reload()
    preview.reload()
  }

  function clearFree(period: Period) {
    const cleared = { ...edits, [period]: "" }
    const left = limitsFor("amount", stored, cleared)
    setConfirming(undefined)
    setError(undefined)
    // Without any other personal limit, that is the default.
    if ("problem" in left && left.problem === "empty") setPicked("default")
    else setEdits(cleared)
  }

  const base = inherited.data
  const sources = base ? new Set(base.periods.map((p) => p.source).filter((s) => s !== "none")) : undefined
  const only = sources?.size === 1 ? [...sources][0] : undefined
  const defaults = !base ? inherited.loading ? t("member.checking") : ""
    : base.groups_unknown && !base.periods.some((p) => p.in_effect.length) ? t("member.defaultUnknown")
      : formPeriods.filter((p) => periodLimit(t, base, p) !== t("people.unlimited")).map((p) => {
        const limit = phrase(t(`people.${p}`), periodLimit(t, base, p)), source = inheritedFrom(t, base, p, groupName)
        return source ? t("member.fromSource", limit, source) : limit
      })
  const fields = formPeriods.filter((p) => p === "monthly" || more || edits[p] !== undefined || stored.some((l) => l.period === p))
  const formBase = choiceOf(stored) === "none" ? [] : stored
  const also = choice === "amount" ? keptLimits(formBase) : []
  const replaced = also.filter((l) => wanted && !wanted.some((w) => w.period === l.period && w.currency === l.currency))
  const kept = also.filter((l) => !replaced.includes(l))
  const named = (limits: StoredLimit[]) => limits.map((l) => t(`people.${l.period}`) + " " + formatPoolMicros(l.amount, l.currency)).join(" · ")
  const currency = displayCurrency()
  const activeZone = saved.timezone || limitsZone
  const resets = (preview.data ?? saved).periods.flatMap((p) => {
    const at = p.in_effect.find((l) => l.resets_at)?.resets_at
    return at ? [{ period: p.period, at }] : []
  })
  const storedCurrencies = stored.filter((l) => !l.unlimited).map((l) => l.currency)
  // While the shared limit is used up, a higher personal one changes nothing. Near it, both count.
  const sharedLimit = saved.shared?.find((l) => l.state === "reached") ?? saved.shared?.find((l) => l.state === "near")

  return (
    <form ref={form} onSubmit={submit} noValidate className="flex min-h-0 flex-1 flex-col">
      <div className="min-h-0 flex-1 space-y-4 overflow-y-auto p-4 wrap-anywhere">
        <LimitClockAndCurrency inputCurrency={currency} storedCurrencies={storedCurrencies} limitsZone={activeZone} resets={resets} />
        {sharedLimit?.group && <p data-testid="limit-shared-close">
          {sharedLimit.state === "reached" ? t("member.sharedReached", groupName(sharedLimit.group))
            : t(sharedLimit.remaining == null ? "member.sharedClose" : "member.sharedCloseLeft", groupName(sharedLimit.group), limitVerdict(t, sharedLimit).percent, formatPoolMicros(sharedLimit.remaining ?? 0, sharedLimit.currency))}{" "}
          <a className={LINK} href={keepInboxReturn(groupLimits(sharedLimit.group, "pool"))}>{t("member.sharedCloseLink")}</a>
        </p>}
        {saved.paused && <p className="text-warning">{t(saved.limits ? "member.pausedPanel" : "member.pausedPanelUnknown")}</p>}
        <fieldset disabled={busy} className="min-w-0 space-y-2">
          <legend className="sr-only">{t("member.limits")}</legend>
          <RadioOption name="limit-choice" value="default" chosen={choice} choose={chooseOption}
            title={t(only === "group" ? "member.useGroupDefault" : only === "everyone" ? "member.useEveryoneDefault" : "member.useDefault")}
            note={typeof defaults === "string" ? defaults : defaults.length ? defaults.map((line) => <span key={line} className="block">{line}</span>) : t("member.defaultNone")}>
            {!base && inherited.error && <div className="pe-3 ps-10"><PortalErrorView message={t("member.unread")} error={inherited.error} retry={inherited.reload} /></div>}
          </RadioOption>
          <RadioOption name="limit-choice" value="amount" chosen={choice} choose={chooseOption} title={t("member.setAmount")} note={t("member.setAmountNote")}>
            {choice === "amount" && <div className="space-y-2 pe-3 pb-3 ps-10">
              {fields.map((period) => {
                const wrong = !!problem && (problem.period ?? "monthly") === period
                // A period can be free of every default beside another with an amount.
                if (edits[period] === undefined && formBase.some((l) => l.period === period && l.unlimited)) return <div key={period} className="flex min-h-9 flex-wrap items-center gap-x-2 max-md:min-h-11">
                  <span className="w-16 shrink-0">{t(`people.${period}`)}</span>
                  <span className="font-semibold">{t("member.chooseNone")}</span>
                  <Button type="button" variant="link" className="px-1" aria-label={t("member.clearFreeOf", t(`people.${period}`))} onClick={() => clearFree(period)}>{t("member.clearFree")}</Button>
                </div>
                return <label key={period} className="flex items-center gap-2">
                  <span className="w-16 shrink-0">{t(`people.${period}`)}</span>
                  <Input className="w-32 tabular-nums" inputMode="decimal" autoComplete="off" name={"limit-" + period}
                    value={edits[period] ?? fieldText(formBase, period)}
                    aria-invalid={wrong || undefined} aria-describedby={wrong ? "limit-problem" : undefined}
                    onChange={(e) => updateEdit(period, e.currentTarget.value)} />
                  <span className="text-muted-foreground">{currency}</span>
                </label>
              })}
              {problem && <p id="limit-problem" role="alert" className="text-xs text-destructive">{t(problem.problem === "invalid" ? "member.badAmount" : "member.enterAmount")}</p>}
              {fields.length < formPeriods.length
                ? <Button type="button" variant="link" className="-ms-1 px-1" onClick={() => setMore(true)}><Plus />{t("member.addPeriods")}</Button>
                : <p className="text-xs text-muted-foreground">{t("member.blankPeriod")}</p>}
              {replaced.length > 0 && <p className="text-xs">{t("member.replaced", named(replaced))}</p>}
              {kept.length > 0 && <p className="text-xs text-muted-foreground">{t("member.keeps", named(kept))}</p>}
            </div>}
          </RadioOption>
          <RadioOption name="limit-choice" value="none" chosen={choice} choose={chooseOption} title={t("member.chooseNone")} note={t("member.chooseNoneNote")} />
        </fieldset>
        {changedElsewhere ? <div role="alert" className="space-y-2 rounded-lg bg-warning-soft p-3" data-testid="limit-conflict">
          <p>{t("member.conflict")}</p>
          <Button type="button" variant="outline" onClick={loadCurrent}>{t("member.loadCurrent")}</Button>
        </div> : <div role="status" className="space-y-1 border-s-2 border-primary ps-3" data-testid="limit-result">
          {reviewed && <p className="text-xs text-muted-foreground">{t("people.review")}</p>}
          {unchanged ? <p className="text-muted-foreground">{t("member.unchanged")}</p>
            : problem ? <p className="text-muted-foreground">{t("member.enterAmount")}</p>
              : preview.data ? <>
                <p className="text-xs text-muted-foreground">{t("member.result")}</p>
                <Result now={preview.data} was={saved} groupName={groupName} />
              </>
                : preview.error ? <Refused error={preview.error} retry={preview.reload} />
                  : <p className="text-muted-foreground">{t("member.checking")}</p>}
        </div>}
        {!confirming && error != null && <Refused error={error} />}
      </div>
      <div className="flex flex-wrap gap-2 border-t p-4">
        <Button type="submit" disabled={busy || changedElsewhere || !preview.data}>{t("member.save")}</Button>
        <Button type="button" variant="outline" disabled={busy} onClick={cancel}>{t("overview.pending.cancel")}</Button>
      </div>
      <LimitConfirmDialog
        open={!!confirming}
        title={t("people.confirmBlockTitle")}
        description={t("people.confirmBlockMember")}
        busy={busy}
        error={error}
        onConfirm={() => { if (confirming) void saveSnapshot(confirming.revision, confirming.limits) }}
        onCancel={() => { setConfirming(undefined); setError(undefined) }}
      >
        {confirming && <Result now={confirming.preview} was={saved} groupName={groupName} />}
      </LimitConfirmDialog>
    </form>
  )
}

export type LimitDiscard = {
  ask?: (go: () => void) => void
  onDirtyChange: (dirty: boolean) => void
  requestClose: (close: () => void) => void
  open: boolean
  onKeep: () => void
  onDiscard: () => void
}

export function useLimitDiscard(): LimitDiscard {
  const [dirty, setDirty] = React.useState(false)
  const [pending, setPending] = React.useState<(() => void) | null>(null)
  const ask = React.useCallback((go: () => void) => { setPending(() => go) }, [])
  usePageLeave("people", dirty ? ask : undefined, "panel")
  const onDirtyChange = React.useCallback((next: boolean) => {
    setDirty(next)
    if (!next) setPending(null)
  }, [])
  return {
    ask: dirty ? ask : undefined,
    onDirtyChange,
    requestClose: (close) => { if (dirty) setPending(() => close); else close() },
    open: pending !== null,
    onKeep: () => setPending(null),
    onDiscard: () => { const go = pending; setDirty(false); setPending(null); go?.() },
  }
}

/** The panel that changes one member's limit. It is open while `user` is set. */
export function ChangeLimit({ user, name, groupName, limitsZone, saved, close, discard, returnFocus }: {
  user?: string
  name: string
  groupName: GroupName
  limitsZone?: string
  saved?: () => void
  close: () => void
  discard?: LimitDiscard
  returnFocus?: (user: string) => HTMLElement | null | undefined
}) {
  const { t } = useI18n()
  // Retain the heading and return target during the exit animation, never the draft.
  const [shown, setShown] = React.useState({ user: "", name: "" })
  const [used, setUsed] = React.useState("")
  const [state, setState] = React.useState<boolean | "saving">(false)
  const [askDiscard, setAskDiscard] = React.useState(false)
  const discardDirty = discard?.onDirtyChange
  const onDirty = React.useCallback((dirty: boolean | "saving") => {
    setState(dirty)
    if (!dirty) setAskDiscard(false)
    discardDirty?.(!!dirty)
  }, [discardDirty])
  React.useEffect(() => {
    if (!user) discardDirty?.(false)
  }, [user, discardDirty])
  if (user && (shown.user !== user || shown.name !== name)) {
    setShown({ user, name })
    setUsed("")
    setAskDiscard(false)
  }
  const requestClose = () => {
    if (discard) discard.requestClose(close)
    else if (state) setAskDiscard(true)
    else close()
  }
  return (
    <>
      <SidePanel
        open={!!user}
        close={requestClose}
        title={t("member.changeFor", shown.name)}
        description={used || t("member.limits")}
        returnFocus={returnFocus && shown.user ? () => returnFocus(shown.user) : undefined}
      >
        {user && <Form key={user} user={user} groupName={groupName} limitsZone={limitsZone} saved={saved} close={close} cancel={discard ? requestClose : close} onUsed={setUsed} onDirtyChange={onDirty} />}
      </SidePanel>
      <DiscardDraftDialog
        saving={state === "saving"}
        open={discard ? discard.open : askDiscard}
        onKeep={discard ? discard.onKeep : () => setAskDiscard(false)}
        onDiscard={discard ? discard.onDiscard : () => { setState(false); setAskDiscard(false); close() }}
      />
    </>
  )
}
