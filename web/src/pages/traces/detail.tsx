import { DemoSwitch } from "@/components/demo-notice"
import * as React from "react"
import { ArrowDown, ArrowUp, Check, Link, X } from "lucide-react"

import { useCopyFeedback } from "@/components/copy-id"
import { PortalEmpty, PortalErrorView, PortalLoading } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { Sheet, SheetClose, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { useI18n } from "@/i18n"
import { en } from "@/i18n/en"
import { PortalError, usePortal } from "@/lib/portal"
import { costWords } from "@/lib/charge"
import { estimateAmount, formatUnitMoney, inDisplay } from "@/lib/currency"
import { auditPath, exact, exactBill, outcome, shownStatus, validAudit, type Audit, type Trace } from "./data"
import { costReasonName } from "./filters"
import { RequestView } from "./request"

const tones = { denied: "bg-warning", ok: "bg-success", error: "bg-destructive", unknown: "bg-muted-foreground", pending: "bg-chart-2" }
type T = ReturnType<typeof useI18n>["t"]

/** The result of a request in words. */
export function statusText(status: string, t: T) {
  if (status === "aborted") return t("request.canceled")
  const kind = outcome(status)
  return t(kind === "pending" ? "request.running" : kind === "unknown" ? "traces.legendUnconfirmed" : `status.${kind}`)
}

// A client that leaves is no fault, so it has no alarming color.
const tone = (status: string) => status === "aborted" ? "bg-muted-foreground" : tones[outcome(status)]
export const OutcomeDot = ({ status }: { status: string }) => <span aria-hidden className={`size-1.5 shrink-0 rounded-full ${tone(status)}`} />

export function Outcome({ status, cause }: { status: string; cause?: string }) {
  const { t } = useI18n()
  const shown = shownStatus(status, cause)
  return <span className="inline-flex items-center gap-1.5"><OutcomeDot status={shown} />{statusText(shown, t)}</span>
}

/** Whether the whole cost is a known amount. */
export function costKnown(row: Trace) {
  const { cost, pending, unbilled } = exactBill(row)
  return !row.charge && !unbilled && !pending && Object.keys(cost).length > 0
}

export function planSettlement(row: Trace) {
  return row.funding?.mode === "subscription_quota" && costKnown(row) && Object.values(exactBill(row).cost).every(amount => amount === 0)
}

/** The list uses display settings. The record keeps the currencies of its parts. */
export function costText(row: Trace, t: T, recorded = false): string {
  const amounts = exactBill(row).cost
  if (planSettlement(row)) {
    return row.subscription_estimate ? t("vendors.fundEstimated", estimateAmount(row.subscription_estimate)) : t("vendors.fundEstimateMissing")
  }
  const known = Object.entries(recorded ? amounts : inDisplay(amounts)).map(([code, amount]) => formatUnitMoney(amount, code))
  return costWords(known, row.charge, costKnown(row), t)
}

/** Why the cost of a finished request is pending, as the reasons above the list say it. */
export const pendingReason = (row: Trace, t: T) =>
  row.charge === "pending" && row.cost_status !== "running" ? costReasonName(row.cost_status ?? "", t) : ""

// The gateway names the cause. A cause this version does not know still shows
// the recorded text.
export function Cause({ row, short = false }: { row: Trace; short?: boolean }) {
  const { t } = useI18n()
  const key = `cause.${short ? "short." : ""}${row.cause}`
  return <>{t(key in en ? key as keyof typeof en : short ? "cause.short.unknown" : "cause.unknown")}</>
}

const PROTOCOL_LABELS: Record<string, string> = {
  "openai-chat": "OpenAI Chat Completions",
  chat: "OpenAI Chat Completions",
  "openai-responses": "OpenAI Responses",
  responses: "OpenAI Responses",
  anthropic: "Anthropic Messages",
  messages: "Anthropic Messages",
  gemini: "Gemini",
  "portico-decision": "Portico Decisions",
}

export function formatProtocol(protocol: string): string {
  const key = protocol.trim().toLowerCase()
  return PROTOCOL_LABELS[key] ?? protocol
}

export function formatServiceTier(
  tier: string,
  t: (key: keyof typeof en, ...args: (string | number)[]) => string,
): string {
  const key = `traces.serviceTier.${tier.trim().toLowerCase()}` as keyof typeof en
  return key in en ? t(key) : tier
}

export function formatEgress(
  egress: string | undefined,
  egressName: string | undefined,
  t: (key: keyof typeof en, ...args: (string | number)[]) => string,
): string {
  if (egressName) return egressName
  if (egress === "system") return t("traces.tech.egressSystem")
  if (egress === "direct") return t("traces.tech.egressDirect")
  return egress ?? ""
}

export function TraceBody({ id, names }: { id: string; names: Map<string, string> }) {
  const { t } = useI18n()
  const query = usePortal<Audit>(id ? auditPath(new URLSearchParams({ id })) : null, 0, validAudit)
  const row = exact(query.data?.rows ?? [], id)
  return (
    <div key={id} className="text-sm wrap-anywhere tabular-nums" aria-live="polite">
      {query.loading ? <PortalLoading /> : query.error && !(query.error instanceof PortalError && query.error.status === 404)
        ? <PortalErrorView error={query.error} retry={query.reload} /> : !row ? <PortalEmpty title={t("traces.missing")} />
          : <RequestView row={row} names={names} />}
    </div>
  )
}

// The record on its own, without the filters of the list behind it.
export const recordPath = (id: string) => "/traces?" + new URLSearchParams({ id })

export function TraceSheet({ id, rows, names, select, restore }: {
  id: string; rows: readonly { request_id: string }[]; names: Map<string, string>; select: (id: string) => void; restore: () => void
}) {
  const { t } = useI18n()
  const { state: copyState, copy: copyValue, reset: resetCopy } = useCopyFeedback()
  const prevId = React.useRef(id)
  React.useEffect(() => {
    if (prevId.current !== id) {
      prevId.current = id
      resetCopy()
    }
  }, [id, resetCopy])
  const copied = copyState === "copied" ? true : copyState === "failed" ? false : undefined
  async function copy() {
    await copyValue(new URL(recordPath(id), window.location.origin).href)
  }
  const index = rows.findIndex((r) => r.request_id === id)
  const adjacent = (step: number) => index >= 0 ? rows[index + step]?.request_id : undefined
  function move(step: number) {
    const next = adjacent(step)
    if (next) select(next)
  }
  return <Sheet open={!!id} onOpenChange={(open) => { if (!open) select("") }}>
    <SheetContent showCloseButton={false} className="w-full! gap-0 md:max-w-3xl!"
      onCloseAutoFocus={(e) => { e.preventDefault(); restore() }}
      onKeyDown={(e) => { if (rows.length > 1 && ["ArrowDown", "ArrowUp"].includes(e.key)) { e.preventDefault(); move(e.key === "ArrowDown" ? 1 : -1) } }}>
      <DemoSwitch panel />
      <SheetHeader className="flex-row items-center justify-between border-b">
        <div className="min-w-0">
          <SheetTitle>{t("status.details")}</SheetTitle>
          <SheetDescription className="sr-only">{id}</SheetDescription>
        </div>
        <div className="flex gap-1">
          {rows.length > 1 && (
            <>
              <Button variant="ghost" size="icon" disabled={!adjacent(-1)} aria-label={t("traces.prev")} onClick={() => move(-1)}><ArrowUp /></Button>
              <Button variant="ghost" size="icon" disabled={!adjacent(1)} aria-label={t("traces.next")} onClick={() => move(1)}><ArrowDown /></Button>
            </>
          )}
          <Button variant="ghost" size="icon" aria-label={t("traces.copyLink")} title={t("traces.copyLink")} onClick={copy}>{copied ? <Check /> : <Link />}</Button>
          <SheetClose asChild><Button variant="ghost" size="icon" aria-label={t("status.close")}><X /></Button></SheetClose>
        </div>
      </SheetHeader>
      {/* The icon shows that it worked. Only a refusal needs words. */}
      <p role="status" className={copied === false ? "border-b px-4 py-2 text-xs text-warning" : "sr-only"}>{copied !== undefined && t(copied ? "traces.linkCopied" : "traces.linkManual")}</p>
      <div className="min-h-0 overflow-y-auto p-4">
        <TraceBody id={id} names={names} />
      </div>
    </SheetContent>
  </Sheet>
}
