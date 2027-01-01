import * as React from "react"

import { ListedIP } from "@/components/ip-place"
import { callerText, ServiceAccountName } from "@/components/service-account"
import { DayRow, Time, useNow } from "@/components/time"
import { Button } from "@/components/ui/button"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { useI18n } from "@/i18n"
import { clientName } from "@/lib/client-name"
import { formatDuration } from "@/lib/time"
import { useTime } from "@/lib/time-zone"
import { opensRow, plainClick } from "@/lib/rows"
import { tokenCounts } from "../usage/data"
import { noEgress, outcome, recordsAttempts, redacted, requestName, shownStatus, type Attempt, type Trace } from "./data"
import { FundingLabel, subscriptionLabels } from "./funding"
import { Cause, costKnown, costText, OutcomeDot, recordPath, statusText } from "./detail"
import { fromConsole, Origin, useTested } from "./origin"

type T = ReturnType<typeof useI18n>["t"]

function switched(attempts: Attempt[]) {
  return new Set(attempts.map((a) => a.connection_id || a.account_name || a.supplier_name).filter(Boolean)).size > 1
}

function Attempts({ attempts }: { attempts: Attempt[] }) {
  const { t, locale } = useI18n()
  const hops = attempts.map((a, i) => t("traces.attemptHop", i + 1, a.account_name || t("status.account"),
    a.http_status ? `HTTP ${a.http_status}` : statusText(a.status, t), a.latency_ms === undefined ? "—" : formatDuration(a.latency_ms, locale, t))).join(" → ")
  return <Tooltip>
    <TooltipTrigger asChild>
      <span tabIndex={0} className="rounded-xs text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring">
        {t(switched(attempts) ? "traces.attemptFallback" : "traces.attemptSame", attempts.length)}<span className="sr-only"> {hops}</span>
      </span>
    </TooltipTrigger>
    <TooltipContent side="top" sideOffset={6} className="max-w-sm wrap-anywhere tabular-nums">{hops}</TooltipContent>
  </Tooltip>
}

// A phone gives a tap near a control to that control. A line with a handler of its own keeps
// the tap, which then opens the record through the row.
const keepTap = () => {}

// What sets a request apart from a normal one. A normal request has nothing here.
function notes(row: Trace, t: T): React.ReactNode[] {
  const status = shownStatus(row.status, row.cause), kind = outcome(status), word = statusText(status, t)
  const failed = (kind === "error" || kind === "denied") && status !== "aborted"
  return [
    kind !== "ok" && <span className={failed ? kind === "error" ? "text-destructive" : "text-warning" : undefined}>
      {failed && row.cause ? t("traces.reason", word, "\n").split("\n").map((part, i) => <React.Fragment key={i}>{i > 0 && <Cause row={row} short />}{part}</React.Fragment>) : word}
    </span>,
    noEgress(row) && t("traces.noOutbound"),
    recordsAttempts(row) && !row.attempts?.length && !noEgress(row) && row.status !== "pending" && row.observed?.kind !== "running"
      && t("traces.attemptsMissing"),
    !noEgress(row) && !!row.attempts && row.attempts.length > 1 && <Attempts attempts={row.attempts} />,
    redacted(row) && t("traces.guardrailRedacted", row.redacted_count!),
  ].filter(Boolean)
}

export function Results({ rows, names, open }: { rows: Trace[]; names: Map<string, string>; open: (id: string) => void }) {
  const { t, locale } = useI18n()
  const time = useTime()
  const now = useNow()
  const tested = useTested()
  // Seven columns need room beside the sidebar, so the width of the list decides, not that of the window.
  return <div className="@container"><Table className="table-fixed tabular-nums">
    <TableHeader className="@max-4xl:hidden"><TableRow>
      <TableHead className="w-24 whitespace-normal">{t("traces.started", time.zoneNames(rows.map((r) => r.time)))}</TableHead>
      <TableHead className="w-1/8">{t("overview.members.person")}</TableHead>
      <TableHead>{t("status.model")}</TableHead>
      <TableHead className="w-1/6">{t("request.client")}</TableHead>
      <TableHead className="w-32 text-right">{t("traces.tokens")}</TableHead>
      <TableHead className="w-20 text-right">{t("traces.elapsed")}</TableHead>
      <TableHead className="w-28 text-right">{t("usage.cost")}</TableHead>
    </TableRow></TableHeader>
    <TableBody>{rows.map((r, i) => {
      const fullName = callerText(r, names, t)
      // Shorten only the member name on narrow rows. Keep the account note, client and IP intact.
      const name = !fullName || r.service_account ? fullName
        : <span title={fullName} className="inline-block max-w-1/2 truncate align-bottom">{fullName}</span>
      const ip = r.client_ip && <ListedIP value={r.client_ip} place={r.client_ip_location} />
      const { input, output } = tokenCounts(r.dims)
      const sources = subscriptionLabels(r, t)
      const count = (n: number | null) => n === null ? "—" : n.toLocaleString("en-US")
      const measured = input !== null || output !== null
      const showTokens = measured || recordsAttempts(r)
      const tokens = `${count(input)} / ${count(output)}`
      const elapsed = r.latency_ms === undefined ? null : <span className="whitespace-nowrap">{formatDuration(r.latency_ms, locale, t)}</span>
      const cost = <span className={costKnown(r) ? "" : "text-muted-foreground"}>{costText(r, t)}</span>
      // Without the column heading, the hidden text names the fact too.
      const missing = (shown = "—", label?: "traces.elapsed" | "traces.tokens") => {
        const why = t(noEgress(r) ? "traces.noOutbound" : "status.unknown")
        return <span className="text-muted-foreground"><span aria-hidden>{shown}</span><span className="sr-only">{label ? t("traces.reason", t(label), why) : why}</span></span>
      }
      const internal = fromConsole(r), feature = tested(r)
      const client = internal ? <Origin row={r} /> : r.client === "none" ? t("traces.clientMissing") : r.client ? clientName(r.client, t, r.client_version) : t("traces.clientUnrecorded")
      const more = notes(r, t)
      const newDay = i === 0 || time.day(rows[i - 1].time) !== time.day(r.time)
      return <React.Fragment key={r.request_id}>
      {newDay && <DayRow at={rows.filter((x) => time.day(x.time) === time.day(r.time)).map((x) => x.time)} now={now} spans={[{ columns: 1, className: "@4xl:hidden", zone: true }, { columns: 7, className: "hidden @4xl:table-cell" }]} />}
      <TableRow className="*:align-top *:whitespace-normal *:wrap-anywhere" onClick={(e) => { if (opensRow(e)) open(r.request_id) }}>
        <TableCell className="text-muted-foreground @max-4xl:hidden"><Time form="row" value={r.time} /></TableCell>
        <TableCell className="@max-4xl:hidden" title={fullName}>
          {r.service_account ? <ServiceAccountName id={r.user} account={r.service_account} stacked /> : <span className="line-clamp-2">{fullName}</span>}
        </TableCell>
        <TableCell className="@max-4xl:px-0 max-md:pt-0 max-md:pb-3">
          {/* On a phone the first line of the name is 44px high, and the dot and the cost stand on it. */}
          <div data-row-main="" className="flex items-start gap-x-2 @max-4xl:flex-wrap">
            <span className="flex h-5 items-center max-md:h-11"><OutcomeDot status={shownStatus(r.status, r.cause)} />{outcome(r.status) === "ok" && <span className="sr-only">{statusText(r.status, t)}</span>}</span>
            {/* A link, so that the browser can copy its address or open it beside the list. */}
            <Button asChild variant="link" className="h-auto min-w-0 shrink justify-start p-0 text-left font-mono font-normal whitespace-normal text-foreground max-md:py-3">
              <a href={recordPath(r.request_id)} data-request-id={r.request_id} data-row-title="" aria-haspopup="dialog" onClick={(e) => {
                if (!plainClick(e)) return
                e.preventDefault()
                open(r.request_id)
              }} onKeyDown={(e) => {
                if (e.key !== "ArrowUp" && e.key !== "ArrowDown") return
                e.preventDefault()
                // The headings of the days lie between the rows.
                const links = [...e.currentTarget.closest("tbody")?.querySelectorAll<HTMLElement>("[data-request-id]") ?? []]
                links[links.indexOf(e.currentTarget) + (e.key === "ArrowDown" ? 1 : -1)]?.focus()
              }}>{requestName(r, t) || <span className="font-sans">{t("request.model_unrecorded")}</span>}</a>
            </Button>
            <span className={r.cost_estimated || r.charge === "unpriced_search_fee" ? "basis-full whitespace-normal pb-1 @4xl:hidden" : "ms-auto shrink-0 ps-2 text-right max-md:leading-11 @4xl:hidden"}>{cost}</span>
          </div>
          {r.funding && ["subscription_quota", "paygo", "mixed", "free_pool"].includes(r.funding.mode) && <p className="text-xs font-medium wrap-anywhere">
            <FundingLabel source={r.funding} names={sources} />
          </p>}
          {/* Without columns the same facts stand below the model. The area to tap the time covers no other text, so it is lower than 44px. */}
          <div className="text-xs text-muted-foreground md:flex md:justify-between md:gap-4 @4xl:hidden">
            <p onClick={keepTap}>{name && <>{name} · </>}{client}{feature && <> · {feature}</>}{ip && <> · {ip}</>}</p>
            <p className="shrink-0"><Time form="row" value={r.time} className={more.length ? "max-md:after:inset-y-0" : "max-md:after:top-0 max-md:after:-bottom-3"} /> · {elapsed || missing("—", "traces.elapsed")}{showTokens && <> · {measured ? t("traces.tokensLine", tokens) : missing(t("traces.tokensLine", "—"), "traces.tokens")}</>}</p>
          </div>
          {more.length > 0 && <p data-notes onClick={keepTap} className="text-xs text-muted-foreground">{more.map((part, n) => <React.Fragment key={n}>{n > 0 && " · "}{part}</React.Fragment>)}</p>}
        </TableCell>
        <TableCell className="@max-4xl:hidden">
          <span className={internal || r.client && r.client !== "none" ? "" : "text-muted-foreground"}>{client}</span>
          {feature && <span className="block text-xs text-muted-foreground">{feature}</span>}
          {ip && <span className="block text-xs text-muted-foreground">{ip}</span>}
        </TableCell>
        <TableCell className="text-right @max-4xl:hidden">{showTokens && (measured ? tokens : missing())}</TableCell>
        <TableCell className="text-right @max-4xl:hidden">{elapsed || missing()}</TableCell>
        <TableCell className="text-right @max-4xl:hidden">{cost}</TableCell>
      </TableRow>
      </React.Fragment>
    })}</TableBody>
  </Table></div>
}
