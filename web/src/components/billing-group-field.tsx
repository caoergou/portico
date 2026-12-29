import * as React from "react"

import { PortalErrorView } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { NativeSelect } from "@/components/ui/native-select"
import { useI18n } from "@/i18n"
import { PortalError, portalJSON, usePortal } from "@/lib/portal"
import { isAssignableBillingGroup, validBillingGroup, type BillingGroupState } from "@/pages/traces/billing-data"

export type BillingGroupWork = { dirty: boolean; busy: boolean }

/** One caller for the life of the field: give it a `key` for each caller. */
type Props = {
  callerId: string
  /** Every known group, or undefined while the groups could not be read. */
  groups: readonly { name: string }[] | undefined
  groupName: (id: string) => string
  /** Changes with the caller's account. The revision of the assignment is that of the whole account. */
  accountRevision?: string | number
  /** Another write to this account is on its way. */
  disabled?: boolean
  /** Hears about an unsaved choice and a save in progress, for the question before leaving. */
  onWork?: (work: BillingGroupWork) => void
  onSaved?: () => void
}

/** What a later read found: another group, only another account revision, or no answer. */
type Conflict = "group" | "account" | "unread"

const idle: BillingGroupWork = { dirty: false, busy: false }

/** Assigns the billing group of a person or a service account. A save that was refused as
 * stale shows the present value beside the choice, and only the next Save replaces it. */
export function BillingGroupField({ callerId, groups, groupName, accountRevision, disabled = false, onWork, onSaved }: Props) {
  const { t, locale } = useI18n()
  const path = `/admin/api/billing-groups/${encodeURIComponent(callerId)}`
  const read = usePortal<BillingGroupState>(path, 0, validBillingGroup)
  const [newer, setNewer] = React.useState<BillingGroupState>()
  const saved = newer ?? read.data
  const [draft, setDraft] = React.useState<string>()
  const [saving, setSaving] = React.useState(false)
  const [reading, setReading] = React.useState(false)
  const [conflict, setConflict] = React.useState<Conflict>()
  const [error, setError] = React.useState<unknown>()
  const [done, setDone] = React.useState(false)
  // Every later read and every saved write takes the next number. A read with an older one is ignored.
  const latest = React.useRef(0)
  const savingPut = React.useRef<AbortController>(undefined)
  const rereading = React.useRef<AbortController>(undefined)
  // A save was refused, and no read since then has said what is saved.
  const refused = React.useRef(false)
  const select = React.useRef<HTMLSelectElement>(null)
  const hint = React.useId()

  const savedGroup = saved?.primary_billing_group_id ?? ""
  const selected = draft ?? savedGroup
  const dirty = !!saved && selected !== savedGroup

  React.useEffect(() => { onWork?.({ dirty, busy: saving }) }, [dirty, saving, onWork])
  React.useEffect(() => () => onWork?.(idle), [onWork])

  // The select is disabled during a save and the buttons go away after it.
  const returnFocus = React.useRef(false)
  React.useEffect(() => {
    if (saving || reading || disabled || !returnFocus.current) return
    returnFocus.current = false
    select.current?.focus()
  }, [saving, reading, disabled])

  /** Takes a value that was read again. A choice is never set against a value that nobody has seen. */
  function accept(next: BillingGroupState, choice: string | undefined) {
    const changed = next.primary_billing_group_id !== savedGroup
    setNewer(next)
    // "Saved" is about the value that was saved, not about one that came later.
    if (changed) setDone(false)
    if (changed && (choice !== undefined || done)) setConflict("group")
    else if (choice !== undefined) { if (refused.current) setConflict("account") }
    else if (conflict !== "group") setConflict(undefined)
    refused.current = false
  }

  async function readAgain(choice?: string) {
    const turn = ++latest.current
    const controller = new AbortController()
    rereading.current = controller
    setReading(true)
    try {
      const next = await portalJSON<BillingGroupState>(path, { signal: controller.signal, validate: validBillingGroup })
      if (!controller.signal.aborted && turn === latest.current) accept(next, choice)
    } catch {
      if (!controller.signal.aborted && turn === latest.current) setConflict("unread")
    } finally {
      // Also when a newer read has cancelled this one. The read of the account does not set it.
      setReading(false)
    }
  }

  React.useEffect(() => () => {
    savingPut.current?.abort()
    rereading.current?.abort()
  }, [])

  // Count every account revision transition so an A -> B -> A bounce while a
  // read is in flight still completes a fresh read for the latest state.
  const [seenRevision, setSeenRevision] = React.useState(accountRevision)
  const [revisionTurn, setRevisionTurn] = React.useState(0)
  if (seenRevision !== accountRevision) {
    setSeenRevision(accountRevision)
    setRevisionTurn((n) => n + 1)
  }
  const [followedTurn, setFollowedTurn] = React.useState(0)
  const behind = followedTurn !== revisionTurn
  const follow = React.useEffectEvent((turn: number, targetTurn: number, next?: BillingGroupState) => {
    if (turn === latest.current) {
      if (next) accept(next, draft)
      // Without an answer the old value stays. A save with it is refused and reads again.
      else if (refused.current) setConflict("unread")
    }
    setFollowedTurn(targetTurn)
  })
  React.useEffect(() => {
    if (!behind) return
    const targetTurn = revisionTurn
    const controller = new AbortController()
    const { signal } = controller
    // A read that was sent during a save can answer after it, with the value from before.
    const turn = ++latest.current
    rereading.current?.abort()
    portalJSON<BillingGroupState>(path, { signal, validate: validBillingGroup }).then(
      (next) => { if (!signal.aborted) follow(turn, targetTurn, next) },
      () => { if (!signal.aborted) follow(turn, targetTurn) },
    )
    return () => controller.abort()
  }, [behind, revisionTurn, path])

  async function save() {
    if (!saved || saving || reading || behind || disabled || !dirty || conflict === "unread") return
    const controller = new AbortController()
    savingPut.current = controller
    const { signal } = controller
    returnFocus.current = true
    setSaving(true)
    setDone(false)
    setError(undefined)
    try {
      const next = await portalJSON<BillingGroupState>(path, {
        method: "PUT",
        body: { primary_billing_group_id: selected, revision: saved.revision },
        signal,
        validate: validBillingGroup,
      })
      if (signal.aborted) return
      latest.current++
      refused.current = false
      setNewer(next)
      setDraft(undefined)
      setConflict(undefined)
      setDone(true)
      onSaved?.()
    } catch (reason) {
      if (signal.aborted) return
      if (reason instanceof PortalError && reason.status === 409) {
        refused.current = true
        await readAgain(draft)
      } else {
        setError(reason)
      }
    } finally {
      if (!signal.aborted) setSaving(false)
    }
  }

  function reset() {
    const unknown = conflict === "unread" || refused.current
    refused.current = false
    setDraft(undefined)
    setError(undefined)
    if (!unknown) {
      setConflict(undefined)
      select.current?.focus()
      return
    }
    // What is saved is still not known.
    returnFocus.current = true
    void readAgain()
  }

  const options = React.useMemo(() => (groups ?? []).map((g) => g.name).filter(isAssignableBillingGroup)
    .sort((a, b) => groupName(a).localeCompare(groupName(b), locale)), [groups, groupName, locale])

  if (!saved) return read.error ? <PortalErrorView error={read.error} retry={read.reload} />
    : <p className="text-xs text-muted-foreground">{t("shell.loading")}</p>

  // Only a group that was assigned when the list was read can be missing from it. A later one can be new.
  const name = (id: string) => !id ? t("billing.unallocated")
    : groups && !options.includes(id) && id === read.data?.primary_billing_group_id ? t("billing.assignMissing", id) : groupName(id)
  const others = [...new Set([savedGroup, selected])].filter((id) => id && !options.includes(id))
  const waiting = saving || reading

  return (
    <div className="min-w-0 flex-1 space-y-2 wrap-anywhere" data-testid={`billing-group-${callerId}`}>
      <div className="flex flex-wrap items-center gap-2">
        <NativeSelect
          ref={select}
          aria-label={t("billing.assignLabel")}
          aria-describedby={hint}
          data-testid={`billing-group-select-${callerId}`}
          className="w-56"
          value={selected}
          disabled={waiting || disabled || !groups}
          onChange={(e) => {
            setDraft(e.currentTarget.value)
            setDone(false)
            setError(undefined)
          }}
        >
          <option value="">{t("billing.unallocated")}</option>
          {[...others, ...options].map((id) => <option key={id} value={id}>{name(id)}</option>)}
        </NativeSelect>
        {dirty && (
          <Button
            type="button"
            variant="outline"
            size="sm"
            data-testid={`billing-group-save-${callerId}`}
            aria-busy={saving}
            disabled={waiting || behind || disabled || conflict === "unread"}
            onClick={() => void save()}
          >
            {t(saving ? "billing.assignSaving" : "billing.assignSave")}
          </Button>
        )}
        {(dirty || (conflict && conflict !== "unread")) && (
          <Button
            type="button"
            variant="ghost"
            size="sm"
            data-testid={`billing-group-reset-${callerId}`}
            disabled={waiting}
            onClick={reset}
          >
            {t("billing.assignDiscard")}
          </Button>
        )}
        {done && (
          <span role="status" data-testid={`billing-group-saved-${callerId}`} className="inline-flex flex-wrap items-center gap-2 text-xs text-success">
            {t("billing.assignSaved")}
            {/* Without the kind of the target: a record can name a person, a service account or a principal. */}
            <a className="inline-flex items-center text-primary underline-offset-4 hover:underline"
              href={"/changes?" + new URLSearchParams({ q: callerId })}>{t("billing.assignHistory")}</a>
          </span>
        )}
      </div>
      <p id={hint} className="text-xs text-muted-foreground">{t("billing.assignHint")}</p>
      {conflict && (
        <div role="alert" data-testid={`billing-group-conflict-${callerId}`}
          className="flex flex-wrap items-center justify-between gap-2 rounded-lg bg-warning-soft px-3 py-2 text-xs text-foreground">
          <p className="min-w-0">
            {conflict === "unread" ? t("billing.assignConflictUnread")
              : draft === undefined ? t("billing.assignChanged", name(savedGroup))
              : t(conflict === "group" ? "billing.assignConflict" : "billing.assignConflictAccount", name(savedGroup), name(selected))}
          </p>
          {conflict === "unread" && (
            <Button
              type="button"
              variant="outline"
              size="sm"
              data-testid={`billing-group-reread-${callerId}`}
              disabled={waiting}
              onClick={() => { returnFocus.current = true; void readAgain(draft) }}
            >
              {t("billing.assignReadAgain")}
            </Button>
          )}
        </div>
      )}
      {error != null && <PortalErrorView error={error} retry={() => void save()} />}
    </div>
  )
}
