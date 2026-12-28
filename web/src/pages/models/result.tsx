import * as React from "react"

import { StatusDot } from "@/components/status-dot"
import { Time } from "@/components/time"
import { useI18n } from "@/i18n"
import { en } from "@/i18n/en"
import { exactDuration } from "@/lib/time"
import { useTime } from "@/lib/time-zone"
import { tracePath } from "../status/data"
import { StateDot } from "../status/verdict"
import type { Directory } from "./data"
import type { Result, SupplierState, SupplierStatus, TestOutcome } from "./suppliers"

type Key = keyof typeof en
type T = ReturnType<typeof useI18n>["t"]

export function SupplierDot({ status, testing }: { status: SupplierState; testing?: boolean }) {
  const { t } = useI18n()
  return testing ? <StatusDot tone="muted" label={t("models.testing")} /> : <StateDot state={status} />
}

export function reasonText(t: T, reason = "unknown") {
  const key = `models.why_${reason}`
  return t(key in en ? key as Key : "models.why_unknown")
}

/** Why no request reaches a supplier: a setting that stops every call, or a pause of the routing. */
export function SupplierNotes({ status: { problem, skipped, skipped_until } }: { status: Pick<SupplierStatus, "problem" | "skipped" | "skipped_until"> }) {
  const { t } = useI18n()
  const time = useTime()
  return <>
    {problem && <p className="text-xs text-destructive">{reasonText(t, problem)}</p>}
    {skipped && <p data-skipped="" className="text-xs text-warning">{skipped_until ? t("models.skippedUntil", time.minute(skipped_until)) : t("models.skipped")}</p>}
  </>
}

// What the provider answered comes first; the gateway's reading of a known
// error code follows it.
export function resultTitle(t: T, r: Result) {
  if (!r.http_status) return reasonText(t, r.reason)
  const code = "HTTP " + r.http_status
  return !r.reason || r.reason === "http_error" ? code : code + " · " + reasonText(t, r.reason)
}

function noMessage(t: T, r: Result) {
  if (r.error_code) return r.error_code
  if (!r.test || !r.http_status || r.http_status < 400) return ""
  return t(r.reply_format === "empty" ? "models.replyEmpty" : r.reply_format === "json" ? "models.replyNoText" : "models.replyNotJSON")
}

export const protocolName = (d: Directory, id: string) => d.protocols.find((p) => p.id === id)?.name ?? id

/** One failure, word for word. `format` names the API format when the others work. */
export function Failure({ result: r, format }: { result: Result; format?: string }) {
  const { t, locale } = useI18n()
  const note = r.message ? "" : noMessage(t, r)
  return (
    <div data-failure={r.route_id} className="mt-3 space-y-1 border-s-2 border-destructive ps-3 text-sm">
      <div className="flex flex-wrap items-baseline justify-between gap-x-4">
        <span className="font-semibold">{format && format + " · "}{resultTitle(t, r)}</span>
        <span className="text-xs text-muted-foreground tabular-nums">
          {t(r.test ? "models.fromTest" : "models.fromRequest")} · <Time form="relative" value={r.at} /> · {exactDuration(r.elapsed_ms, locale, t)}
        </span>
      </div>
      {r.message && <p className="font-mono wrap-anywhere">{r.message}</p>}
      {note && <p className="text-muted-foreground wrap-anywhere">{note}</p>}
      {r.request_id && (
        <a className="inline-flex items-center text-xs text-primary hover:underline max-md:min-h-11" href={tracePath(r.request_id)}>{t("models.fullError")}</a>
      )}
    </div>
  )
}

/** Links to the request records of what passed in a test, one for each API format. A failure has its own link. */
export function PassedRecords({ outcome, d }: { outcome?: TestOutcome; d: Directory }) {
  const { t } = useI18n()
  return outcome?.results.map((r) => r.ok && r.request_id && <React.Fragment key={r.route_id}>{" "}<a data-test-record="" href={tracePath(r.request_id)}
    className="inline-flex items-center text-xs text-primary hover:underline max-md:min-h-11">{outcome.results.length > 1 ? t("request.view_of", protocolName(d, r.protocol)) : t("request.view")}</a></React.Fragment>)
}

// Formats that failed in the same way are one failure for the reader.
export function Failures({ results, d, others }: { results: Result[]; d: Directory; others: string[] }) {
  const { t } = useI18n()
  const same = results.every((r) => r.http_status === results[0].http_status && r.reason === results[0].reason && r.message === results[0].message)
  if (!results.length) return null
  if (same && !others.length) return <Failure result={results[0]} />
  return (
    <>
      {results.map((r) => <Failure key={r.route_id} result={r} format={protocolName(d, r.protocol)} />)}
      {others.length > 0 && <p data-still-works="" className="mt-2 text-sm">{t("models.stillWorks", others.map((p) => protocolName(d, p)).join(", "))}</p>}
    </>
  )
}
