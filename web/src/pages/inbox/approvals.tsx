import * as React from "react"

import { Heading } from "@/components/heading"
import { StatusDot } from "@/components/status-dot"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { useI18n } from "@/i18n"
import { unitMoney } from "@/lib/currency"
import { inputOnly } from "@/lib/model-price"
import { useTime } from "@/lib/time-zone"
import { capabilityLabel, formatCount, groupLabel, type AccessRequest, type Routes } from "../overview/overview-data"

type Asker = { name: string; groups?: string[] | null }
type Pool = { name: string; pct: number; tone: "success" | "warning" | "destructive" }
export type Askers = ReadonlyMap<string, Asker>

const poolLook = {
  success: ["muted", "text-muted-foreground"], warning: ["warn", "text-warning"], destructive: ["danger", "text-destructive"],
} as const

const nameOf = (people: Askers, user: string) => people.get(user)?.name || user

function useMoment() {
  const time = useTime()
  return (at?: string) => at && Number.isFinite(Date.parse(at)) ? time.full(at) : ""
}

/** The requests for access that wait for a decision. Approving takes one click and can be
 * taken back in the notice that follows. Declining asks first: the member reads the note. */
export function AccessRequests({ requests, people, summaries, pools, busy, approve, decline }: {
  requests: readonly AccessRequest[]
  people: Askers
  summaries?: Routes["model_summaries"]
  /** The fullest shared limit of a group, by the ID of the group. */
  pools: ReadonlyMap<string, Pool>
  busy: boolean
  approve: (request: AccessRequest) => void
  decline: (request: AccessRequest, trigger: HTMLElement) => void
}) {
  const { t, locale } = useI18n()
  const moment = useMoment()
  function price(target: string) {
    const summary = summaries?.[target], p = summary?.price
    if (typeof p?.input !== "number" || typeof p.output !== "number") return ""
    const input = unitMoney(p.input, p.currency || "USD")
    return inputOnly(summary?.model_type, p.output) ? t("inbox.reqPriceInput", input) + " · " + t("models.inputOnly") : t("inbox.reqPrice", input, unitMoney(p.output, p.currency || "USD"))
  }
  return <section data-testid="inbox-approvals" className="space-y-3 border-t pt-4">
    <div className="space-y-1">
      <div className="flex items-baseline gap-2">
        <Heading level={3}>{t("inbox.section.approvals")}</Heading>
        <span className="text-xs font-semibold tabular-nums text-muted-foreground">{formatCount(requests.length, locale)}</span>
      </div>
      <p className="text-xs text-muted-foreground">{t("models.approveMemberOnly")}</p>
    </div>
    <ul className="divide-y border-y">
      {requests.map((request) => {
        const who = nameOf(people, request.user), target = capabilityLabel(request.capability)
        const groups = people.get(request.user)?.groups ?? []
        const pool = groups.map((g) => pools.get(g)).find(Boolean)
        const facts = [
          groups.length > 0 && t("inbox.reqGroup", groups.map((g) => pools.get(g)?.name || groupLabel(g, t("overview.flow.admin_group"))).join(" · ")),
          price(target),
          moment(request.created) && t("inbox.reqSubmitted", moment(request.created)),
        ].filter(Boolean)
        return <li key={request.id} data-request-id={request.id} className="flex flex-col gap-3 py-4 md:flex-row md:items-center md:justify-between">
          <div className="min-w-0 flex-1 space-y-1 wrap-anywhere">
            <p><span className="font-semibold">{who}</span> {t("inbox.asksFor")} <code className="font-mono text-xs font-semibold">{target}</code></p>
            <p className={request.reason.trim() ? "text-sm" : "text-sm text-muted-foreground"}>{request.reason.trim() ? t("inbox.reason", request.reason.trim()) : t("inbox.no_reason")}</p>
            <ul className="flex flex-wrap gap-x-4 gap-y-1 text-xs text-muted-foreground tabular-nums">
              {facts.map((fact) => <li key={fact as string}>{fact}</li>)}
              {pool && <li><StatusDot tone={poolLook[pool.tone][0]} className={poolLook[pool.tone][1]}
                label={t("inbox.reqBudget", pool.name, `${Math.floor(pool.pct)}%`)} /></li>}
            </ul>
          </div>
          <div className="flex shrink-0 gap-2">
            <Button type="button" variant="outline" data-testid={`inbox-approve-${request.id}`} aria-label={t("inbox.approveAria", who, target)}
              disabled={busy} onClick={() => approve(request)}>{t("inbox.approve")}</Button>
            <Button type="button" variant="outline" data-testid={`inbox-reject-${request.id}`} aria-label={t("inbox.rejectAria", who, target)}
              aria-haspopup="dialog" disabled={busy} onClick={(e) => decline(request, e.currentTarget)}>{t("inbox.decline")}</Button>
          </div>
        </li>
      })}
    </ul>
  </section>
}

/** Declines one request. The note stays when the dialog is closed or the gateway does not answer. */
export function DeclineDialog({ request, people, note, setNote, busy, failure, decline, close, afterClose }: {
  request?: AccessRequest
  people: Askers
  note: string
  setNote: (note: string) => void
  busy: boolean
  failure?: React.ReactNode
  decline: () => void
  close: () => void
  /** Moves the focus, because the row of the request can be gone. */
  afterClose: () => void
}) {
  const { t } = useI18n()
  const who = request ? nameOf(people, request.user) : ""
  return <Dialog open={!!request} onOpenChange={(open) => { if (!open && !busy) close() }}>
    {request && <DialogContent data-testid="inbox-decline-dialog" showCloseButton={!busy} closeLabel={t("keys.close")}
      onCloseAutoFocus={(e) => { e.preventDefault(); afterClose() }}>
      <form className="space-y-4" onSubmit={(e) => { e.preventDefault(); if (!busy) decline() }}>
        <DialogHeader>
          <DialogTitle className="wrap-anywhere">{t("inbox.declineTitle", who, capabilityLabel(request.capability))}</DialogTitle>
          <DialogDescription>{t("inbox.declineHint", who)}</DialogDescription>
        </DialogHeader>
        <label className="block space-y-1 text-sm">
          <span>{t("overview.pending.note")}</span>
          <Input data-testid="inbox-decline-note" value={note} disabled={busy} onChange={(e) => setNote(e.currentTarget.value)} />
        </label>
        {failure}
        <DialogFooter className="flex-row justify-end">
          <Button type="button" variant="outline" disabled={busy} onClick={close}>{t("overview.pending.cancel")}</Button>
          <Button type="submit" variant="destructive" data-testid="inbox-decline-confirm" disabled={busy}>{t("inbox.decline")}</Button>
        </DialogFooter>
      </form>
    </DialogContent>}
  </Dialog>
}

/** What was decided before: who asked for what and why, who decided, when, and the note. */
export function DecidedRequests({ requests, people }: { requests: readonly AccessRequest[]; people: Askers }) {
  const { t } = useI18n()
  const moment = useMoment()
  return <ul className="divide-y">
    {requests.map((item) => {
      const approved = item.status === "approved", reason = item.reason?.trim(), note = item.note?.trim()
      const decided = [item.decided_by && t("inbox.decidedBy", nameOf(people, item.decided_by)), moment(item.decided_at)].filter(Boolean).join(" · ")
      return <li key={item.id} className="space-y-1 py-3">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <p><span className="font-semibold">{nameOf(people, item.user)}</span> {t("inbox.askedFor")} <code className="font-mono text-xs">{capabilityLabel(item.capability)}</code></p>
          <StatusDot tone={approved ? "ok" : "danger"} className={approved ? "text-xs text-success" : "text-xs text-destructive"}
            label={t(approved ? "inbox.statusApproved" : "inbox.statusRejected")} />
        </div>
        <p className={reason ? "text-xs" : "text-xs text-muted-foreground"}>{reason ? t("inbox.reason", reason) : t("inbox.no_reason")}</p>
        {decided && <p className="text-xs text-muted-foreground">{decided}</p>}
        {note && <p className="text-xs">{t("inbox.noteText", note)}</p>}
      </li>
    })}
  </ul>
}
